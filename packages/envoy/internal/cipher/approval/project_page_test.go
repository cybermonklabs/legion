package approval_test

import (
	"context"
	"crypto/ecdsa"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/accesscount"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const privProject = "PRIV"

func projectRig(t *testing.T, profiles ...string) (*rig, *projectaccesstest.Server) {
	t.Helper()
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		privProject: {Visibility: "private", Owner: ada, Listed: []string{ben}},
	}, nil)
	tagged := func(name, owner string) memory.Secret {
		s := policytest.Secret(name, owner, policy.TierHuman, strings.ToLower(name)+"-v1")
		s.Tags[policy.TagProject] = privProject
		return s
	}
	r := newRig(t, func(s *rigSetup) {
		s.secrets = []memory.Secret{tagged("PRIV_SECRET", ada), tagged("PRIV_SHARED", policy.OwnerShared)}
		s.projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
		if len(profiles) > 0 {
			s.profiles = policytest.KindsFile(profiles...)
		}
	})
	return r, dispatch
}

func (r *rig) nameProjects(t *testing.T, enrollmentID string, projects ...string) {
	t.Helper()
	if _, err := r.st.Pool.Exec(t.Context(), `update enrollments set projects=$2 where id=$1`, enrollmentID, projects); err != nil {
		t.Fatalf("name the session's projects: %v", err)
	}
}

func (r *rig) requestSignedElsewhere(t *testing.T, enrollmentID string, key *ecdsa.PrivateKey, reason string, names ...string) string {
	t.Helper()
	const elsewhere = "https://the-old-public-url.example"
	details := make([]record.AuthorizationDetail, len(names))
	for i, n := range names {
		details[i] = record.AuthorizationDetail{Type: record.KindAgentSecret, Identifier: n, Actions: []string{"inject"}}
	}
	compact, err := record.Sign(key, elsewhere, details, reason, "", nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	current := r.machine.Audience
	r.machine.Audience = elsewhere
	subject, live, err := r.enrollments.Lookup(t.Context(), enrollmentID)
	if err != nil || !live {
		t.Fatalf("read the requesting enrollment: live %t, %v", live, err)
	}
	principal := r.machine.ProvedSession(proof.Subject{EnrollmentID: enrollmentID, Enrollment: subject})
	created, err := r.machine.Create(t.Context(), principal, compact, "")
	r.machine.Audience = current
	if err != nil || created.RecordID == nil || created.State != "pending" {
		t.Fatalf("Create under %s = %+v, %v; want a pending request on a record", elsewhere, created, err)
	}
	return *created.RecordID
}

// If this test fails because it is brittle, delete it.
func TestTheApprovalPageShowsAPrivateSecretsProject(t *testing.T) {
	r, _ := projectRig(t)
	enrollmentID, key := r.benSession(t, "ben-priv-box")
	r.nameProjects(t, enrollmentID, privProject)
	p := r.request(t, enrollmentID, key, "deploy PRIV", nil, "", "PRIV_SECRET")

	b := r.browser(t)
	b.SignIn(t, p.recordID, person(ada))
	got := pageText(t, b.Page(t, p.recordID).Body)
	for _, want := range []string{
		"Project of PRIV_SECRET PRIV, private, which the session names",
		"Projects the session names PRIV",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the page of %s does not say %q:\n%s", p.recordID, want, got)
		}
	}
}

// countedLossReads is a store that counts the reads of the counts of losses that requests make.
type countedLossReads struct {
	*store.Store
	counts atomic.Int64
}

func (c *countedLossReads) AccessCounts(ctx context.Context, names []accesscount.Name) (accesscount.Counts, error) {
	c.counts.Add(1)
	return c.Store.AccessCounts(ctx, names)
}

// TestFurtherRequestsCostThePageNoReadOfTheCountsOfLosses counts three reads for each page: one before the
// reader's member kind is asked, which comes before any record is read, one for the project of the page's own
// request, and one before the page is written.
func TestFurtherRequestsCostThePageNoReadOfTheCountsOfLosses(t *testing.T) {
	t.Parallel()
	r, _ := projectRig(t)
	kept := &countedLossReads{Store: r.st}
	r.machine.Projects.(*projectaccess.Client).Keep(kept, nil, nil)
	asks := func(host string) string {
		enrollmentID, key := r.benSession(t, host)
		r.nameProjects(t, enrollmentID, privProject)
		return r.request(t, enrollmentID, key, "deploy PRIV from "+host, nil, "", "PRIV_SECRET").recordID
	}
	own := asks("ben-own-box")
	b := r.browser(t)
	b.SignIn(t, own, person(ada))
	opens := func(shown ...string) int64 {
		t.Helper()
		before := kept.counts.Load()
		page := b.Page(t, own).Body
		for _, id := range shown {
			if !strings.Contains(page, id) {
				t.Errorf("the page does not show the further request %s", id)
			}
		}
		return kept.counts.Load() - before
	}
	const reads = 3
	alone := opens()
	if with := opens(asks("ben-second-box"), asks("ben-third-box"), asks("ben-fourth-box")); alone != reads || with != reads {
		t.Errorf("the page read the counts of losses %d times for its own request, and %d times with three further ones; want %d each time", alone, with, reads)
	}
}

// TestAPageShowsNothingThatItsReaderLosesWhileItIsRead is a page of ada's with two outcomes, of a request of
// PRIV and then of one of SIDE. The loss comes while Dispatch answers for SIDE, when the broker has just
// remembered that she may see PRIV. A further request of PRIV waits that no page has shown her.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAPageShowsNothingThatItsReaderLosesWhileItIsRead(t *testing.T) {
	const sideProject = "SIDE"
	for _, row := range []struct {
		name      string
		ownOfPriv bool
		limited   bool
		losses    int64
		status    int
		says      string
	}{
		{name: "a further request that she never saw", losses: 1, status: http.StatusOK, says: "TEST_SECRET: still pending; it was not decided."},
		{name: "the request that the page is for", ownOfPriv: true, losses: 1, status: http.StatusNotFound, says: "The secrets broker has no credential request"},
		{name: "she becomes a restricted member", limited: true, losses: 1, status: http.StatusForbidden, says: "so this page shows you no secret request."},
		{name: "a loss each time that the page is read", losses: 2, status: http.StatusServiceUnavailable, says: "The secrets broker could not read the request just now. Try again shortly."},
	} {
		t.Run(row.name, func(t *testing.T) {
			capture := &logtest.Recorder{}
			logtest.SetDefault(t, capture)
			r, dispatch := projectRig(t)
			dispatch.SetRow(sideProject, projectaccesstest.Row{Visibility: "private", Owner: ada, Listed: []string{ben}})
			asks := func(host, reason, secret string, projects ...string) string {
				t.Helper()
				enrollmentID, key := r.benSession(t, host)
				if len(projects) > 0 {
					r.nameProjects(t, enrollmentID, projects...)
				}
				return r.request(t, enrollmentID, key, reason, nil, "", secret).recordID
			}
			plain := asks("ben-plain-box", "rotate the second key", "SECOND_SECRET")
			b := r.browser(t)
			b.SignIn(t, plain, person(ada))
			own := plain
			if row.ownOfPriv {
				own = asks("ben-own-box", "deploy PRIV first", "PRIV_SECRET", privProject)
			}
			ofPriv := asks("ben-priv-box", "deploy PRIV", "PRIV_SECRET", privProject)
			ofSide := asks("ben-side-box", "SIDE-1: rotate the test key", "TEST_SECRET", sideProject)
			unseen := asks("ben-unseen-box", "deploy PRIV again", "PRIV_SECRET", privProject)

			client := projectaccess.New(dispatch.URL, dispatch.Account, nil)
			client.Keep(r.st, nil, nil)
			r.machine.Projects = client
			var lost atomic.Int64
			var loses func()
			loses = func() {
				if lost.Add(1) < row.losses {
					dispatch.WhileOnItsWay(sideProject, loses)
				}
				loss := wire.AccessLoss{ID: uuid.NewString(), Person: ada, Limited: row.limited, RecordedAt: time.Now()}
				if row.limited {
					dispatch.SetMemberKind(ada, projectaccess.MemberRestricted)
				} else {
					loss.Project = privProject
					dispatch.SetRow(privProject, projectaccesstest.Row{Visibility: "private", Owner: ben})
				}
				if err := oauthstore.New(r.st.Pool).EndLost(context.WithoutCancel(t.Context()), []wire.AccessLoss{loss}); err != nil {
					t.Errorf("EndLost at the other copy: %v", err)
				}
			}
			dispatch.WhileOnItsWay(sideProject, loses)

			page := b.Get(t, "/approve/"+own+"?decided="+ofPriv+","+ofSide)
			text := pageText(t, page.Body)
			if page.Status != row.status || strings.Count(text, row.says) != 1 {
				t.Errorf("the page = %d; want %d saying %q once:\n%s", page.Status, row.status, row.says, text)
			}
			if strings.Contains(text, privProject) || strings.Contains(page.Body, unseen) {
				t.Errorf("the page shows a request of PRIV after the loss (the one that ada never saw is %s):\n%s", unseen, text)
			}
			if _, label := approveAll(t, page.Body); row.status == http.StatusOK && label != "Approve all 2 shown" {
				t.Errorf("the page offers %q; want its own request and the one of SIDE, each once", label)
			}
			if got := lost.Load(); got != row.losses {
				t.Fatalf("%d losses came while the page was read, want %d: the test is blind", got, row.losses)
			}
			requireNoErrorLine(t, "a page overtaken by a loss", capture.Records())
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAPrivateProjectsProfileIsShownAndHiddenAsItsSource(t *testing.T) {
	r, _ := projectRig(t, `{"name": "PRIV_SHARED_READ", "source": "PRIV_SHARED", "proxy": "example"}`)
	enrollmentID, key := r.benSession(t, "ben-profile-box")
	r.nameProjects(t, enrollmentID, privProject)
	profiled := r.request(t, enrollmentID, key, "rotate the shared key", nil, "", "PRIV_SHARED_READ")
	wikiSession, wikiKey := r.benSession(t, "ben-profile-wiki-box")
	visible := r.request(t, wikiSession, wikiKey, "rotate the wiki key", nil, "", "SHARED_SECRET")

	owner := r.browser(t)
	owner.SignIn(t, profiled.recordID, person(ada))
	if got, want := pageText(t, owner.Page(t, profiled.recordID).Body), "Project of PRIV_SHARED_READ PRIV, private, which the session names"; !strings.Contains(got, want) {
		t.Errorf("the page of %s does not say %q:\n%s", profiled.recordID, want, got)
	}

	outsider := r.browser(t)
	outsider.SignIn(t, visible.recordID, person(carol))
	if res := outsider.Get(t, "/approve/"+profiled.recordID); res.Status != http.StatusNotFound || !strings.Contains(pageText(t, res.Body), "No such request") {
		t.Errorf("carol's page of %s = %d:\n%s\nwant the 404 an id no record has", profiled.recordID, res.Status, pageText(t, res.Body))
	}
}

// If this test fails because it is brittle, delete it.
func TestTheApprovalPageOfAnUntaggedRequestAsksOnlyThePersonsMemberKind(t *testing.T) {
	r, dispatch := projectRig(t)
	enrollmentID, key := r.benSession(t, "ben-plain-box")
	p := r.request(t, enrollmentID, key, "deploy the billing service", nil, "", "TEST_SECRET")
	before, projectsBefore := dispatch.Calls(), dispatch.ProjectCalls()

	b := r.browser(t)
	b.SignIn(t, p.recordID, person(ada))
	got := pageText(t, b.Page(t, p.recordID).Body)
	if strings.Contains(got, "Project") {
		t.Errorf("the page of an untagged request prints a project row:\n%s", got)
	}
	if calls := dispatch.Calls() - before; calls != 1 {
		t.Errorf("the page of an untagged request asked Dispatch %d times; want once, the signed-in person's member kind", calls)
	}
	if calls := dispatch.ProjectCalls() - projectsBefore; calls != 0 {
		t.Errorf("the page of an untagged request asked Dispatch's project route %d times; want none", calls)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnOutsiderSeesNoPrivateRequest(t *testing.T) {
	r, _ := projectRig(t)
	enrollmentID, key := r.benSession(t, "ben-shared-box")
	r.nameProjects(t, enrollmentID, privProject)
	tagged := r.request(t, enrollmentID, key, "rotate the shared key", nil, "", "PRIV_SHARED")
	plainSession, plainKey := r.benSession(t, "ben-reason-box")
	reasoned := r.request(t, plainSession, plainKey, "PRIV-12: rotate the shared key", nil, "", "SHARED_SECRET")
	staleSession, staleKey := r.benSession(t, "ben-stale-box")
	stale := pending{recordID: r.requestSignedElsewhere(t, staleSession, staleKey, "PRIV-12: rotate the shared key", "SHARED_SECRET")}
	wikiSession, wikiKey := r.benSession(t, "ben-wiki-box")
	visible := r.request(t, wikiSession, wikiKey, "rotate the wiki key", nil, "", "SHARED_SECRET")

	b := r.browser(t)
	b.SignIn(t, visible.recordID, person(carol))
	for _, hidden := range []pending{tagged, reasoned, stale} {
		if res := b.Get(t, "/approve/"+hidden.recordID); res.Status != http.StatusNotFound || !strings.Contains(pageText(t, res.Body), "No such request") {
			t.Errorf("carol's page of %s = %d:\n%s\nwant the 404 an id no record has", hidden.recordID, res.Status, pageText(t, res.Body))
		}
	}
	page := b.Get(t, "/approve/"+visible.recordID+"?decided="+tagged.recordID+","+reasoned.recordID+","+stale.recordID)
	if page.Status != http.StatusOK {
		t.Fatalf("carol's page of %s = %d", visible.recordID, page.Status)
	}
	for _, hidden := range []pending{tagged, reasoned, stale} {
		if strings.Contains(page.Body, hidden.recordID) {
			t.Errorf("carol's page names %s, a request of PRIV:\n%s", hidden.recordID, page.Body)
		}
	}
	if text := pageText(t, page.Body); strings.Contains(text, "PRIV") {
		t.Errorf("carol's page says PRIV:\n%s", text)
	}
	form := decisionForm(t, page.Body, visible.recordID)
	if form == nil {
		t.Fatalf("carol's page offers no form for %s", visible.recordID)
	}
	form.Set("record", tagged.recordID)
	b.FromPage(t, "/approve", decision(form, "approve"))
	r.requirePending(t, tagged.recordID)

	turnedSession, turnedKey := r.benSession(t, "ben-turned-box")
	turned := r.request(t, turnedSession, turnedKey, "rotate the turned key", nil, "", "SHARED_SECRET")
	turnedForm := decisionForm(t, b.Page(t, turned.recordID).Body, turned.recordID)
	if turnedForm == nil {
		t.Fatalf("carol's page of %s, which touches no private project yet, offers no form", turned.recordID)
	}
	r.nameProjects(t, turnedSession, privProject)
	res := b.FromPage(t, "/approve", decision(turnedForm, "approve"))
	if to := res.Header.Get("Location"); res.Status != http.StatusSeeOther || strings.Contains(to, "&refused=") {
		t.Errorf("carol's Approve of %s once its session names PRIV = %d to %q; want 303 to an address carrying no refusal code", turned.recordID, res.Status, to)
	}
	r.requirePending(t, turned.recordID)

	insider := r.browser(t)
	insider.SignIn(t, tagged.recordID, person(ben))
	for _, shown := range []pending{tagged, reasoned} {
		if res := insider.Get(t, "/approve/"+shown.recordID); res.Status != http.StatusOK {
			t.Errorf("ben's page of %s = %d, want 200: he is on PRIV's list", shown.recordID, res.Status)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestASignInToAHiddenRequestNamesNoApprover(t *testing.T) {
	r, _ := projectRig(t)
	enrollmentID, key := r.benSession(t, "ben-hint-box")
	r.nameProjects(t, enrollmentID, privProject)
	tagged := r.request(t, enrollmentID, key, "deploy PRIV", nil, "", "PRIV_SECRET")
	reasonSession, reasonKey := r.benSession(t, "ben-hint-reason-box")
	reasoned := r.request(t, reasonSession, reasonKey, "PRIV-12: deploy the billing service", nil, "", "TEST_SECRET")
	plainSession, plainKey := r.benSession(t, "ben-hint-plain-box")
	plain := r.request(t, plainSession, plainKey, "deploy the billing service", nil, "", "TEST_SECRET")

	for _, p := range []pending{tagged, reasoned, plain} {
		if auth := r.browser(t).StartSignIn(t, "/approve/"+p.recordID); auth.Query().Has("login_hint") {
			t.Errorf("a signed-out sign-in to %s hints %q; want no login_hint for any record", p.recordID, auth.Query().Get("login_hint"))
		}
	}
	outsider := r.browser(t)
	outsider.SignIn(t, plain.recordID, person(carol))
	for _, hidden := range []pending{tagged, reasoned} {
		res := outsider.Get(t, "/approve/"+hidden.recordID+"?switch=1")
		if res.Status != http.StatusNotFound || !strings.Contains(pageText(t, res.Body), "No such request") || res.Header.Get("Location") != "" {
			t.Errorf("carol's switch to %s, a request of PRIV = %d Location %q:\n%s\nwant the 404 an id no record has, and no sign-in", hidden.recordID, res.Status, res.Header.Get("Location"), pageText(t, res.Body))
		}
	}
	if auth := outsider.StartSignIn(t, "/approve/"+plain.recordID+"?switch=1"); auth.Query().Get("login_hint") != ada {
		t.Errorf("carol's switch to %s, a request of no project, hints %q; want its approver %s", plain.recordID, auth.Query().Get("login_hint"), ada)
	}
}

const unansweredNote = "the secrets broker could not ask Dispatch whether you may see this request, so it shows nothing of it and cannot decide it until Dispatch answers. Try again shortly."

// If this test fails because it is brittle, delete it.
func TestADispatchOutageShowsOnlyItsRequestAsUnavailable(t *testing.T) {
	up := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{}, nil)
	access := &projectaccesstest.Swappable{}
	access.Serve(up)
	r := newRig(t, func(s *rigSetup) { s.projects = access })
	plainSession, plainKey := r.benSession(t, "ben-plain-box")
	plain := r.request(t, plainSession, plainKey, "rotate the wiki key", nil, "", "SHARED_SECRET")
	keyedSession, keyedKey := r.benSession(t, "ben-keyed-box")
	keyed := r.request(t, keyedSession, keyedKey, "INFRA-12: rotate the deploy key", nil, "", "SHARED_SECRET")

	b := r.browser(t)
	b.SignIn(t, plain.recordID, person(ben))
	all, label := approveAll(t, b.Page(t, plain.recordID).Body)
	if label != "Approve all 2 shown" {
		t.Fatalf("ben's page offers %q; want both requests shown while Dispatch answers", label)
	}
	down := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{}, nil)
	down.SetProjectsDown(true)
	access.Serve(down)

	res := b.FromPage(t, "/approve", all)
	if res.Status != http.StatusSeeOther {
		t.Fatalf("approve all while Dispatch is down = %d, want 303:\n%s", res.Status, res.Body)
	}
	if state := r.state(t, plain.recordID); state != "approved" {
		t.Errorf("the request naming no issue = %s, want approved: Dispatch is asked nothing for it", state)
	}
	r.requirePending(t, keyed.recordID)
	landed := b.Get(t, res.Header.Get("Location"))
	text := pageText(t, landed.Body)
	if landed.Status != http.StatusOK || !strings.Contains(text, keyed.recordID+": unavailable: "+unansweredNote) {
		t.Fatalf("the page approve all lands on = %d; want 200 with the INFRA-12 request's outcome %q:\n%s", landed.Status, unansweredNote, text)
	}
	if strings.Contains(text, "INFRA-12") || strings.Contains(text, "rotate the deploy key") {
		t.Errorf("the page shows the reason of a request Dispatch could not answer for:\n%s", text)
	}

	own := b.Get(t, "/approve/"+keyed.recordID)
	text = pageText(t, own.Body)
	if own.Status != http.StatusServiceUnavailable || !strings.Contains(text, "Request "+keyed.recordID) || !strings.Contains(text, "The "+strings.TrimPrefix(unansweredNote, "the ")) {
		t.Fatalf("the INFRA-12 request's page while Dispatch is down = %d; want 503 showing it unavailable:\n%s", own.Status, text)
	}
	if strings.Contains(text, "INFRA-12") || strings.Contains(text, "SHARED_SECRET") || decisionForm(t, own.Body, keyed.recordID) != nil {
		t.Errorf("the INFRA-12 request's page while Dispatch is down shows its names, its reason or a button:\n%s", text)
	}
	if down.Calls() == 0 {
		t.Fatal("the down Dispatch was never asked: the test is blind")
	}

	access.Serve(projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{}, nil))
	if back := b.Page(t, keyed.recordID); back.Status != http.StatusOK || decisionForm(t, back.Body, keyed.recordID) == nil {
		t.Fatalf("the INFRA-12 request's page once Dispatch answers = %d with no button; want it decidable again:\n%s", back.Status, pageText(t, back.Body))
	}
}

// If this test fails because it is brittle, delete it.
func TestADispatchOutageLeavesATaggedRequestUnavailableAndDecidesTheRest(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	up := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		privProject: {Visibility: "private", Owner: ada, Listed: []string{ben}},
	}, nil)
	access := &projectaccesstest.Swappable{}
	access.Serve(up)
	r := newRig(t, func(s *rigSetup) {
		shared := policytest.Secret("PRIV_SHARED", policy.OwnerShared, policy.TierHuman, "priv-shared-not-a-secret")
		shared.Tags[policy.TagProject] = privProject
		s.secrets = []memory.Secret{shared}
		s.projects = access
	})
	plainSession, plainKey := r.benSession(t, "ben-plain-box")
	plain := r.request(t, plainSession, plainKey, "rotate the wiki key", nil, "", "SHARED_SECRET")
	taggedSession, taggedKey := r.benSession(t, "ben-tagged-box")
	r.nameProjects(t, taggedSession, privProject)
	tagged := r.request(t, taggedSession, taggedKey, "rotate the shared key", nil, "", "PRIV_SHARED")

	b := r.browser(t)
	b.SignIn(t, plain.recordID, person(ben))
	all, label := approveAll(t, b.Page(t, plain.recordID).Body)
	if label != "Approve all 2 shown" {
		t.Fatalf("ben's page offers %q; want both requests shown while Dispatch answers", label)
	}
	down := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{}, nil)
	down.SetProjectsDown(true)
	access.Serve(down)
	logged := len(capture.Records())

	res := b.FromPage(t, "/approve", all)
	if res.Status != http.StatusSeeOther {
		t.Errorf("approve all while Dispatch is down = %d, want 303:\n%s", res.Status, pageText(t, res.Body))
	}
	if state := r.state(t, plain.recordID); state != "approved" {
		t.Errorf("the untagged request = %s, want approved: Dispatch is asked nothing for it", state)
	}
	if pending, grants := r.count(t, `select count(*) from requests where record_id = $1 and state = 'pending'`, tagged.recordID), r.grants(t, tagged.recordID); pending != 1 || grants != 0 {
		t.Errorf("the PRIV_SHARED request has %d pending request rows and %d grants; want it still pending with none", pending, grants)
	}
	if res.Status == http.StatusSeeOther {
		landed := b.Get(t, res.Header.Get("Location"))
		if text := pageText(t, landed.Body); landed.Status != http.StatusOK || !strings.Contains(text, tagged.recordID+": unavailable: "+unansweredNote) {
			t.Errorf("the page approve all lands on = %d; want 200 with the PRIV_SHARED request's outcome %q:\n%s", landed.Status, unansweredNote, text)
		}
	}
	if down.Calls() == 0 {
		t.Fatal("the down Dispatch was never asked: the test is blind")
	}
	requireNoErrorLine(t, "approve all while Dispatch is down", capture.Records()[logged:])
}

// If this test fails because it is brittle, delete it.
func TestAnApprovalWhosePersonDispatchCannotReadIsUnavailable(t *testing.T) {
	access := &projectaccesstest.Swappable{}
	up := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{}, nil)
	access.Serve(up)
	r := newRig(t, func(s *rigSetup) { s.projects = access })
	session, key := r.benSession(t, "ben-member-kind-box")
	req := r.request(t, session, key, "rotate the wiki key", nil, "", "SHARED_SECRET")
	b := r.browser(t)
	b.SignIn(t, req.recordID, person(ben))
	form := decisionForm(t, b.Page(t, req.recordID).Body, req.recordID)
	if form == nil {
		t.Fatalf("ben's page for %s offers no decision while Dispatch answers", req.recordID)
	}
	down := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{}, nil)
	down.SetDown(true)
	access.Serve(down)
	var records logtest.Recorder
	logtest.SetDefault(t, &records)

	res := b.FromPage(t, "/approve", decision(form, "approve"))
	to := res.Header.Get("Location")
	if want := "&refused=" + req.recordID + ":error"; res.Status != http.StatusSeeOther || !strings.Contains(to, want) {
		t.Fatalf("approve while Dispatch is down = %d to %q, want 303 carrying %q:\n%s", res.Status, to, want, res.Body)
	}
	r.requirePending(t, req.recordID)
	landed := b.Get(t, to)
	if text := pageText(t, landed.Body); landed.Status != http.StatusServiceUnavailable || !strings.Contains(text, kindUnreadNote) || strings.Contains(text, "SHARED_SECRET") {
		t.Fatalf("the page the approval lands on = %d; want 503 saying %q, and nothing of the request:\n%s", landed.Status, kindUnreadNote, text)
	}
	for _, rec := range records.Records() {
		if rec.Level >= slog.LevelError {
			t.Errorf("the approval wrote the ERROR line %q; want none: Dispatch not answering is no fault of the page's", rec.Message)
		}
	}
	if down.Calls() == 0 {
		t.Fatal("the down Dispatch was never asked: the test is blind")
	}

	access.Serve(up)
	const couldNotDecide = "SHARED_SECRET: still pending; it was not decided: the secrets broker could not decide it. Try again shortly."
	if back := b.Get(t, to); back.Status != http.StatusOK || !strings.Contains(pageText(t, back.Body), couldNotDecide) {
		t.Fatalf("the address the approval landed on, once Dispatch answers = %d; want 200 saying %q:\n%s", back.Status, couldNotDecide, pageText(t, back.Body))
	}
}

type stalledKinds struct {
	answers projectaccess.Access
	stall   atomic.Bool
	asked   chan struct{}
}

func (s *stalledKinds) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	return s.answers.Access(ctx, project, person)
}

func (s *stalledKinds) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	return s.answers.States(ctx, projects)
}

func (s *stalledKinds) MemberKind(ctx context.Context, person string) (string, error) {
	if !s.stall.Load() {
		return s.answers.MemberKind(ctx, person)
	}
	select {
	case s.asked <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return "", ctx.Err()
}

// If this test fails because it is brittle, delete it.
func TestTheApprovalPageReadsTheMemberKindWithinItsBound(t *testing.T) {
	start := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	reads := clocktest.New(start)
	stand := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{}, nil)
	stalled := &stalledKinds{answers: projectaccess.New(stand.URL, stand.Account, nil), asked: make(chan struct{}, 1)}
	r := newRig(t, withPageClock(reads), func(s *rigSetup) { s.projects = stalled })
	session, key := r.benSession(t, "ben-stalled-box")
	req := r.request(t, session, key, "rotate the wiki key", nil, "", "SHARED_SECRET")
	b := r.browser(t)
	b.SignIn(t, req.recordID, person(ben))
	b.Page(t, req.recordID)
	stalled.stall.Store(true)

	get, err := http.NewRequestWithContext(t.Context(), http.MethodGet, r.url+"/approve/"+req.recordID, nil)
	if err != nil {
		t.Fatal(err)
	}
	get.AddCookie(&http.Cookie{Name: "__Host-broker-session", Value: b.Cookie(t, "__Host-broker-session")})
	type opened struct {
		res ciphertest.Response
		err error
	}
	answered := make(chan opened, 1)
	go func() {
		res, err := r.srv.Client().Do(get)
		if err != nil {
			answered <- opened{err: err}
			return
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		answered <- opened{ciphertest.Response{Status: res.StatusCode, Header: res.Header, Body: string(body)}, err}
	}()
	testwait.Receive(t, "ben's member-kind read to reach the Dispatch that does not answer", stalled.asked)
	reads.AwaitArmedAt(t, "the page's member-kind read's bound, projectaccess.RelayedReadBound on the page's clock", start.Add(projectaccess.RelayedReadBound))
	reads.Advance(projectaccess.RelayedReadBound)
	got := testwait.Receive(t, "ben's page, once the page's clock reached his member-kind read's bound", answered)
	if got.err != nil {
		t.Fatalf("GET /approve/%s: %v", req.recordID, got.err)
	}
	checkPageHeaders(t, get, got.res)
	if text := pageText(t, got.res.Body); got.res.Status != http.StatusServiceUnavailable || !strings.Contains(text, kindUnreadNote) {
		t.Fatalf("ben's page while Dispatch does not answer = %d; want 503 saying %q:\n%s", got.res.Status, kindUnreadNote, text)
	}
}

const (
	restrictedNote = "A person Dispatch calls a restricted member is no approver of a secret, and Dispatch calls you one, so this page shows you no secret request."
	kindUnreadNote = "The secrets broker could not ask Dispatch whether you may decide secret requests, so this page shows you none, nor what became of a decision you made. Try again shortly."
)

// If this test fails because it is brittle, delete it.
func TestTheApprovalPageShowsARestrictedMemberNothing(t *testing.T) {
	access := &projectaccesstest.Swappable{}
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{}, nil)
	access.Serve(dispatch)
	r := newRig(t, func(s *rigSetup) { s.projects = access })
	session, key := r.benSession(t, "ben-restricted-box")
	p := r.request(t, session, key, "deploy the billing service", nil, "", "TEST_SECRET")
	b := r.browser(t)
	b.SignIn(t, p.recordID, person(ada))
	form := decisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
	if form == nil {
		t.Fatalf("%s's page for %s offers no decision while Dispatch holds no row for her", ada, p.recordID)
	}
	dispatch.SetMemberKind(ada, projectaccess.MemberRestricted)
	access.Serve(dispatch)

	res := b.FromPage(t, "/approve", decision(form, "approve"))
	to := res.Header.Get("Location")
	if want := "&refused=" + p.recordID + ":restricted"; res.Status != http.StatusSeeOther || !strings.Contains(to, want) {
		t.Fatalf("%s's Approve as a restricted member = %d to %q; want 303 carrying %q", ada, res.Status, to, want)
	}
	r.requirePending(t, p.recordID)
	shows := func(t *testing.T, what, path string, status int, note string) {
		t.Helper()
		got := b.Get(t, path)
		text := pageText(t, got.Body)
		if got.Status != status || !strings.Contains(text, note) || strings.Contains(text, "TEST_SECRET") || decisionForm(t, got.Body, p.recordID) != nil {
			t.Fatalf("%s = %d; want %d saying %q, and nothing of the request:\n%s", what, got.Status, status, note, text)
		}
	}
	shows(t, "the page her approval lands on", to, http.StatusForbidden, restrictedNote)
	shows(t, "the request's page", "/approve/"+p.recordID, http.StatusForbidden, restrictedNote)
	shows(t, "the page of an id no record has", "/approve/"+strings.Repeat("a", 64), http.StatusForbidden, restrictedNote)

	dispatch.SetMemberKind(ada, "guest-of-honour")
	access.Serve(dispatch)
	shows(t, "the request's page while her kind cannot be read", "/approve/"+p.recordID, http.StatusServiceUnavailable, kindUnreadNote)

	dispatch.SetMemberKind(ada, projectaccess.MemberNone)
	access.Serve(dispatch)
	landed := b.Get(t, to)
	const why = "TEST_SECRET: still pending; it was not decided: Dispatch called you a restricted member, who decides no secret request."
	if text := pageText(t, landed.Body); landed.Status != http.StatusOK || !strings.Contains(text, why) || decisionForm(t, landed.Body, p.recordID) == nil {
		t.Fatalf("the address her approval landed on, once Dispatch holds no row for her = %d; want 200 saying %q, and the decision:\n%s", landed.Status, why, text)
	}
}
