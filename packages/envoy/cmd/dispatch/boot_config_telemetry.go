package main

import (
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

type telemetryBootConfig struct {
	ClickHouse telemetry.Config
}

func collectBootTelemetryFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.ClickHouse = clickHouseConfig(env, problems)
	return boot
}

// clickHouseConfig is the DISPATCH_CLICKHOUSE_* settings as the boot takes them: none set, no
// ClickHouse; a URL, which must be an absolute http(s) URL naming no credential, with the schema
// user beside it. Each setting that is missing or malformed is a problem of its own. The read
// user, beside the URL alone, is the login Dispatch's reads of the store's views run as; a URL
// with no read user runs the migrations and reads nothing (telemetry.Config.Reads). The passwords
// and the read user are read once, here (fileSetting). A refusal names settings, never their
// values.
func clickHouseConfig(env settingValues, problems *settingProblems) telemetry.Config {
	raw := strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_URL"))
	user := strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_SCHEMA_USER"))
	reader, readerErr := fileSetting(env, "DISPATCH_CLICKHOUSE_READ_USER")
	if readerErr != nil {
		problems.file(readerErr)
	}
	if raw == "" {
		if user != "" {
			problems.invalid("DISPATCH_CLICKHOUSE_SCHEMA_USER", errors.New("DISPATCH_CLICKHOUSE_SCHEMA_USER is read only beside DISPATCH_CLICKHOUSE_URL; set the URL, or unset the user"))
		}
		if reader != "" {
			problems.invalid("DISPATCH_CLICKHOUSE_READ_USER", errors.New("DISPATCH_CLICKHOUSE_READ_USER is read only beside DISPATCH_CLICKHOUSE_URL; set the URL, or unset the user"))
		}
		return telemetry.Config{}
	}
	base, urlErr := httpURLSetting("DISPATCH_CLICKHOUSE_URL", "ClickHouse's HTTP interface", raw)
	problems.invalid("DISPATCH_CLICKHOUSE_URL", urlErr)
	var userErr error
	if user == "" {
		userErr = errors.New("DISPATCH_CLICKHOUSE_SCHEMA_USER is required beside DISPATCH_CLICKHOUSE_URL: the event store's migrations run as that user")
		problems.add("DISPATCH_CLICKHOUSE_SCHEMA_USER", "required", userErr)
	}
	password, passwordErr := fileSetting(env, "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD")
	if passwordErr != nil {
		problems.file(passwordErr)
	}
	var readPassword string
	var readPasswordErr *settingFileError
	if reader != "" {
		if readPassword, readPasswordErr = fileSetting(env, "DISPATCH_CLICKHOUSE_READ_PASSWORD"); readPasswordErr != nil {
			problems.file(readPasswordErr)
		}
	}
	if urlErr != nil || userErr != nil || passwordErr != nil || readerErr != nil || readPasswordErr != nil {
		return telemetry.Config{}
	}
	config := telemetry.Config{URL: base, Schema: telemetry.Login{User: user, Password: password}}
	if reader != "" {
		config.Read = telemetry.Login{User: reader, Password: readPassword}
	}
	return config
}
