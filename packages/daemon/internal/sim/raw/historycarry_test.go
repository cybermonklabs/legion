package raw

import (
	"encoding/json"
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
		`{"time":"2001-03-05T08:00:00Z","level":"INFO","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":3}`,
		`{"time":"2001-03-05T08:00:00Z","level":"INFO","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":3,"via":"outbox"}`,
		`{"time":"2001-03-05T08:00:00Z","level":"INFO","msg":"admission orphan","issue":"ACME-1","parent":"ACME-9"}`,
		`{"time":"2001-03-05T08:00:00Z","level":"INFO","msg":"workflow: a queued root joined a live tree","issue":"ACME-1","tree":"ACME-9","generation":3}`,
		`{"time":"2001-03-05T08:00:00Z","level":"INFO","msg":"workflow: a closed tree's member joined a live tree","issue":"ACME-1","tree":"ACME-9","from":"ACME-8","generation":4}`,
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
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: a queued root joined a live tree","tree":"ACME-1","generation":2}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: a closed tree's member joined a live tree","tree":"ACME-1","from":"ACME-8","generation":2}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: a root that ran was re-parented under a live tree and stays its own tree","issue":"ACME-1","parent":"ACME-9","tree":"ACME-9","reason":"ran"}`,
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

func TestAHistoryScopeRecordWithoutAdoptionCoverageIsRefused(t *testing.T) {
	t.Parallel()
	valid := func() HistoryScopeRecord {
		record := HistoryScopeRecord{
			ScopeSHA256: strings.Repeat("a", 64), Issues: []string{"ACME-1", "ACME-2"}, FilesRead: 1,
			MissingFiles: []string{}, Coverage: map[string]map[string]HistoryCoverage{}, CoverageLimit: HistoryCoverageLimit,
		}
		for _, kind := range []string{"admission", "adoption", "phase", "gate", "leave"} {
			record.Coverage[kind] = map[string]HistoryCoverage{"ACME-1": {}, "ACME-2": {}}
		}
		return record
	}
	encode := func(record HistoryScopeRecord) []byte {
		content, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		return content
	}
	if _, err := ParseHistoryScopeRecord(encode(valid())); err != nil {
		t.Errorf("refused a scope record covering every kind of each issue: %v", err)
	}
	for name, change := range map[string]func(HistoryScopeRecord){
		"without adoption":            func(r HistoryScopeRecord) { delete(r.Coverage, "adoption") },
		"adoption in place of leave":  func(r HistoryScopeRecord) { delete(r.Coverage, "leave") },
		"adoption lacking an issue":   func(r HistoryScopeRecord) { delete(r.Coverage["adoption"], "ACME-2") },
		"adoption lines and no times": func(r HistoryScopeRecord) { r.Coverage["adoption"]["ACME-1"] = HistoryCoverage{Lines: 1} },
	} {
		record := valid()
		change(record)
		_, err := ParseHistoryScopeRecord(encode(record))
		if err == nil {
			t.Errorf("accepted a scope record %s", name)
		} else if name == "without adoption" && !strings.Contains(err.Error(), "adoption") {
			t.Errorf("refusal %q does not name the adoption kind", err)
		}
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
