package onepassword

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/testexec"
)

// opVault is the vault id the op client's tests name, as testdata/op's outputs do: no real
// vault's.
const opVault = "vault0000000000000000000aa"

// withoutBase is item with no client record, so two Items compare by what they say.
func withoutBase(item Item) Item {
	item.base = nil
	return item
}

// fakeOp is the op the process tests put first on PATH: it writes its arguments, one a line, and
// its standard input under OP_FAKE_RECORD, then fails as op 2.41.1 failed on the test vault for an
// id the vault does not hold when OP_FAKE_MISSING names one (opMissingItem), fails writing
// OP_FAKE_STDERR on its standard error when that is set, and otherwise prints the file
// OP_FAKE_ANSWER names.
const fakeOp = `#!/bin/sh
printf '%s\n' "$@" > "$OP_FAKE_RECORD/args"
cat > "$OP_FAKE_RECORD/stdin"
if [ -n "$OP_FAKE_MISSING" ]; then
  echo "[ERROR] 2026/11/23 09:30:00 unable to process element 1: \"$OP_FAKE_MISSING\" isn't an item in the \"cipher-example\" vault (including Archived items). Specify the item with its UUID, name, or domain." >&2
  exit 1
fi
if [ -n "$OP_FAKE_STDERR" ]; then
  printf '%s\n' "$OP_FAKE_STDERR" >&2
  exit 1
fi
cat "$OP_FAKE_ANSWER"
`

// putFakeOpOnPath writes fakeOp as op into a directory of the test's own, under the fork lock
// (testexec.WriteFile), puts that directory first on PATH, and answers the directory its records
// are written to. The fake prints the answers one after the other: op prints several items as one
// JSON object after another, not as one JSON document, so a recorded output of two items is two
// files under testdata/op, each a valid JSON object.
func putFakeOpOnPath(t *testing.T, answers ...string) string {
	t.Helper()
	bin, record, answered := t.TempDir(), t.TempDir(), t.TempDir()
	if err := testexec.WriteFile(filepath.Join(bin, "op"), []byte(fakeOp), 0o755); err != nil {
		t.Fatal(err)
	}
	var printed []byte
	for _, answer := range answers {
		raw, err := os.ReadFile(answer)
		if err != nil {
			t.Fatal(err)
		}
		printed = append(printed, raw...)
	}
	answer := filepath.Join(answered, "answer")
	if err := os.WriteFile(answer, printed, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("OP_FAKE_RECORD", record)
	t.Setenv("OP_FAKE_ANSWER", answer)
	t.Setenv("OP_FAKE_MISSING", "")
	t.Setenv("OP_FAKE_STDERR", "")
	return record
}

// recorded reads the arguments and standard input the fake op wrote under record.
func recorded(t *testing.T, record string) (args []string, stdin string) {
	t.Helper()
	a, err := os.ReadFile(filepath.Join(record, "args"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := os.ReadFile(filepath.Join(record, "stdin"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(a), "\n"), "\n"), string(s)
}

// runProcess is a RunChild that runs the command, as the CLI's tracker does less its process
// group.
func runProcess(cmd *exec.Cmd) error { return cmd.Run() }

// TestOpParsesItsJSON: the outputs of op 2.41.1 under testdata/op - `op item list` and `op item
// get` of two items, one archived and one whose cipher section the 1Password app made with an id
// of its own - parse to the Overviews and Items they hold, through op run as a process with the
// commands and standard input the client gives it.
func TestOpParsesItsJSON(t *testing.T) {
	client := NewOpClient(opVault, runProcess)
	ctx := context.Background()

	record := putFakeOpOnPath(t, filepath.Join("testdata", "op", "item-list.json"))
	overviews, err := client.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	wantOverviews := []Overview{
		{ID: "item000000000000000000000a", Title: "cipher-deel-api-key", State: StateActive, UpdatedAt: time.Date(2026, 11, 21, 9, 30, 0, 250_000_000, time.UTC)},
		{ID: "item000000000000000000000b", Title: "cipher-gone-key", State: StateArchived, UpdatedAt: time.Date(2026, 11, 22, 17, 45, 10, 0, time.UTC)},
	}
	if !reflect.DeepEqual(overviews, wantOverviews) {
		t.Errorf("List:\n got %+v\nwant %+v", overviews, wantOverviews)
	}
	if args, stdin := recorded(t, record); !slices.Equal(args, []string{"item", "list", "--vault", opVault, "--include-archive", "--format", "json"}) || stdin != "" {
		t.Errorf("List ran op %q with standard input %q", args, stdin)
	}

	record = putFakeOpOnPath(t, filepath.Join("testdata", "op", "item-get-a.json"), filepath.Join("testdata", "op", "item-get-b.json"))
	items, err := client.Get(ctx, "item000000000000000000000a", "item000000000000000000000b")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	wantItems := []Item{
		{
			ID: "item000000000000000000000a", Title: "cipher-deel-api-key", State: StateActive, Version: 3,
			CreatedAt: time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC), UpdatedAt: time.Date(2026, 11, 21, 9, 30, 0, 250_000_000, time.UTC),
			Credential: "deel-value", Cipher: map[string]string{"owner": "ada@example.com", "tier": "agent", "type": "github-app"},
		},
		{
			ID: "item000000000000000000000b", Title: "cipher-gone-key", State: StateArchived, Version: 2,
			CreatedAt: time.Date(2026, 11, 19, 8, 0, 0, 0, time.UTC), UpdatedAt: time.Date(2026, 11, 22, 17, 45, 10, 0, time.UTC),
			Cipher: map[string]string{"owner": "grace@example.com"},
		},
	}
	for i := range items {
		items[i] = withoutBase(items[i])
	}
	if !reflect.DeepEqual(items, wantItems) {
		t.Errorf("Get:\n got %+v\nwant %+v", items, wantItems)
	}
	args, stdin := recorded(t, record)
	if !slices.Equal(args, []string{"item", "get", "-", "--vault", opVault, "--reveal", "--include-archive", "--format", "json"}) {
		t.Errorf("Get ran op %q", args)
	}
	var asked []map[string]string
	if err := json.Unmarshal([]byte(stdin), &asked); err != nil || !reflect.DeepEqual(asked, []map[string]string{{"id": "item000000000000000000000a"}, {"id": "item000000000000000000000b"}}) {
		t.Errorf("Get gave op standard input %q (%v), want the two ids as a JSON list", stdin, err)
	}
}

// TestOpGetOfAMissingItemIsNotFound: op's refusal of an id the vault does not hold is
// secretstore.ErrNotFound.
func TestOpGetOfAMissingItemIsNotFound(t *testing.T) {
	putFakeOpOnPath(t, filepath.Join("testdata", "op", "item-get-a.json"))
	missing := "item000000000000000000000z"
	t.Setenv("OP_FAKE_MISSING", missing)
	_, err := NewOpClient(opVault, runProcess).Get(context.Background(), missing)
	if !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatalf("Get(%s) = %v, want ErrNotFound", missing, err)
	}
}

// TestOpReadsItsRefusalsByWhatOpWrites: op's standard error is the only place its refusals say
// which they are, so the client is held to op's own words. The denial is what op 2.41.1 wrote
// on the test vault for the read-only token's create; the two at the request limit are 1Password's
// documented texts for the hourly and the daily limit (https://www.1password.dev/service-accounts/
// rate-limits), which no run spends the account's shared requests to provoke.
func TestOpReadsItsRefusalsByWhatOpWrites(t *testing.T) {
	for _, row := range []struct {
		name, stderr string
		want         error
	}{
		{"the read-only token's create", "[ERROR] 2026/12/06 07:55:17 unable to process line 1: Permission: (101) You do not have permission to perform this action", ErrDenied},
		{"the hourly limit", "Error: [ERROR] (429) Too Many Requests: You've reached the maximum number of this type of requests this service account is allowed to make. Please retry in 59 minutes or try other requests.", ErrRateLimited},
		{"the daily limit", "Error: [ERROR] (429) Too Many Requests: You've reached the maximum number of this type of requests this 1Password account is allowed to make. Please retry in 23 hours and 59 minutes or try other requests.", ErrRateLimited},
	} {
		t.Run(row.name, func(t *testing.T) {
			putFakeOpOnPath(t, os.DevNull)
			t.Setenv("OP_FAKE_STDERR", row.stderr)
			_, err := NewOpClient(opVault, runProcess).Create(context.Background(), Item{Title: "cipher-deel-api-key", Credential: "v"})
			if !errors.Is(err, row.want) {
				t.Fatalf("a create op refused with %q = %v; want %v", row.stderr, err, row.want)
			}
			if strings.Contains(err.Error(), "You") {
				t.Errorf("the error %q quotes op's text, which can quote what a write sent", err)
			}
		})
	}
}

// slowOp is an op that never answers within a test's deadline. It execs sleep, so the one process
// holding the pipes is the one the context kills: a sh that left a child behind would hold the
// call until that child ended.
const slowOp = `#!/bin/sh
exec sleep 5
`

// TestAnOpThatOutlivesItsDeadlineTellsThePersonTheTimeItHad: a call whose context ran out is told
// to the person as the time it had, not as the signal that killed op. exec.Cmd.Wait answers the
// kill as an *exec.ExitError ("signal: killed"), with no context error of its own, so a client
// that answered Wait's error alone would leave failureWords with no deadline to name.
// If this test fails because it is brittle, delete it.
func TestAnOpThatOutlivesItsDeadlineTellsThePersonTheTimeItHad(t *testing.T) {
	bin := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(bin, "op"), []byte(slowOp), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	const deadline = secretstore.CallDeadline(300 * time.Millisecond)
	ctx, cancel := deadline.Bound(context.Background())
	defer cancel()
	_, err := runOp(ctx, runProcess, nil, "item", "list", "--vault", opVault)
	if err == nil {
		t.Fatal("an op that never answers returned no error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the error of an op that outlived its deadline is %v; want it to carry context.DeadlineExceeded, which failureWords reads", err)
	}
	words := failureWithin("read cipher-deel-api-key from 1Password vault "+opVault, err, deadline).Error()
	if !strings.Contains(words, "1Password did not answer within "+deadline.String()) {
		t.Errorf("the person reads %q; want it to say 1Password did not answer within %s", words, deadline)
	}
	if strings.Contains(words, "signal: killed") {
		t.Errorf("the person reads %q, which names the signal that killed op rather than the time the call had", words)
	}
}

// opCall is one command a recording RunChild was handed: its arguments after op's path, and what
// it read on its standard input.
type opCall struct {
	args  []string
	stdin string
}

// recordingRun is a RunChild that runs nothing: it records each command and prints answer on its
// standard output.
func recordingRun(calls *[]opCall, answer []byte) func(*exec.Cmd) error {
	return func(cmd *exec.Cmd) error {
		var stdin []byte
		if cmd.Stdin != nil {
			var err error
			if stdin, err = io.ReadAll(cmd.Stdin); err != nil {
				return err
			}
		}
		*calls = append(*calls, opCall{args: cmd.Args[1:], stdin: string(stdin)})
		_, err := cmd.Stdout.Write(answer)
		return err
	}
}

// firstOpItem is testdata/op/item-get-a.json, the first item of op's output, as op prints it.
func firstOpItem(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "op", "item-get-a.json"))
	if err != nil {
		t.Fatal(err)
	}
	return bytes.TrimSpace(raw)
}

// TestOpCommandsCarryNoValue: the op client's create and put give op the credential and every
// cipher field on its standard input, as an item template, and none of them among its
// arguments, which other processes of the machine can read; and each command is the one the
// client documents.
// If this test fails because it is brittle, delete it.
func TestOpCommandsCarryNoValue(t *testing.T) {
	putFakeOpOnPath(t, os.DevNull)
	var calls []opCall
	client := NewOpClient(opVault, recordingRun(&calls, firstOpItem(t)))
	ctx := context.Background()
	item := Item{
		ID: "item000000000000000000000a", Title: "cipher-deel-api-key", Version: 3, Credential: "s3cret-credential-value",
		Cipher: map[string]string{"owner": "ada@example.com", "tier": "agent", "requesters": "grace@example.com", CreateField: "0123456789abcdef0123456789abcdef"},
	}
	made, err := client.Create(ctx, item)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	made.Credential, made.Cipher = item.Credential, item.Cipher
	if _, err := client.Put(ctx, made); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := client.Archive(ctx, item.ID); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	want := [][]string{
		{"item", "create", "--vault", opVault, "--format", "json", "-"},
		{"item", "edit", item.ID, "--vault", opVault, "--format", "json"},
		{"item", "delete", item.ID, "--vault", opVault, "--archive"},
	}
	if len(calls) != len(want) {
		t.Fatalf("op ran %d times, want %d: %+v", len(calls), len(want), calls)
	}
	values := []string{item.Credential}
	for _, v := range item.Cipher {
		values = append(values, v)
	}
	for i, call := range calls {
		if !slices.Equal(call.args, want[i]) {
			t.Errorf("command %d is op %q, want op %q", i, call.args, want[i])
		}
		for _, arg := range call.args {
			for _, v := range values {
				if strings.Contains(arg, v) {
					t.Errorf("op %q carries the value %q among its arguments", call.args, v)
				}
			}
		}
		if i == 2 {
			continue
		}
		for _, v := range values {
			if !strings.Contains(call.stdin, v) {
				t.Errorf("op %q read no %q on its standard input: %s", call.args, v, call.stdin)
			}
		}
	}
}

// TestOpPutTagsWritesTheTagsAloneAsFieldAssignments: the op client's tag write is one op item
// edit with a field assignment for each tag it sets or removes, in the cipher section, and no
// template on op's standard input, so it sends no credential and no tag it does not change; a
// period, an equal sign and a backslash in a tag's name are escaped, as op's help says, and a
// write with nothing to change runs no op.
func TestOpPutTagsWritesTheTagsAloneAsFieldAssignments(t *testing.T) {
	putFakeOpOnPath(t, os.DevNull)
	var calls []opCall
	client := NewOpClient(opVault, recordingRun(&calls, firstOpItem(t)))
	ctx := context.Background()
	item := Item{ID: "item000000000000000000000a", Version: 3, Credential: "s3cret-credential-value", Cipher: map[string]string{"owner": "ada@example.com"}}
	if _, err := client.PutTags(ctx, item, map[string]string{"tier": "human", `a.b=c\d`: "x=y"}, []string{"requesters"}); err != nil {
		t.Fatalf("PutTags: %v", err)
	}
	want := []string{"item", "edit", item.ID, "--vault", opVault, "--format", "json",
		`cipher.a\.b\=c\\d[text]=x=y`, "cipher.tier[text]=human", "cipher.requesters[delete]"}
	if len(calls) != 1 || !slices.Equal(calls[0].args, want) || calls[0].stdin != "" {
		t.Fatalf("op ran %+v; want op %q once, with nothing on its standard input", calls, want)
	}
	for _, arg := range calls[0].args {
		if strings.Contains(arg, item.Credential) || strings.Contains(arg, "ada@example.com") {
			t.Errorf("op %q carries the credential or a tag it does not change", calls[0].args)
		}
	}
	if _, err := client.PutTags(ctx, item, nil, nil); err != nil || len(calls) != 1 {
		t.Errorf("a tag write with nothing to change = %v and ran op %d times; want no op", err, len(calls)-1)
	}
}

// TestOpPutKeepsTheFieldsCipherDoesNotOwn: a Put of an item op read writes op's own JSON of it
// back with the credential and the cipher fields changed - a tag's field set, a removed tag's
// field dropped, a new tag's field added in the cipher section - and every other key and field as
// op answered it.
// If this test fails because it is brittle, delete it.
func TestOpPutKeepsTheFieldsCipherDoesNotOwn(t *testing.T) {
	putFakeOpOnPath(t, os.DevNull)
	var calls []opCall
	answer := firstOpItem(t)
	client := NewOpClient(opVault, recordingRun(&calls, answer))
	ctx := context.Background()
	items, err := client.Get(ctx, "item000000000000000000000a")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	item := items[0]
	item.Credential = "new-value"
	item.Cipher = map[string]string{"owner": "grace@example.com", "tier": "agent", "requesters": "ada@example.com"}
	if _, err := client.Put(ctx, item); err != nil {
		t.Fatalf("Put: %v", err)
	}
	var sent, read map[string]json.RawMessage
	if err := json.Unmarshal([]byte(calls[1].stdin), &sent); err != nil {
		t.Fatalf("the Put's standard input is no JSON object: %v\n%s", err, calls[1].stdin)
	}
	if err := json.Unmarshal(answer, &read); err != nil {
		t.Fatal(err)
	}
	for key, value := range read {
		if key == "fields" {
			continue
		}
		if !bytes.Equal(compact(t, sent[key]), compact(t, value)) {
			t.Errorf("the Put changed key %s: %s, op answered %s", key, sent[key], value)
		}
	}
	var fields []struct {
		ID      string `json:"id"`
		Section *struct {
			ID string `json:"id"`
		} `json:"section"`
		Type  string `json:"type"`
		Label string `json:"label"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(sent["fields"], &fields); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range fields {
		section := ""
		if f.Section != nil {
			section = f.Section.ID
		}
		got[section+"/"+f.ID+"/"+f.Type+"/"+f.Label] = f.Value
	}
	want := map[string]string{
		"/username/STRING/username":                  "deploy-bot",
		"/credential/CONCEALED/credential":           "new-value",
		"/type/MENU/type":                            "bearer",
		"cipher/cipher-owner/STRING/owner":           "grace@example.com",
		"cipher/cipher-tier/STRING/tier":             "agent",
		"cipher/cipher-requesters/STRING/requesters": "ada@example.com",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the Put's fields:\n got %v\nwant %v", got, want)
	}
}

// compact is raw with no insignificant space, so two encodings of one value compare equal.
func compact(t *testing.T, raw json.RawMessage) []byte {
	t.Helper()
	var out bytes.Buffer
	if len(raw) == 0 {
		return nil
	}
	if err := json.Compact(&out, raw); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
