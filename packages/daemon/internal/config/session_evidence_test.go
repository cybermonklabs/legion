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
