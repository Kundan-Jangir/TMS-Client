package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
)

// Config holds runtime settings for both desktop CLI and Android embedded mode.
type Config struct {
	ListenAddr     string `json:"listen_addr"`
	DataDir        string `json:"data_dir"`
	DBPath         string `json:"db_path"`
	Secret         string `json:"secret"`
	Username       string `json:"username"`
	Password       string `json:"password"`
	ServerName     string `json:"server_name"`
	APIID          int    `json:"api_id"`
	APIHash        string `json:"api_hash"`
	BotTokens      []string `json:"bot_tokens,omitempty"`
	FastStartBytes int    `json:"fast_start_bytes"`
	HeadCacheBytes int    `json:"head_cache_bytes"`
	TailCacheBytes int    `json:"tail_cache_bytes"`
	MaxCacheMB     int    `json:"max_cache_mb"`
}

// Default returns an optimized, mobile-friendly default configuration.
func Default(dataDir string) *Config {
	if dataDir == "" {
		dataDir = "./data"
	}
	return &Config{
		ListenAddr:     "127.0.0.1:8080",
		DataDir:        dataDir,
		DBPath:         filepath.Join(dataDir, "music.db"),
		Secret:         randomHex(16),
		Username:       "music",
		Password:       "music",
		ServerName:     "TMS Music",
		FastStartBytes: 2 * 1024 * 1024, // 2 MB fast-start preamble
		HeadCacheBytes: 128 * 1024,      // 128 KB header/tag slice
		TailCacheBytes: 512 * 1024,      // 512 KB tail slice (MP4 moov / APEv2)
		MaxCacheMB:     24,              // tight default budget for phones
	}
}

// LoadOrCreate loads config.json inside dataDir or creates one with defaults.
func LoadOrCreate(dataDir string) (*Config, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dataDir, "config.json")
	cfg := Default(dataDir)

	data, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(data, cfg); err != nil {
			return nil, err
		}
		if cfg.DataDir == "" {
			cfg.DataDir = dataDir
		}
		if cfg.DBPath == "" {
			cfg.DBPath = filepath.Join(cfg.DataDir, "music.db")
		}
		if cfg.Secret == "" {
			cfg.Secret = randomHex(16)
		}
		return cfg, nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	if err := cfg.Save(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Save writes config.json atomically inside DataDir.
func (c *Config) Save() error {
	if err := os.MkdirAll(c.DataDir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(c.DataDir, "config.json")
	tmp := path + ".tmp"
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
