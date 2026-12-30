package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/natscred"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	accessListKeySetting: func(t *testing.T) {
		t.Parallel()
		if boot := resolveWith(t, nil); boot.AccessList.key != nil {
			t.Fatal("a server with no configured key signs a list")
		}
		for _, env := range []map[string]string{
			{accessListKeySetting: accessListTestKey},
			{accessListKeySetting: "an invalid value that must not be used", accessListKeySetting + "_FILE": writeFile(t, "access-list", accessListTestKey+"\n")},
		} {
			boot := resolveWith(t, env)
			public, ok := parsePublicKey(accessListTestPublic)
			if !ok || boot.AccessList.key == nil || !boot.AccessList.key.PublicKey.Equal(public) {
				t.Fatal("the configured key is not the one that the start names")
			}
		}
		const invalid = "not-a-key-must-not-be-logged"
		_, err := resolveBootConfig(bootEnvironment(map[string]string{accessListKeySetting: invalid}))
		if err == nil || !strings.Contains(err.Error(), accessListKeySetting) || strings.Contains(err.Error(), invalid) {
			t.Fatalf("invalid access-list key refusal: %v", err)
		}
	},
	accessListOldKeysSetting: func(t *testing.T) {
		t.Parallel()
		boot := resolveWith(t, map[string]string{accessListOldKeysSetting: accessListTestPublic + ", " + accessListTestPublic})
		if len(boot.AccessList.oldKeys) != 2 {
			t.Fatalf("read %d keys, want 2", len(boot.AccessList.oldKeys))
		}
		for _, invalid := range []string{"not-a-key", accessListTestPublic + "," + accessListTestKey} {
			refusedWith(t, map[string]string{accessListOldKeysSetting: invalid}, accessListOldKeysSetting)
		}
	},
})

func TestTheAccessListNamesTheSettingItLacks(t *testing.T) {
	t.Parallel()
	complete := resolveWith(t, map[string]string{accessListKeySetting: accessListTestKey, machineIDSetting: "example-dispatch"})
	if err := accessListLacks(complete); err != nil {
		t.Fatalf("a complete configuration lacks something: %v", err)
	}
	for _, row := range []struct {
		change func(*bootConfig)
		want   string
	}{
		{func(boot *bootConfig) { boot.NATSDisabled = true }, "without NATS"},
		{func(boot *bootConfig) { boot.AccessList.key = nil }, accessListKeySetting},
		{func(boot *bootConfig) { boot.MachineID = "" }, machineIDSetting},
		{func(boot *bootConfig) { boot.NATSCredential = natscred.Credential{SeedSet: true} }, "static NATS user"},
	} {
		boot := complete
		row.change(&boot)
		if err := accessListLacks(boot); err == nil || !strings.Contains(err.Error(), row.want) {
			t.Errorf("the reason is %v, want one with %q", err, row.want)
		}
	}
}
