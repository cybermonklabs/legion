package api

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// waitingLineState is a state whose admission line holds three members — a root a person has
// answered, a root whose first phase has never started, and a member a Dispatch link blocks,
// which stands in the line like any other — beside an issue holding a slot and a closed issue
// the line does not name. Each member carries the place the projection gave it and the line's
// own fields beside it: the answered root stands in the returned part, with the moment its work
// came back and the row it kept through the wait, and the two roots that have never started
// stand in the starting part, with the ranks that placed them there and no row at all.
func waitingLineState() State {
	admittedAt := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	answeredAt := admittedAt.Add(-time.Hour)
	holds, waits := true, false
	line := []string{"LEGION-40", "LEGION-20", "LEGION-30"}
	members := map[string]WaitingLineView{
		"LEGION-40": {Part: "returned", Kind: "answered", PartPlace: 1, PartLength: 1,
			HoldsSlot: &holds, Since: &answeredAt},
		"LEGION-20": {Part: "starting", Kind: "queued_root", PartPlace: 1, PartLength: 2,
			HoldsSlot: &waits, OwnRank: "C", RootKey: "LEGION-20"},
		"LEGION-30": {Part: "starting", Kind: "queued_root", PartPlace: 2, PartLength: 2,
			HoldsSlot: &waits, OwnRank: "E", RootKey: "LEGION-30"},
	}
	issues := map[string]Issue{
		"LEGION-10": {Key: "LEGION-10", Phase: phase.Implementing, Status: "in_progress",
			Slot: &SlotView{Index: 0, AdmittedAt: admittedAt}},
		"LEGION-50": {Key: "LEGION-50", Phase: phase.Done, Status: "done"},
	}
	for i, key := range line {
		stands := phase.Admitted
		if key == "LEGION-40" {
			stands = phase.AwaitingPerson
		}
		member := members[key]
		member.Place, member.Length = i+1, len(line)
		issues[key] = Issue{Key: key, Phase: stands, Status: "todo", WaitingLine: &member}
	}
	return State{
		Admission: Admission{Cap: 2, Active: []string{"LEGION-10"}, Waiting: line,
			Blocked: []BlockedIssue{{Issue: "LEGION-30", BlockedBy: []string{"LEGION-99"}}}},
		Issues: issues,
	}
}

// waitingLinesServed is the place of every issue of a state body that carries one, by issue key.
// The key is read by name (WaitingLineField) and an issue without it is in no entry, because
// whether the key is on the wire at all is what the strip is read by: a reader below
// waitingLineContract is to be served no such key, whether its own schema would refuse one it
// does not name or quietly drop it.
func waitingLinesServed(t *testing.T, body []byte) map[string]WaitingLineView {
	t.Helper()
	places := make(map[string]WaitingLineView)
	for key, raw := range issueKeyServed(t, body, WaitingLineField) {
		var place WaitingLineView
		if err := json.Unmarshal(raw, &place); err != nil {
			t.Fatalf("decode the %s of %s, %s: %v", WaitingLineField, key, raw, err)
		}
		places[key] = place
	}
	return places
}

// issueKeyServed is the raw JSON of one key of every issue of a state body that carries it, by
// issue key: the one read behind every test of this package that asks what reached the wire
// (waitingLinesServed above, waitingLineFieldsServed and whysServed). An issue without the key
// is in no entry, because whether the key is on the wire at all is the question each of them
// puts.
func issueKeyServed(t *testing.T, body []byte, name string) map[string]json.RawMessage {
	t.Helper()
	var state struct {
		Issues map[string]map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	served := make(map[string]json.RawMessage, len(state.Issues))
	for key, issue := range state.Issues {
		if raw, carried := issue[name]; carried {
			served[key] = raw
		}
	}
	return served
}

// The state route serves each issue of `admission.waiting` its own place in that line and the
// line's length: the places run 1 to the length in the order the list is published in, and no two
// issues stand at the same one. The member a link blocks stands in the line like the answered
// root and the queued root, and what holds it is `admission.blocked` beside this. An issue
// holding a slot and an issue the line does not name are served no `waitingLine` key at all.
func TestTheWaitingLinePlaceIsServedOnEachIssue(t *testing.T) {
	state := waitingLineState()
	body := stateFrom(t, state, "10.1.24.9:4100", podClaims(DaemonAPIVersion()))
	line, served := state.Admission.Waiting, waitingLinesServed(t, body)

	if blocked := state.Admission.Blocked; len(blocked) != 1 || blocked[0].Issue != "LEGION-30" ||
		!slices.Contains(line, "LEGION-30") {
		t.Fatalf("the line %v and the blocked %#v must hold LEGION-30 together; this test proves nothing", line, blocked)
	}
	stands := make(map[int]string, len(line))
	for i, key := range line {
		place, carried := served[key]
		if !carried {
			t.Fatalf("%s stands at %d in %v and is served no %s: %s", key, i+1, line, WaitingLineField, body)
		}
		if place.Place != i+1 || place.Length != len(line) {
			t.Errorf("%s's %s = %+v, want place %d of %d, its place in %v", key, WaitingLineField, place, i+1, len(line), line)
		}
		if taken, twice := stands[place.Place]; twice {
			t.Errorf("%s and %s are both served place %d of %v", taken, key, place.Place, line)
		}
		stands[place.Place] = key
	}
	for _, key := range []string{"LEGION-10", "LEGION-50"} {
		if place, carried := served[key]; carried {
			t.Errorf("%s is served %s %+v, want no such key: the line does not name it", key, WaitingLineField, place)
		}
	}
}

// A plugin below waitingLineContract is served no issue carrying `waitingLine`: one built
// before sjawhar/legion#2788 reads the state with a strict schema and would refuse the whole
// body for a key it does not name, and one built after strips the key, so the strip is what
// keeps the field from a caller that did not ask for it. The route authenticates nobody, so
// it knows that plugin by the pod the request came from: a caller whose pod's claims record a
// contract below this one is served no issue carrying the field, and a caller whose pod
// records this contract is served it on every member of the line.
func TestTheWaitingLinePlaceIsStrippedBelowItsContract(t *testing.T) {
	state := waitingLineState()
	behind := stateFrom(t, state, statePodAddr+":4100", podClaims(waitingLineContract-1))
	if served := waitingLinesServed(t, behind); len(served) != 0 {
		t.Errorf("the pod below %d is served the places %+v, want none: the field is not its contract's",
			waitingLineContract, served)
	}

	at := stateFrom(t, state, statePodAddr+":4100", podClaims(waitingLineContract))
	served := waitingLinesServed(t, at)
	for _, key := range state.Admission.Waiting {
		if _, carried := served[key]; !carried {
			t.Errorf("the pod at %d is served no %s for %s, want its place: %s",
				waitingLineContract, WaitingLineField, key, at)
		}
	}
}

// waitingLineContract is the contract whose entry in version.go added the field, and this
// daemon's own contract is never below it: a caller at this contract is served the place.
func TestWaitingLineContractIsTheContractThatAddedTheField(t *testing.T) {
	const addedWaitingLine = 58
	if waitingLineContract != addedWaitingLine {
		t.Fatalf("waitingLineContract = %d, want %d, the contract whose entry in version.go added each waiting issue's place in the line",
			waitingLineContract, addedWaitingLine)
	}
	if waitingLineContract > DaemonAPIVersion() {
		t.Fatalf("waitingLineContract = %d, above DaemonAPIVersion %d: no caller could be served the field",
			waitingLineContract, DaemonAPIVersion())
	}
}

// mergeWaitState is a state whose two reviewing issues each carry what their round waits on from
// GitHub — one waiting for GitHub's first answer about the head the approval stands on, one
// GitHub has held `behind` its base, whose architect and reviewer have been told of it — beside an
// implementing issue, whose round waits on nothing there and carries no such object.
func mergeWaitState() State {
	const (
		waitingHead = "c7d2a91f480b6e35a2c80d4f9b1e63a7d05c82f4"
		stuckHead   = "41e9b7c0d8a2f36514be09c7d2a8f0b36e415c9d"
	)
	read := time.Date(2026, 11, 9, 7, 30, 0, 0, time.UTC)
	pushed := time.Date(2026, 11, 9, 7, 12, 0, 0, time.UTC)
	stood := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	return State{
		Admission: Admission{Cap: 3, Active: []string{"LEGION-10", "LEGION-20", "LEGION-30"}, Waiting: []string{}},
		Issues: map[string]Issue{
			"LEGION-10": {Key: "LEGION-10", Phase: phase.Implementing, Status: "in_progress"},
			"LEGION-20": {Key: "LEGION-20", Phase: phase.Reviewing, Status: "needs_review",
				PullRequest: &PullRequestView{Repo: "acme/widgets", Number: 20, Head: waitingHead,
					State: "open", ReviewDecision: "approved"},
				MergeWait: &MergeWaitView{WaitsOn: waitingHead, HeadUpdatedAt: &pushed}},
			"LEGION-30": {Key: "LEGION-30", Phase: phase.Reviewing, Status: "needs_review",
				PullRequest: &PullRequestView{Repo: "acme/widgets", Number: 30, Head: stuckHead,
					State: "open", MergeState: "behind", ReviewDecision: "approved"},
				MergeWait: &MergeWaitView{WaitsOn: stuckHead, MergeState: "behind", StateReadAt: &read,
					HeadUpdatedAt: &stood, CheckRuns: 2, ToldHead: stuckHead, ToldState: "behind"}},
		},
	}
}

// mergeWaitsServed is what every issue of a state body that carries a `mergeWait` waits on, by
// issue key. The key is read by name (MergeWaitField) and an issue without it is in no entry,
// because whether the key is on the wire at all is what the strip is read by: a reader below
// mergeWaitContract is to be served no such key, whether its own schema would refuse one it does
// not name or quietly drop it.
func mergeWaitsServed(t *testing.T, body []byte) map[string]MergeWaitView {
	t.Helper()
	var state struct {
		Issues map[string]map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	waits := make(map[string]MergeWaitView, len(state.Issues))
	for key, issue := range state.Issues {
		raw, carried := issue[MergeWaitField]
		if !carried {
			continue
		}
		var wait MergeWaitView
		if err := json.Unmarshal(raw, &wait); err != nil {
			t.Fatalf("decode the %s of %s, %s: %v", MergeWaitField, key, raw, err)
		}
		waits[key] = wait
	}
	return waits
}

// A plugin below mergeWaitContract is served no issue carrying `mergeWait`: one built before
// sjawhar/legion#2788 reads the state with a strict schema and would refuse the whole body for a
// key it does not name, and one built after strips the key, so the strip is what keeps the object
// from a caller that did not ask for it. The route authenticates nobody, so it knows that plugin
// by the pod the request came from: a caller whose pod's claims record a contract below this one
// is served no issue carrying the key, and a caller whose pod records this contract is served it
// on every round that waits, with everything the round waits on.
func TestTheMergeWaitIsStrippedBelowItsContract(t *testing.T) {
	state := mergeWaitState()
	behind := stateFrom(t, state, statePodAddr+":4100", podClaims(mergeWaitContract-1))
	if served := mergeWaitsServed(t, behind); len(served) != 0 {
		t.Errorf("the pod below %d is served the merge waits %+v, want none: the object is not its contract's",
			mergeWaitContract, served)
	}

	at := stateFrom(t, state, statePodAddr+":4100", podClaims(mergeWaitContract))
	served := mergeWaitsServed(t, at)
	for key, issue := range state.Issues {
		wait, carried := served[key]
		if issue.MergeWait == nil {
			if carried {
				t.Errorf("%s is served %s %+v, want no such key: its round waits on nothing at GitHub",
					key, MergeWaitField, wait)
			}
			continue
		}
		if !carried {
			t.Fatalf("the pod at %d is served no %s for %s, want what its round waits on: %s",
				mergeWaitContract, MergeWaitField, key, at)
		}
		if !reflect.DeepEqual(wait, *issue.MergeWait) {
			t.Errorf("%s's %s = %+v, want the state's %+v", key, MergeWaitField, wait, *issue.MergeWait)
		}
	}
}

// mergeWaitContract is the contract whose entry in version.go added the object, and this daemon's
// own contract is never below it: a caller at this contract is served what the round waits on.
func TestMergeWaitContractIsTheContractThatAddedTheObject(t *testing.T) {
	// The literal is a deliberate pin of the number the version.go entry that added the merge wait
	// declares: a renumber moves it with the other sites, and the test fails while
	// mergeWaitContract says another number.
	const addedMergeWait = 133
	if mergeWaitContract != addedMergeWait {
		t.Fatalf("mergeWaitContract = %d, want %d, the contract whose entry in version.go added what a review round waits on from GitHub",
			mergeWaitContract, addedMergeWait)
	}
	if mergeWaitContract > DaemonAPIVersion() {
		t.Fatalf("mergeWaitContract = %d, above DaemonAPIVersion %d: no caller could be served the object",
			mergeWaitContract, DaemonAPIVersion())
	}
}

// Shipped descriptions must name the boundary the daemon actually serves: waitingLineContract
// for place and length, or whyAndLineFieldsContract for a window naming partPlace. The daemon's
// sources are read directly, and every other text through its windows in
// waiting_line_contract_extract.txt; this scan does not compare that copy with its sources.
// Windows naming retired or stranded describe another contract and are not waiting-line windows.
// This scan cannot cover numbers more than 220 bytes from the field; declaration comments that
// need whole-comment coverage use contractScan.declarations, as the quiet-time scan does.
func TestTheShippedTextsNameTheWaitingLinesOwnContract(t *testing.T) {
	checked := scanContractTexts(t, contractScan{
		fields:         []string{WaitingLineField},
		without:        []string{"retired", "stranded"},
		contract:       waitingLineContract,
		marked:         "partPlace",
		markedContract: whyAndLineFieldsContract,
		files: []string{
			"packages/daemon/cmd/legion/main.go",
			"packages/daemon/cmd/legion/main_test.go",
			"packages/daemon/internal/api/shaping.go",
			"packages/daemon/internal/api/state.go",
			"packages/daemon/internal/projection/project.go",
			"packages/daemon/internal/projection/project_test.go",
			// The windows of every shipped text outside packages/daemon, in their own bytes.
			"packages/daemon/internal/api/waiting_line_contract_extract.txt",
		},
	}, func(name, said, near string, want int) {
		t.Errorf("%s says `%s` of the %s, want the number %d, the contract that added what the sentence states: %q",
			name, said, WaitingLineField, want, near)
	})
	if checked == 0 {
		t.Fatalf("no shipped text names a contract beside %s; this test proves nothing", WaitingLineField)
	}
}

// contractScan selects a field's windows and declaration comments, and the contract they state.
type contractScan struct {
	// A window must name at least one field and none of the neighbouring field's exclusion words.
	fields  []string
	without []string
	// files are repository-relative shipped texts whose 220-byte windows are read.
	files []string
	// declarations have their whole comments read, including numbers beyond the windows.
	// Each declaration must be found under a comment naming at least one contract.
	declarations []contractDeclaration
	contract     int
	// A window or whole declaration comment naming marked states markedContract instead.
	// An empty marker leaves all numbers held to contract.
	marked         string
	markedContract int
}

// contractDeclaration identifies the one declaring line by its prefix, ignoring indentation.
// file is repository-relative; declarationComment reads the comment immediately above that line.
type contractDeclaration struct{ file, declares string }

// contractNumbers reads both contract <N> and below <N>, with spaces or one wrapped line between
// word and number. The wrapped line may open with one Go, TypeScript or YAML comment marker.
// A blank paragraph is not a wrap.
var contractNumbers = regexp.MustCompile(`(?:contract|below)(?:[ \t]+|[ \t]*\n[ \t]*(?:(?://|\*|#)[ \t]*)?)(\d+)`)

// scanContractTexts reads the scan's files and declarations, reports each wrong number and
// returns the number of mentions held, so callers can reject a scan that covered nothing.
func scanContractTexts(t *testing.T, scan contractScan, wrong func(name, said, near string, want int)) int {
	t.Helper()
	checked, _ := scanContractTextsIn(t, scan, readContractTexts(t, scan), wrong)
	return checked
}

// readContractTexts reads each repository-relative file once, including declaration-only files.
func readContractTexts(t *testing.T, scan contractScan) map[string]string {
	t.Helper()
	root := filepath.Join("..", "..", "..", "..")
	texts := make(map[string]string, len(scan.files)+len(scan.declarations))
	read := func(name string) {
		if _, done := texts[name]; done {
			return
		}
		body, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		texts[name] = string(body)
	}
	for _, name := range scan.files {
		read(name)
	}
	for _, place := range scan.declarations {
		read(place.file)
	}
	return texts
}

// scanContractTextsIn applies the same scanner to disk texts and in-memory mutations. Every
// requested file must be supplied. comments[i] is the byte span [start, end) above declaration i,
// so a mutation changes the comment this scanner found, not one a separate parser selects.
func scanContractTextsIn(t *testing.T, scan contractScan, texts map[string]string,
	wrong func(name, said, near string, want int)) (checked int, comments [][2]int) {
	t.Helper()
	const window = 220
	names := func(near string, words []string) bool {
		return slices.ContainsFunc(words, func(word string) bool { return strings.Contains(near, word) })
	}
	textOf := func(name string) string {
		text, handed := texts[name]
		if !handed {
			t.Fatalf("the scan reads %s and was handed no text of it", name)
		}
		return text
	}
	// Windows and declaration comments use the same rule for choosing between two boundaries.
	hold := func(name, text string, at []int, near string) {
		checked++
		holds := scan.contract
		if scan.marked != "" && strings.Contains(near, scan.marked) {
			holds = scan.markedContract
		}
		if said := text[at[2]:at[3]]; said != strconv.Itoa(holds) {
			wrong(name, strings.TrimSpace(text[at[0]:at[1]]), strings.TrimSpace(near), holds)
		}
	}
	for _, name := range scan.files {
		text := textOf(name)
		for _, at := range contractNumbers.FindAllStringSubmatchIndex(text, -1) {
			near := text[max(0, at[0]-window):min(len(text), at[1]+window)]
			if !names(near, scan.fields) || names(near, scan.without) {
				continue
			}
			hold(name, text, at, near)
		}
	}
	comments = make([][2]int, 0, len(scan.declarations))
	for _, place := range scan.declarations {
		text := textOf(place.file)
		start, end, err := declarationComment(text, place.declares)
		if err != nil {
			t.Fatalf("%s: %v", place.file, err)
		}
		comments = append(comments, [2]int{start, end})
		comment := text[start:end]
		found := contractNumbers.FindAllStringSubmatchIndex(comment, -1)
		if len(found) == 0 {
			t.Errorf("the comment above %s's %q names no contract: it is where the field's own contract is stated",
				place.file, place.declares)
		}
		for _, at := range found {
			hold(place.file, comment, at, comment)
		}
	}
	return checked, comments
}

// declarationComment returns the byte span [start, end) of the comment lines immediately above
// the one line beginning with declares, ignoring indentation. Missing or ambiguous declarations
// and declarations without a comment are errors, rather than uncovered text silently passed over.
func declarationComment(text, declares string) (start, end int, err error) {
	lines := strings.SplitAfter(text, "\n")
	offsets := make([]int, len(lines)+1)
	declaration := -1
	for i, line := range lines {
		offsets[i+1] = offsets[i] + len(line)
		if !strings.HasPrefix(strings.TrimSpace(line), declares) {
			continue
		}
		if declaration >= 0 {
			return 0, 0, fmt.Errorf("lines %d and %d both begin with %q: the scanner reads the comment above the one line that declares the field",
				declaration+1, i+1, declares)
		}
		declaration = i
	}
	if declaration < 0 {
		return 0, 0, fmt.Errorf("no line begins with %q: the scanner reads the comment above the line that declares the field", declares)
	}
	first := declaration
	for first > 0 {
		above := strings.TrimSpace(lines[first-1])
		if !strings.HasPrefix(above, "//") && !strings.HasPrefix(above, "/*") && !strings.HasPrefix(above, "*") {
			break
		}
		first--
	}
	if first == declaration {
		return 0, 0, fmt.Errorf("line %d, which begins with %q, stands under no comment: that comment is where the field's contract is stated",
			declaration+1, declares)
	}
	return offsets[first], offsets[declaration], nil
}

// Every supported wrap must reach the scanner's number check, not merely match its regex.
// A paragraph break must yield neither a held number nor a rejected phrase. This test does not
// check that the extract carries every wrapped window of the shipped texts.
func TestTheContractScanHoldsANumberWrappedOntoTheNextLine(t *testing.T) {
	stale := waitingLineContract - 1
	for _, wrapped := range []struct {
		shape, text string
		refused     []string
	}{
		{"a Markdown sentence", fmt.Sprintf("`handoff_complete` takes no `ready`), after contract\n%d's `why` and the\n`waitingLine` fields beside it\n", stale),
			[]string{fmt.Sprintf("contract\n%d", stale)}},
		{"a Go line comment", fmt.Sprintf("\t// The waitingLine of an issue the line names, served from contract\n\t// %d on.\n", stale),
			[]string{fmt.Sprintf("contract\n\t// %d", stale)}},
		{"a TypeScript block comment", fmt.Sprintf("  /** Where the issue stands in `admission.waiting` (contract\n   * %d). */\n  waitingLine: legionWaitingLineView.optional(),\n", stale),
			[]string{fmt.Sprintf("contract\n   * %d", stale)}},
		{"a YAML scalar", fmt.Sprintf("body: 'Adds `waitingLine`, and a caller from a pod below\n  %d is served the state without it.'\n", stale),
			[]string{fmt.Sprintf("below\n  %d", stale)}},
		{"a paragraph break", fmt.Sprintf("The `waitingLine` passage ends on the word contract\n\n%d opens the next paragraph.\n", stale),
			nil},
	} {
		scan := contractScan{
			fields:   []string{WaitingLineField},
			without:  []string{"retired", "stranded"},
			contract: waitingLineContract,
			files:    []string{wrapped.shape},
		}
		var refused []string
		checked, _ := scanContractTextsIn(t, scan, map[string]string{wrapped.shape: wrapped.text}, func(_, said, _ string, _ int) {
			refused = append(refused, said)
		})
		if checked != len(wrapped.refused) || !slices.Equal(refused, wrapped.refused) {
			t.Errorf("%s: the scanner held %d numbers and refused %q, want %d held and %q refused: %q",
				wrapped.shape, checked, refused, len(wrapped.refused), wrapped.refused, wrapped.text)
		}
	}
}
