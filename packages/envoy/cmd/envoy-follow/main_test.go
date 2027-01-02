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

	"github.com/sjawhar/envoy/cmd/envoy-follow/follow"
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
	never := func(natscred.TokenReader) login {
		return login{
			signIn: func(context.Context) (follow.SignedIn, error) {
				t.Error("the command signs in")
				return follow.SignedIn{}, context.Canceled
			},
			rights: func(string) native.TokenAnswer { return native.TokenAnswer{} },
		}
	}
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
		"an address with encryption":    {[]string{pushes, "--to", "https://localhost/push"}, wholeEnvironment(), 2, "https://localhost/push"},
		"an unknown flag":               {[]string{pushes, "--from", here}, wholeEnvironment(), 2, "-from"},
		"no server":                     {good, with(serversSetting, ""), 2, serversSetting},
		"a server that cannot be read":  {good, with(serversSetting, "wss://nats.example.com:port"), 2, serversSetting},
		"no token":                      {good, with(natscred.ServiceTokenFileEnvVar, ""), 2, natscred.ServiceTokenFileEnvVar},
		"two tokens":                    {good, with(natscred.ServiceGoogleAudienceEnvVar, "envoy"), 2, natscred.ServiceGoogleAudienceEnvVar},
		"more topics than a list holds": {[]string{"notifications.team." + strings.Repeat("a", native.ListedTopicsMaxBytes), pushes, "--to", here}, wholeEnvironment(), 1, "do not fit"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), row.args, environment(row.values), &stdout, &stderr, never); code != row.code {
			t.Errorf("%s: the command ends with %d, want %d", name, code, row.code)
		}
		if !strings.Contains(stderr.String(), row.says) || stdout.Len() != 0 {
			t.Errorf("%s: the command says %q and %q, want %q in the first", name, &stderr, &stdout, row.says)
		}
	}
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"--help"}, environment(nil), &stdout, &stderr, never); code != 0 || stderr.Len() != 0 {
		t.Errorf("--help ends with %d and says %q", code, &stderr)
	}
	for _, name := range []string{"--to", serversSetting, natscred.ServiceTokenFileEnvVar, natscred.ServiceGoogleAudienceEnvVar} {
		if !strings.Contains(stdout.String(), name) {
			t.Errorf("--help does not name %s", name)
		}
	}
}
