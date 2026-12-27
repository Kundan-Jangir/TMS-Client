package com.tms.musichost

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.wifi.WifiManager
import android.os.Build
import android.os.IBinder
import androidx.core.app.NotificationCompat
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import mobile.Engine
import mobile.Mobile
import org.json.JSONObject

data class SourceItem(
    val key: String,
    val chatId: Long,
    val title: String,
    val trackCount: Int,
    val lastMessageId: Long,
)

data class TgChannelItem(
    val chatId: Long,
    val title: String,
    val username: String,
    val isPrivate: Boolean,
)

data class HostState(
    val running: Boolean = false,
    val listenAddr: String = "127.0.0.1:8080",
    val trackCount: Int = 0,
    val telegramReady: Boolean = false,
    val cacheBytes: Long = 0L,
    val subsonicUrl: String = "http://127.0.0.1:8080",
    val bitchordUrl: String = "",
    val error: String = "",
    val authState: String = "idle",
    val authError: String = "",
    val scanning: Boolean = false,
    val scanStatus: String = "",
    val savedApiId: Int = 0,
    val savedApiHash: String = "",
    val sources: List<SourceItem> = emptyList(),
)

class MusicHostService : Service() {

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private var engine: Engine? = null
    private var pollJob: Job? = null
    private var wifiLock: WifiManager.WifiLock? = null

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        when (intent?.action) {
            ACTION_STOP -> {
                stopEngineAndSelf()
                return START_NOT_STICKY
            }
            ACTION_START, null -> {
                startInForeground("Starting local music server...")
                startEngine()
            }
        }
        return START_STICKY
    }

    override fun onDestroy() {
        pollJob?.cancel()
        pollJob = null
        releaseWifiLock()
        try {
            engine?.stop()
        } catch (_: Exception) {
        }
        engine = null
        activeEngine = null
        _state.value = _state.value.copy(running = false)
        super.onDestroy()
    }

    private fun startEngine() {
        if (engine != null) return
        scope.launch {
            try {
                val dataDir = filesDir.resolve("tms").absolutePath
                val eng = Mobile.newEngine(dataDir)
                eng.start(DEFAULT_ADDR)
                engine = eng
                activeEngine = eng

                acquireWifiLock()

                _state.value = _state.value.copy(
                    running = true,
                    listenAddr = DEFAULT_ADDR,
                    subsonicUrl = eng.openSubsonicBaseURL(),
                    bitchordUrl = eng.bitChordManifestURL(),
                    error = "",
                )
                updateNotification("Running on $DEFAULT_ADDR")
                startPolling(eng)
            } catch (e: Exception) {
                _state.value = _state.value.copy(
                    running = false,
                    error = e.message ?: "Failed to start engine",
                )
                stopSelf()
            }
        }
    }

    private fun startPolling(eng: Engine) {
        pollJob?.cancel()
        pollJob = scope.launch {
            while (engine === eng) {
                try {
                    val json = JSONObject(eng.statusJSON())
                    val tracks = json.optInt("track_count", 0)
                    val tgReady = json.optBoolean("telegram_ready", false)
                    val cacheBytes = json.optLong("cache_bytes", 0L)
                    val running = json.optBoolean("running", true)

                    val authJson = JSONObject(eng.authStateJSON())
                    val aState = authJson.optString("state", "idle")
                    val aErr = authJson.optString("error", "")
                    val scanning = authJson.optBoolean("scanning", false)
                    val scanStatus = authJson.optString("scan_status", "")
                    val apiId = authJson.optInt("api_id", 0)
                    val apiHash = authJson.optString("api_hash", "")

                    val srcArr = org.json.JSONArray(eng.sourcesJSON())
                    val srcList = mutableListOf<SourceItem>()
                    for (i in 0 until srcArr.length()) {
                        val o = srcArr.getJSONObject(i)
                        srcList.add(
                            SourceItem(
                                key = o.optString("key", ""),
                                chatId = o.optLong("chat_id", 0L),
                                title = o.optString("title", "Untitled"),
                                trackCount = o.optInt("track_count", 0),
                                lastMessageId = o.optLong("last_message_id", 0L),
                            )
                        )
                    }

                    _state.value = _state.value.copy(
                        running = running,
                        trackCount = tracks,
                        telegramReady = tgReady,
                        cacheBytes = cacheBytes,
                        authState = aState,
                        authError = aErr,
                        scanning = scanning,
                        scanStatus = scanStatus,
                        savedApiId = apiId,
                        savedApiHash = apiHash,
                        sources = srcList,
                    )
                    updateNotification(
                        "Running • $tracks tracks • " +
                            if (tgReady) "Telegram connected" else "Login pending"
                    )
                } catch (_: Exception) {
                }
                delay(1500)
            }
        }
    }

    private fun stopEngineAndSelf() {
        pollJob?.cancel()
        pollJob = null
        releaseWifiLock()
        try {
            engine?.stop()
        } catch (_: Exception) {
        }
        engine = null
        activeEngine = null
        _state.value = _state.value.copy(running = false)
        stopForeground(STOP_FOREGROUND_REMOVE)
        stopSelf()
    }

    private fun startInForeground(text: String) {
        ensureChannel()
        val notif = buildNotification(text)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            startForeground(NOTIF_ID, notif, ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC)
        } else {
            startForeground(NOTIF_ID, notif)
        }
    }

    private fun updateNotification(text: String) {
        val nm = getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        nm.notify(NOTIF_ID, buildNotification(text))
    }

    private fun buildNotification(text: String): Notification {
        val openIntent = PendingIntent.getActivity(
            this,
            0,
            Intent(this, MainActivity::class.java),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        val stopIntent = PendingIntent.getService(
            this,
            1,
            Intent(this, MusicHostService::class.java).apply { action = ACTION_STOP },
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        return NotificationCompat.Builder(this, CHANNEL_ID)
            .setSmallIcon(android.R.drawable.ic_media_play)
            .setContentTitle("TMS Music Host")
            .setContentText(text)
            .setOngoing(true)
            .setContentIntent(openIntent)
            .addAction(android.R.drawable.ic_menu_close_clear_cancel, "Stop", stopIntent)
            .build()
    }

    private fun ensureChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val nm = getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
            val ch = NotificationChannel(
                CHANNEL_ID,
                "Music Host Server",
                NotificationManager.IMPORTANCE_LOW,
            )
            nm.createNotificationChannel(ch)
        }
    }

    private fun acquireWifiLock() {
        try {
            val wm = applicationContext.getSystemService(Context.WIFI_SERVICE) as WifiManager
            val mode = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                WifiManager.WIFI_MODE_FULL_LOW_LATENCY
            } else {
                @Suppress("DEPRECATION")
                WifiManager.WIFI_MODE_FULL_HIGH_PERF
            }
            wifiLock = wm.createWifiLock(mode, "TMSMusicHost:WifiLock").apply {
                setReferenceCounted(false)
                acquire()
            }
        } catch (_: Exception) {
        }
    }

    private fun releaseWifiLock() {
        try {
            wifiLock?.let { if (it.isHeld) it.release() }
        } catch (_: Exception) {
        }
        wifiLock = null
    }

    companion object {
        const val ACTION_START = "com.tms.musichost.START"
        const val ACTION_STOP = "com.tms.musichost.STOP"
        private const val CHANNEL_ID = "tms_host_channel"
        private const val NOTIF_ID = 1001
        private const val DEFAULT_ADDR = "127.0.0.1:8080"

        private val _state = MutableStateFlow(HostState())
        val state: StateFlow<HostState> = _state.asStateFlow()

        @Volatile
        private var activeEngine: Engine? = null

        fun connectTelegram(apiId: Int, apiHash: String, phone: String): String? {
            val eng = activeEngine ?: return "Start the server first"
            return try {
                eng.configureTelegram(apiId.toLong(), apiHash)
                eng.startTelegramLogin(phone)
                null
            } catch (e: Exception) {
                e.message ?: "Failed to start Telegram login"
            }
        }

        fun submitCode(code: String) {
            activeEngine?.submitTelegramCode(code.trim())
        }

        fun submitPassword(password: String) {
            activeEngine?.submitTelegramPassword(password)
        }

        fun scanChannel(channel: String): String? {
            val eng = activeEngine ?: return "Start the server first"
            return try {
                eng.scanChannel(channel.trim())
                null
            } catch (e: Exception) {
                e.message ?: "Failed to start scan"
            }
        }

        fun listChannels(): List<TgChannelItem> {
            val eng = activeEngine ?: return emptyList()
            return try {
                val raw = eng.listChannelsJSON()
                val arr = org.json.JSONArray(raw)
                val out = mutableListOf<TgChannelItem>()
                for (i in 0 until arr.length()) {
                    val o = arr.getJSONObject(i)
                    out.add(
                        TgChannelItem(
                            chatId = o.optLong("chat_id", 0L),
                            title = o.optString("title", "Untitled"),
                            username = o.optString("username", ""),
                            isPrivate = o.optBoolean("is_private", true),
                        )
                    )
                }
                out
            } catch (_: Exception) {
                emptyList()
            }
        }

        fun logoutTelegram() {
            try {
                activeEngine?.logoutTelegram()
            } catch (_: Exception) {
            }
        }

        fun removeSource(sourceKey: String): String? {
            val eng = activeEngine ?: return "Start the server first"
            return try {
                eng.removeSource(sourceKey)
                null
            } catch (e: Exception) {
                e.message ?: "Failed to remove source"
            }
        }

        fun start(context: Context) {
            val intent = Intent(context, MusicHostService::class.java).apply { action = ACTION_START }
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                context.startForegroundService(intent)
            } else {
                context.startService(intent)
            }
        }

        fun stop(context: Context) {
            val intent = Intent(context, MusicHostService::class.java).apply { action = ACTION_STOP }
            context.startService(intent)
        }
    }
}
