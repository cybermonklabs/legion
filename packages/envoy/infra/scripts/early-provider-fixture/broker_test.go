package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeDocker(t *testing.T, logs string) {
	t.Helper()
	tools := t.TempDir()
	script := `#!/bin/sh
case "$1" in
port) echo 127.0.0.1:5432 ;;
inspect) echo false 3 ;;
logs) ` + logs + ` ;;
esac
`
	if err := os.WriteFile(filepath.Join(tools, "docker"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", tools+":"+os.Getenv("PATH"))
}

func TestABrokerWhoseLogIsNotKeptFailsTheCheck(t *testing.T) {
	for _, row := range []struct{ name, logs, out, want string }{
		{"docker logs fails", `echo "no such container" >&2; exit 1`, t.TempDir(), "docker logs"},
		{"broker.log cannot be written", `echo "broker stdout line"`, filepath.Join(t.TempDir(), "absent"), "broker.log"},
	} {
		t.Run(row.name, func(t *testing.T) {
			fakeDocker(t, row.logs)
			var obs observations
			evidence, err := runBroker(t.Context(), "broker-image", "postgres-image", t.TempDir(), row.out, &obs)
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("error %v, want one that names %q", err, row.want)
			}
			if evidence.BrokerExit == nil || *evidence.BrokerExit != 3 {
				t.Fatalf("evidence %+v, want the broker's exit code beside the error", evidence)
			}
		})
	}
}

func TestABrokerThatDoesNotStartSaysWhyInItsLog(t *testing.T) {
	out := t.TempDir()
	fakeDocker(t, `echo "broker stdout line"; echo "BROKER_GOOGLE_OIDC_AUDIENCE is refused" >&2`)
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
