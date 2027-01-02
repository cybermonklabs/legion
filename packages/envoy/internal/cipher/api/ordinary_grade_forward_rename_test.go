package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
)

// A forward reads a repository by its scope's name only while GitHub still names the repository ID
// so (forwardToken), as the roster does (readCallerTip): a ticket the roster issued before a
// rename reads nothing under the old name, which another repository can hold now. Two admissions
// of repository 42 (example/grades) get tickets. Control: the first ticket's forward reaches GitHub
// while the name is unchanged. Then GitHub names repository 42 example/renamed, and the second
// ticket forwards a read under example/grades. The test wants no GitHub request under the old name.
// The next roster, which checks the name, lists neither admission: that is the control that the
// fixture's rename is seen. Every name and address here is invented.
func TestOrdinaryGradeForwardAfterARenameReadsNothingUnderTheOldName(t *testing.T) {
	t.Parallel()
	var renamed atomic.Bool
	f := newRosterFixture(t, func(sources *OrdinaryGradeSources) {
		sources.RepositoryToken = func(_ context.Context, _, repositoryID int64) (string, string, error) {
			if repositoryID == 42 && renamed.Load() {
				return transportToken, "example/renamed", nil
			}
			return transportToken, rosterRepository(repositoryID), nil
		}
	})
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	first, second := f.admit(t, at, 0), f.admit(t, at, 1)
	f.seedBudget(t, 6000)
	answers := make(map[string]string)
	activityOf := make(map[string]string)
	for _, a := range []ordinarygrade.InstallAdmission{first, second} {
		install := a.Install
		answers["/repos/example/grades/git/ref/heads/"+strings.TrimPrefix(install.Ref, "refs/heads/")] =
			fmt.Sprintf(`{"ref":%q,"object":{"type":"commit","sha":%q}}`, install.Ref, install.Push.After)
		activity := "/repos/example/grades/activity?ref=" + install.Ref + "&per_page=100"
		activityOf[a.AdmissionID] = activity
		answers[activity] = fmt.Sprintf(`[{"id":%d,"repository_id":42,"ref":%q,"before":%q,"after":%q,"activity_type":"push","timestamp":%q}]`,
			install.Push.EventID, install.Ref, install.Push.Before, install.Push.After, install.Push.Timestamp)
	}
	f.upstream = func(uri string) (int, string) {
		if body, ok := answers[uri]; ok {
			return http.StatusOK, body
		}
		return http.StatusNotFound, ""
	}
	roster, _ := f.roster(t)
	tickets := make(map[string]string)
	for _, row := range roster.Rows {
		tickets[row.AdmissionID] = row.ReadID
	}
	if len(roster.Rows) != 2 || tickets[first.AdmissionID] == "" || tickets[second.AdmissionID] == "" {
		t.Fatalf("roster = %+v; want a row with a ticket for each of %s and %s", roster, first.AdmissionID, second.AdmissionID)
	}
	forward := func(a ordinarygrade.InstallAdmission) *httptest.ResponseRecorder {
		t.Helper()
		return f.do(t, http.MethodGet, rosterInstalls+"/"+a.AdmissionID+"/observations/"+tickets[a.AdmissionID]+"/github"+activityOf[a.AdmissionID], nil)
	}

	// Control: before the rename, the first ticket's forward reaches GitHub.
	calls := len(f.callsSince(0))
	if out := forward(first); out.Code != http.StatusOK || len(f.callsSince(calls)) == 0 {
		t.Fatalf("forward before the rename = %d %s, GitHub requests %v; want 200 from GitHub", out.Code, out.Body, f.callsSince(calls))
	}

	renamed.Store(true)
	calls = len(f.callsSince(0))
	out := forward(second)
	if sent := f.callsSince(calls); len(sent) != 0 || out.Code == http.StatusOK {
		t.Errorf("forward of a ticket issued before GitHub renamed repository 42 to example/renamed = %d, GitHub requests %v; want no read under the old name example/grades",
			out.Code, sent)
	}

	// Control: the roster sees the rename and lists neither admission.
	next, _ := f.roster(t)
	if len(next.Rows) != 0 || !next.PendingEvidenceUnavailable {
		t.Errorf("roster after the rename = %d rows, flag %t; want no row and the flag", len(next.Rows), next.PendingEvidenceUnavailable)
	}
}
