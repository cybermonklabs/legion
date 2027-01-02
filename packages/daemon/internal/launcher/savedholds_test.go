package launcher

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func savedDir(t *testing.T, stateRoot, slot string) string {
	t.Helper()
	dir := filepath.Join(stateRoot, slot, agentSavedDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeSaved(t *testing.T, dir, name string, request any) {
	t.Helper()
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func savedReport(key string, savedAt time.Time) launcherwire.SavedReport {
	return launcherwire.SavedReport{
		Key: key, Method: "PUT", Path: "/api/v2/issues/ACME-7/runs/a1/reports", Body: "{}", Issue: "ACME-7", Attempt: "a1",
		Launch: 1, BindingID: "b1", Session: "s1", SavedAt: savedAt,
	}
}

func TestSavedHoldsListsTheSavedReportsWithNoFinalAnswer(t *testing.T) {
	t.Parallel()
	states := t.TempDir()
	savedAt := time.Date(2026, time.December, 31, 6, 0, 0, 0, time.UTC)
	controller := savedDir(t, states, "controller")
	writeSaved(t, controller, "held.json", savedReport("held", savedAt))
	writeSaved(t, controller, "answered.json", savedReport("answered", savedAt))
	writeSaved(t, controller, "answered.answer.json", launcherwire.SavedAnswer{Status: 200, Body: "{}", At: savedAt.Add(time.Second)})
	writeSaved(t, controller, "waiting.json", launcherwire.SavedWait{
		Key: "waiting", Body: "{}", Issue: "ACME-7", Attempt: "a1", Launch: 1, BindingID: "b1", Session: "s1", SavedAt: savedAt,
	})
	if err := os.WriteFile(filepath.Join(controller, "garbled.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(controller, "fifo.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	writeSaved(t, outside, "elsewhere.json", savedReport("elsewhere", savedAt))
	if err := os.Symlink(filepath.Join(outside, "elsewhere.json"), filepath.Join(controller, "linked.json")); err != nil {
		t.Fatal(err)
	}
	writeSaved(t, savedDir(t, states, "architect"), "second.json", savedReport("second", savedAt.Add(time.Minute)))
	writeSaved(t, savedDir(t, states, ".pool"), "not-a-role.json", savedReport("not-a-role", savedAt))
	if err := os.MkdirAll(filepath.Join(states, "tester"), 0o700); err != nil {
		t.Fatal(err)
	}

	ended := make(chan struct{})
	var holds []shimwire.LauncherSavedHold
	var unread []string
	var err error
	go func() {
		defer close(ended)
		holds, unread, err = SavedHolds(states)
	}()
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		t.Fatal("SavedHolds has not returned after 30s: it blocks on the FIFO a role planted")
	}
	if err != nil {
		t.Fatal(err)
	}
	want := []shimwire.LauncherSavedHold{
		{Slot: "architect", Key: "second", SavedAt: savedAt.Add(time.Minute)},
		{Slot: "controller", Key: "held", SavedAt: savedAt},
	}
	if !slices.EqualFunc(holds, want, func(a, b shimwire.LauncherSavedHold) bool {
		return a.Slot == b.Slot && a.Key == b.Key && a.SavedAt.Equal(b.SavedAt)
	}) {
		t.Errorf("holds = %+v, want %+v: the report with an answer file, the wait and the directory that is no role's hold nothing", holds, want)
	}
	unreadDir := "controller/" + agentSavedDir + "/"
	if wantUnread := []string{unreadDir + "fifo.json", unreadDir + "garbled.json", unreadDir + "linked.json"}; !slices.Equal(unread, wantUnread) {
		t.Errorf("unread = %q, want %q", unread, wantUnread)
	}
}

// An answer counts only when the agent run's sender could take it: a regular file that decodes as a
// saved answer. A report whose answer file is damaged, a FIFO or a directory is named in unread,
// since the sender sends that report again, and a cleanup that read it as answered would delete
// the volume under it. The control is the report whose answer decodes, which holds nothing. A
// build that counts an answer by its name alone leaves the damaged ones out of unread, and the
// test fails.
func TestSavedHoldsNamesAReportWhoseAnswerTheSenderCannotTakeAsUnread(t *testing.T) {
	t.Parallel()
	states := t.TempDir()
	savedAt := time.Date(2026, time.December, 31, 6, 0, 0, 0, time.UTC)
	dir := savedDir(t, states, "implementer")
	writeSaved(t, dir, "answered.json", savedReport("answered", savedAt))
	writeSaved(t, dir, "answered.answer.json", launcherwire.SavedAnswer{Status: 200, Body: "{}", At: savedAt.Add(time.Second)})
	writeSaved(t, dir, "damaged.json", savedReport("damaged", savedAt))
	if err := os.WriteFile(filepath.Join(dir, "damaged.answer.json"), []byte(`{"status":`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSaved(t, dir, "piped.json", savedReport("piped", savedAt))
	if err := syscall.Mkfifo(filepath.Join(dir, "piped.answer.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSaved(t, dir, "folder.json", savedReport("folder", savedAt))
	if err := os.Mkdir(filepath.Join(dir, "folder.answer.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	// An answer that holds no HTTP status or no clock is no final answer: the sender sends the report
	// again, so it is unread too.
	for name, body := range map[string]string{
		"empty":    `{}`,
		"null":     `null`,
		"nostatus": `{"status":0,"body":"{}","at":"2026-12-31T06:00:01Z"}`,
		"noclock":  `{"status":200,"body":"{}"}`,
	} {
		writeSaved(t, dir, name+".json", savedReport(name, savedAt))
		if err := os.WriteFile(filepath.Join(dir, name+".answer.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	holds, unread, err := listSavedWithin(t, states)
	if err != nil {
		t.Fatal(err)
	}
	if len(holds) != 0 {
		t.Errorf("holds = %+v, want none: each report has a file of its answer's name", holds)
	}
	at := "implementer/" + agentSavedDir + "/"
	want := []string{at + "damaged.json", at + "empty.json", at + "folder.json", at + "noclock.json", at + "nostatus.json", at + "null.json", at + "piped.json"}
	if !slices.Equal(unread, want) {
		t.Errorf("unread = %q, want %q: the reports whose answer the sender cannot take", unread, want)
	}
}

// A role that puts a FIFO in place of its saved directory does not hang the list: the open is
// refused at once, and the list is an error, which holds the actor. A build that opens the
// directory without O_NONBLOCK and O_DIRECTORY waits on the FIFO for ever, and the test fails at
// its bound.
func TestSavedHoldsRefusesAFIFOInPlaceOfTheSavedDirectoryAtOnce(t *testing.T) {
	t.Parallel()
	states := t.TempDir()
	if err := os.MkdirAll(filepath.Join(states, "tester", filepath.Dir(agentSavedDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(states, "tester", agentSavedDir), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSaved(t, savedDir(t, states, "controller"), "held.json", savedReport("held", time.Date(2026, time.December, 31, 6, 0, 0, 0, time.UTC)))
	_, _, err := listSavedWithin(t, states)
	if err == nil || !strings.Contains(err.Error(), "tester/"+agentSavedDir) {
		t.Fatalf("SavedHolds = %v, want an error naming the tester's saved directory, which is a FIFO", err)
	}
	if result := savedListResult("s1", states); result.Error == "" {
		t.Errorf("the saved list result is %+v, want an error, which keeps the actor", result)
	}
}

// listSavedWithin is SavedHolds of states, failing the test when it has not returned in 10 seconds.
func listSavedWithin(t *testing.T, states string) ([]shimwire.LauncherSavedHold, []string, error) {
	t.Helper()
	type listed struct {
		holds  []shimwire.LauncherSavedHold
		unread []string
		err    error
	}
	done := make(chan listed, 1)
	go func() {
		holds, unread, err := SavedHolds(states)
		done <- listed{holds, unread, err}
	}()
	select {
	case got := <-done:
		return got.holds, got.unread, got.err
	case <-time.After(10 * time.Second):
		t.Fatal("SavedHolds has not returned after 10s: it blocks on a FIFO a role planted")
	}
	return nil, nil, nil
}

// A slot that is a symbolic link may hold a saved report that SavedHolds does not read through the
// link, so it is named in unread by its name, whether it leads outside the state root or to
// another slot; the real slot's report is still a hold.
func TestSavedHoldsNamesASlotThatIsASymlinkAsUnread(t *testing.T) {
	t.Parallel()
	states := t.TempDir()
	savedAt := time.Date(2026, time.December, 31, 6, 0, 0, 0, time.UTC)
	writeSaved(t, savedDir(t, states, "controller"), "held.json", savedReport("held", savedAt))
	outside := t.TempDir()
	writeSaved(t, savedDir(t, outside, "elsewhere"), "outside.json", savedReport("outside", savedAt))
	if err := os.Symlink(filepath.Join(outside, "elsewhere"), filepath.Join(states, "tester")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("controller", filepath.Join(states, "reviewer")); err != nil {
		t.Fatal(err)
	}
	holds, unread, err := SavedHolds(states)
	if err != nil {
		t.Fatal(err)
	}
	if len(holds) != 1 || holds[0].Slot != "controller" || holds[0].Key != "held" {
		t.Errorf("holds = %+v, want the controller's held alone", holds)
	}
	if want := []string{"reviewer", "tester"}; !slices.Equal(unread, want) {
		t.Errorf("unread = %q, want %q: each slot that is a symbolic link, by its name", unread, want)
	}
}

func TestTheSavedListResultCutsEachListAndCountsTheRest(t *testing.T) {
	t.Parallel()
	states := t.TempDir()
	dir := savedDir(t, states, "controller")
	savedAt := time.Date(2026, time.December, 31, 6, 0, 0, 0, time.UTC)
	for i := range shimwire.MaxSavedListEntries + 3 {
		writeSaved(t, dir, fmt.Sprintf("held-%04d.json", i), savedReport(fmt.Sprintf("held-%04d", i), savedAt))
	}
	result := savedListResult("list-1", states)
	if err := result.Validate(); err != nil {
		t.Fatalf("the result does not validate: %v", err)
	}
	if result.ID != "list-1" || len(result.Holds) != shimwire.MaxSavedListEntries || !strings.Contains(result.Error, "3 more holds") {
		t.Errorf("the result names %q, holds %d entries and says %q; want list-1, %d entries and an error counting 3 more holds",
			result.ID, len(result.Holds), result.Error, shimwire.MaxSavedListEntries)
	}
	for name, root := range map[string]string{"a state root with no saved directory": t.TempDir(), "no state root": filepath.Join(t.TempDir(), "absent")} {
		if control := savedListResult("list-2", root); control.Error != "" || len(control.Holds) != 0 || len(control.Unread) != 0 {
			t.Errorf("control: the result for %s is %+v, want empty", name, control)
		}
	}
}

// v-saved-report-keeps-disk, through the real launcher: a report that the agent saved, whose answer
// file holds {} and so no final answer, is a hold on the actor in the list that the actor link
// answers (SavedHolds), so the daemon keeps the actor and its volume. The role's launcher sends the
// report to Dispatch, writes Dispatch's receipt as the final answer in place of the {}, and the list
// then holds nothing, so the daemon's delete goes on. Control: an answer writer that keeps any answer
// file that is JSON keeps the {}, the list still names the report, and this test fails.
func TestASavedReportHoldsTheActorUntilTheLauncherHasDispatchsReceipt(t *testing.T) {
	t.Parallel()
	board := newReportBoard(t)
	cfg := board.podWithLogin(t)
	leaveReport(t, cfg.StateHome, "tester")
	answer := filepath.Join(cfg.StateHome, "tester", agentSavedDir, "r1"+launcherwire.SavedAnswerSuffix)
	if err := os.WriteFile(answer, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	told := make(chan struct{})
	board.answersWith(func(w http.ResponseWriter, r *http.Request) {
		<-told
		answers(http.StatusOK, receiptOfLeft)(w, r)
	})
	g := newSessionRigWith(t, cfg, shimwire.LauncherHelloAck{AgentRuns: true})
	if g.latest.UnsentReports != 1 {
		t.Fatalf("the launcher told %+v, want the report whose answer is {} unsent", g.latest)
	}
	holds, unread, err := SavedHolds(cfg.StateHome)
	held := "tester/" + agentSavedDir + "/r1.json"
	if err != nil || len(holds) != 0 || !slices.Equal(unread, []string{held}) {
		t.Fatalf("the actor link's list before the receipt = %+v, %q, %v; want %s held as unread", holds, unread, err, held)
	}
	close(told)
	if state, ok := g.next().(shimwire.LauncherState); !ok || state.UnsentReports != 0 {
		t.Fatalf("after Dispatch's receipt the launcher told %+v, want no report that waits", state)
	}
	if got := board.reports(); !slices.Equal(got, []string{reportOnBoard}) {
		t.Errorf("Dispatch got %q, want the saved report once", got)
	}
	kept, err := answerOnDisk(cfg, "tester")
	if err != nil || kept.Status != http.StatusOK || kept.Body != receiptOfLeft || kept.At.IsZero() {
		t.Fatalf("the answer on the disk is %+v, %v; want Dispatch's receipt with its clock in place of the {}", kept, err)
	}
	holds, unread, err = SavedHolds(cfg.StateHome)
	if err != nil || len(holds) != 0 || len(unread) != 0 {
		t.Fatalf("the actor link's list after the receipt = %+v, %q, %v; want nothing held", holds, unread, err)
	}
}
