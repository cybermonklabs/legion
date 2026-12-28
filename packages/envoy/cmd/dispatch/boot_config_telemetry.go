package main

import (
	"errors"
	"strings"

	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

type telemetryBootConfig struct {
	ClickHouse telemetry.Config
}

func collectBootTelemetryFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.ClickHouse = clickHouseConfig(env, boot.Roles, problems)
	return boot
}

func clickHouseConfig(env settingValues, roles dispatchroles.Set, problems *settingProblems) telemetry.Config {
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
	if user == "" && roles.Has(dispatchroles.Worker) {
		userErr = errors.New("DISPATCH_CLICKHOUSE_SCHEMA_USER is required beside DISPATCH_CLICKHOUSE_URL when DISPATCH_ROLES includes worker: the event store's migrations run as that user")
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
