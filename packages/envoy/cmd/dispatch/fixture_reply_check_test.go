package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

// fixtureReplyCheckPlan is a planned copy of one comment parent holding body and one reply that
// quotes excerpt as block b7, under synthetic origins and ids.
func fixtureReplyCheckPlan(body, excerpt string) []byte {
	const parent, copied, reply = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"
	sum := sha256.Sum256([]byte(body))
	plan, _ := json.Marshal(map[string]any{
		"source_origins": []string{"https://source.example"}, "copy_origins": []string{"https://copy.example"},
		"ids":     []map[string]string{{"kind": "comment", "source": parent, "target": copied}},
		"parents": []map[string]any{{"kind": "comment", "source_id": parent, "source_body": body, "source_sha256": hex.EncodeToString(sum[:])}},
		"replies": []map[string]any{{"kind": "comment", "source_id": reply, "reply_block": map[string]any{
			"node": "comment/" + parent + "#b7", "block_id": "b7", "text": excerpt, "removed": false,
		}}},
		"whole_lists": []any{}, "texts": []any{}, "copy_lists": []any{},
	})
	return plan
}

// envoy-dispatch fixture-reply-check reads one planned copy on stdin and writes its report on
// stdout: exit 0 with the reply remapped to the copy's id, 1 for a stop or a wait on a whole
// list, and 2, with no report, for an argument or an input it cannot read.
func TestFixtureReplyCheckAnswersTheReportAndItsExitStatus(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		input []byte
		code  int
		want  string
	}{
		{"remapped", fixtureReplyCheckPlan("First paragraph.\n\nQuoted words.", "Quoted words."), 0, `"copy_block_id":"b2"`},
		{"no match", fixtureReplyCheckPlan("First paragraph.", "Quoted words."), 1, `"stop":"NO_MATCHING_BLOCK"`},
		{"duplicates", fixtureReplyCheckPlan("Quoted words.\n\nQuoted words.", "Quoted words."), 1, `"status":"pending_whole_list"`},
		{"not JSON", []byte("not json"), 2, ""},
		{"an unknown member", []byte(`{"source_origins":["https://source.example"],"unknown":1}`), 2, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := fixtureReplyCheck(nil, bytes.NewReader(row.input), &stdout, &stderr)
			if code != row.code {
				t.Fatalf("exit %d, want %d: stdout %q, stderr %q", code, row.code, stdout.String(), stderr.String())
			}
			if row.code == 2 {
				if stdout.Len() != 0 || stderr.Len() == 0 {
					t.Fatalf("an unreadable input wrote stdout %q, stderr %q", stdout.String(), stderr.String())
				}
				return
			}
			var report struct {
				InputSHA256 string `json:"input_sha256"`
			}
			sum := sha256.Sum256(row.input)
			if err := json.Unmarshal(stdout.Bytes(), &report); err != nil || report.InputSHA256 != hex.EncodeToString(sum[:]) || !strings.Contains(stdout.String(), row.want) {
				t.Fatalf("report %q (%v), want the input's hash and %s", stdout.String(), err, row.want)
			}
		})
	}
}

// The subcommand table runs it, and an argument is refused before stdin is read.
func TestFixtureReplyCheckRefusesAnArgument(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := runSubcommand(context.Background(), []string{"fixture-reply-check", "--database"}, envGetter(nil), &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), `"--database"`) {
		t.Fatalf("fixture-reply-check --database: exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}
