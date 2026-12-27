package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The import payloads the Dispatch-side close cases are fed. They are produced by the real import
// code (convertTaskWorkflow) over the two-generation fixture, written to testdata, and compared on
// every run. Set LEGION_REASON802_WRITE=1 to rewrite them.
//
// The Dispatch side of INFRA-3570 that holds the inclusion evidence (#13824, a7ed879e) and the
// daemon side that builds this payload (#14262 over #13801, da761f10) have no common head: merging
// them leaves 152 conflicting paths. So the payload crosses between them as these files, which the
// real producer writes.
//
// testdata/reason802 holds what the producer writes today, with generation 3 dropped.
// LEGION_REASON802_DIR names another directory: testdata/reason802-fixed holds the same three
// variants produced with the conversion probe described in that directory's README, applied locally
// and never pushed.
func reason802PayloadDir() string {
	if dir := os.Getenv("LEGION_REASON802_DIR"); dir != "" {
		return dir
	}
	return "testdata/reason802"
}

type reason802Payload struct {
	name       string
	passedHead string
	ambiguous  bool
}

func reason802Payloads() []reason802Payload {
	return []reason802Payload{
		// Generation 3 reported the commit that is the merged pull's own final head.
		{name: "current-head", passedHead: twoGenerationPullHead},
		// Generation 3 reported an earlier commit of that pull: INFRA-9633's recorded shape.
		{name: "earlier-valid-report", passedHead: twoGenerationPassedHead},
		// Generation 3 reported a commit the merged pull does not hold.
		{name: "unmerged", passedHead: twoGenerationUnmergedHead},
		// Two eligible earlier results: the producer selects none.
		{name: "ambiguous", passedHead: twoGenerationPassedHead, ambiguous: true},
	}
}

// TestTheTwoGenerationImportPayloadsAreTheProducersOwn keeps the testdata honest: each file is what
// convertTaskWorkflow writes for its variant, byte for byte.
func TestTheTwoGenerationImportPayloadsAreTheProducersOwn(t *testing.T) {
	t.Parallel()
	write := os.Getenv("LEGION_REASON802_WRITE") == "1"
	for _, payload := range reason802Payloads() {
		t.Run(payload.name, func(t *testing.T) {
			t.Parallel()
			stage, source := twoGenerationSourceWith(t, payload.passedHead, payload.ambiguous)
			imported, err := convertTaskWorkflow(twoGenerationIssue, stage, twoGenerationTeam, source, nil)
			if err != nil {
				t.Fatalf("convert the %s variant: %v", payload.name, err)
			}
			body, err := json.MarshalIndent(imported, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			body = append(body, '\n')
			path := filepath.Join(reason802PayloadDir(), payload.name+".json")
			if write {
				if err := os.MkdirAll(reason802PayloadDir(), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, body, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			held, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read the saved %s payload: %v. Rewrite the payloads with LEGION_REASON802_WRITE=1.", payload.name, err)
			}
			if string(held) != string(body) {
				t.Fatalf("the saved %s payload is not what the producer writes now.\nsaved:\n%s\nproduced:\n%s", payload.name, held, body)
			}
		})
	}
}

// TestTheThreeVariantsProduceTheSameImportToday is the discrimination control. The Dispatch side can
// only tell a delivered earlier report from a truly unmerged one if the import carries generation 3.
// Today it does not, so all three variants produce the same bytes and no close case written over
// them can discriminate. When the conversion fix lands, this test must fail: that failure is the
// signal that the close cases have become meaningful.
func TestTheThreeVariantsProduceTheSameImportToday(t *testing.T) {
	t.Parallel()
	var first string
	for _, payload := range reason802Payloads() {
		stage, source := twoGenerationSourceWith(t, payload.passedHead, payload.ambiguous)
		imported, err := convertTaskWorkflow(twoGenerationIssue, stage, twoGenerationTeam, source, nil)
		if err != nil {
			t.Fatalf("convert the %s variant: %v", payload.name, err)
		}
		body, err := json.Marshal(imported)
		if err != nil {
			t.Fatal(err)
		}
		if first == "" {
			first = string(body)
			continue
		}
		if string(body) != first {
			t.Fatalf("the %s variant now imports different bytes from the first variant. "+
				"If the conversion now carries generation 3, delete this test: the close cases discriminate and it has done its work.",
				payload.name)
		}
	}
}
