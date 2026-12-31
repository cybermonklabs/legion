package launcher

import (
	"encoding/json"
	"fmt"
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

func savedDir(t *testing.T, rolesDir, slot string) string {
	t.Helper()
	dir := filepath.Join(rolesDir, slot, RoleStateDir, agentSavedDir)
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
	roles := t.TempDir()
	savedAt := time.Date(2026, time.December, 31, 6, 0, 0, 0, time.UTC)
	controller := savedDir(t, roles, "controller")
	writeSaved(t, controller, "held.json", savedReport("held", savedAt))
	writeSaved(t, controller, "answered.json", savedReport("answered", savedAt))
	writeSaved(t, controller, "answered.answer.json", launcherwire.SavedAnswer{Status: 200, Body: "{}"})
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
	writeSaved(t, savedDir(t, roles, "architect"), "second.json", savedReport("second", savedAt.Add(time.Minute)))
	writeSaved(t, savedDir(t, roles, ".pool"), "not-a-role.json", savedReport("not-a-role", savedAt))
	if err := os.MkdirAll(filepath.Join(roles, "tester", RoleStateDir), 0o700); err != nil {
		t.Fatal(err)
	}

	ended := make(chan struct{})
	var holds []shimwire.LauncherSavedHold
	var unread []string
	var err error
	go func() {
		defer close(ended)
		holds, unread, err = SavedHolds(roles)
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
	unreadDir := "controller/" + RoleStateDir + "/" + agentSavedDir + "/"
	if wantUnread := []string{unreadDir + "fifo.json", unreadDir + "garbled.json", unreadDir + "linked.json"}; !slices.Equal(unread, wantUnread) {
		t.Errorf("unread = %q, want %q", unread, wantUnread)
	}
}

func TestTheSavedListResultCutsEachListAndCountsTheRest(t *testing.T) {
	t.Parallel()
	roles := t.TempDir()
	dir := savedDir(t, roles, "controller")
	savedAt := time.Date(2026, time.December, 31, 6, 0, 0, 0, time.UTC)
	for i := range shimwire.MaxSavedListEntries + 3 {
		writeSaved(t, dir, fmt.Sprintf("held-%04d.json", i), savedReport(fmt.Sprintf("held-%04d", i), savedAt))
	}
	result := savedListResult("list-1", roles)
	if err := result.Validate(); err != nil {
		t.Fatalf("the result does not validate: %v", err)
	}
	if result.ID != "list-1" || len(result.Holds) != shimwire.MaxSavedListEntries || !strings.Contains(result.Error, "3 more holds") {
		t.Errorf("the result names %q, holds %d entries and says %q; want list-1, %d entries and an error counting 3 more holds",
			result.ID, len(result.Holds), result.Error, shimwire.MaxSavedListEntries)
	}
	control := savedListResult("list-2", t.TempDir())
	if control.Error != "" || len(control.Holds) != 0 || len(control.Unread) != 0 {
		t.Errorf("control: the result for roles with no saved directory is %+v, want empty", control)
	}
}
