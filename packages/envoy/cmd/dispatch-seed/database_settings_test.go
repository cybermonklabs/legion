package main

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestTheSeedsSettingsTakeThePlaceOfTheDatabaseURLs(t *testing.T) {
	t.Setenv("PGAPPNAME", "environment-name")
	for _, given := range []string{
		"postgres://seed@db.invalid:5432/dispatch",
		"postgresql://seed@db.invalid/dispatch?Application_Name=first&%61pplication_name=second&statement_timeout=19s&options=-c%20lock_timeout%3D2300ms",
		"host=db.invalid user=seed dbname=dispatch application_name=first statement_timeout=19s",
	} {
		for _, name := range []string{"", "a seed's \\ name & more"} {
			config, err := pgx.ParseConfig(withSetting(withSetting(given, "application_name", name), "statement_timeout", "0"))
			if err != nil {
				t.Fatalf("parse %s with the seed's settings: %v", given, err)
			}
			if config.Host != "db.invalid" || config.User != "seed" || config.Database != "dispatch" {
				t.Errorf("%s with the seed's settings connects as %s to %s on %s", given, config.User, config.Database, config.Host)
			}
			found := map[string]string{}
			for key, value := range config.RuntimeParams {
				if key != "options" {
					found[key] = value
				}
			}
			if len(found) != 2 || found["application_name"] != name || found["statement_timeout"] != "0" {
				t.Errorf("%s with the seed's settings sends %q, want the name %q and no statement timeout", given, found, name)
			}
		}
	}
	if got, want := withSetting("postgres://db.invalid/%zz", "statement_timeout", "0"), "postgres://db.invalid/%zz"; got != want {
		t.Errorf("a URL that does not parse is %q with a setting, want it as given", got)
	}
}
