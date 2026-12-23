package fleetalert

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/timewords"
)

// writer uses the same redacting JSON handler as the daemon in cmd/legion/main.go.
// The alert policy reads jsonPayload.msg, so the tests read the handler's msg field.
func writer(t *testing.T) (*Writer, *testlog.Buffer) {
	t.Helper()
	buf := &testlog.Buffer{}
	return New(slog.New(slog.NewJSONHandler(buf, redact.HandlerOptions(nil))), "ACME"), buf
}

// lines decodes every JSON log entry in the buffer.
func lines(t *testing.T, buf *testlog.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line is not JSON: %v (%s)", err, line)
		}
		out = append(out, entry)
	}
	return out
}

// alertLines is each entry of buf that starts with the fixed text the policy matches.
func alertLines(t *testing.T, buf *testlog.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, entry := range lines(t, buf) {
		if msg, _ := entry["msg"].(string); strings.HasPrefix(msg, Prefix) {
			out = append(out, entry)
		}
	}
	return out
}

// The fixed text is the contract with the deployment repository's alert policy, which matches
// it in jsonPayload.msg. Neither side changes it alone.
func TestTheFixedTextIsTheContractWithTheAlertPolicy(t *testing.T) {
	if Prefix != "LEGION FLEET ALERT" {
		t.Fatalf("the fixed text is %q; the deployment repository's alert policy matches %q in jsonPayload.msg", Prefix, "LEGION FLEET ALERT")
	}
}

func TestALineIsOneErrorEntryOfTheDaemonsJSONLog(t *testing.T) {
	w, buf := writer(t)

	w.Open(NoLiveSession, "", "sessions", 0)

	got := alertLines(t, buf)
	if len(got) != 1 {
		t.Fatalf("one open wrote %d alert lines, want 1: %s", len(got), buf.String())
	}
	for key, want := range map[string]any{
		"level":    "ERROR",
		"msg":      "LEGION FLEET ALERT: " + NoLiveSession.Sentence,
		"case":     "envoy_no_live_session",
		"project":  "ACME",
		"sessions": float64(0),
	} {
		if got[0][key] != want {
			t.Errorf("first line's %s = %v, want %v", key, got[0][key], want)
		}
	}
	if claim, named := got[0]["claim"]; named {
		t.Errorf("a case with no claim named one: %v", claim)
	}

	w.Open(NewerProcessRefused, "claim-1", "generation", 3, "boundGeneration", 2, "reason", errors.New("the older connection did not close"))

	got = alertLines(t, buf)
	if len(got) != 2 {
		t.Fatalf("two opens wrote %d alert lines, want 2: %s", len(got), buf.String())
	}
	for key, want := range map[string]any{
		"claim":           "claim-1",
		"generation":      float64(3),
		"boundGeneration": float64(2),
		"reason":          "the older connection did not close",
	} {
		if got[1][key] != want {
			t.Errorf("second line's %s = %v, want %v", key, got[1][key], want)
		}
	}
}

func TestALineIsWrittenOnceUntilItsCaseEnds(t *testing.T) {
	w, buf := writer(t)

	if wrote := w.Open(ControllerUnreachable, "claim-1"); !wrote {
		t.Fatal("the first open wrote nothing")
	}
	if wrote := w.Open(ControllerUnreachable, "claim-1"); wrote {
		t.Error("the second open of an open case wrote a line")
	}
	if got := len(alertLines(t, buf)); got != 1 {
		t.Fatalf("an open case wrote %d alert lines, want 1: %s", got, buf.String())
	}

	w.Close(ControllerUnreachable, "claim-1")
	if wrote := w.Open(ControllerUnreachable, "claim-1"); !wrote {
		t.Error("the case came back and wrote nothing")
	}
	if got := len(alertLines(t, buf)); got != 2 {
		t.Fatalf("the case that came back wrote %d alert lines in all, want 2: %s", got, buf.String())
	}
}

func TestEachClaimOfOneCaseHasItsOwnLine(t *testing.T) {
	w, buf := writer(t)

	w.Open(NewerProcessRefused, "claim-1", "generation", 3)
	w.Open(NewerProcessRefused, "claim-2", "generation", 7)
	w.Open(NewerProcessRefused, "claim-1", "generation", 3)

	got := alertLines(t, buf)
	if len(got) != 2 {
		t.Fatalf("two claims of one case wrote %d alert lines, want 2: %s", len(got), buf.String())
	}
	if got[0]["claim"] != "claim-1" || got[1]["claim"] != "claim-2" {
		t.Errorf("the lines name %v and %v, want claim-1 and claim-2", got[0]["claim"], got[1]["claim"])
	}
}

// A closed case the writer never opened changes nothing: a caller that ends a case it never
// raised (a daemon that booted with the case already over) writes no line and clears nothing else.
func TestClosingACaseThatIsNotOpenChangesNothing(t *testing.T) {
	w, buf := writer(t)

	w.Open(SessionListUnreadable, "")
	w.Close(NoLiveSession, "")
	w.Open(SessionListUnreadable, "")

	if got := alertLines(t, buf); len(got) != 1 {
		t.Fatalf("closing another case left %d alert lines, want 1: %s", len(got), buf.String())
	}
}

func TestTheWriterKnowsEachCaseOfR6(t *testing.T) {
	seen := map[string]bool{}
	for _, row := range []struct {
		c    Case
		word string
	}{
		{ControllerUnreachable, "controller_unreachable"},
		{ControllerRelaunchRefused, "controller_relaunch_refused"},
		{ClaimUnreachable, "claim_unreachable"},
		{ClaimRelaunchRefused, "claim_relaunch_refused"},
		{NoLiveSession, "envoy_no_live_session"},
		{SessionListUnreadable, "envoy_session_list_unreadable"},
		{NewerProcessRefused, "newer_process_refused"},
	} {
		if row.c.Word != row.word {
			t.Errorf("case word = %q, want %q", row.c.Word, row.word)
		}
		if row.c.Sentence == "" || !strings.Contains(row.c.Sentence, "a person must") {
			t.Errorf("%s sentence = %q, want it to say what a person must do", row.word, row.c.Sentence)
		}
		if seen[row.c.Word] {
			t.Errorf("two cases share the word %q", row.c.Word)
		}
		seen[row.c.Word] = true
	}
}

// If this test fails because it is brittle, delete it.
func TestASentenceThatNamesABoundSaysItFromTheBoundsConstant(t *testing.T) {
	if ListSilentFor != 20*time.Minute {
		t.Errorf("ListSilentFor = %s, want 20 minutes", ListSilentFor)
	}
	if RelaunchAgainAfter != 6*time.Hour {
		t.Errorf("RelaunchAgainAfter = %s, want 6 hours", RelaunchAgainAfter)
	}

	for _, row := range []struct {
		c          Case
		sentence   func(time.Duration) string
		bound      time.Duration
		otherBound time.Duration
		wantSuffix string
	}{
		{ControllerUnreachable, controllerUnreachableSentence, RelaunchAgainAfter, 5 * time.Hour, ""},
		{ClaimUnreachable, claimUnreachableSentence, RelaunchAgainAfter, 5 * time.Hour, ""},
		{NoLiveSession, noLiveSessionSentence, ListSilentFor, 45 * time.Minute, "a person must look at the Envoy listener and its NATS server"},
		{SessionListUnreadable, sessionListUnreadableSentence, ListSilentFor, 45 * time.Minute, "a person must look at the Envoy listener and the daemon's connection to it"},
	} {
		t.Run(row.c.Word, func(t *testing.T) {
			words := timewords.Words(row.bound)
			if !strings.Contains(row.c.Sentence, words) {
				t.Errorf("sentence = %q, want it to say %q", row.c.Sentence, words)
			}
			if want := row.sentence(row.bound); row.c.Sentence != want {
				t.Errorf("sentence = %q, want %q from the bound's constant", row.c.Sentence, want)
			}
			if row.wantSuffix != "" && !strings.HasSuffix(row.c.Sentence, row.wantSuffix) {
				t.Errorf("sentence = %q, want it to end with %q", row.c.Sentence, row.wantSuffix)
			}
			otherWords := timewords.Words(row.otherBound)
			if got := row.sentence(row.otherBound); !strings.Contains(got, otherWords) || strings.Contains(got, words) {
				t.Errorf("sentence with another bound = %q, want it to say %q and not %q", got, otherWords, words)
			}
		})
	}
}

// heldLines is a store of open lines that outlives the writers it is loaded into, as the
// daemon's database outlives a daemon. refuseDelete refuses its next delete, and refusePut its next
// put. readErr refuses a read and puts counts all put requests, including refusals.
type heldLines struct {
	open         map[Line]bool
	refuseDelete error
	refusePut    error
	readErr      error
	puts         int
}

func (h *heldLines) OpenLines(context.Context) ([]Line, error) {
	if h.readErr != nil {
		return nil, h.readErr
	}
	return slices.Collect(maps.Keys(h.open)), nil
}

func (h *heldLines) PutLine(_ context.Context, l Line) error {
	h.puts++
	if err := h.refusePut; err != nil {
		h.refusePut = nil
		return err
	}
	h.open[l] = true
	return nil
}

func (h *heldLines) DeleteLine(_ context.Context, l Line) error {
	if err := h.refuseDelete; err != nil {
		h.refuseDelete = nil
		return err
	}
	delete(h.open, l)
	return nil
}

// boot is a writer of a daemon that has just booted over held.
func boot(t *testing.T, held Lines) (*Writer, *testlog.Buffer) {
	t.Helper()
	w, buf := writer(t)
	if err := w.Load(context.Background(), held); err != nil {
		t.Fatalf("load the open lines: %v", err)
	}
	return w, buf
}

// A daemon's boot ends no case: one the last daemon opened and nothing ended writes no line
// from the daemon that boots next, and one that ended before the boot writes again when it comes back.
func TestALineOpenBeforeABootIsNotWrittenAgainAfterIt(t *testing.T) {
	held := &heldLines{open: map[Line]bool{}}
	first, firstLog := boot(t, held)
	first.Open(ControllerUnreachable, "claim-1")
	first.Open(NoLiveSession, "")
	if got := len(alertLines(t, firstLog)); got != 2 {
		t.Fatalf("the first daemon wrote %d alert lines, want 2", got)
	}
	testwait.Returns(t, "the first daemon's writer to drain its records", first.Wait)

	second, secondLog := boot(t, held)
	bootEntries := 0
	for _, entry := range lines(t, secondLog) {
		if entry["msg"] != "fleet alert: lines open at boot" {
			continue
		}
		bootEntries++
		if entry["level"] != "INFO" || entry["project"] != "ACME" || entry["open"] != float64(2) {
			t.Errorf("boot entry = %v, want level INFO, project ACME, open 2", entry)
		}
	}
	if bootEntries != 1 {
		t.Errorf("the second daemon wrote %d boot entries, want 1: %s", bootEntries, secondLog.String())
	}
	if wrote := second.Open(ControllerUnreachable, "claim-1"); wrote {
		t.Error("the daemon that booted next wrote the line of a case the last one opened")
	}
	if wrote := second.Open(NoLiveSession, ""); wrote {
		t.Error("the daemon that booted next wrote the line of a case with no claim the last one opened")
	}
	if got := alertLines(t, secondLog); len(got) != 0 {
		t.Fatalf("the daemon that booted next wrote %d alert lines of cases still open: %v", len(got), got)
	}

	second.Close(ControllerUnreachable, "claim-1")
	testwait.Returns(t, "the second daemon's writer to drain the close", second.Wait)
	third, thirdLog := boot(t, held)
	if wrote := third.Open(ControllerUnreachable, "claim-1"); !wrote {
		t.Error("a case that ended before the boot and came back wrote nothing")
	}
	if wrote := third.Open(NoLiveSession, ""); wrote {
		t.Error("a case open through two boots wrote its line again")
	}
	if got := len(alertLines(t, thirdLog)); got != 1 {
		t.Fatalf("the third daemon wrote %d alert lines, want the one of the case that came back", got)
	}
	testwait.Returns(t, "the third daemon's writer to drain its open", third.Wait)
}

// A close the store refused is kept and made again at the next close of the same line, so the
// next daemon does not read a case that ended as open.
func TestAClosedLineTheStoreKeptIsDeletedAtTheNextClose(t *testing.T) {
	held := &heldLines{open: map[Line]bool{}}
	w, _ := boot(t, held)
	w.Open(SessionListUnreadable, "")
	testwait.Returns(t, "the writer to drain the open", w.Wait)
	held.refuseDelete = errors.New("the database is restarting")
	w.Close(SessionListUnreadable, "")
	testwait.Returns(t, "the writer to drain the refused delete", w.Wait)
	if !held.open[Line{Word: SessionListUnreadable.Word}] {
		t.Fatal("the refused delete took the line out of the store")
	}
	w.Close(SessionListUnreadable, "")
	testwait.Returns(t, "the writer to drain the next delete", w.Wait)
	if held.open[Line{Word: SessionListUnreadable.Word}] {
		t.Fatal("the next close of the line did not delete it from the store")
	}
}

// A case whose end only the caller can read — a lock-out the worker stream no longer holds — is
// ended for each claim that reading no longer holds, and kept for each it still holds.
func TestCloseEndedEndsTheLinesWhoseCaseNoLongerHolds(t *testing.T) {
	held := &heldLines{open: map[Line]bool{}}
	w, _ := boot(t, held)
	w.Open(NewerProcessRefused, "claim-1")
	w.Open(NewerProcessRefused, "claim-2")
	w.Open(ControllerUnreachable, "claim-1")

	w.CloseEnded(NewerProcessRefused, func(claim string) bool { return claim == "claim-2" })
	testwait.Returns(t, "the writer to drain CloseEnded's deletes", w.Wait)
	want := map[Line]bool{{Word: NewerProcessRefused.Word, Claim: "claim-2"}: true, {Word: ControllerUnreachable.Word, Claim: "claim-1"}: true}
	if !maps.Equal(held.open, want) {
		t.Fatalf("the open lines are %v, want %v", held.open, want)
	}
}

// An open whose record the store refused is kept again at the case's next open, which writes no
// second line, so the daemon that boots next reads the case as open and writes nothing for it.
func TestAnOpenTheStoreRefusedIsKeptAtTheCasesNextOpen(t *testing.T) {
	held := &heldLines{open: map[Line]bool{}, refusePut: errors.New("the database is restarting")}
	w, buf := boot(t, held)
	w.Open(ClaimRelaunchRefused, "claim-1")
	testwait.Returns(t, "the writer to drain the refused put", w.Wait)
	line := Line{Word: ClaimRelaunchRefused.Word, Claim: "claim-1"}
	if held.open[line] {
		t.Fatal("the refused put kept the line in the store")
	}
	if wrote := w.Open(ClaimRelaunchRefused, "claim-1"); wrote {
		t.Fatal("the case's next open wrote a second line")
	}
	testwait.Returns(t, "the writer to drain the next open's put", w.Wait)
	if !held.open[line] {
		t.Fatal("the case's next open did not keep the line in the store")
	}
	if got := len(alertLines(t, buf)); got != 1 {
		t.Fatalf("the daemon wrote %d alert lines, want the one", got)
	}
	next, nextLog := boot(t, held)
	if wrote := next.Open(ClaimRelaunchRefused, "claim-1"); wrote || len(alertLines(t, nextLog)) != 0 {
		t.Fatal("the daemon that booted next wrote the line of a case still open")
	}
}

// A line CloseEnded closed whose delete the store refused is deleted again by the next
// CloseEnded of its case, as the next Close of it would, so a reading that ends cases only through
// CloseEnded leaves no ended case open in the store.
func TestCloseEndedDeletesAgainALineWhoseDeleteTheStoreRefused(t *testing.T) {
	held := &heldLines{open: map[Line]bool{}}
	w, _ := boot(t, held)
	w.Open(NewerProcessRefused, "claim-1")
	testwait.Returns(t, "the writer to drain the open", w.Wait)
	held.refuseDelete = errors.New("the database is restarting")
	ended := func(string) bool { return false }
	w.CloseEnded(NewerProcessRefused, ended)
	testwait.Returns(t, "the writer to drain the refused delete", w.Wait)
	line := Line{Word: NewerProcessRefused.Word, Claim: "claim-1"}
	if !held.open[line] {
		t.Fatal("the refused delete took the line out of the store")
	}
	w.CloseEnded(NewerProcessRefused, ended)
	testwait.Returns(t, "the writer to drain the next delete", w.Wait)
	if held.open[line] {
		t.Fatal("the next CloseEnded of the case did not delete the line from the store")
	}
}

// blockingLines is a store of open lines whose puts wait until release closes. entered receives
// each line whose put has begun.
type blockingLines struct {
	*heldLines
	entered chan Line
	release chan struct{}
}

func (b *blockingLines) PutLine(ctx context.Context, l Line) error {
	b.entered <- l
	<-b.release
	return b.heldLines.PutLine(ctx, l)
}

// A store that does not answer holds back the record of a line, never another line: the writer
// writes each line, and answers its caller, while the store still waits on an earlier record.
func TestAStoreThatDoesNotAnswerStallsNoOtherLine(t *testing.T) {
	held := &blockingLines{heldLines: &heldLines{open: map[Line]bool{}}, entered: make(chan Line, 2), release: make(chan struct{})}
	defer close(held.release)
	w, buf := boot(t, held)
	go w.Open(ControllerUnreachable, "claim-1")
	testwait.Receive(t, "the first put to reach the store", held.entered)

	opened := make(chan bool, 1)
	go func() { opened <- w.Open(NoLiveSession, "") }()
	if wrote := testwait.Receive(t, "the second Open to return while the first put is held", opened); !wrote {
		t.Error("the second case's line was not written")
	}
	if got := len(alertLines(t, buf)); got != 2 {
		t.Fatalf("the writer wrote %d alert lines while the store held the first record back, want 2: %s", got, buf.String())
	}
}

func TestWaitReturnsOnlyOnceEveryRecordTheWriterAskedForIsWritten(t *testing.T) {
	held := &blockingLines{heldLines: &heldLines{open: map[Line]bool{}}, entered: make(chan Line, 1), release: make(chan struct{})}
	release := held.release
	defer func() {
		if release != nil {
			close(release)
		}
	}()
	w, _ := boot(t, held)
	opened := make(chan bool, 1)
	go func() { opened <- w.Open(ClaimUnreachable, "claim-1") }()
	if !testwait.Receive(t, "Open to return while the put is held", opened) {
		t.Fatal("Open wrote no alert line")
	}
	line := Line{Word: ClaimUnreachable.Word, Claim: "claim-1"}
	if got := testwait.Receive(t, "the put to reach the store", held.entered); got != line {
		t.Fatalf("put of %v, want %v", got, line)
	}

	waiting, done := make(chan struct{}), make(chan struct{})
	go func() {
		close(waiting)
		w.Wait()
		close(done)
	}()
	testwait.Receive(t, "the goroutine to call Wait", waiting)
	select {
	case <-done:
		t.Fatal("Wait returned before the put was released")
	case <-time.After(200 * time.Millisecond):
	}

	close(release)
	release = nil
	testwait.Receive(t, "Wait to return after the put was released", done)
	if !held.open[line] {
		t.Fatalf("Wait returned without the store keeping %v", line)
	}
}

func TestALoadWhoseReadFailsIsAnErrorAndKeepsNoStore(t *testing.T) {
	readErr := errors.New("the database is restarting")
	held := &heldLines{open: map[Line]bool{}, readErr: readErr}
	w, buf := writer(t)
	if err := w.Load(context.Background(), held); err == readErr || !errors.Is(err, readErr) {
		t.Fatalf("Load error = %v, want an error wrapping %v", err, readErr)
	}

	if !w.Open(NoLiveSession, "") {
		t.Error("the case did not open after Load failed")
	}
	testwait.Returns(t, "the writer to drain after the failed Load", w.Wait)
	if got := len(alertLines(t, buf)); got != 1 {
		t.Errorf("Open after Load failed wrote %d alert lines, want 1: %s", got, buf.String())
	}
	if held.puts != 0 {
		t.Errorf("Open asked the store for %d puts after Load failed, want none", held.puts)
	}
}
