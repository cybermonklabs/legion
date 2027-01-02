package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/signinlog"
)

func TestTheLogsOfTwoLoginsAreCompared(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	logOf := func(program, rights string, since int64) string {
		var text strings.Builder
		for i := range int64(11) {
			line := signinlog.Line{At: since + i*60_000, Program: program, Connection: fmt.Sprintf("U%d", i), Kind: "session", Name: "session/ses_a", User: "ses_a", Answer: signinlog.Yes, Rights: rights, Path: "legacy"}
			if i%2 == 0 {
				line.Kind, line.Name, line.User, line.Path = "service", "listener/a", "service", ""
			}
			if err := json.NewEncoder(&text).Encode(map[string]any{"message": signinlog.Message, signinlog.Member: line}); err != nil {
				t.Fatal(err)
			}
		}
		return text.String()
	}
	cipher, judge := file("cipher", logOf("cipher", "r1", 0)), file("judge", logOf("envoy-login", "r1", 0))
	with := func(flags ...string) []string {
		return append([]string{"--cipher", cipher, "--judge", judge}, flags...)
	}
	for name, row := range map[string]struct {
		args []string
		code int
		want string
	}{
		"the same":                   {with("--paths", "legacy"), 0, "result: the two decide the same\n"},
		"a name of the file":         {with("--paths", "legacy", "--expect", file("there", "\nlistener/a  service\n")), 0, "result: the two decide the same\n"},
		"another name of the file":   {with("--paths", "legacy", "--expect", file("away", "listener/a service\ncatchup/b catchup-store\n")), 3, "not compared with a yes of both: catchup/b catchup-store\n"},
		"no session on native":       {with(), 3, "not compared with a yes of both: session/native\n"},
		"no session on native, told": {with("--paths", "legacy,native"), 3, "not compared with a yes of both: session/native\n"},
		"a difference":               {[]string{"--paths", "legacy", "--cipher", cipher, "--judge", file("other", logOf("envoy-login", "r2", 0))}, 1, "result: the two decide differently\n"},
		"help":                       {[]string{"--help"}, 0, compareUsage},

		"no flag":                {nil, 2, "--cipher and --judge are required"},
		"no judge":               {[]string{"--cipher", cipher}, 2, "--cipher and --judge are required"},
		"a word beside":          {with("legacy"), 2, "--cipher and --judge are required"},
		"an unknown flag":        {with("--servers", "x"), 2, "a flag or its value cannot be read"},
		"native alone":           {with("--paths", "native"), 2, "--paths takes legacy,native or legacy"},
		"a name without a user":  {with("--expect", file("short", "listener/a\n")), 2, `"listener/a" is no name with its user`},
		"no file of names":       {with("--expect", filepath.Join(dir, "none")), 2, "none: no such file"},
		"no file of Cipher":      {[]string{"--cipher", filepath.Join(dir, "none"), "--judge", judge}, 2, "none: no such file"},
		"a log that is no JSON":  {[]string{"--cipher", cipher, "--judge", file("text", "panic: x\n")}, 2, "text: after 0 lines: "},
		"the two files changed":  {[]string{"--cipher", judge, "--judge", cipher}, 2, "no time that both logs cover: 0 lines of cipher and 0 of envoy-login"},
		"logs of different hour": {[]string{"--cipher", cipher, "--judge", file("later", logOf("envoy-login", "r1", 3_600_000))}, 2, "no time that both logs cover"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out, errout bytes.Buffer
			code := run(t.Context(), append([]string{"hub", "compare"}, row.args...), nil, &out, &errout)
			said, silent := out.String(), errout.String()
			if row.code == 2 {
				said, silent = silent, said
			}
			if code != row.code || !strings.Contains(said, row.want) || silent != "" {
				t.Errorf("ended with %d, want %d and %q:\n%s%s", code, row.code, row.want, out.String(), errout.String())
			}
		})
	}
	for _, args := range [][]string{{"hub"}, {"hub", "cut"}} {
		var out, errout bytes.Buffer
		if code := run(t.Context(), args, nil, &out, &errout); code != 2 || errout.String() != "envoy-admin: name the hub command compare or end\n"+usage {
			t.Errorf("%v ended with %d and\n%s", args, code, errout.String())
		}
	}
}

func TestAnEndTakesItsFlags(t *testing.T) {
	t.Parallel()
	const uid = "0f7c1c0e-1111-4222-8333-444455556666"
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("example-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	asked := make(chan string, 2)
	cipher := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked <- r.Header.Get("Authorization") + " " + string(body)
		fmt.Fprintf(w, `{"pod_uid":%q,"ended_at":"2027-01-02T03:04:05Z","confirms":["broker","hub"]}`, uid)
	}))
	t.Cleanup(cipher.Close)
	with := func(flags ...string) []string {
		return append([]string{"--reason", "its token leaked", "--token-file", tokenFile}, flags...)
	}
	for name, row := range map[string]struct {
		args []string
		code int
		want string
	}{
		"a pod":                    {with("--pod", uid, "--cipher-url", cipher.URL), 0, "\nout: the broker's routes and the hub refuse pod " + uid + " since 2027-01-02T03:04:05Z\n"},
		"a stack without a broker": {with("--pod", uid, "--without-cipher", "--login-url", cipher.URL), 0, "\nout: the hub refuses pod " + uid + " since 2027-01-02T03:04:05Z\n"},
		"help":                     {[]string{"--help"}, 0, endUsage},

		"no flag":                         {nil, 2, "--pod or --account is required, and not both"},
		"neither pod nor account":         {with("--cipher-url", cipher.URL), 2, "--pod or --account is required, and not both"},
		"a pod and an account":            {with("--pod", uid, "--account", "google:a@example.com", "--cipher-url", cipher.URL), 2, "--pod or --account is required, and not both"},
		"no reason":                       {[]string{"--pod", uid, "--cipher-url", cipher.URL, "--token-file", tokenFile}, 2, "--reason, --cipher-url and --token-file are required"},
		"an empty reason":                 {with("--pod", uid, "--cipher-url", cipher.URL, "--reason", " "), 2, "--reason, --cipher-url and --token-file are required"},
		"no address of the broker":        {with("--pod", uid, "--login-url", cipher.URL), 2, "--reason, --cipher-url and --token-file are required"},
		"no address of the login":         {with("--pod", uid, "--without-cipher"), 2, "--without-cipher goes with --login-url, in place of --cipher-url"},
		"a broker of a stack without one": {with("--pod", uid, "--without-cipher", "--login-url", cipher.URL, "--cipher-url", cipher.URL), 2, "--without-cipher goes with --login-url, in place of --cipher-url"},
		"no token file":                   {[]string{"--pod", uid, "--cipher-url", cipher.URL, "--reason", "x"}, 2, "--reason, --cipher-url and --token-file are required"},
		"a token file that is absent":     {with("--pod", uid, "--cipher-url", cipher.URL, "--token-file", tokenFile+"-none"), 2, "--token-file"},
		"an address with a credential": {with("--pod", uid, "--cipher-url", "https://user:example-password@broker.example.test"), 2,
			"--cipher-url: the URL must be https, or http on a loopback host, with no credential and no query\n"},
		"an address without TLS": {with("--pod", uid, "--cipher-url", cipher.URL, "--login-url", "http://login.example.test"), 2,
			"--login-url: the URL must be https, or http on a loopback host, with no credential and no query\n"},
		"a word beside":   {with("--pod", uid, "--cipher-url", cipher.URL, "now"), 2, "nothing stands beside the flags"},
		"an unknown flag": {with("--uid", uid), 2, "a flag or its value cannot be read"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out, errout bytes.Buffer
			code := run(t.Context(), append([]string{"hub", "end"}, row.args...), nil, &out, &errout)
			said, silent := out.String(), errout.String()
			if row.code == 2 {
				said, silent = silent, said
			}
			if code != row.code || !strings.Contains(said, row.want) || silent != "" || strings.Contains(said, "example-password") {
				t.Errorf("ended with %d, want %d and %q:\n%s%s", code, row.code, row.want, out.String(), errout.String())
			}
		})
	}
	t.Cleanup(func() {
		want := `Bearer example-token {"pod_uid":"` + uid + `","reason":"its token leaked"}`
		if len(asked) != 2 {
			t.Fatalf("the programs were asked %d times, want once for each of the two commands that end a pod", len(asked))
		}
		for range 2 {
			if got := <-asked; got != want {
				t.Errorf("a program was asked %q, want %q", got, want)
			}
		}
	})
}
