package config

import (
	"strings"
	"testing"
)

func TestSessionEvidenceNeedsAnExactSessionIdentity(t *testing.T) {
	const enabled = "    capture_session_evidence: true\n"
	const broker = "    agent_secrets:\n      url: https://secrets.example.invalid\n" + agentSecretsTokenFile + "      exchange_audience: legion-broker-exchange\n"
	for _, scenario := range []struct{ name, body, refusal string }{
		{"off by default", kubernetesFile, ""},
		{"enabled for a named session", kubernetesFile + broker + enabled, ""},
		{"cannot attest an unnamed session", kubernetesFile + enabled, "capture_session_evidence requires runtime.kubernetes.agent_secrets.exchange_audience"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, scenario.body), noEnv)
			if scenario.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), scenario.refusal) {
					t.Fatalf("LoadForValidation = %v, want %q", err, scenario.refusal)
				}
			} else if err != nil {
				t.Fatal(err)
			} else if got, want := cfg.Runtime.Kubernetes.CaptureSessionEvidence, strings.Contains(scenario.body, enabled); got != want {
				t.Fatalf("CaptureSessionEvidence = %t, want %t", got, want)
			}
		})
	}
}

func TestRDSIAMSessionStore(t *testing.T) {
	const database = "    session_database: {host: sessions.abc123.us-west-2.rds.amazonaws.com, port: 5432, region: us-west-2, name: legion_sessions, user: legion_writer, ca_file: /run/rds/us-west-2-bundle.pem}\n"
	const store = "    session_store: rds-iam\n"
	for _, scenario := range []struct {
		name, database, refusal string
	}{
		{"native endpoint", database, ""},
		{"custom DNS alias", strings.Replace(database, "sessions.abc123.us-west-2.rds.amazonaws.com", "db.example.org", 1), "session_database.host"},
		{"region mismatch", strings.Replace(database, "region: us-west-2", "region: us-east-1", 1), "session_database.host"},
		{"port out of range", strings.Replace(database, "5432", "65536", 1), "session_database.port"},
		{"missing database name", strings.Replace(database, "name: legion_sessions, ", "", 1), "session_database.name"},
		{"missing user", strings.Replace(database, "user: legion_writer, ", "", 1), "session_database.user"},
		{"relative CA file", strings.Replace(database, "/run/rds/us-west-2-bundle.pem", "us-west-2-bundle.pem", 1), "session_database.ca_file"},
		{"password secret", database + "    session_dsn_secret: unused-dsn\n", "session_dsn_secret"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, withSessionStore(store+scenario.database)), noEnv)
			if scenario.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), scenario.refusal) {
					t.Fatalf("LoadForValidation error = %v, want an error naming %q", err, scenario.refusal)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := cfg.Runtime.Kubernetes.SessionStore
			if got.Kind != "rds-iam" || !got.InDatabase() || got.DSNSecretKey() != "" {
				t.Fatal("RDS IAM must use a session database without a mounted DSN secret")
			}
			if got.Database.Name != "legion_sessions" || got.Database.User != "legion_writer" {
				t.Fatal("RDS IAM must retain the configured database name and user")
			}
		})
	}
}
