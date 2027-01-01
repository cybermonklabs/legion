package main

import (
	"maps"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestTheSeedsSettingsTakeThePlaceOfTheDatabaseURLs(t *testing.T) {
	t.Setenv("PGAPPNAME", "environment-name")
	t.Setenv("PGTZ", "Europe/Oslo")
	for _, given := range []struct{ url, host, database string }{
		{"postgres://seed@db.invalid:5432/dispatch", "db.invalid", "dispatch"},
		{"postgresql://seed@db.invalid/dispatch?Application_Name=first&%61pplication_name=second&statement_timeout=19s&options=-c%20lock_timeout%3D2300ms", "db.invalid", "dispatch"},
		{"host=db.invalid user=seed dbname=dispatch application_name=first statement_timeout=19s", "db.invalid", "dispatch"},
		{"host=db.invalid user=seed dbname=dispatch Statement_Timeout=19s", "db.invalid", "dispatch"},
		{"postgres://seed@%2Fvar%2Frun%2Fpostgresql/dispatch", "/var/run/postgresql", "dispatch"},
		{"postgres://seed@db.invalid/dispatch#", "db.invalid", "dispatch#"},
		{"postgres://seed@db.invalid/dispatch#two", "db.invalid", "dispatch#two"},
	} {
		for _, name := range []string{"", "a seed's \\ name & more"} {
			config, err := seedConfig(given.url, &name)
			if err != nil {
				t.Fatalf("read %s for the seed: %v", given.url, err)
			}
			conn := config.ConnConfig
			if conn.Host != given.host || conn.User != "seed" || conn.Database != given.database {
				t.Errorf("the seed given %s connects as %s to %s on %s, want seed to %s on %s", given.url, conn.User, conn.Database, conn.Host, given.database, given.host)
			}
			server, err := store.ReadConfig(given.url)
			if err != nil {
				t.Fatalf("read %s as the server does: %v", given.url, err)
			}
			want := server.ConnConfig.RuntimeParams
			maps.DeleteFunc(want, func(key, _ string) bool {
				return strings.EqualFold(key, "application_name") || strings.EqualFold(key, "statement_timeout")
			})
			want["application_name"], want["statement_timeout"] = name, "0"
			if !maps.Equal(conn.RuntimeParams, want) {
				t.Errorf("the seed given %s sends %q, want the name %q, no statement timeout and the server's other settings: %q", given.url, conn.RuntimeParams, name, want)
			}
		}
	}
	if config, err := seedConfig("postgres://db.invalid/%zz", nil); err == nil || strings.Contains(err.Error(), "%zz") {
		t.Errorf("a URL that does not parse: %v, %v, want an error that prints no part of it", config, err)
	}
}
