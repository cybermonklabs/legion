package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadReadsTheDaemonServiceTokenFileUnderTheConfigDirectory(t *testing.T) {
	for _, tc := range []struct {
		name, line string
		want       string
	}{
		{name: "none"},
		{name: "a relative path, under the file's directory", line: "nats_daemon_service_token_file: secrets/nats-token", want: "{dir}/secrets/nats-token"},
		{name: "an absolute path, as written", line: "nats_daemon_service_token_file: /var/run/secrets/legion/nats-token", want: "/var/run/secrets/legion/nats-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := minimalFile
			if tc.line != "" {
				body += tc.line + "\n"
			}
			path := writeConfigFile(t, body)

			cfg, err := Load(path, noEnv)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if want := strings.ReplaceAll(tc.want, "{dir}", filepath.Dir(path)); cfg.NatsDaemonServiceTokenFile != want {
				t.Errorf("NatsDaemonServiceTokenFile = %q, want %q", cfg.NatsDaemonServiceTokenFile, want)
			}
		})
	}
	for _, blank := range []string{`""`, `" "`} {
		t.Run("blank: "+blank, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, minimalFile+"nats_daemon_service_token_file: "+blank+"\n"), noEnv)
			if want := "nats_daemon_service_token_file must not be empty"; err == nil || err.Error() != want {
				t.Fatalf("Load = %v, want %q", err, want)
			}
		})
	}
}
