package classify

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type fixture struct {
	Function string          `json:"fn"`
	Input    json.RawMessage `json:"input"`
	Output   json.RawMessage `json:"output"`
}

func TestFixturesReplayByteExactly(t *testing.T) {
	files := fixtureFiles(t)
	if len(files) == 0 {
		t.Fatal("classification fixture directory is empty")
	}
	for _, path := range files {
		path := path
		t.Run(strings.TrimSuffix(filepath.Base(path), ".json"), func(t *testing.T) {
			encoded, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read fixture: %v", err)
			}
			var fixture fixture
			if err := json.Unmarshal(encoded, &fixture); err != nil {
				t.Fatalf("decode fixture: %v", err)
			}
			got, err := replayFixture(fixture.Function, fixture.Input)
			if err != nil {
				t.Fatalf("replay %s: %v", fixture.Function, err)
			}
			want, err := keptFixtureOutput(fixture.Function, fixture.Output)
			if err != nil {
				t.Fatalf("project expected output: %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("%s output differs\n got: %s\nwant: %s", fixture.Function, got, want)
			}
		})
	}
}

// canonicalRecordJSON re-encodes raw in the records' canonical form, the one `jq -cjS .` prints:
// object keys sorted, no whitespace, no trailing newline, numbers as written, and no HTML escaping.
// The replay compares both of its sides in this form too.
func canonicalRecordJSON(raw []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(encoded.Bytes(), []byte("\n")), nil
}

func fixtureFiles(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(fixtureDirectory(t))
	if err != nil {
		t.Fatalf("read classification fixture directory: %v", err)
	}
	var files []string
	for _, entry := range entries {
		// Only the TypeScript reducers still replay these records.
		if !entry.IsDir() || entry.Name() == "reduceGithubEvent" || entry.Name() == "reduceDispatchEvent" {
			continue
		}
		matches, err := filepath.Glob(filepath.Join(fixtureDirectory(t), entry.Name(), "*.json"))
		if err != nil {
			t.Fatalf("list %s fixtures: %v", entry.Name(), err)
		}
		if len(matches) == 0 {
			t.Fatalf("fixture class %s has no records", entry.Name())
		}
		files = append(files, matches...)
	}
	sort.Strings(files)
	return files
}

func fixtureDirectory(t *testing.T) string {
	t.Helper()
	return filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(sourceDirectory(t)))), "contracts", "fixtures", "classification")
}

func sourceDirectory(t *testing.T) string {
	t.Helper()
	_, path, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate classifier test source")
	}
	return filepath.Dir(testcheckout.Runfile(path))
}

func replayFixture(function string, input json.RawMessage) ([]byte, error) {
	switch function {
	case "compareAttemptSets":
		var decoded struct {
			Stored   []record.AttemptRun `json:"stored"`
			Incoming []record.AttemptRun `json:"incoming"`
		}
		if err := decodeFixture(input, &decoded); err != nil {
			return nil, err
		}
		return canonicalJSON(CompareAttemptSets(decoded.Stored, decoded.Incoming))
	case "classifySettlement":
		var decoded struct {
			PR       fixturePullRequest `json:"pr"`
			Incoming fixtureCandidate   `json:"incoming"`
		}
		if err := decodeFixture(input, &decoded); err != nil {
			return nil, err
		}
		return canonicalJSON(ClassifySettlement(decoded.PR.record(), decoded.Incoming.candidate()))
	case "effectiveOutcome":
		var decoded struct {
			PR       fixturePullRequest `json:"pr"`
			Incoming fixtureCandidate   `json:"incoming"`
		}
		if err := decodeFixture(input, &decoded); err != nil {
			return nil, err
		}
		return canonicalOutcome(EffectiveOutcome(decoded.PR.record(), decoded.Incoming.candidate()))
	default:
		return nil, fmt.Errorf("unknown fixture function %q", function)
	}
}

// keptFixtureOutput keeps only the part of an effective outcome classified by Go.
func keptFixtureOutput(function string, raw json.RawMessage) ([]byte, error) {
	keys := map[string][]string{
		"effectiveOutcome": {"failing"},
	}[function]
	if keys == nil {
		return canonicalRecordJSON(raw)
	}
	var output map[string]json.RawMessage
	if err := decodeFixture(raw, &output); err != nil {
		return nil, err
	}
	kept := map[string]json.RawMessage{}
	for _, key := range keys {
		if value, found := output[key]; found {
			kept[key] = value
		}
	}
	return canonicalJSON(kept)
}

func decodeFixture(input json.RawMessage, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return fmt.Errorf("multiple JSON values")
		}
		return err
	}
	return nil
}

// canonicalJSON is value encoded in the records' canonical form (canonicalRecordJSON).
func canonicalJSON(value any) ([]byte, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return canonicalRecordJSON(encoded)
}

func canonicalOutcome(outcome CiOutcome) ([]byte, error) {
	return canonicalJSON(map[string]any{"failing": outcome.Failing})
}

// fixtureCandidate is a record's settlement candidate as the shipped daemon wrote it, with the
// verdict it derived from the same settlement, which the Go classifier keeps none of.
type fixtureCandidate struct {
	CheckRuns  []record.AttemptRun `json:"checkRuns"`
	Generation int64               `json:"generation"`
	Snapshot   string              `json:"snapshot"`
	Verdict    string              `json:"verdict"`
	Failing    []string            `json:"failing"`
}

func (c fixtureCandidate) candidate() SettlementCandidate {
	return SettlementCandidate{CheckRuns: c.CheckRuns, Generation: c.Generation, Snapshot: c.Snapshot, Failing: c.Failing}
}

type fixturePullRequest struct {
	Key           string          `json:"key"`
	Repo          string          `json:"repo"`
	Number        int             `json:"number"`
	Branch        string          `json:"branch"`
	HeadSHA       string          `json:"headSha"`
	HeadUpdatedAt json.RawMessage `json:"headUpdatedAt"`
	Verdict       string          `json:"verdict"`
	Failing       []string        `json:"failing"`
	// ReviewDecision is the shipped state's; the Go record keeps it on the review round instead.
	ReviewDecision string                 `json:"reviewDecision"`
	CheckRuns      *[]record.AttemptRun   `json:"ciCheckRuns"`
	Generation     *int64                 `json:"ciSettlementGeneration"`
	Snapshot       *string                `json:"ciSnapshot"`
	PendingPush    *record.ClassifiedPush `json:"pendingPush"`
}

func (fixture fixturePullRequest) record() record.PullRequest {
	checkRuns := []record.AttemptRun(nil)
	if fixture.CheckRuns != nil {
		checkRuns = append([]record.AttemptRun{}, (*fixture.CheckRuns)...)
	}
	generation := int64(0)
	if fixture.Generation != nil {
		generation = *fixture.Generation
	}
	snapshot := ""
	if fixture.Snapshot != nil {
		snapshot = *fixture.Snapshot
	}
	// The shipped state holds one pending push; the Go record keeps every one.
	var pushes []record.ClassifiedPush
	if fixture.PendingPush != nil {
		pending := *fixture.PendingPush
		// The shipped daemon matched a head's pending push by its sha alone and read it as the push
		// that replaced the recorded head, whatever before it named (none, from a listener that
		// predated the field); the Go record judges a move by the chain of pushes from the recorded
		// head, so the replay places the push there.
		if pending.SHA != fixture.HeadSHA {
			pending.Before = fixture.HeadSHA
		}
		pushes = []record.ClassifiedPush{pending}
	}
	// The shipped state's verdict is always its head's (a new head cleared it), and a state that
	// records one has settled, so its head is the checked head.
	checkedHead := ""
	if fixture.Verdict != "" {
		checkedHead = fixture.HeadSHA
	}
	return record.PullRequest{Issue: fixture.Key, Repo: fixture.Repo, Number: fixture.Number, Branch: fixture.Branch, HeadSHA: fixture.HeadSHA, CheckedHead: checkedHead,
		HeadUpdatedAt: timestampJSON(fixture.HeadUpdatedAt), Failing: append([]string{}, fixture.Failing...),
		CheckRuns: checkRuns, Generation: generation, Snapshot: snapshot, Pushes: pushes}
}

func timestampJSON(raw json.RawMessage) time.Time {
	var value any
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return time.Time{}
	}
	switch value := value.(type) {
	case float64:
		return time.UnixMilli(int64(value))
	case string:
		parsed, _ := time.Parse(time.RFC3339Nano, value)
		return parsed
	}
	return time.Time{}
}
