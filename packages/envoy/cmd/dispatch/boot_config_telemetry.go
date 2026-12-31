package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

type telemetryBootConfig struct {
	ClickHouse                   telemetry.Config
	ClickHousePublicRepositories []string
}

func collectBootTelemetryFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.ClickHouse = clickHouseConfig(env, boot.Roles, problems)
	var err error
	boot.ClickHousePublicRepositories, err = clickHousePublicRepositories(env)
	problems.invalid("DISPATCH_CLICKHOUSE_PUBLIC_REPOSITORIES", err)
	return boot
}

func clickHousePublicRepositories(env settingValues) ([]string, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_PUBLIC_REPOSITORIES"))
	if raw == "" {
		return nil, nil
	}
	var repositories []string
	for entry := range strings.SplitSeq(raw, ",") {
		repository := strings.ToLower(strings.TrimSpace(entry))
		owner, name, _ := strings.Cut(repository, "/")
		if owner == "" || name == "" || strings.Contains(name, "/") {
			return nil, fmt.Errorf("DISPATCH_CLICKHOUSE_PUBLIC_REPOSITORIES: entry %q: must be owner/name, such as acme/widgets", entry)
		}
		if !slices.Contains(repositories, repository) {
			repositories = append(repositories, repository)
		}
	}
	return repositories, nil
}

func clickHouseConfig(env settingValues, roles dispatchroles.Set, problems *settingProblems) telemetry.Config {
	raw := strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_URL"))
	user := strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_SCHEMA_USER"))
	projectsUser := strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_PROJECTS_USER"))
	if raw == "" {
		if user != "" {
			problems.invalid("DISPATCH_CLICKHOUSE_SCHEMA_USER", errors.New("DISPATCH_CLICKHOUSE_SCHEMA_USER is read only beside DISPATCH_CLICKHOUSE_URL; set the URL, or unset the user"))
		}
		if projectsUser != "" {
			problems.invalid("DISPATCH_CLICKHOUSE_PROJECTS_USER", errors.New("DISPATCH_CLICKHOUSE_PROJECTS_USER is read only beside DISPATCH_CLICKHOUSE_URL; set the URL, or unset the user"))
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
	switch {
	case user != "" && projectsUser != "":
		userErr = errors.New("DISPATCH_CLICKHOUSE_SCHEMA_USER and DISPATCH_CLICKHOUSE_PROJECTS_USER are both set; keep the first for a worker that applies the event store's migrations, or the second for one that keeps the list of projects and applies none")
		problems.group("conflict", userErr, "DISPATCH_CLICKHOUSE_SCHEMA_USER", "DISPATCH_CLICKHOUSE_PROJECTS_USER")
	case user == "" && projectsUser == "" && roles.Has(dispatchroles.Worker):
		userErr = errors.New("DISPATCH_CLICKHOUSE_SCHEMA_USER is required beside DISPATCH_CLICKHOUSE_URL when DISPATCH_ROLES includes worker: the event store's migrations run as that user; or set DISPATCH_CLICKHOUSE_PROJECTS_USER for a worker that keeps the list of projects and applies no migration")
		problems.add("DISPATCH_CLICKHOUSE_SCHEMA_USER", "required", userErr)
	}
	password, _, passwordErr := fileSetting(env, "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD")
	problems.file(passwordErr)
	projectsPassword, _, projectsPasswordErr := fileSetting(env, "DISPATCH_CLICKHOUSE_PROJECTS_PASSWORD")
	problems.file(projectsPasswordErr)
	var readPassword string
	var readPasswordErr *settingFileError
	if reader != "" {
		readPassword, _, readPasswordErr = fileSetting(env, "DISPATCH_CLICKHOUSE_READ_PASSWORD")
		problems.file(readPasswordErr)
	}
	if urlErr != nil || userErr != nil || passwordErr != nil || projectsPasswordErr != nil || readerErr != nil || readPasswordErr != nil {
		return telemetry.Config{}
	}
	config := telemetry.Config{URL: base, Schema: telemetry.Login{User: user, Password: password}}
	if projectsUser != "" {
		config.Schema, config.ProjectsOnly = telemetry.Login{User: projectsUser, Password: projectsPassword}, true
	}
	if reader != "" {
		config.Read = telemetry.Login{User: reader, Password: readPassword}
	}
	return config
}
