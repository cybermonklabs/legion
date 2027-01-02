package hooks

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

type takesTurnCase struct {
	name    string
	content string
	ids     []string
	stderr  []string
}

var takesTurnCases = []takesTurnCase{
	{name: "not JSON", content: "not JSON", ids: []string{}, stderr: []string{"envoy: <F> is damaged, so it counts as missing — JSON Parse error: Unexpected identifier \"not\"\n"}},
	{name: "empty", content: "", ids: []string{}, stderr: []string{"envoy: <F> is damaged, so it counts as missing — JSON Parse error: Unexpected EOF\n"}},
	{name: "unfinished (TS: a command's start is saved over a damaged record)", content: "{\"handled\":", ids: []string{}, stderr: []string{"envoy: <F> is damaged, so it counts as missing — JSON Parse error: Unexpected EOF\n"}},
	{name: "null", content: "null", ids: []string{}, stderr: []string{"envoy: <F> is damaged, so it counts as missing — [ { \"expected\": \"object\", \"code\": \"invalid_type\", \"path\": [], \"message\": \"Invalid input: expected object, received null\" } ]\n"}},
	{name: "array", content: "[]", ids: []string{}, stderr: []string{"envoy: <F> is damaged, so it counts as missing — [ { \"expected\": \"object\", \"code\": \"invalid_type\", \"path\": [], \"message\": \"Invalid input: expected object, received array\" } ]\n"}},
	{name: "string", content: "\"x\"", ids: []string{}, stderr: []string{"envoy: <F> is damaged, so it counts as missing — [ { \"expected\": \"object\", \"code\": \"invalid_type\", \"path\": [], \"message\": \"Invalid input: expected object, received string\" } ]\n"}},
	{name: "number", content: "7", ids: []string{}, stderr: []string{"envoy: <F> is damaged, so it counts as missing — [ { \"expected\": \"object\", \"code\": \"invalid_type\", \"path\": [], \"message\": \"Invalid input: expected object, received number\" } ]\n"}},
	{name: "empty object", content: "{}", ids: []string{}, stderr: []string{}},
	{name: "handled not an array", content: "{\"handled\":\"x\"}", ids: []string{}, stderr: []string{"envoy: <F> is damaged, so it counts as missing — [ { \"expected\": \"array\", \"code\": \"invalid_type\", \"path\": [ \"handled\" ], \"message\": \"Invalid input: expected array, received string\" } ]\n"}},
	{name: "handled null", content: "{\"handled\":null}", ids: []string{}, stderr: []string{"envoy: <F> is damaged, so it counts as missing — [ { \"expected\": \"array\", \"code\": \"invalid_type\", \"path\": [ \"handled\" ], \"message\": \"Invalid input: expected array, received null\" } ]\n"}},
	{name: "every list wrong", content: "{\"handled\":1,\"commands\":{},\"rows\":true,\"host_records\":null,\"waiting\":\"w\"}", ids: []string{}, stderr: []string{"envoy: <F> is damaged, so it counts as missing — [ { \"expected\": \"array\", \"code\": \"invalid_type\", \"path\": [ \"handled\" ], \"message\": \"Invalid input: expected array, received number\" }, { \"expected\": \"array\", \"code\": \"invalid_type\", \"path\": [ \"commands\" ], \"message\": \"Invalid input: expected array, received object\" }, { \"expected\": \"array\", \"code\": \"invalid_type\", \"path\": [ \"rows\" ], \"message\": \"Invalid input: expected array, received boolean\" }, { \"expected\": \"array\", \"code\": \"invalid_type\", \"path\": [ \"host_records\" ], \"message\": \"Invalid input: expected array, received null\" }, { \"expected\": \"array\", \"code\": \"invalid_type\", \"path\": [ \"waiting\" ], \"message\": \"Invalid input: expected array, received string\" } ]\n"}},
	{name: "handled row a number", content: "{\"handled\":[7]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"expected\": \"string\", \"code\": \"invalid_type\", \"path\": [], \"message\": \"Invalid input: expected string, received number\" } ]\n"}},
	{name: "handled row without an attempt", content: "{\"handled\":[\"m2\"]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"origin\": \"string\", \"code\": \"invalid_format\", \"format\": \"regex\", \"pattern\": \"/^.+#[1-9][0-9]{0,14}$/\", \"path\": [], \"message\": \"Invalid string: must match pattern /^.+#[1-9][0-9]{0,14}$/\" } ]\n"}},
	{name: "command row short", content: "{\"commands\":[[\"m1#1\"]]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"code\": \"invalid_value\", \"values\": [ \"queued\", \"started\", \"answered\" ], \"path\": [ 1 ], \"message\": \"Invalid option: expected one of \\\"queued\\\"|\\\"started\\\"|\\\"answered\\\"\" } ]\n"}},
	{name: "command row long", content: "{\"commands\":[[\"m1#1\",\"queued\",\"x\"]]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"code\": \"too_big\", \"maximum\": 2, \"inclusive\": true, \"origin\": \"array\", \"path\": [], \"message\": \"Too big: expected array to have <=2 items\" } ]\n"}},
	{name: "command row long and wrong", content: "{\"commands\":[[\"m1\",\"lost\",\"x\"]]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"code\": \"too_big\", \"maximum\": 2, \"inclusive\": true, \"origin\": \"array\", \"path\": [], \"message\": \"Too big: expected array to have <=2 items\" } ]\n"}},
	{name: "command row empty", content: "{\"commands\":[[]]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"code\": \"too_small\", \"minimum\": 2, \"origin\": \"array\", \"path\": [], \"message\": \"Too small: expected array to have >2 items\" } ]\n"}},
	{name: "command row receipt unknown", content: "{\"commands\":[[\"m1#1\",\"lost\"]]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"code\": \"invalid_value\", \"values\": [ \"queued\", \"started\", \"answered\" ], \"path\": [ 1 ], \"message\": \"Invalid option: expected one of \\\"queued\\\"|\\\"started\\\"|\\\"answered\\\"\" } ]\n"}},
	{name: "command row both wrong", content: "{\"commands\":[[\"m1\",\"lost\"]]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"origin\": \"string\", \"code\": \"invalid_format\", \"format\": \"regex\", \"pattern\": \"/^.+#[1-9][0-9]{0,14}$/\", \"path\": [ 0 ], \"message\": \"Invalid string: must match pattern /^.+#[1-9][0-9]{0,14}$/\" }, { \"code\": \"invalid_value\", \"values\": [ \"queued\", \"started\", \"answered\" ], \"path\": [ 1 ], \"message\": \"Invalid option: expected one of \\\"queued\\\"|\\\"started\\\"|\\\"answered\\\"\" } ]\n"}},
	{name: "command row first a number", content: "{\"commands\":[[7]]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"expected\": \"string\", \"code\": \"invalid_type\", \"path\": [ 0 ], \"message\": \"Invalid input: expected string, received number\" }, { \"code\": \"invalid_value\", \"values\": [ \"queued\", \"started\", \"answered\" ], \"path\": [ 1 ], \"message\": \"Invalid option: expected one of \\\"queued\\\"|\\\"started\\\"|\\\"answered\\\"\" } ]\n"}},
	{name: "command row not a tuple", content: "{\"commands\":[\"m1#1\"]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"expected\": \"tuple\", \"code\": \"invalid_type\", \"path\": [], \"message\": \"Invalid input: expected tuple, received string\" } ]\n"}},
	{name: "command row null", content: "{\"commands\":[null]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"expected\": \"tuple\", \"code\": \"invalid_type\", \"path\": [], \"message\": \"Invalid input: expected tuple, received null\" } ]\n"}},
	{name: "command row object", content: "{\"commands\":[{\"0\":\"m1#1\",\"1\":\"queued\"}]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"expected\": \"tuple\", \"code\": \"invalid_type\", \"path\": [], \"message\": \"Invalid input: expected tuple, received object\" } ]\n"}},
	{name: "delivered row without message", content: "{\"rows\":[{\"row\":\"row-2\"}]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"expected\": \"string\", \"code\": \"invalid_type\", \"path\": [ \"message_id\" ], \"message\": \"Invalid input: expected string, received undefined\" } ]\n"}},
	{name: "delivered row empty", content: "{\"rows\":[{}]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"expected\": \"string\", \"code\": \"invalid_type\", \"path\": [ \"row\" ], \"message\": \"Invalid input: expected string, received undefined\" }, { \"expected\": \"string\", \"code\": \"invalid_type\", \"path\": [ \"message_id\" ], \"message\": \"Invalid input: expected string, received undefined\" } ]\n"}},
	{name: "delivered row of other types", content: "{\"rows\":[{\"row\":1,\"message_id\":true}]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"expected\": \"string\", \"code\": \"invalid_type\", \"path\": [ \"row\" ], \"message\": \"Invalid input: expected string, received number\" }, { \"expected\": \"string\", \"code\": \"invalid_type\", \"path\": [ \"message_id\" ], \"message\": \"Invalid input: expected string, received boolean\" } ]\n"}},
	{name: "delivered row a number", content: "{\"rows\":[5]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"expected\": \"object\", \"code\": \"invalid_type\", \"path\": [], \"message\": \"Invalid input: expected object, received number\" } ]\n"}},
	{name: "delivered row null", content: "{\"rows\":[null]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"expected\": \"object\", \"code\": \"invalid_type\", \"path\": [], \"message\": \"Invalid input: expected object, received null\" } ]\n"}},
	{name: "delivered row an array", content: "{\"rows\":[[\"a\"]]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"expected\": \"object\", \"code\": \"invalid_type\", \"path\": [], \"message\": \"Invalid input: expected object, received array\" } ]\n"}},
	{name: "waiting post wrong", content: "{\"waiting\":[{\"attempt\":\"m5\",\"message_id\":\"m5\",\"body\":\"b\",\"mode\":\"x\"}]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"origin\": \"string\", \"code\": \"invalid_format\", \"format\": \"regex\", \"pattern\": \"/^.+#[1-9][0-9]{0,14}$/\", \"path\": [ \"attempt\" ], \"message\": \"Invalid string: must match pattern /^.+#[1-9][0-9]{0,14}$/\" }, { \"code\": \"invalid_value\", \"values\": [ \"aside\", \"steer\" ], \"path\": [ \"mode\" ], \"message\": \"Invalid option: expected one of \\\"aside\\\"|\\\"steer\\\"\" } ]\n"}},
	{name: "waiting post empty", content: "{\"waiting\":[{}]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"expected\": \"string\", \"code\": \"invalid_type\", \"path\": [ \"attempt\" ], \"message\": \"Invalid input: expected string, received undefined\" }, { \"expected\": \"string\", \"code\": \"invalid_type\", \"path\": [ \"message_id\" ], \"message\": \"Invalid input: expected string, received undefined\" }, { \"expected\": \"string\", \"code\": \"invalid_type\", \"path\": [ \"body\" ], \"message\": \"Invalid input: expected string, received undefined\" }, { \"code\": \"invalid_value\", \"values\": [ \"aside\", \"steer\" ], \"path\": [ \"mode\" ], \"message\": \"Invalid option: expected one of \\\"aside\\\"|\\\"steer\\\"\" } ]\n"}},
	{name: "waiting post mode a number", content: "{\"waiting\":[{\"attempt\":\"a#1\",\"message_id\":\"m\",\"body\":\"b\",\"mode\":5}]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"code\": \"invalid_value\", \"values\": [ \"aside\", \"steer\" ], \"path\": [ \"mode\" ], \"message\": \"Invalid option: expected one of \\\"aside\\\"|\\\"steer\\\"\" } ]\n"}},
	{name: "host record row a number", content: "{\"host_records\":[3]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"expected\": \"string\", \"code\": \"invalid_type\", \"path\": [], \"message\": \"Invalid input: expected string, received number\" } ]\n"}},
	{name: "bad row then damaged list", content: "{\"rows\":[{\"row\":\"r\"}],\"waiting\":\"w\"}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"expected\": \"string\", \"code\": \"invalid_type\", \"path\": [ \"message_id\" ], \"message\": \"Invalid input: expected string, received undefined\" } ]\n"}},
	{name: "rows in schema order", content: "{\"waiting\":[{}],\"handled\":[7]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"expected\": \"string\", \"code\": \"invalid_type\", \"path\": [], \"message\": \"Invalid input: expected string, received number\" } ]\n"}},
	{name: "a row that cannot be read hides no other row of the record, and the log names the file once", content: "{\"handled\":[\"m1#1\",\"m2\",7],\"commands\":[[\"m3#1\",\"answered\"],[\"m4\",\"queued\"],[\"m4#1\",\"lost\"]],\"rows\":[{\"row\":\"row-1\",\"message_id\":\"m1\"},{\"row\":\"row-2\"}],\"host_records\":[\"m3#1\",\"m6\"],\"waiting\":[{\"attempt\":\"m5#1\",\"message_id\":\"m5\",\"body\":\"ship it\",\"mode\":\"steer\"},{\"attempt\":\"m5\",\"message_id\":\"m5\",\"body\":\"ship it\",\"mode\":\"steer\"}]}", ids: []string{"m1"}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"origin\": \"string\", \"code\": \"invalid_format\", \"format\": \"regex\", \"pattern\": \"/^.+#[1-9][0-9]{0,14}$/\", \"path\": [], \"message\": \"Invalid string: must match pattern /^.+#[1-9][0-9]{0,14}$/\" } ]\n"}},
	{name: "good rows", content: "{\"rows\":[{\"row\":\"r\",\"message_id\":\"t1\"},{\"row\":\"q\",\"message_id\":\"t2\",\"x\":1}],\"handled\":[\"a#1\"],\"commands\":[[\"a#1\",\"answered\"]]}", ids: []string{"t1", "t2"}, stderr: []string{}},
	{name: "handled and commands are never takes", content: "{\"handled\":[\"t1#1\"],\"commands\":[[\"t2#1\",\"answered\"]],\"host_records\":[\"t3#1\"],\"waiting\":[{\"attempt\":\"t4#1\",\"message_id\":\"t4\",\"body\":\"b\",\"mode\":\"aside\"}]}", ids: []string{}, stderr: []string{}},
	{name: "trailing text", content: "{\"rows\":[]} x", ids: []string{}, stderr: []string{"envoy: <F> is damaged, so it counts as missing — JSON Parse error: Unable to parse JSON string\n"}},
	{name: "byte order mark", content: "\ufeff{}", ids: []string{}, stderr: []string{"envoy: <F> is damaged, so it counts as missing — JSON Parse error: Unrecognized token ' '\n"}},
	{name: "form feed", content: "\x0c{}", ids: []string{}, stderr: []string{"envoy: <F> is damaged, so it counts as missing — JSON Parse error: Unrecognized token ' '\n"}},
	{name: "no-break space", content: "\u00a0{}", ids: []string{}, stderr: []string{"envoy: <F> is damaged, so it counts as missing — JSON Parse error: Unrecognized token ' '\n"}},
	{name: "number past float64", content: "{\"rows\":[{\"row\":\"r\",\"message_id\":1e400}]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"expected\": \"string\", \"code\": \"invalid_type\", \"path\": [ \"message_id\" ], \"message\": \"Invalid input: expected string, received number\" } ]\n"}},
	{name: "white space in a row", content: "{\"rows\":[{\"row\":\"r\",\"message_id\":\"a\\n  b\"}],\"handled\":[\" \\t\"]}", ids: []string{"a\n  b"}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"origin\": \"string\", \"code\": \"invalid_format\", \"format\": \"regex\", \"pattern\": \"/^.+#[1-9][0-9]{0,14}$/\", \"path\": [], \"message\": \"Invalid string: must match pattern /^.+#[1-9][0-9]{0,14}$/\" } ]\n"}},
	{name: "invalid UTF-8 in a key", content: "{\"\xe2\x82\":1}", ids: []string{}, stderr: []string{}},
	{name: "invalid UTF-8 token", content: "\xe2\x82A", ids: []string{}, stderr: []string{"envoy: <F> is damaged, so it counts as missing — JSON Parse error: Unrecognized token '\ufffd'\n"}},
	{name: "attempt with a new line", content: "{\"handled\":[\"a#1\\n\"]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"origin\": \"string\", \"code\": \"invalid_format\", \"format\": \"regex\", \"pattern\": \"/^.+#[1-9][0-9]{0,14}$/\", \"path\": [], \"message\": \"Invalid string: must match pattern /^.+#[1-9][0-9]{0,14}$/\" } ]\n"}},
	{name: "attempt with a carriage return", content: "{\"handled\":[\"a\\r#1\"]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"origin\": \"string\", \"code\": \"invalid_format\", \"format\": \"regex\", \"pattern\": \"/^.+#[1-9][0-9]{0,14}$/\", \"path\": [], \"message\": \"Invalid string: must match pattern /^.+#[1-9][0-9]{0,14}$/\" } ]\n"}},
	{name: "attempt of 16 digits", content: "{\"handled\":[\"a#1234567890123456\"]}", ids: []string{}, stderr: []string{"envoy: a row of <F> cannot be read, so it counts as missing — [ { \"origin\": \"string\", \"code\": \"invalid_format\", \"format\": \"regex\", \"pattern\": \"/^.+#[1-9][0-9]{0,14}$/\", \"path\": [], \"message\": \"Invalid string: must match pattern /^.+#[1-9][0-9]{0,14}$/\" } ]\n"}},
	{name: "attempt of 15 digits", content: "{\"handled\":[\"a#123456789012345\"],\"rows\":[{\"row\":\"r\",\"message_id\":\"ok\"}]}", ids: []string{"ok"}, stderr: []string{}},
	{name: "repeated key", content: "{\"rows\":[{\"row\":\"r\",\"message_id\":\"first\"}],\"rows\":[{\"row\":\"r\",\"message_id\":\"last\"}]}", ids: []string{"last"}, stderr: []string{}},
}

func takesTestRun(t *testing.T, host Host, env map[string]string) (*Invocation, *bytes.Buffer) {
	t.Helper()
	var stderr bytes.Buffer
	cwd := t.TempDir()
	return &Invocation{Host: host, Process: &Process{
		Stderr: &stderr,
		Lookup: func(name string) (string, bool) {
			value, ok := env[name]
			return value, ok
		},
		Getwd: func() (string, error) { return cwd, nil },
	}}, &stderr
}

func takesTestWrite(t *testing.T, file, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, mode); err != nil {
		t.Fatal(err)
	}
}

func takesTestSet(ids []string) string {
	sorted := append([]string{}, ids...)
	sort.Strings(sorted)
	return fmt.Sprintf("%q", sorted)
}

func takesTestKeys(taken map[string]bool) string {
	var ids []string
	for id := range taken {
		ids = append(ids, id)
	}
	return takesTestSet(ids)
}

func takesTestFailure(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("got no error, want %q", want)
	}
	if got := kit.MessageFor(err); got != want {
		t.Fatalf("error\n got %q\nwant %q", got, want)
	}
}

func takesTestCandidates(ids []string) []any {
	candidates := make([]any, len(ids))
	for i, id := range ids {
		candidates[i] = id
	}
	return candidates
}

func takesTestMarked(run *Invocation, directory, session string, ids []string) ([]string, error) {
	marked, _, err := takesMarked(&takesLog{run: run}, directory, session, takesTestCandidates(ids))
	var taken []string
	for _, index := range marked {
		taken = append(taken, ids[index])
	}
	return taken, err
}

func takesTestTaken(run *Invocation, session string, ids []string) (map[string]bool, error) {
	takes := takenMessages(run, session, takesTestCandidates(ids))
	takes.print(run, func(at takesStep) bool { return takes.err == nil || at.before(takes.failed) })
	return takes.ids, takes.err
}

func TestTurnFileRowsAndDamageAsUserTurnStateReadsThem(t *testing.T) {
	for _, c := range takesTurnCases {
		t.Run(c.name, func(t *testing.T) {
			run, stderr := takesTestRun(t, Claude, nil)
			file := takesTurnsFile(t.TempDir(), "S")
			takesTestWrite(t, file, c.content, 0o600)
			ids, err := takesLegacyRows(&takesLog{run: run}, file)
			if err != nil {
				t.Fatal(err)
			}
			if fmt.Sprintf("%q", ids) != fmt.Sprintf("%q", c.ids) {
				t.Errorf("ids %q, want %q", ids, c.ids)
			}
			want := strings.ReplaceAll(strings.Join(c.stderr, ""), "<F>", file)
			if stderr.String() != want {
				t.Errorf("stderr\n got %q\nwant %q", stderr.String(), want)
			}
			stderr.Reset()
			if _, err := takesLegacyRows(&takesLog{run: run}, file); err != nil || stderr.Len() != 0 {
				t.Errorf("a second read wrote %q (error %v); the log names a file once", stderr.String(), err)
			}
		})
	}
}

func TestTurnFileMissingReadsAsNoRows(t *testing.T) {
	run, stderr := takesTestRun(t, Claude, nil)
	ids, err := takesLegacyRows(&takesLog{run: run}, takesTurnsFile(t.TempDir(), "S"))
	if err != nil || len(ids) != 0 || stderr.Len() != 0 {
		t.Fatalf("ids %q, error %v, stderr %q", ids, err, stderr.String())
	}
}

func TestTurnFileNamesAnEncodedSession(t *testing.T) {
	for session, want := range map[string]string{"ses_a": "/data/turns/ses_a.json", "..": "/data/turns/...json", "a/b c": "/data/turns/a%2Fb%20c.json"} {
		if got := takesTurnsFile("/data", session); got != want {
			t.Errorf("the record is kept per session id, and a session id that is not a path segment is encoded: %q gives %q, want %q", session, got, want)
		}
	}
}

func TestTurnFileThatCannotBeReadIsAFailure(t *testing.T) {
	run, _ := takesTestRun(t, Claude, nil)
	root := t.TempDir()
	directory := filepath.Join(root, "dir", "S.json")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := takesLegacyRows(&takesLog{run: run}, directory)
	takesTestFailure(t, err, directory+" cannot be read: EISDIR: illegal operation on a directory, read")

	if os.Geteuid() != 0 {
		locked := filepath.Join(root, "locked", "S.json")
		takesTestWrite(t, locked, "{}", 0)
		_, err = takesLegacyRows(&takesLog{run: run}, locked)
		takesTestFailure(t, err, locked+" cannot be read: EACCES: permission denied, open '"+locked+"'")
	}

	blocker := filepath.Join(root, "blocker")
	takesTestWrite(t, blocker, "", 0o600)
	under := filepath.Join(blocker, "S.json")
	_, err = takesLegacyRows(&takesLog{run: run}, under)
	takesTestFailure(t, err, under+" cannot be read: ENOTDIR: not a directory, open '"+under+"'")
}

func TestTakeMarkersReadEncodedIdsWithoutPathTraversal(t *testing.T) {
	run, stderr := takesTestRun(t, Claude, nil)
	directory := t.TempDir()
	taken, err := takesTestMarked(run, directory, "missing", []string{"absent"})
	if err != nil || len(taken) != 0 {
		t.Fatalf("taken %q, error %v", taken, err)
	}
	markers := takesMarkersDirectory(directory, "../a")
	if markers != filepath.Join(directory, "turns", "..%2Fa.taken") {
		t.Fatalf("markers directory %q", markers)
	}
	takesTestWrite(t, filepath.Join(markers, "..%2Fm.taken"), "", 0o600)
	takesTestWrite(t, filepath.Join(markers, "broken.taken"), "not an empty marker", 0o600)
	taken, err = takesTestMarked(run, directory, "../a", []string{"../m", "broken", "absent"})
	if err != nil || takesTestSet(taken) != takesTestSet([]string{"../m"}) {
		t.Fatalf("taken %q, error %v", taken, err)
	}
	broken := filepath.Join(markers, "broken.taken")
	if want := "envoy: " + broken + " is damaged, so it counts as missing — a take marker is an empty file\n"; stderr.String() != want {
		t.Fatalf("stderr %q, want %q", stderr.String(), want)
	}
	unread := filepath.Join(markers, "unread.taken")
	if err := os.Mkdir(unread, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = takesTestMarked(run, directory, "../a", []string{"../m", "unread"})
	takesTestFailure(t, err, "the take marker "+unread+" cannot be read")
}

func TestTakeMarkerFiles(t *testing.T) {
	type marker struct {
		name    string
		content string
		mode    os.FileMode
		link    bool
	}
	for _, c := range []struct {
		name    string
		session string
		markers []marker
		ids     []string
		taken   []string
		stderr  []string
		failure string
	}{
		{name: "an empty file that only its owner reads", session: "S", markers: []marker{{name: "t1", mode: 0o400}}, ids: []string{"t1"}, taken: []string{"t1"}},
		{name: "a file its owner cannot read", session: "S", markers: []marker{{name: "t1", mode: 0o200}}, ids: []string{"t1"}, failure: "the take marker <M>/t1.taken cannot be read"},
		{name: "a link to an empty file", session: "S", markers: []marker{{name: "t1", mode: 0o600, link: true}}, ids: []string{"t1"}, failure: "the take marker <M>/t1.taken cannot be read"},
		{name: "a byte order mark alone", session: "S", markers: []marker{{name: "t1", content: "\ufeff", mode: 0o600}, {name: "t2", mode: 0o600}, {name: "t3", content: "x", mode: 0o600}}, ids: []string{"t1", "t2", "t3"}, taken: []string{"t2"}, stderr: []string{
			"envoy: <M>/t1.taken is damaged, so it counts as missing — a take marker is an empty file\n",
			"envoy: <M>/t3.taken is damaged, so it counts as missing — a take marker is an empty file\n",
		}},
		{name: "ids that encodeURIComponent escapes", session: "a/b c", markers: []marker{{name: "x%2Fy!'()*~", mode: 0o600}}, ids: []string{"x/y!'()*~", ""}, taken: []string{"x/y!'()*~"}},
		{name: "a failure stops the later markers", session: "S", markers: []marker{{name: "t1", mode: 0o200}, {name: "t2", content: "x", mode: 0o600}}, ids: []string{"t1", "t2"}, failure: "the take marker <M>/t1.taken cannot be read"},
	} {
		t.Run(c.name, func(t *testing.T) {
			run, stderr := takesTestRun(t, Claude, nil)
			directory := t.TempDir()
			markers := takesMarkersDirectory(directory, c.session)
			for _, m := range c.markers {
				file := filepath.Join(markers, m.name+".taken")
				if m.link {
					target := filepath.Join(directory, "target")
					takesTestWrite(t, target, m.content, m.mode)
					if err := os.MkdirAll(markers, 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(target, file); err != nil {
						t.Fatal(err)
					}
					continue
				}
				takesTestWrite(t, file, m.content, m.mode)
			}
			taken, err := takesTestMarked(run, directory, c.session, c.ids)
			if c.failure != "" {
				takesTestFailure(t, err, strings.ReplaceAll(c.failure, "<M>", markers))
			} else if err != nil || takesTestSet(taken) != takesTestSet(c.taken) {
				t.Fatalf("taken %q, error %v, want %q", taken, err, c.taken)
			}
			if want := strings.ReplaceAll(strings.Join(c.stderr, ""), "<M>", markers); stderr.String() != want {
				t.Fatalf("stderr\n got %q\nwant %q", stderr.String(), want)
			}
		})
	}
}

func TestTakeMarkersUnderAFileAreAFailure(t *testing.T) {
	run, _ := takesTestRun(t, Claude, nil)
	directory := t.TempDir()
	markers := takesMarkersDirectory(directory, "S")
	takesTestWrite(t, markers, "", 0o600)
	_, err := takesTestMarked(run, directory, "S", []string{"t1"})
	takesTestFailure(t, err, "ENOTDIR: not a directory, lstat '"+filepath.Join(markers, "t1.taken")+"'")
}

func TestTakenMessagesUnionOfMarkersLegacyRowsAndHostRecords(t *testing.T) {
	data, config := t.TempDir(), t.TempDir()
	run, stderr := takesTestRun(t, Claude, map[string]string{"CLAUDE_PLUGIN_DATA": data, "CLAUDE_CONFIG_DIR": config})
	takesTestWrite(t, filepath.Join(takesMarkersDirectory(data, "S"), "t1.taken"), "", 0o600)
	takesTestWrite(t, takesTurnsFile(data, "S"), `{"handled":["t4#1"],"commands":[["t4#1","answered"]],"rows":[{"row":"r","message_id":"t2"}]}`, 0o600)
	takesTestWrite(t, filepath.Join(config, "envoy-host-records-S.ndjson"), recordsTestCompletion("S", "c1", "p3", recordsTestAnswered), 0o600)
	taken, err := takesTestTaken(run, "S", []string{"t1", "t2", "p3", "t4", "t5"})
	if err != nil || takesTestKeys(taken) != takesTestSet([]string{"t1", "t2", "p3"}) || stderr.Len() != 0 {
		t.Fatalf("taken %s, error %v, stderr %q", takesTestKeys(taken), err, stderr.String())
	}
}

func TestTakenMessagesFailures(t *testing.T) {
	for _, c := range []struct {
		name    string
		host    Host
		session string
		env     func(data, config, home string) map[string]string
		files   func(t *testing.T, data, config, home string)
		ids     []string
		taken   []string
		stderr  string
		failure string
	}{
		{
			name: "takes-unset-plugin-data: no plugin state directory", host: Claude, session: "S",
			env:     func(_, config, _ string) map[string]string { return map[string]string{"CLAUDE_CONFIG_DIR": config} },
			ids:     []string{"t1"},
			failure: "the plugin's state directory is unset",
		},
		{
			name: "a blank plugin state directory is unset", host: Codex, session: "S",
			env: func(_, _, _ string) map[string]string {
				return map[string]string{"PLUGIN_DATA": " ", "CLAUDE_PLUGIN_DATA": "\t"}
			},
			ids:     []string{"t1"},
			failure: "the plugin's state directory is unset",
		},
		{
			name: "takes-codex-records-lock-only: the host records are missing", host: Codex, session: "S",
			env: func(data, _, _ string) map[string]string { return map[string]string{"PLUGIN_DATA": data} },
			files: func(t *testing.T, data, _, _ string) {
				takesTestWrite(t, filepath.Join(data, "codex-host-records", "S.jsonl"), "", 0o600)
				takesTestWrite(t, filepath.Join(data, "codex-host-records", "S.jsonl.lock"), "4242", 0o600)
			},
			ids:     []string{"t1"},
			failure: "the host records are missing",
		},
		{
			name: "codex reads CLAUDE_PLUGIN_DATA when PLUGIN_DATA is unset", host: Codex, session: "S",
			env: func(data, _, _ string) map[string]string { return map[string]string{"CLAUDE_PLUGIN_DATA": data} },
			files: func(t *testing.T, data, _, _ string) {
				takesTestWrite(t, filepath.Join(data, "codex-host-records", "S.jsonl"), recordsTestCompletion("S", "c1", "t1", recordsTestAnswered), 0o600)
			},
			ids:   []string{"t1", "t2"},
			taken: []string{"t1"},
		},
		{
			name: "a Codex session that is no path segment", host: Codex, session: "a/b",
			env:     func(data, _, _ string) map[string]string { return map[string]string{"PLUGIN_DATA": data} },
			ids:     []string{"t1"},
			failure: "Codex host records require a valid session id",
		},
		{
			name: "takes-order-marker-fail: the markers' failure comes first, and the damaged turns file read after it does not tell", host: Claude, session: "S",
			env: func(data, config, _ string) map[string]string {
				return map[string]string{"CLAUDE_PLUGIN_DATA": data, "CLAUDE_CONFIG_DIR": config}
			},
			files: func(t *testing.T, data, config, _ string) {
				if err := os.MkdirAll(filepath.Join(takesMarkersDirectory(data, "S"), "t1.taken"), 0o700); err != nil {
					t.Fatal(err)
				}
				takesTestWrite(t, takesTurnsFile(data, "S"), "not JSON", 0o600)
				takesTestWrite(t, filepath.Join(config, "envoy-host-records-S.ndjson"), "{bad}\n", 0o600)
			},
			ids:     []string{"t1"},
			failure: "the take marker <D>/turns/S.taken/t1.taken cannot be read",
		},
		{
			name: "the damaged turns file tells before the host records' failure", host: Claude, session: "S",
			env: func(data, config, _ string) map[string]string {
				return map[string]string{"CLAUDE_PLUGIN_DATA": data, "CLAUDE_CONFIG_DIR": config}
			},
			files: func(t *testing.T, data, config, _ string) {
				takesTestWrite(t, takesTurnsFile(data, "S"), "not JSON", 0o600)
				takesTestWrite(t, filepath.Join(config, "envoy-host-records-S.ndjson"), "{bad}\n", 0o600)
			},
			ids:     []string{"t1"},
			stderr:  "envoy: <D>/turns/S.json is damaged, so it counts as missing — JSON Parse error: Unexpected identifier \"not\"\n",
			failure: "Invalid complete host record JSON",
		},
		{
			name: "takes-order-no-failure: the turns file reads before a marker's contents", host: Claude, session: "S",
			env: func(data, config, _ string) map[string]string {
				return map[string]string{"CLAUDE_PLUGIN_DATA": data, "CLAUDE_CONFIG_DIR": config}
			},
			files: func(t *testing.T, data, _, _ string) {
				takesTestWrite(t, filepath.Join(takesMarkersDirectory(data, "S"), "t1.taken"), "x", 0o600)
				takesTestWrite(t, takesTurnsFile(data, "S"), "not JSON", 0o600)
			},
			ids: []string{"t1"},
			stderr: "envoy: <D>/turns/S.json is damaged, so it counts as missing — JSON Parse error: Unexpected identifier \"not\"\n" +
				"envoy: <D>/turns/S.taken/t1.taken is damaged, so it counts as missing — a take marker is an empty file\n",
		},
		{
			name: "the host records' failure when the rest read", host: Claude, session: "S",
			env: func(data, config, _ string) map[string]string {
				return map[string]string{"CLAUDE_PLUGIN_DATA": data, "CLAUDE_CONFIG_DIR": config}
			},
			files: func(t *testing.T, data, config, _ string) {
				takesTestWrite(t, filepath.Join(config, "envoy-host-records-S.ndjson"), "{bad}\n", 0o600)
			},
			ids:     []string{"t1"},
			failure: "Invalid complete host record JSON",
		},
		{
			name: "a Claude session that is not native reads no host records", host: Claude, session: "a.b",
			env: func(data, config, _ string) map[string]string {
				return map[string]string{"CLAUDE_PLUGIN_DATA": data, "CLAUDE_CONFIG_DIR": config}
			},
			files: func(t *testing.T, _, config, _ string) {
				takesTestWrite(t, filepath.Join(config, "envoy-host-records-a.b.ndjson"), "{bad}\n", 0o600)
			},
			ids: []string{"t1"},
		},
		{
			name: "Claude reads $HOME/.claude when CLAUDE_CONFIG_DIR is blank", host: Claude, session: "S",
			env: func(data, _, home string) map[string]string {
				return map[string]string{"CLAUDE_PLUGIN_DATA": data, "CLAUDE_CONFIG_DIR": "  ", "HOME": home}
			},
			files: func(t *testing.T, _, _, home string) {
				takesTestWrite(t, filepath.Join(home, ".claude", "envoy-host-records-S.ndjson"), recordsTestCompletion("S", "c1", "t1", recordsTestShown), 0o600)
			},
			ids:   []string{"t1"},
			taken: []string{"t1"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			data, config, home := t.TempDir(), t.TempDir(), t.TempDir()
			run, stderr := takesTestRun(t, c.host, c.env(data, config, home))
			if c.files != nil {
				c.files(t, data, config, home)
			}
			taken, err := takesTestTaken(run, c.session, c.ids)
			if c.failure != "" {
				takesTestFailure(t, err, strings.ReplaceAll(c.failure, "<D>", data))
			} else if err != nil || takesTestKeys(taken) != takesTestSet(c.taken) {
				t.Fatalf("taken %s, error %v, want %q", takesTestKeys(taken), err, c.taken)
			}
			if want := strings.ReplaceAll(c.stderr, "<D>", data); stderr.String() != want {
				t.Fatalf("stderr\n got %q\nwant %q", stderr.String(), want)
			}
		})
	}
}

func TestTakeDamageLineWithholdsHeldSecrets(t *testing.T) {
	run, stderr := takesTestRun(t, Claude, nil)
	secret := "dsp_secret_token_0123456789"
	run.Held.Hold(secret)
	file := takesTurnsFile(filepath.Join(t.TempDir(), secret), "S")
	takesTestWrite(t, file, "[]", 0o600)
	if _, err := takesLegacyRows(&takesLog{run: run}, file); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stderr.String(), secret) || !strings.Contains(stderr.String(), kit.Withheld) {
		t.Fatalf("stderr %q shows the held secret", stderr.String())
	}
}
