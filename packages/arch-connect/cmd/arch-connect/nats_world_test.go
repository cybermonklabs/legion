package main

import (
	"path/filepath"
	"testing"
)

func TestNATSUsesSubjectBuilderFromOtherModule(t *testing.T) {
	const contract = "github.com/sjawhar/envoy/fixture"
	lib := fixtureModule(t, contract, "", `func Subject() string { return "fixture.shared.subject" }`)
	var dir string
	for file := range lib.files {
		dir = filepath.Dir(file.Name())
		break
	}
	if dir == "" {
		t.Fatal("fixture contract has no source file")
	}
	app := fixture(t, `require (
 github.com/nats-io/nats.go v1.56.1-0.20261214110948-3817e088bf1f
 `+contract+` v0.0.0
)
replace `+contract+` => `+dir, `
import (
 "github.com/nats-io/nats.go"
 "github.com/sjawhar/envoy/fixture"
)
func Send(nc *nats.Conn) { nc.Publish(fixture.Subject(), nil) }
`)
	rows := natsRows(lib, app)
	if len(rows) != 1 || rows[0].Name != "fixture.shared.subject" || len(rows[0].Via) != 1 || rows[0].Via[0].Name != "fixture.shared.subject" {
		t.Fatalf("subject body was unavailable across the pinned modules: %+v", rows)
	}
}
