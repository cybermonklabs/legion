package main

import (
	"bytes"
	"encoding/json"
	"fmt"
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
	onNative := func(name, program string) string {
		return file(name, strings.ReplaceAll(logOf(program, "r1", 0), `"path":"legacy"`, `"path":"native"`))
	}
	native := []string{"--cipher", onNative("cipher-native", "cipher"), "--judge", onNative("judge-native", "envoy-login")}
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
		"native alone":               {append([]string{"--paths", "native"}, native...), 0, "result: the two decide the same\n"},
		"native alone, not told":     {native, 3, "not compared with a yes of both: session/legacy\n"},
		"a difference":               {[]string{"--paths", "legacy", "--cipher", cipher, "--judge", file("other", logOf("envoy-login", "r2", 0))}, 1, "result: the two decide differently\n"},
		"help":                       {[]string{"--help"}, 0, compareUsage},

		"no flag":                {nil, 2, "--cipher and --judge are required"},
		"no judge":               {[]string{"--cipher", cipher}, 2, "--cipher and --judge are required"},
		"a word beside":          {with("legacy"), 2, "--cipher and --judge are required"},
		"an unknown flag":        {with("--servers", "x"), 2, "a flag or its value cannot be read"},
		"an unknown path":        {with("--paths", "new"), 2, "--paths takes legacy,native, legacy or native"},
		"a name without a user":  {with("--expect", file("short", "listener/a\n")), 2, `"listener/a" is no name with its user`},
		"names of no file":       {with("--paths", "legacy", "--expect", ""), 2, "--expect needs a value"},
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
	for _, args := range [][]string{{"hub"}, {"hub", "end"}} {
		var out, errout bytes.Buffer
		if code := run(t.Context(), args, nil, &out, &errout); code != 2 || !strings.HasPrefix(errout.String(), "envoy-admin: name the hub command compare\nusage: envoy-admin hub compare ") {
			t.Errorf("%v ended with %d and\n%s", args, code, errout.String())
		}
	}
}
