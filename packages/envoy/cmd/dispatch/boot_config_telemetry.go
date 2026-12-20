package main

import (
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

type telemetryBootConfig struct {
	// ClickHouse is the event store's ClickHouse (DISPATCH_CLICKHOUSE_*, clickHouseConfig): no URL
	// for none, and otherwise the login its migrations run as.
	ClickHouse telemetry.Config
}

func resolveBootTelemetryFeatures(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	if boot.ClickHouse, err = clickHouseConfig(env); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}

// clickHouseConfig is the DISPATCH_CLICKHOUSE_* settings as the boot takes them: none set, no
// ClickHouse; a URL, which must be an absolute http(s) URL naming no credential, with the schema
// user beside it, or the start is refused naming the setting that is missing or malformed. The
// password is read once, here (fileSetting). A refusal names settings, never their values.
func clickHouseConfig(env settingValues) (telemetry.Config, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_URL"))
	user := strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_SCHEMA_USER"))
	if raw == "" {
		if user != "" {
			return telemetry.Config{}, errors.New("DISPATCH_CLICKHOUSE_SCHEMA_USER is read only beside DISPATCH_CLICKHOUSE_URL; set the URL, or unset the user")
		}
		return telemetry.Config{}, nil
	}
	base, err := httpURLSetting("DISPATCH_CLICKHOUSE_URL", "ClickHouse's HTTP interface", raw)
	if err != nil {
		return telemetry.Config{}, err
	}
	if user == "" {
		return telemetry.Config{}, errors.New("DISPATCH_CLICKHOUSE_SCHEMA_USER is required beside DISPATCH_CLICKHOUSE_URL: the event store's migrations run as that user")
	}
	password, err := fileSetting(env, "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD")
	if err != nil {
		return telemetry.Config{}, err
	}
	return telemetry.Config{URL: base, Schema: telemetry.Login{User: user, Password: password}}, nil
}
