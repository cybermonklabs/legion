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
	const exactHoursSetting = "DISPATCH_EXPERIMENT_EXACT_HOURS"
	exactHours, exactHoursErr := strictOnOffSetting(env, exactHoursSetting)
	problems.invalid(exactHoursSetting, exactHoursErr)
	raw := strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_URL"))
	user := strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_SCHEMA_USER"))
	if raw == "" {
		if user != "" {
			problems.invalid("DISPATCH_CLICKHOUSE_SCHEMA_USER", errors.New("DISPATCH_CLICKHOUSE_SCHEMA_USER is read only beside DISPATCH_CLICKHOUSE_URL; set the URL, or unset the user"))
		}
		if strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_READ_USER_FILE")) != "" || strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_READ_USER")) != "" {
			problems.invalid("DISPATCH_CLICKHOUSE_READ_USER", errors.New("DISPATCH_CLICKHOUSE_READ_USER is read only beside DISPATCH_CLICKHOUSE_URL; set the URL, or unset the user"))
		}
		return telemetry.Config{}
	}
	reader, _, readerErr := fileSetting(env, "DISPATCH_CLICKHOUSE_READ_USER")
	problems.file(readerErr)
	base, urlErr := httpURLSetting("DISPATCH_CLICKHOUSE_URL", "ClickHouse's HTTP interface", raw)
	problems.invalid("DISPATCH_CLICKHOUSE_URL", urlErr)
	var userErr error
	if user == "" && roles.Has(dispatchroles.Worker) {
		userErr = errors.New("DISPATCH_CLICKHOUSE_SCHEMA_USER is required beside DISPATCH_CLICKHOUSE_URL when DISPATCH_ROLES includes worker: the event store's migrations run as that user")
		problems.add("DISPATCH_CLICKHOUSE_SCHEMA_USER", "required", userErr)
	}
	password, _, passwordErr := fileSetting(env, "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD")
	problems.file(passwordErr)
	var readPassword string
	var readPasswordErr *settingFileError
	if reader != "" {
		readPassword, _, readPasswordErr = fileSetting(env, "DISPATCH_CLICKHOUSE_READ_PASSWORD")
		problems.file(readPasswordErr)
	}
	if urlErr != nil || userErr != nil || passwordErr != nil || readerErr != nil || readPasswordErr != nil {
		return telemetry.Config{}
	}
	config := telemetry.Config{URL: base, Schema: telemetry.Login{User: user, Password: password}, ExactExperimentHours: exactHours}
	if reader != "" {
		config.Read = telemetry.Login{User: reader, Password: readPassword}
	}
	return config
}
