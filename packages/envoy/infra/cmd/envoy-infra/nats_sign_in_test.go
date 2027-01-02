package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
)

const signInToken = "example-header.example-payload.example_signature-0"

func signInTokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nats-token")
	require.NoError(t, os.WriteFile(path, []byte(token+"\n"), 0o600))
	return path
}

func runSignIn(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(t.Context(), append([]string{"nats-sign-in"}, args...), &out, &errOut, closed(t))
	return code, out.String(), errOut.String()
}

func requireNoToken(t *testing.T, token string, outputs ...string) {
	t.Helper()
	for _, output := range outputs {
		require.NotContains(t, output, token, "the command printed the token")
	}
}

// The command signs in as the user with the token as its password, as the event store's reader does, and
// exits 0 only where NATS admits that login. A server that does not admit it, with the same URL and user, is
// the control: the command exits 1 there. Neither prints the token.
func TestNATSSignInExitsZeroOnlyWhereNATSAdmitsTheLogin(t *testing.T) {
	t.Parallel()
	hub := testnats.StartGranted(t, testnats.GrantedUser{User: natscred.ClickHouseUser, Password: signInToken})
	for _, row := range []struct {
		name, urls, user, token string
		code                    int
		say                     string
	}{
		{"the admitted login", hub.URL(), natscred.ClickHouseUser, signInToken, 0, "NATS admitted the user clickhouse"},
		{"the admitted login at two URLs", hub.URL() + "," + hub.URL(), natscred.ClickHouseUser, signInToken, 0, "NATS admitted the user clickhouse"},
		{"another token", hub.URL(), natscred.ClickHouseUser, "example-header.example-payload.another_signature-1", 1, "NATS did not admit the user clickhouse"},
		{"another user", hub.URL(), natscred.ServiceUser, signInToken, 1, "NATS did not admit the user service"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := runSignIn(t, "--nats", row.urls, "--user", row.user, "--token-file", signInTokenFile(t, row.token))
			require.Equal(t, row.code, code, "stdout %q, stderr %q", stdout, stderr)
			require.Contains(t, stdout+stderr, row.say)
			requireNoToken(t, row.token, stdout, stderr)
		})
	}
}

func TestNATSSignInRefusesWhatItCannotUse(t *testing.T) {
	t.Parallel()
	const password = "example-url-password"
	token := signInTokenFile(t, signInToken)
	for _, row := range []struct {
		name string
		args []string
		code int
		say  string
	}{
		{"a URL with a password", []string{"--nats", "nats://clickhouse:" + password + "@127.0.0.1:4222", "--user", "clickhouse", "--token-file", token}, 2,
			"--nats URL 0 carries a user name or password"},
		{"a second URL with a user", []string{"--nats", "nats://127.0.0.1:4222,nats://" + password + "@127.0.0.1:4223", "--user", "clickhouse", "--token-file", token}, 2,
			"--nats URL 1 carries a user name or password"},
		{"an empty URL", []string{"--nats", "nats://127.0.0.1:4222,", "--user", "clickhouse", "--token-file", token}, 2, "--nats URL 1 is empty"},
		{"no URL", []string{"--user", "clickhouse", "--token-file", token}, 2, "--nats is required"},
		{"no user", []string{"--nats", "nats://127.0.0.1:4222", "--token-file", token}, 2, "--user is required"},
		{"a user with a space", []string{"--nats", "nats://127.0.0.1:4222", "--user", "click house", "--token-file", token}, 2, "--user holds whitespace"},
		{"no token file", []string{"--nats", "nats://127.0.0.1:4222", "--user", "clickhouse"}, 2, "--token-file is required"},
		{"an argument", []string{"--nats", "nats://127.0.0.1:4222", "--user", "clickhouse", "--token-file", token, "extra"}, 2, "no argument"},
		{"a missing token file", []string{"--nats", "nats://127.0.0.1:4222", "--user", "clickhouse", "--token-file", filepath.Join(t.TempDir(), "absent")}, 1,
			"--token-file names a service token file that could not be read"},
		{"an empty token file", []string{"--nats", "nats://127.0.0.1:4222", "--user", "clickhouse", "--token-file", signInTokenFile(t, "")}, 1, "is empty"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := runSignIn(t, row.args...)
			require.Equal(t, row.code, code, "stdout %q, stderr %q", stdout, stderr)
			require.Empty(t, stdout)
			require.Contains(t, stderr, row.say)
			if code == 2 {
				require.Contains(t, stderr, "usage: envoy-infra nats-sign-in")
			}
			requireNoToken(t, password, stderr)
			requireNoToken(t, signInToken, stderr)
		})
	}
	code, stdout, stderr := runSignIn(t, "--help")
	require.Equal(t, 0, code)
	require.Empty(t, stdout)
	require.True(t, strings.HasPrefix(stderr, "usage: envoy-infra nats-sign-in"), stderr)
}
