package server

import (
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the server configuration file. Agents are not listed anywhere:
// they register themselves by pushing reports to POST /api/v1/report.
type Config struct {
	Listen                string        `yaml:"listen"`
	DBPath                string        `yaml:"db_path"`
	Token                 string        `yaml:"token"`
	AgentOfflineAfter     time.Duration `yaml:"-"`
	SnapshotRetentionDays int           `yaml:"snapshot_retention_days"`
	RemovedRetentionHours int           `yaml:"removed_retention_hours"`
	LogLevel              string        `yaml:"log_level"`
}

// rawConfig mirrors the YAML file; duration fields are strings there.
type rawConfig struct {
	Listen                string `yaml:"listen"`
	DBPath                string `yaml:"db_path"`
	Token                 string `yaml:"token"`
	AgentOfflineAfter     string `yaml:"agent_offline_after"`
	SnapshotRetentionDays int    `yaml:"snapshot_retention_days"`
	RemovedRetentionHours int    `yaml:"removed_retention_hours"`
	LogLevel              string `yaml:"log_level"`
}

// LoadConfig reads and validates the server config file. Defaults are applied
// for unset fields; token is required.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	var raw rawConfig
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse config %q: %w", path, err)
	}

	cfg := &Config{
		Listen:                orDefault(raw.Listen, ":8090"),
		DBPath:                orDefault(raw.DBPath, "/data/cron-checker.db"),
		Token:                 raw.Token,
		SnapshotRetentionDays: orDefaultInt(raw.SnapshotRetentionDays, 7),
		RemovedRetentionHours: orDefaultInt(raw.RemovedRetentionHours, 72),
		LogLevel:              orDefault(raw.LogLevel, "info"),
	}
	if cfg.Token == "" {
		return nil, fmt.Errorf("config %q: token is required", path)
	}
	if cfg.AgentOfflineAfter, err = parseDuration(raw.AgentOfflineAfter, 15*time.Minute); err != nil {
		return nil, fmt.Errorf("config %q: agent_offline_after: %w", path, err)
	}
	return cfg, nil
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func orDefaultInt(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

func parseDuration(v string, def time.Duration) (time.Duration, error) {
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, err
	}
	return d, nil
}
