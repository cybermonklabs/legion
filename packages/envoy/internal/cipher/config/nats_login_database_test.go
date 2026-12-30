package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTheLoginsDatabaseSignsInByTheRulesOfTheBrokersOwn(t *testing.T) {
	isolatePostgresDefaults(t)
	load := func(url string) (NATSCallout, error) {
		e := validEnv()
		e[NATSLoginDatabaseVariable] = url
		cfg, err := Load(env(e))
		return cfg.NATS, err
	}
	const local = "postgres://login@db.internal.example:5432/login"
	for name, row := range map[string]struct {
		url  string
		want NATSCallout
	}{
		"unset":    {"", NATSCallout{}},
		"a-user":   {local, NATSCallout{LoginDatabaseURL: local}},
		"rds-user": {verifiedRDSURL, NATSCallout{LoginDatabaseURL: verifiedRDSURL, LoginDatabaseIAM: true}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := load(row.url)
			require.NoError(t, err)
			require.Equal(t, row.want, NATSCallout{LoginDatabaseURL: got.LoginDatabaseURL, LoginDatabaseIAM: got.LoginDatabaseIAM})
		})
	}
	for name, url := range map[string]string{
		"removed-placeholder":    "postgres://login:" + databasePasswordPlaceholder + "@db.internal.example:5432/login",
		"rds-user-of-any-server": "postgres://login@" + rdsHost + ":5432/login?sslmode=require",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := load(url)
			require.ErrorContains(t, err, NATSLoginDatabaseVariable)
		})
	}
}

func TestTheTwoDatabasesAreRefusedByTheirOwnNames(t *testing.T) {
	isolatePostgresDefaults(t)
	const broker, login = "postgres://broker@db.internal.example:5432/broker", "postgres://login@db.internal.example:5432/login"
	cfg, err := LoadDatabases(env(map[string]string{"BROKER_DATABASE_URL": broker, NATSLoginDatabaseVariable: login}))
	require.NoError(t, err)
	require.Equal(t, [2]string{broker, login}, [2]string{cfg.DatabaseURL, cfg.NATS.LoginDatabaseURL})
	for name, row := range map[string]struct{ broker, login, names string }{
		"no-broker":         {"", login, "BROKER_DATABASE_URL"},
		"login-placeholder": {broker, "postgres://login:" + databasePasswordPlaceholder + "@db.internal.example:5432/login", NATSLoginDatabaseVariable},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadDatabases(env(map[string]string{"BROKER_DATABASE_URL": row.broker, NATSLoginDatabaseVariable: row.login}))
			require.ErrorContains(t, err, row.names)
		})
	}
}
