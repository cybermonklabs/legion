package dispatchsettings

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func valueResult(value string, err error) map[string]any {
	if err != nil {
		return map[string]any{"thrown": err.Error()}
	}
	return map[string]any{"value": value}
}

func TestFileValueMatchesTheBunRecording(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "command_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name     string            `json:"name"`
		Value    string            `json:"value"`
		Path     string            `json:"path"`
		Env      map[string]string `json:"env"`
		Commands string            `json:"commands"`
		Files    []testFile        `json:"files"`
		Want     any               `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			root := testRoot(t)
			writeTestFiles(t, root, c.Files)
			env := map[string]string{"TMPDIR": root, "PATH": os.Getenv("PATH")}
			for name, value := range c.Env {
				env[name] = strings.ReplaceAll(value, "${ROOT}", root)
			}
			got := valueResult(fileValue(c.Value, "dispatch.token", strings.ReplaceAll(c.Path, "${ROOT}", root), testEnv(env), nil, c.Commands == "kept"))
			if got, want := normalJSON(t, got, root), normalJSON(t, c.Want, root); got != want {
				t.Errorf("fileValue:\n got %s\nwant %s", got, want)
			}
		})
	}
}

func commandFile(t *testing.T) (string, string) {
	t.Helper()
	root := testRoot(t)
	file := filepath.Join(root, "envoy.json")
	if err := os.WriteFile(file, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, file
}

func TestFileValueKeepsWhatACommandGave(t *testing.T) {
	root, file := commandFile(t)
	counter := filepath.Join(root, "runs")
	env := testEnv(map[string]string{"TMPDIR": root, "PATH": os.Getenv("PATH")})
	command := "!printf x >> " + counter + "; printf tok-$(wc -c < " + counter + " | tr -d ' ')"
	for range 3 {
		value, err := fileValue(command, "dispatch.token", file, env, nil, false)
		if err != nil || value != "tok-1" {
			t.Fatalf("fileValue = %q, %v; want the first run's tok-1", value, err)
		}
	}
	value, err := fileValue(command, "dispatch.token", file, env, func() CommandMode { return KeepCommands }, false)
	if err != nil || value != "tok-1" {
		t.Fatalf("a kept read = %q, %v; want tok-1", value, err)
	}
}

func TestFileValueKeepsAFailureForAMinuteAndATimeoutForever(t *testing.T) {
	root, file := commandFile(t)
	env := testEnv(map[string]string{"TMPDIR": root, "PATH": os.Getenv("PATH")})
	marker := filepath.Join(root, "ok")
	command := "![ -e " + marker + " ] && printf ok || exit 4"
	_, err := fileValue(command, "dispatch.token", file, env, nil, false)
	if err == nil || !strings.HasSuffix(err.Error(), "exited with status 4") {
		t.Fatalf("first read: %v", err)
	}
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := fileValue(command, "dispatch.token", file, env, nil, false); err == nil || !strings.HasSuffix(err.Error(), "exited with status 4") {
		t.Fatalf("a read within the minute ran the command again: %v", err)
	}
	key := commandKey(command[1:], file)
	commandState.Lock()
	kept := commandState.outcomes[key]
	kept.at = kept.at.Add(-failureKept)
	commandState.outcomes[key] = kept
	commandState.Unlock()
	if _, err := fileValue(command, "dispatch.token", file, testEnv(map[string]string{"TMPDIR": root}), func() CommandMode { return KeepCommands }, false); err == nil || !strings.HasSuffix(err.Error(), "exited with status 4") {
		t.Fatalf("a kept read of a stale failure: %v", err)
	}
	if value, err := fileValue(command, "dispatch.token", file, env, nil, false); err != nil || value != "ok" {
		t.Fatalf("a read after the minute = %q, %v; want ok", value, err)
	}

	timeoutEnv := testEnv(map[string]string{"TMPDIR": root, "PATH": os.Getenv("PATH"), "ENVOY_COMMAND_TIMEOUT_MS": "200"})
	slow := "![ -e " + marker + ".fast ] && printf fast || sleep 5"
	if _, err := fileValue(slow, "dispatch.token", file, timeoutEnv, nil, false); err == nil || !strings.HasSuffix(err.Error(), "did not finish within 0.2 s, and does not run again in this process") {
		t.Fatalf("slow read: %v", err)
	}
	if err := os.WriteFile(marker+".fast", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	slowKey := commandKey(slow[1:], file)
	commandState.Lock()
	timedOut := commandState.outcomes[slowKey]
	timedOut.at = timedOut.at.Add(-2 * failureKept)
	commandState.outcomes[slowKey] = timedOut
	commandState.Unlock()
	if _, err := fileValue(slow, "dispatch.token", file, timeoutEnv, nil, false); err == nil || !strings.Contains(err.Error(), "did not finish within 0.2 s") {
		t.Fatalf("a timed-out command ran again: %v", err)
	}
}

func commandKey(command, file string) string {
	directory := filepath.Dir(resolvePath(file))
	return hookkit.StringifyValue([]any{command, file, directory})
}

func TestFileValueKillsTheCommandsGroup(t *testing.T) {
	root, file := commandFile(t)
	late := filepath.Join(root, "late")
	env := testEnv(map[string]string{"TMPDIR": root, "PATH": os.Getenv("PATH")})
	value, err := fileValue("!(sleep 0.5; : > "+late+") & printf quick", "dispatch.token", file, env, nil, false)
	if err != nil || value != "quick" {
		t.Fatalf("fileValue = %q, %v", value, err)
	}
	time.Sleep(900 * time.Millisecond)
	if _, err := os.Stat(late); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a background child of the command outlived it: %v", err)
	}
}

func TestFileValueRunsACommandOnceForReadsAtOnce(t *testing.T) {
	root, file := commandFile(t)
	counter := filepath.Join(root, "runs")
	env := testEnv(map[string]string{"TMPDIR": root, "PATH": os.Getenv("PATH")})
	command := "!printf x >> " + counter + "; sleep 0.2; printf once"
	var group sync.WaitGroup
	values := make([]string, 4)
	for i := range values {
		group.Add(1)
		go func() {
			defer group.Done()
			values[i], _ = fileValue(command, "dispatch.token", file, env, nil, false)
		}()
	}
	group.Wait()
	runs, err := os.ReadFile(counter)
	if err != nil {
		t.Fatal(err)
	}
	if string(runs) != "x" || strings.Join(values, ",") != "once,once,once,once" {
		t.Errorf("runs %q, values %q", runs, values)
	}
}

func TestFileValueReportsAnUnusableTemporaryDirectory(t *testing.T) {
	root, file := commandFile(t)
	env := testEnv(map[string]string{"TMPDIR": filepath.Join(root, "none") + "/"})
	_, err := fileValue("!printf x", "dispatch.token", file, env, nil, false)
	prefix := "ENOENT: no such file or directory, mkdtemp '" + filepath.Join(root, "none", "envoy-command-")
	if err == nil || !strings.HasPrefix(err.Error(), prefix) || len(err.Error()) != len(prefix)+7 {
		t.Fatalf("fileValue with a missing TMPDIR: %v", err)
	}
	_, err = fileValue("!printf y", "dispatch.token", file, env, func() CommandMode { return KeepCommands }, false)
	if err == nil || !strings.HasPrefix(err.Error(), prefix) {
		t.Fatalf("a kept read by function with a missing TMPDIR: %v", err)
	}
	_, err = fileValue("!printf y", "dispatch.token", file, env, nil, true)
	if want := file + ": dispatch.token's command has not run in this process yet, and this read does not run it"; err == nil || err.Error() != want {
		t.Fatalf("the literal kept read with a missing TMPDIR: %v", err)
	}
}

func TestCommandTemporaryDirectory(t *testing.T) {
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{}, "/tmp"},
		{map[string]string{"TMPDIR": ""}, "/tmp"},
		{map[string]string{"TMPDIR": "/x/"}, "/x"},
		{map[string]string{"TMPDIR": "/"}, "/"},
		{map[string]string{"TMP": "/t"}, "/t"},
		{map[string]string{"TEMP": "/e", "TMP": ""}, "/e"},
		{map[string]string{"TMPDIR": "rel"}, "rel"},
	} {
		if got := commandTemporaryDirectory(testEnv(c.env)); got != c.want {
			t.Errorf("commandTemporaryDirectory(%v) = %q, want %q", c.env, got, c.want)
		}
	}
}

func TestCommandTimeout(t *testing.T) {
	for text, want := range map[string]time.Duration{
		"":                        10 * time.Second,
		"300":                     300 * time.Millisecond,
		"0":                       10 * time.Second,
		"01":                      10 * time.Second,
		"1.5":                     10 * time.Second,
		" 300":                    10 * time.Second,
		"300\n":                   10 * time.Second,
		"2147483647":              2147483647 * time.Millisecond,
		"2147483648":              10 * time.Second,
		"99999999999999999999999": 10 * time.Second,
	} {
		if got := CommandTimeout(testEnv(map[string]string{"ENVOY_COMMAND_TIMEOUT_MS": text})); got != want {
			t.Errorf("CommandTimeout(%q) = %s, want %s", text, got, want)
		}
	}
	if got := CommandTimeout(testEnv(map[string]string{})); got != 10*time.Second {
		t.Errorf("CommandTimeout with the variable unset = %s", got)
	}
}
