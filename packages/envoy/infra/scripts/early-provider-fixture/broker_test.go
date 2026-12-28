package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestABrokerThatDoesNotStartSaysWhyInItsLog(t *testing.T) {
	tools, out := t.TempDir(), t.TempDir()
	script := `#!/bin/sh
case "$1" in
port) echo 127.0.0.1:5432 ;;
inspect) echo false 3 ;;
logs) echo "broker stdout line"; echo "BROKER_GOOGLE_OIDC_AUDIENCE is refused" >&2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(tools, "docker"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", tools+":"+os.Getenv("PATH"))
	var obs observations
	evidence, err := runBroker(t.Context(), "broker-image", "postgres-image", t.TempDir(), out, &obs)
	if err != nil || obs.BrokerStarted || evidence.BrokerExit == nil || *evidence.BrokerExit != 3 {
		t.Fatalf("evidence %+v, started %t, error %v, want a broker that exited 3", evidence, obs.BrokerStarted, err)
	}
	log, err := os.ReadFile(filepath.Join(out, "broker.log"))
	if want := "broker stdout line\nBROKER_GOOGLE_OIDC_AUDIENCE is refused\n"; err != nil || string(log) != want {
		t.Fatalf("broker.log holds %q (%v), want %q", log, err, want)
	}
}
