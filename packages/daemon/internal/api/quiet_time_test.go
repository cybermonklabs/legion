package api

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// quietTimeState is a state whose two issues of one live tree carry that tree's quiet time — the
// root, which holds a slot, and a child of it past its own review, which holds none — beside an
// issue of a tree that has left the workflow, which carries neither key. The pair is the tree's,
// so the two members carry the same two values, which is what a reader of either of them reads.
func quietTimeState() State {
	movedAt := time.Date(2026, 11, 9, 7, 30, 0, 0, time.UTC)
	quiet := 2.5
	member := func(key string, stands phase.Phase, slot *SlotView) Issue {
		return Issue{Key: key, Tree: "LEGION-10", Phase: stands, Status: "in_progress", Slot: slot,
			TreeMovedAt: &movedAt, QuietHours: &quiet}
	}
	admittedAt := time.Date(2026, 11, 9, 5, 0, 0, 0, time.UTC)
	return State{
		Admission: Admission{Cap: 2, Active: []string{"LEGION-10"}, Trees: []string{"LEGION-10"}},
		Issues: map[string]Issue{
			"LEGION-10": member("LEGION-10", phase.Implementing, &SlotView{Index: 0, AdmittedAt: admittedAt}),
			"LEGION-11": member("LEGION-11", phase.Retro, nil),
			"LEGION-20": {Key: "LEGION-20", Tree: "LEGION-20", Phase: phase.Done, Status: "done"},
		},
	}
}

// quietTimesServed is the tree quiet time of every issue of a state body that carries one, by
// issue key: the raw movement and the raw hours, read by name (TreeMovedAtField, QuietHoursField).
// An issue carrying neither key is in no entry, because whether the keys are on the wire at all
// is what the strip is read by: a reader below quietTimeContract is to be served neither, whether
// its own schema would refuse a key it does not name or quietly drop it. An issue carrying one of
// the two alone is an entry all the same, so that half a measure is seen rather than passed over.
func quietTimesServed(t *testing.T, body []byte) map[string][2]json.RawMessage {
	t.Helper()
	var state struct {
		Issues map[string]map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	served := make(map[string][2]json.RawMessage, len(state.Issues))
	for key, issue := range state.Issues {
		movedAt, carriesMovedAt := issue[TreeMovedAtField]
		hours, carriesHours := issue[QuietHoursField]
		if !carriesMovedAt && !carriesHours {
			continue
		}
		served[key] = [2]json.RawMessage{movedAt, hours}
	}
	return served
}

// A plugin below quietTimeContract is served no issue carrying `treeMovedAt` or `quietHours`:
// one built before sjawhar/legion#2788 reads the state with a strict schema and would refuse the
// whole body for a key it does not name, and one built after strips the keys, so the strip is
// what keeps them from a caller that did not ask for them. The route authenticates nobody, so it
// knows that plugin by the pod the request came from: a caller whose pod's claims record a
// contract below this one is served neither key on any issue, and a caller whose pod records
// this contract is served both on every issue of the live tree — the root and the child past its
// review alike — in the same reading of the same state. Every key added since contract 46 is
// served to that second caller today, so what the first is served short of is this change's two
// and nothing else.
func TestAPodBelowTheQuietTimeContractIsServedNeitherKey(t *testing.T) {
	state := quietTimeState()

	behind := stateFrom(t, state, statePodAddr+":4100", podClaims(quietTimeContract-1))
	if served := quietTimesServed(t, behind); len(served) != 0 {
		t.Errorf("the pod below %d is served the quiet times %v, want none: the keys are not its contract's",
			quietTimeContract, served)
	}

	at := stateFrom(t, state, statePodAddr+":4100", podClaims(quietTimeContract))
	served := quietTimesServed(t, at)
	for _, key := range []string{"LEGION-10", "LEGION-11"} {
		pair, carried := served[key]
		if !carried {
			t.Fatalf("the pod at %d is served no %s and no %s for %s, want its tree's measure: %s",
				quietTimeContract, TreeMovedAtField, QuietHoursField, key, at)
		}
		if string(pair[0]) != `"2026-11-09T07:30:00Z"` || string(pair[1]) != "2.5" {
			t.Errorf("%s is served %s %s and %s %s, want its tree's movement and its 2.5 hours",
				key, TreeMovedAtField, pair[0], QuietHoursField, pair[1])
		}
	}
	if pair, carried := served["LEGION-20"]; carried {
		t.Errorf("LEGION-20, whose tree has left the workflow, is served %v, want neither key", pair)
	}
}

// quietTimeContract is the contract whose entry in version.go added the two fields, and this
// daemon's own contract is never below it: a caller at this contract is served the measure.
func TestQuietTimeContractIsTheContractThatAddedTheFields(t *testing.T) {
	const addedQuietTime = 111
	if quietTimeContract != addedQuietTime {
		t.Fatalf("quietTimeContract = %d, want %d, the contract whose entry in version.go added each issue's measure of its tree's quiet time",
			quietTimeContract, addedQuietTime)
	}
	if quietTimeContract > DaemonAPIVersion() {
		t.Fatalf("quietTimeContract = %d, above DaemonAPIVersion %d: no caller could be served the fields",
			quietTimeContract, DaemonAPIVersion())
	}
}

// Shipped quiet-time descriptions must name quietTimeContract. Windows exclude neighbouring
// fields with other boundaries. The comments above the Go and TypeScript declarations are read
// whole as well, since their contract mentions can fall outside any field-name window.
// Each number in those comments is then changed independently in memory and must be rejected
// with windows disabled, proving that the declaration-comment reading covers every mention.
func TestTheShippedTextsNameTheQuietTimesOwnContract(t *testing.T) {
	scan := contractScan{
		fields:   []string{TreeMovedAtField, QuietHoursField},
		without:  []string{WaitingLineField, "memoryGroup", "gatedSteps", "assignments", "experiment"},
		contract: quietTimeContract,
		files: []string{
			"packages/daemon/internal/api/shaping.go",
			"packages/daemon/internal/api/state.go",
			"packages/daemon/internal/projection/project.go",
			"packages/daemon/internal/projection/project_test.go",
			"packages/contracts/src/legion-api.ts",
		},
		// Each pair is documented above its first field, found by that declaring line's prefix.
		declarations: []contractDeclaration{
			{"packages/daemon/internal/api/state.go", "TreeMovedAt "},
			{"packages/contracts/src/legion-api.ts", TreeMovedAtField + ":"},
		},
	}
	texts := readContractTexts(t, scan)
	checked, comments := scanContractTextsIn(t, scan, texts, func(name, said, near string, want int) {
		t.Errorf("%s says `%s` of the tree quiet time, want the number %d, the contract that added it: %q",
			name, said, want, near)
	})
	if checked == 0 {
		t.Fatalf("no shipped text names a contract beside %s or %s, or above their declarations; this test proves nothing",
			TreeMovedAtField, QuietHoursField)
	}

	// A stale boundary differs from this contract without depending on the current version.
	const stale = quietTimeContract - 2
	for i, place := range scan.declarations {
		// No window can reject the mutation in place of the declaration-comment reading.
		alone := scan
		alone.files, alone.declarations = nil, []contractDeclaration{place}
		text, start, end := texts[place.file], comments[i][0], comments[i][1]
		for _, at := range contractNumbers.FindAllStringSubmatchIndex(text[start:end], -1) {
			said := text[start+at[0]:start+at[2]] + strconv.Itoa(stale)
			renumbered := text[:start+at[2]] + strconv.Itoa(stale) + text[start+at[3]:]
			line := strings.Count(text[:start+at[0]], "\n") + 1
			t.Run(fmt.Sprintf("%s saying %s on line %d", filepath.Base(place.file), said, line), func(t *testing.T) {
				var refused []string
				scanContractTextsIn(t, alone, map[string]string{place.file: renumbered}, func(_, phrase, _ string, _ int) {
					refused = append(refused, phrase)
				})
				if !slices.Contains(refused, said) {
					t.Errorf("%s with `%s` in its comment on the tree quiet time has %v refused, want that phrase among them",
						place.file, said, refused)
				}
			})
		}
	}
}
