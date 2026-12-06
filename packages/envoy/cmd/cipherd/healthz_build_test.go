package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

// Both listeners name the immutable identity read after boot migration: the explicit build
// stamp, never a VCS fallback, and only an applied migration embedded by this binary.
func TestHealthzAnswersTheStampedCommitAndSchemaVersion(t *testing.T) {
	t.Parallel()
	const stamp = "1234567890abcdef1234567890abcdef12345678"
	st := storetest.Open(t)
	var newest int64
	if err := st.Pool.QueryRow(t.Context(), `select max(version)::bigint from broker_schema_migrations`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	if newest == 0 {
		t.Fatal("the migrated fixture has no applied embedded migration")
	}
	// This id has no file in the binary. Put it in before boot so a naive max(version), even
	// when computed just once after Migrate, cannot pass by having read before the insert.
	if _, err := st.Pool.Exec(t.Context(), `insert into broker_schema_migrations (version) values ($1)`, newest+1); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, binary string
		commit       any
	}{
		{"stamped", cmdtest.BuildStamped(t, "broker-health-stamped", stamp), stamp},
		{"unstamped", cmdtest.Build(t, "broker-health-unstamped"), nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			broker := startBroker(t, brokerOptions{Binary: row.binary, Env: []string{
				"BROKER_DATABASE_URL=" + st.Pool.Config().ConnString(),
				"BROKER_LISTEN_ADDR=127.0.0.1:0",
				"BROKER_PUBLIC_URL=http://127.0.0.1:0",
				"BROKER_SECRETS_STORE=memory",
				"BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
				"BROKER_MACHINE_LOGIN_URL=" + testMachineLoginURL,
				"BROKER_EDGE_LISTEN_ADDR=127.0.0.1:0",
				"BROKER_EDGE_URL=" + testEdgeURL,
				"BROKER_EDGE_MACHINE_LOGIN_URL=" + testEdgeMachineLoginURL,
				"BROKER_SIGNIN_WORKSPACE_DOMAINS=" + ciphertest.EdgeWorkspaceDomain,
			}})
			edge, _ := broker.AwaitRecord(t, "broker edge listening", nil)["addr"].(string)
			if edge == "" {
				t.Fatal("the edge's listening line has no address")
			}
			check := func(when string) {
				t.Helper()
				for port, addr := range map[string]string{"API": broker.Addr, "edge": edge} {
					status, text := healthz(t, addr)
					if status != http.StatusOK {
						t.Fatalf("%s %s health = %d %s, want 200", when, port, status, text)
					}
					var body map[string]any
					if err := json.Unmarshal([]byte(text), &body); err != nil {
						t.Fatal(err)
					}
					if commit, present := body["commit"]; !present || commit != row.commit {
						t.Errorf("%s %s health commit = %v (present=%t), want %v", when, port, commit, present, row.commit)
					}
					if body["status"] != "ok" || body["schema_version"] != float64(newest) || len(body) != 3 {
						t.Errorf("%s %s health = %s, want exactly status=ok, commit and schema_version=%d (not unembedded id %d)", when, port, text, newest, newest+1)
					}
				}
			}
			check("after boot")
			// A database writer moving the recorded maximum after boot must change neither
			// listener's immutable identity, nor cause the edge to read the version table.
			if _, err := st.Pool.Exec(t.Context(), `insert into broker_schema_migrations (version) values ($1) on conflict do nothing`, newest+2); err != nil {
				t.Fatal(err)
			}
			check("after a later recorded id")
		})
	}
}
