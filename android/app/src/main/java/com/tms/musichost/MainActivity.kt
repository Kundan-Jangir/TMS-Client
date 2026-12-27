package com.tms.musichost

import android.Manifest
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.PowerManager
import android.provider.Settings
import android.widget.Toast
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.core.Animatable
import androidx.compose.animation.core.FastOutSlowInEasing
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.darkColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.scale
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

class MainActivity : ComponentActivity() {

    private val notifPermission = registerForActivityResult(
        ActivityResultContracts.RequestPermission()
    ) { }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            notifPermission.launch(Manifest.permission.POST_NOTIFICATIONS)
        }

        setContent {
            MaterialTheme(
                colorScheme = darkColorScheme(
                    background = Color(0xFF07090B),
                    surface = Color(0xFF111620),
                    primary = Color(0xFF22D3EE),
                    secondary = Color(0xFF38BDF8),
                )
            ) {
                val state by MusicHostService.state.collectAsState()
                var showSplash by remember { mutableStateOf(true) }

                LaunchedEffect(Unit) {
                    delay(1400)
                    showSplash = false
                }

                Box(modifier = Modifier.fillMaxSize().background(Color(0xFF07090B))) {
                    AnimatedVisibility(
                        visible = !showSplash,
                        enter = fadeIn(tween(350)),
                    ) {
                        HostDashboard(
                            state = state,
                            onToggle = {
                                if (state.running) MusicHostService.stop(this@MainActivity)
                                else MusicHostService.start(this@MainActivity)
                            },
                            onCopy = { label, value -> copyText(label, value) },
                            onBatterySettings = { openBatteryOptimization() },
                            onConnectTelegram = { apiId, apiHash, phone ->
                                val err = MusicHostService.connectTelegram(apiId, apiHash, phone)
                                if (err != null) Toast.makeText(this@MainActivity, err, Toast.LENGTH_LONG).show()
                            },
                            onSubmitCode = { code -> MusicHostService.submitCode(code) },
                            onSubmitPassword = { pw -> MusicHostService.submitPassword(pw) },
                            onScanChannel = { ch ->
                                val err = MusicHostService.scanChannel(ch)
                                if (err != null) Toast.makeText(this@MainActivity, err, Toast.LENGTH_LONG).show()
                            },
                            onLogoutTelegram = { MusicHostService.logoutTelegram() },
                        )
                    }

                    AnimatedVisibility(
                        visible = showSplash,
                        exit = fadeOut(tween(400)),
                    ) {
                        TmsSplashScreen()
                    }
                }
            }
        }
    }

    private fun copyText(label: String, value: String) {
        if (value.isBlank()) {
            Toast.makeText(this, "Start the server first", Toast.LENGTH_SHORT).show()
            return
        }
        val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        cm.setPrimaryClip(ClipData.newPlainText(label, value))
        Toast.makeText(this, "$label copied", Toast.LENGTH_SHORT).show()
    }

    private fun openBatteryOptimization() {
        val pm = getSystemService(Context.POWER_SERVICE) as PowerManager
        if (!pm.isIgnoringBatteryOptimizations(packageName)) {
            val intent = Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS).apply {
                data = Uri.parse("package:$packageName")
            }
            startActivity(intent)
        } else {
            Toast.makeText(this, "Battery optimization already disabled", Toast.LENGTH_SHORT).show()
        }
    }
}

@Composable
private fun HostDashboard(
    state: HostState,
    onToggle: () -> Unit,
    onCopy: (String, String) -> Unit,
    onBatterySettings: () -> Unit,
    onConnectTelegram: (Int, String, String) -> Unit,
    onSubmitCode: (String) -> Unit,
    onSubmitPassword: (String) -> Unit,
    onScanChannel: (String) -> Unit,
    onLogoutTelegram: () -> Unit,
) {
    var apiIdText by remember { mutableStateOf("") }
    var apiHashText by remember { mutableStateOf("") }
    var phoneText by remember { mutableStateOf("") }
    var codeText by remember { mutableStateOf("") }
    var passText by remember { mutableStateOf("") }
    var channelText by remember { mutableStateOf("") }
    var showAdvancedCreds by remember { mutableStateOf(false) }
    var myChannels by remember { mutableStateOf<List<TgChannelItem>>(emptyList()) }
    var loadingChannels by remember { mutableStateOf(false) }
    val uiScope = rememberCoroutineScope()

    LaunchedEffect(state.savedApiId, state.savedApiHash) {
        if (apiIdText.isBlank() && state.savedApiId > 0) apiIdText = state.savedApiId.toString()
        if (apiHashText.isBlank() && state.savedApiHash.isNotBlank()) apiHashText = state.savedApiHash
    }
    Column(
        modifier = Modifier
            .fillMaxSize()
            .background(Color(0xFF07090B))
            .verticalScroll(rememberScrollState())
            .padding(20.dp),
        verticalArrangement = Arrangement.spacedBy(16.dp),
    ) {
        Spacer(Modifier.height(10.dp))
        Row(
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Image(
                painter = painterResource(id = R.drawable.ic_launcher_foreground_img),
                contentDescription = "TMS Logo",
                modifier = Modifier
                    .size(48.dp)
                    .clip(RoundedCornerShape(12.dp))
                    .background(Color(0xFF111620)),
                contentScale = ContentScale.Crop,
            )
            Column {
                Text(
                    text = "TMS Music Server",
                    color = Color.White,
                    fontSize = 23.sp,
                    fontWeight = FontWeight.Bold,
                )
                Text(
                    text = "On-device OpenSubsonic & BitChord Host",
                    color = Color(0xFF67E8F9),
                    fontSize = 12.sp,
                )
            }
        }

        Card(
            modifier = Modifier.fillMaxWidth(),
            shape = RoundedCornerShape(20.dp),
            colors = CardDefaults.cardColors(containerColor = Color(0xFF141B29)),
        ) {
            Column(
                modifier = Modifier.padding(18.dp),
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    Box(
                        modifier = Modifier
                            .size(12.dp)
                            .clip(CircleShape)
                            .background(if (state.running) Color(0xFF22C55E) else Color(0xFF64748B))
                    )
                    Text(
                        text = if (state.running) "Server Running" else "Server Stopped",
                        color = Color.White,
                        fontSize = 18.sp,
                        fontWeight = FontWeight.SemiBold,
                    )
                }

                StatRow("Address", "http://${state.listenAddr}")
                StatRow("Indexed Tracks", state.trackCount.toString())
                StatRow("Telegram", if (state.telegramReady) "Connected" else "Not logged in yet")
                StatRow("RAM Cache", formatBytes(state.cacheBytes))

                if (state.error.isNotBlank()) {
                    Text(
                        text = state.error,
                        color = Color(0xFFF87171),
                        fontSize = 12.sp,
                    )
                }

                Button(
                    onClick = onToggle,
                    modifier = Modifier.fillMaxWidth().height(50.dp),
                    shape = RoundedCornerShape(14.dp),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = if (state.running) Color(0xFFEF4444) else Color(0xFF38BDF8),
                        contentColor = if (state.running) Color.White else Color(0xFF0B0F17),
                    ),
                ) {
                    Text(
                        text = if (state.running) "Stop Server" else "Start Server",
                        fontWeight = FontWeight.Bold,
                        fontSize = 15.sp,
                    )
                }
            }
        }

        Card(
            modifier = Modifier.fillMaxWidth(),
            shape = RoundedCornerShape(20.dp),
            colors = CardDefaults.cardColors(containerColor = Color(0xFF141B29)),
        ) {
            Column(
                modifier = Modifier.padding(18.dp),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Text(
                    text = "Telegram & Library Indexer",
                    color = Color.White,
                    fontSize = 16.sp,
                    fontWeight = FontWeight.SemiBold,
                )
                StatRow("Status", state.authState.uppercase())

                if (state.authError.isNotBlank()) {
                    Text(text = state.authError, color = Color(0xFFF87171), fontSize = 12.sp)
                }

                when (state.authState) {
                    "ready" -> {
                        OutlinedTextField(
                            value = channelText,
                            onValueChange = { channelText = it },
                            label = { Text("@username, invite t.me/+..., or ID") },
                            modifier = Modifier.fillMaxWidth(),
                            singleLine = true,
                        )
                        if (state.scanStatus.isNotBlank()) {
                            Text(
                                text = state.scanStatus,
                                color = Color(0xFF38BDF8),
                                fontSize = 12.sp,
                                fontFamily = FontFamily.Monospace,
                            )
                        }
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            Button(
                                onClick = { onScanChannel(channelText) },
                                enabled = !state.scanning && channelText.isNotBlank(),
                                modifier = Modifier.weight(1f),
                                shape = RoundedCornerShape(12.dp),
                            ) {
                                Text(if (state.scanning) "Scanning..." else "Scan Channel")
                            }
                            OutlinedButton(
                                onClick = onLogoutTelegram,
                                shape = RoundedCornerShape(12.dp),
                            ) {
                                Text("Logout")
                            }
                        }
                        OutlinedButton(
                            onClick = {
                                loadingChannels = true
                                uiScope.launch {
                                    myChannels = withContext(Dispatchers.IO) {
                                        MusicHostService.listChannels()
                                    }
                                    loadingChannels = false
                                }
                            },
                            enabled = !loadingChannels,
                            modifier = Modifier.fillMaxWidth(),
                            shape = RoundedCornerShape(12.dp),
                        ) {
                            Text(
                                if (loadingChannels) "Loading Channels..." else "Browse My Channels (Public & Private)",
                                fontSize = 12.sp,
                            )
                        }
                        if (myChannels.isNotEmpty()) {
                            Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                                myChannels.take(15).forEach { ch ->
                                    Row(
                                        modifier = Modifier
                                            .fillMaxWidth()
                                            .clip(RoundedCornerShape(10.dp))
                                            .background(Color(0xFF07090B))
                                            .padding(horizontal = 10.dp, vertical = 8.dp),
                                        verticalAlignment = Alignment.CenterVertically,
                                        horizontalArrangement = Arrangement.SpaceBetween,
                                    ) {
                                        Column(modifier = Modifier.weight(1f).padding(end = 8.dp)) {
                                            Text(
                                                text = ch.title,
                                                color = Color.White,
                                                fontSize = 13.sp,
                                                fontWeight = FontWeight.Medium,
                                                maxLines = 1,
                                            )
                                            Text(
                                                text = if (ch.isPrivate) "Private • ${ch.chatId}" else "@${ch.username}",
                                                color = Color(0xFF67E8F9),
                                                fontSize = 11.sp,
                                                fontFamily = FontFamily.Monospace,
                                            )
                                        }
                                        OutlinedButton(
                                            onClick = {
                                                channelText = ch.chatId.toString()
                                                onScanChannel(ch.chatId.toString())
                                            },
                                            enabled = !state.scanning,
                                            shape = RoundedCornerShape(8.dp),
                                        ) {
                                            Text("Scan", fontSize = 11.sp)
                                        }
                                    }
                                }
                            }
                        }
                    }

                    "need_code" -> {
                        OutlinedTextField(
                            value = codeText,
                            onValueChange = { codeText = it },
                            label = { Text("Telegram OTP Code") },
                            modifier = Modifier.fillMaxWidth(),
                            singleLine = true,
                        )
                        Button(
                            onClick = { onSubmitCode(codeText) },
                            enabled = codeText.isNotBlank(),
                            modifier = Modifier.fillMaxWidth(),
                            shape = RoundedCornerShape(12.dp),
                        ) {
                            Text("Verify Code")
                        }
                    }

                    "need_password" -> {
                        OutlinedTextField(
                            value = passText,
                            onValueChange = { passText = it },
                            label = { Text("2FA Cloud Password") },
                            modifier = Modifier.fillMaxWidth(),
                            singleLine = true,
                        )
                        Button(
                            onClick = { onSubmitPassword(passText) },
                            enabled = passText.isNotBlank(),
                            modifier = Modifier.fillMaxWidth(),
                            shape = RoundedCornerShape(12.dp),
                        ) {
                            Text("Submit 2FA")
                        }
                    }

                    else -> {
                        val hasSavedCreds = apiIdText.isNotBlank() && apiHashText.isNotBlank()
                        if (!hasSavedCreds || showAdvancedCreds) {
                            OutlinedTextField(
                                value = apiIdText,
                                onValueChange = { apiIdText = it },
                                label = { Text("API ID (my.telegram.org)") },
                                modifier = Modifier.fillMaxWidth(),
                                singleLine = true,
                            )
                            OutlinedTextField(
                                value = apiHashText,
                                onValueChange = { apiHashText = it },
                                label = { Text("API Hash") },
                                modifier = Modifier.fillMaxWidth(),
                                singleLine = true,
                            )
                        }
                        if (hasSavedCreds) {
                            OutlinedButton(
                                onClick = { showAdvancedCreds = !showAdvancedCreds },
                                modifier = Modifier.fillMaxWidth(),
                                shape = RoundedCornerShape(12.dp),
                            ) {
                                Text(
                                    if (showAdvancedCreds) "Hide API Credentials" else "Advanced: Edit API ID / Hash",
                                    fontSize = 12.sp,
                                )
                            }
                        }
                        OutlinedTextField(
                            value = phoneText,
                            onValueChange = { phoneText = it },
                            label = { Text("Phone (+countrycode)") },
                            modifier = Modifier.fillMaxWidth(),
                            singleLine = true,
                        )
                        Button(
                            onClick = {
                                val id = apiIdText.trim().toIntOrNull() ?: 0
                                onConnectTelegram(id, apiHashText.trim(), phoneText.trim())
                            },
                            enabled = state.running && apiIdText.isNotBlank() && apiHashText.isNotBlank() && phoneText.isNotBlank(),
                            modifier = Modifier.fillMaxWidth(),
                            shape = RoundedCornerShape(12.dp),
                        ) {
                            Text(if (state.authState == "connecting") "Connecting..." else "Connect Telegram")
                        }
                    }
                }
            }
        }

        if (state.sources.isNotEmpty()) {
            Card(
                modifier = Modifier.fillMaxWidth(),
                shape = RoundedCornerShape(20.dp),
                colors = CardDefaults.cardColors(containerColor = Color(0xFF111620)),
            ) {
                Column(
                    modifier = Modifier.padding(18.dp),
                    verticalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    Text(
                        text = "Subscribed Channels (${state.sources.size})",
                        color = Color.White,
                        fontSize = 16.sp,
                        fontWeight = FontWeight.SemiBold,
                    )
                    state.sources.forEach { src ->
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(12.dp))
                                .background(Color(0xFF07090B))
                                .padding(horizontal = 12.dp, vertical = 10.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            Column(modifier = Modifier.weight(1f).padding(end = 8.dp)) {
                                Text(
                                    text = src.title,
                                    color = Color.White,
                                    fontSize = 13.sp,
                                    fontWeight = FontWeight.Medium,
                                    maxLines = 1,
                                )
                                Text(
                                    text = "${src.trackCount} songs • ${src.chatId}",
                                    color = Color(0xFF67E8F9),
                                    fontSize = 11.sp,
                                    fontFamily = FontFamily.Monospace,
                                )
                            }
                            Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                                OutlinedButton(
                                    onClick = { onScanChannel(src.chatId.toString()) },
                                    enabled = state.telegramReady && !state.scanning,
                                    shape = RoundedCornerShape(8.dp),
                                ) {
                                    Text("Rescan", fontSize = 11.sp)
                                }
                                OutlinedButton(
                                    onClick = { MusicHostService.removeSource(src.key) },
                                    shape = RoundedCornerShape(8.dp),
                                ) {
                                    Text("Remove", fontSize = 11.sp, color = Color(0xFFF87171))
                                }
                            }
                        }
                    }
                }
            }
        }

        Card(
            modifier = Modifier.fillMaxWidth(),
            shape = RoundedCornerShape(20.dp),
            colors = CardDefaults.cardColors(containerColor = Color(0xFF141B29)),
        ) {
            Column(
                modifier = Modifier.padding(18.dp),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Text(
                    text = "Client Endpoints",
                    color = Color.White,
                    fontSize = 16.sp,
                    fontWeight = FontWeight.SemiBold,
                )
                EndpointBox(
                    label = "OpenSubsonic (Resonada / Symfonium / Feishin)",
                    url = state.subsonicUrl,
                    onCopy = { onCopy("OpenSubsonic URL", state.subsonicUrl) },
                )
                EndpointBox(
                    label = "BitChord Manifest URL",
                    url = state.bitchordUrl.ifBlank { "Start server to generate" },
                    onCopy = { onCopy("BitChord URL", state.bitchordUrl) },
                )
            }
        }

        OutlinedButton(
            onClick = onBatterySettings,
            modifier = Modifier.fillMaxWidth().height(48.dp),
            shape = RoundedCornerShape(14.dp),
        ) {
            Text(
                text = "Disable Battery Optimization (Keep Alive)",
                color = Color(0xFFCBD5E1),
                fontSize = 13.sp,
            )
        }
    }
}

@Composable
private fun StatRow(label: String, value: String) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Text(text = label, color = Color(0xFF94A3B8), fontSize = 13.sp)
        Text(
            text = value,
            color = Color.White,
            fontSize = 13.sp,
            fontFamily = FontFamily.Monospace,
        )
    }
}

@Composable
private fun EndpointBox(label: String, url: String, onCopy: () -> Unit) {
    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Text(text = label, color = Color(0xFF94A3B8), fontSize = 12.sp)
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(12.dp))
                .background(Color(0xFF0B0F17))
                .padding(horizontal = 12.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                text = url,
                color = Color(0xFF38BDF8),
                fontSize = 11.sp,
                fontFamily = FontFamily.Monospace,
                modifier = Modifier.weight(1f).padding(end = 8.dp),
                maxLines = 2,
            )
            OutlinedButton(
                onClick = onCopy,
                shape = RoundedCornerShape(10.dp),
            ) {
                Text("Copy", fontSize = 12.sp)
            }
        }
    }
}

@Composable
private fun TmsSplashScreen() {
    val scale = remember { Animatable(0.88f) }
    val alpha = remember { Animatable(0f) }

    LaunchedEffect(Unit) {
        alpha.animateTo(1f, animationSpec = tween(500, easing = FastOutSlowInEasing))
        scale.animateTo(1f, animationSpec = tween(650, easing = FastOutSlowInEasing))
    }

    Box(
        modifier = Modifier
            .fillMaxSize()
            .background(Color(0xFF07090B)),
        contentAlignment = Alignment.Center,
    ) {
        Image(
            painter = painterResource(id = R.drawable.tms_splash_logo),
            contentDescription = "TMS Music Server",
            modifier = Modifier
                .fillMaxWidth(0.76f)
                .scale(scale.value)
                .alpha(alpha.value),
            contentScale = ContentScale.Fit,
        )
    }
}

private fun formatBytes(bytes: Long): String {
    if (bytes < 1024) return "$bytes B"
    val kb = bytes / 1024.0
    if (kb < 1024) return String.format("%.1f KB", kb)
    return String.format("%.2f MB", kb / 1024.0)
}
