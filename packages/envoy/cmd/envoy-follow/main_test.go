package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
)

const (
	here   = "http://localhost:8080/push"
	pushes = "notifications.github.acme.app.>"
	builds = "notifications.team.builds"
)

func environment(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, is := values[name]
		return value, is
	}
}

func wholeEnvironment() map[string]string {
	return map[string]string{serversSetting: "wss://nats.example.com", natscred.ServiceTokenFileEnvVar: "/var/run/secrets/envoy/token"}
}

func TestSettings_TheTopicsStandOnEachSideOfTheAddress(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{pushes, builds, "--to", here}, {"--to", here, pushes, builds}, {pushes, "--to=" + here, builds}, {pushes, "-to", here, "--", builds},
	} {
		s, _, err := settings(args, environment(wholeEnvironment()))
		if err != nil || !slices.Equal(s.Topics, []string{pushes, builds}) || s.To != here || !slices.Equal(s.Servers, []string{"wss://nats.example.com"}) {
			t.Errorf("%q gives %q at %q on %q (%v)", args, s.Topics, s.To, s.Servers, err)
		}
	}
}

func TestSettings_TheTokenIsReadWhereTheSettingSays(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("a-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	values := wholeEnvironment()
	values[natscred.ServiceTokenFileEnvVar] = file
	_, reader, err := settings([]string{pushes, "--to", here}, environment(values))
	if err != nil {
		t.Fatal(err)
	}
	if token, err := reader.Read(); token != "a-token" || err != nil {
		t.Errorf("the token is %q (%v)", token, err)
	}
}

func TestRun_AWrongStartNamesWhatIsWrongAndConnectsNowhere(t *testing.T) {
	t.Parallel()
	with := func(name, value string) map[string]string {
		values := wholeEnvironment()
		values[name] = value
		return values
	}
	over, cancel := context.WithCancel(t.Context())
	cancel()
	good := []string{pushes, "--to", here}
	for name, row := range map[string]struct {
		args   []string
		values map[string]string
		code   int
		says   string
	}{
		"no topic":                      {[]string{"--to", here}, wholeEnvironment(), 2, "topic"},
		"no address":                    {[]string{pushes}, wholeEnvironment(), 2, "--to"},
		"an address elsewhere":          {[]string{pushes, "--to", "http://billing.example.com/push"}, wholeEnvironment(), 2, "billing.example.com"},
		"another machine's IP address":  {[]string{pushes, "--to", "http://10.0.0.5:8080/"}, wholeEnvironment(), 2, "10.0.0.5"},
		"an address with encryption":    {[]string{pushes, "--to", "https://localhost/push"}, wholeEnvironment(), 2, "https://localhost/push"},
		"an unknown flag":               {[]string{pushes, "--from", here}, wholeEnvironment(), 2, "-from"},
		"no server":                     {good, with(serversSetting, ""), 2, serversSetting},
		"a server that cannot be read":  {good, with(serversSetting, "wss://nats.example.com:port"), 2, serversSetting},
		"no token":                      {good, with(natscred.ServiceTokenFileEnvVar, ""), 2, natscred.ServiceTokenFileEnvVar},
		"two tokens":                    {good, with(natscred.ServiceGoogleAudienceEnvVar, "envoy"), 2, natscred.ServiceGoogleAudienceEnvVar},
		"more topics than a list holds": {[]string{"notifications.team." + strings.Repeat("a", native.ListedTopicsMaxBytes), pushes, "--to", here}, wholeEnvironment(), 2, "do not fit"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(over, row.args, environment(row.values), &stdout, &stderr); code != row.code {
			t.Errorf("%s: the command ends with %d, want %d", name, code, row.code)
		}
		if !strings.Contains(stderr.String(), row.says) || stdout.Len() != 0 {
			t.Errorf("%s: the command says %q and %q, want %q in the first", name, &stderr, &stdout, row.says)
		}
	}
	var stdout, stderr bytes.Buffer
	if code := run(over, []string{"--help"}, environment(nil), &stdout, &stderr); code != 0 || stderr.Len() != 0 {
		t.Errorf("--help ends with %d and says %q", code, &stderr)
	}
	for _, name := range []string{"--to", serversSetting, natscred.ServiceTokenFileEnvVar, natscred.ServiceGoogleAudienceEnvVar} {
		if !strings.Contains(stdout.String(), name) {
			t.Errorf("--help does not name %s", name)
		}
	}
}

func TestRun_AnAccountThatNamesNoProgramEndsTheCommand(t *testing.T) {
	t.Parallel()
	for account, fault := range map[string]string{
		"system:serviceaccount:shop:default": "several programs can run as this account",
		"ada@example.com":                    "no service account",
	} {
		values := wholeEnvironment()
		values[natscred.ServiceTokenFileEnvVar] = tokenFile(t, account)
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), []string{pushes, "--to", here}, environment(values), &stdout, &stderr); code != 1 || stdout.Len() != 0 {
			t.Errorf("as %s the command ends with %d and says %q, want 1 and nothing", account, code, &stdout)
		}
		if says := stderr.String(); !strings.Contains(says, "the account "+account+": ") || !strings.Contains(says, fault) {
			t.Errorf("as %s the command says %q, want the account and %q", account, says, fault)
		}
	}
}
