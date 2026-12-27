package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	requireKnownSchemaSetting: func(t *testing.T) {
		for _, tc := range []struct {
			value string
			want  bool
		}{{"", false}, {"0", false}, {"1", true}} {
			boot := resolveWith(t, map[string]string{requireKnownSchemaSetting: tc.value})
			if boot.RequireKnownSchema != tc.want {
				t.Errorf("%s=%q resolves %t, want %t", requireKnownSchemaSetting, tc.value, boot.RequireKnownSchema, tc.want)
			}
		}
		refusedWith(t, map[string]string{requireKnownSchemaSetting: "true"}, requireKnownSchemaSetting)
	},
})

func TestInstalledSchemaSettingRefusesAnUnknownMigrationBeforeServing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into schema_migrations (version) values (99999999999999)`); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		boot := bootConfig{DatabaseURL: database.Pool.Config().ConnString(), RequireKnownSchema: enabled}
		opened, err := openServerStore(t.Context(), boot)
		if err != nil {
			t.Fatal(err)
		}
		ready := false
		err = opened.WithInstalledSchemaReady(t.Context(), func() error {
			ready = true
			return nil
		})
		opened.Pool.Close()
		if enabled && (err == nil || ready) {
			t.Errorf("installed guard = %v, ready=%t, want refusal before readiness", err, ready)
		}
		if !enabled && (err != nil || !ready) {
			t.Errorf("ordinary startup = %v, ready=%t, want existing rolling-schema behavior", err, ready)
		}
	}
}

func TestConfigCheckValidatesInstalledSchemaSettingWithoutDatabase(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "0", "1"} {
		requireConfigCheck(t, map[string]string{requireKnownSchemaSetting: value}, 0, "OK")
	}
	requireConfigCheck(t, map[string]string{requireKnownSchemaSetting: "invalid"}, 1, requireKnownSchemaSetting+": invalid")
}
