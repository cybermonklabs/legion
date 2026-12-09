package raw

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestACarriedHistoryLineOfAnotherKindIsRefused(t *testing.T) {
	t.Parallel()
	allowed := []string{
		`{"time":"2001-03-05T08:00:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"admission: a pass moved slots","slots":1,"cap":4,"given":null,"taken":null,"passed":[{"issue":"ACME-1","kind":"queued_root","place":1,"reason":"cap"}]}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"admission: an earlier observation the trace does not read","issue":"ACME-1"}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"spec","version":1,"open":false}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: design gate opened","issue":"ACME-1","artifact":"spec","version":1,"event":"opened"}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: design gate closed","issue":"ACME-1","artifact":"spec","version":1,"event":"closed"}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`,
	}
	for _, payload := range allowed {
		held, parsed, err := ParseCarriedHistoryLine([]byte(historyRecord(payload)))
		if err != nil || parsed == nil || string(held.Line) != payload {
			t.Errorf("refused history payload %s: %v", payload, err)
		}
	}
	for _, payload := range []string{
		bootLine,
		`{"time":"2001-03-05T08:00:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: a parent waits on its open children","issue":"ACME-1","tree":"ACME-1","from":"planning"}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: design gate changes requested","issue":"ACME-1","artifact":"spec","version":1}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"admission: observation without a subject","tree":"ACME-1"}`,
	} {
		if _, _, err := ParseCarriedHistoryLine([]byte(historyRecord(payload))); err == nil {
			t.Errorf("accepted a carried line of another kind or without a subject: %s", payload)
		}
	}
	for _, digest := range []string{"", "bad", strings.Repeat("g", 64), strings.Repeat("a", 63)} {
		line := fmt.Sprintf(`{"sourceSha256":%q,"line":%s}`, digest, allowed[0])
		if _, _, err := ParseCarriedHistoryLine([]byte(line)); err == nil {
			t.Errorf("accepted source digest %q", digest)
		}
	}
	line := strings.Replace(historyRecord(allowed[0]), `"line":`, `"extra":true,"line":`, 1)
	if _, _, err := ParseCarriedHistoryLine([]byte(line)); err == nil {
		t.Error("accepted an unknown wrapper field")
	}
}

func TestBuildRefusesAMalformedHistoryCarry(t *testing.T) {
	t.Parallel()
	manifest := shortWindow(t)
	files := map[string]string{RawLogFile: jsonLines(bootLine)}
	before, err := Build(writeRawDir(t, manifest, files), BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	valid := historyRecord(`{"time":"2001-03-05T08:00:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":999}`)
	files[RawCarriedHistoryFile] = jsonLines(valid)
	after, err := Build(writeRawDir(t, manifest, files), BuildOptions{})
	if err != nil {
		t.Fatalf("Build refused valid history carry: %v", err)
	}
	delete(after.RawFiles, RawCarriedHistoryFile)
	if !reflect.DeepEqual(before, after) {
		t.Error("validated history was replayed into the trace")
	}
	for name, invalid := range map[string]string{
		"another kind": historyRecord(bootLine),
		"bad digest":   strings.Replace(valid, strings.Repeat("a", 64), "bad", 1),
		"at reach":     strings.Replace(valid, "08:00:00Z", "09:00:00Z", 1),
		"out of order": jsonLines(strings.Replace(valid, "08:00:00Z", "08:10:00Z", 1), valid),
		"invalid JSON": "{",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bad := map[string]string{RawLogFile: jsonLines(bootLine), RawCarriedHistoryFile: jsonLines(invalid)}
			if _, err := Build(writeRawDir(t, manifest, bad), BuildOptions{}); err == nil || !strings.Contains(err.Error(), RawCarriedHistoryFile) {
				t.Errorf("Build = %v, want malformed history refusal naming its file", err)
			}
		})
	}
}

func historyRecord(payload string) string {
	return fmt.Sprintf(`{"sourceSha256":"%s","line":%s}`, strings.Repeat("a", 64), payload)
}
