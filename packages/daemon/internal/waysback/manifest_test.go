package waysback

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

func sampleManifest() Manifest {
	return Manifest{
		Format:      ManifestFormat,
		Revision:    "af2e0f8545044c2cd0e6648b43bbc5961682c943",
		Migrations:  []int{33, 20261221145941},
		OutboxKinds: []string{"notice", "state_change"},
		Procedures: []ProcedureAnswer{
			{File: "generation_way_back.sql", Feature: "2f32bb827b3b2fb5e24eedeca618163c37b103e3", Applies: true},
			{File: "deployment_roles_way_back.sql", Feature: "368db2506ea1058921fad1a634b8cddb1e0335a7", Applies: false},
		},
	}
}

func TestTheManifestReadsBackWhatItWrote(t *testing.T) {
	t.Parallel()
	var encoded bytes.Buffer
	if err := sampleManifest().Encode(&encoded); err != nil {
		t.Fatal(err)
	}
	read, err := ReadManifest(&encoded)
	if err != nil {
		t.Fatalf("read the manifest back: %v", err)
	}
	if !reflect.DeepEqual(read, sampleManifest()) {
		t.Fatalf("read back %+v, want %+v", read, sampleManifest())
	}
}

func TestTheManifestRefusesWhatItCannotTrust(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text, says string
	}{
		{"not JSON", "revision: af2e0f85", "manifest"},
		{"an unknown key", `{"format":1,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[1],"outboxKinds":["notice"],"procedures":[],"extra":1}`, "extra"},
		{"another format", `{"format":2,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[1],"outboxKinds":["notice"],"procedures":[]}`, "format"},
		{"a short revision", `{"format":1,"revision":"af2e0f85","migrations":[1],"outboxKinds":["notice"],"procedures":[]}`, "revision"},
		{"no migration", `{"format":1,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[],"outboxKinds":["notice"],"procedures":[]}`, "migration"},
		{"a migration twice", `{"format":1,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[1,1],"outboxKinds":["notice"],"procedures":[]}`, "1"},
		{"a version below one", `{"format":1,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[0],"outboxKinds":["notice"],"procedures":[]}`, "0"},
		{"no outbox kind", `{"format":1,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[1],"outboxKinds":[],"procedures":[]}`, "kind"},
		{"an empty outbox kind", `{"format":1,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[1],"outboxKinds":[""],"procedures":[]}`, "kind"},
		{"a procedure with a short feature commit", `{"format":1,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[1],"outboxKinds":["notice"],"procedures":[{"file":"generation_way_back.sql","feature":"2f32bb82","applies":true}]}`, "generation_way_back.sql"},
		{"a procedure twice", `{"format":1,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[1],"outboxKinds":["notice"],"procedures":[{"file":"generation_way_back.sql","feature":"2f32bb827b3b2fb5e24eedeca618163c37b103e3","applies":true},{"file":"generation_way_back.sql","feature":"2f32bb827b3b2fb5e24eedeca618163c37b103e3","applies":false}]}`, "generation_way_back.sql"},
		{"a procedure with no applies", `{"format":1,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[1],"outboxKinds":["notice"],"procedures":[{"file":"generation_way_back.sql","feature":"2f32bb827b3b2fb5e24eedeca618163c37b103e3"}]}`, "applies"},
		{"a procedure whose applies is null", `{"format":1,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[1],"outboxKinds":["notice"],"procedures":[{"file":"generation_way_back.sql","feature":"2f32bb827b3b2fb5e24eedeca618163c37b103e3","applies":null}]}`, "applies"},
		{"a procedure whose applies is a string", `{"format":1,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[1],"outboxKinds":["notice"],"procedures":[{"file":"generation_way_back.sql","feature":"2f32bb827b3b2fb5e24eedeca618163c37b103e3","applies":"true"}]}`, "applies"},
		{"a procedure with no file", `{"format":1,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[1],"outboxKinds":["notice"],"procedures":[{"feature":"2f32bb827b3b2fb5e24eedeca618163c37b103e3","applies":true}]}`, "file"},
		{"a null procedure", `{"format":1,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[1],"outboxKinds":["notice"],"procedures":[null]}`, "procedure"},
		{"no procedures key", `{"format":1,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[1],"outboxKinds":["notice"]}`, "procedures"},
		{"null procedures", `{"format":1,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[1],"outboxKinds":["notice"],"procedures":null}`, "procedures"},
		{"no format key", `{"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[1],"outboxKinds":["notice"],"procedures":[]}`, "format"},
		{"null outbox kinds", `{"format":1,"revision":"af2e0f8545044c2cd0e6648b43bbc5961682c943","migrations":[1],"outboxKinds":null,"procedures":[]}`, "outboxKinds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ReadManifest(strings.NewReader(tc.text))
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("ReadManifest = %v, want an error naming %q", err, tc.says)
			}
		})
	}
}

func TestTheManifestOfAFullReleaseFitsAnEnvironmentVariable(t *testing.T) {
	t.Parallel()
	m := sampleManifest()
	m.Migrations = nil
	for i := range 2000 {
		m.Migrations = append(m.Migrations, 20261101000000+i)
	}
	for i := range 80 {
		m.OutboxKinds = append(m.OutboxKinds, strings.Repeat("k", 24)+string(rune('a'+i%26))+strings.Repeat("x", i/26))
	}
	for _, feature := range Features {
		m.Procedures = append(m.Procedures, ProcedureAnswer{File: feature.File, Feature: feature.Commit})
	}
	var encoded bytes.Buffer
	if err := m.Encode(&encoded); err != nil {
		t.Fatal(err)
	}
	// A ConfigMap holds 1 MiB; one environment variable holds 128 KiB on Linux (MAX_ARG_STRLEN).
	if size := encoded.Len(); size > 64<<10 {
		t.Fatalf("a manifest of 2000 migrations takes %d bytes, more than 64 KiB", size)
	}
}
