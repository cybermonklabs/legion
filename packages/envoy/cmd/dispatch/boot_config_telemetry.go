package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/eventstoreaccess"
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
	if raw == "" {
		if user != "" {
			problems.invalid("DISPATCH_CLICKHOUSE_SCHEMA_USER", errors.New("DISPATCH_CLICKHOUSE_SCHEMA_USER is read only beside DISPATCH_CLICKHOUSE_URL; set the URL, or unset the user"))
		}
		if strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_READ_USER_FILE")) != "" || strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_READ_USER")) != "" {
			problems.invalid("DISPATCH_CLICKHOUSE_READ_USER", errors.New("DISPATCH_CLICKHOUSE_READ_USER is read only beside DISPATCH_CLICKHOUSE_URL; set the URL, or unset the user"))
		}
		if strings.TrimSpace(env.get(clickHouseReplicaURLsSetting)) != "" {
			problems.invalid(clickHouseReplicaURLsSetting, errors.New(clickHouseReplicaURLsSetting+" is read only beside DISPATCH_CLICKHOUSE_URL; set the URL, or unset the list"))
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
	replicas, replicasErr := clickHouseReplicaURLs(strings.TrimSpace(env.get(clickHouseReplicaURLsSetting)), user)
	problems.invalid(clickHouseReplicaURLsSetting, replicasErr)
	password, _, passwordErr := fileSetting(env, "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD")
	problems.file(passwordErr)
	var readPassword string
	var readPasswordErr *settingFileError
	if reader != "" {
		readPassword, _, readPasswordErr = fileSetting(env, "DISPATCH_CLICKHOUSE_READ_PASSWORD")
		problems.file(readPasswordErr)
	}
	if urlErr != nil || userErr != nil || passwordErr != nil || readerErr != nil || readPasswordErr != nil || replicasErr != nil {
		return telemetry.Config{}
	}
	config := telemetry.Config{URL: base, Schema: eventstoreaccess.Login{User: user, Password: password}, ReplicaURLs: replicas}
	if reader != "" {
		config.Read = eventstoreaccess.Login{User: reader, Password: readPassword}
	}
	return config
}

const clickHouseReplicaURLsSetting = "DISPATCH_CLICKHOUSE_REPLICA_URLS"

// maxClickHouseReplicas bounds DISPATCH_CLICKHOUSE_REPLICA_URLS, whose ordinals label the store
// check's series.
const maxClickHouseReplicas = 8

// clickHouseReplicaURLs reads DISPATCH_CLICKHOUSE_REPLICA_URLS: comma-separated base URLs of each
// copy's HTTP interface, ordinal 0 first, each refused as DISPATCH_CLICKHOUSE_URL refuses one. It is
// read only where the schema user is set, the login the check reads them as.
func clickHouseReplicaURLs(raw, schemaUser string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	if schemaUser == "" {
		return nil, errors.New(clickHouseReplicaURLsSetting + " is read only beside DISPATCH_CLICKHOUSE_SCHEMA_USER, the login the worker's store check reads each copy as; set the user, or unset the list")
	}
	var urls []string
	for entry := range strings.SplitSeq(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, errors.New(clickHouseReplicaURLsSetting + " holds an empty entry; list each copy's URL once, separated by commas")
		}
		base, err := httpURLSetting(clickHouseReplicaURLsSetting, "a copy's HTTP interface", entry)
		if err != nil {
			return nil, err
		}
		if slices.Contains(urls, base) {
			return nil, fmt.Errorf("%s lists copy %d's URL again as copy %d; list each copy once", clickHouseReplicaURLsSetting, slices.Index(urls, base), len(urls))
		}
		urls = append(urls, base)
	}
	if len(urls) > maxClickHouseReplicas {
		return nil, fmt.Errorf("%s lists %d copies, more than %d", clickHouseReplicaURLsSetting, len(urls), maxClickHouseReplicas)
	}
	return urls, nil
}
