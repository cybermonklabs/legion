package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	// DISPATCH_DATABASE_GAUGE reaches its reader, databaseGaugeSetting, through the table: a
	// connection name gives the Cloud SQL gauge of that project, region and instance; unset or
	// blank, no gauge; and a value that is no connection name is refused naming the setting, by the
	// reader and by `envoy-dispatch database-gauge`, which reads nothing then.
	"DISPATCH_DATABASE_GAUGE": func(t *testing.T) {
		gauge, ok, err := databaseGaugeSetting(envGetter(map[string]string{"DISPATCH_DATABASE_GAUGE": " example-project:us-central1:example-instance "}))
		if err != nil || !ok || gauge.Project != "example-project" || gauge.Region != "us-central1" || gauge.Instance != "example-instance" {
			t.Errorf("databaseGaugeSetting = %+v, %t, %v, want the gauge of example-project, us-central1 and example-instance", gauge, ok, err)
		}
		for _, value := range []string{"", "  "} {
			if gauge, ok, err := databaseGaugeSetting(envGetter(map[string]string{"DISPATCH_DATABASE_GAUGE": value})); err != nil || ok {
				t.Errorf("databaseGaugeSetting with DISPATCH_DATABASE_GAUGE=%q = %+v, %t, %v, want no gauge", value, gauge, ok, err)
			}
		}
		for _, value := range []string{"example-project:example-instance", "example-project:us-central1:Example-instance"} {
			if _, ok, err := databaseGaugeSetting(envGetter(map[string]string{"DISPATCH_DATABASE_GAUGE": value})); ok || err == nil || !strings.Contains(err.Error(), "DISPATCH_DATABASE_GAUGE") {
				t.Errorf("databaseGaugeSetting with DISPATCH_DATABASE_GAUGE=%q: ok %t, err %v, want a refusal naming the setting", value, ok, err)
			}
			var stdout, stderr bytes.Buffer
			code := runSubcommand(context.Background(), []string{"database-gauge"}, envGetter(map[string]string{"DISPATCH_DATABASE_GAUGE": value}), &stdout, &stderr)
			if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "DISPATCH_DATABASE_GAUGE") {
				t.Errorf("database-gauge with DISPATCH_DATABASE_GAUGE=%q: exit %d, stdout %q, stderr %q, want exit 1 naming the setting", value, code, stdout.String(), stderr.String())
			}
		}
	},
})
