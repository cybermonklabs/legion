package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type switchesStandIn struct {
	mu       sync.Mutex
	compared bool
	missing  []string
	revision int64
	since    time.Duration
}

func (s *switchesStandIn) Compared() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.compared
}

func (s *switchesStandIn) Missing(_ string, revision int64, since time.Duration) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revision, s.since = revision, since
	return s.missing
}

func (s *switchesStandIn) say(compared bool, missing ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.compared, s.missing = compared, missing
}

func rowRulesHold(context.Context, pgx.Tx) (string, error) { return "", nil }

func newClickFixture(t *testing.T, options testServerOptions) accessFixture {
	t.Helper()
	options.privateSwitch = true
	if options.rowRules == nil {
		options.rowRules = rowRulesHold
	}
	return newAccessFixture(t, options)
}

func (f accessFixture) click(t *testing.T, version, key, visibility, login string) *httptest.ResponseRecorder {
	t.Helper()
	return f.send(t, http.MethodPut, version+"/projects/"+key+"/access", map[string]any{"visibility": visibility}, login)
}

func (f accessFixture) listChannel(t *testing.T, key, channel string) {
	t.Helper()
	accessWrite(t, f.database, "list "+channel+" on "+key, func(tx pgx.Tx) error {
		_, _, err := access.SetSlackChannels(context.Background(), tx, f.deps.Events, key, []string{channel},
			model.Actor{Kind: "user", ID: accessOwner}, model.ServerViewer)
		return err
	})
}

type switchRows struct {
	visibility string
	events     int64
	switches   []string
}

func (f accessFixture) switchRows(t *testing.T, key string) switchRows {
	t.Helper()
	rows := switchRows{events: countRows(t, f.database, `select count(*) from events where project_key = $1`, key)}
	if err := f.database.Pool.QueryRow(context.Background(), `
		select visibility, array(select state from project_privacy_preparations where project_key = key order by revision)
		from projects where key = $1`, key).Scan(&rows.visibility, &rows.switches); err != nil {
		t.Fatal(err)
	}
	return rows
}

func (rows switchRows) same(other switchRows) bool {
	return rows.visibility == other.visibility && rows.events == other.events && slices.Equal(rows.switches, other.switches)
}

func TestARefusedClickSaysWhyAndWritesNothing(t *testing.T) {
	t.Parallel()
	const channel = "C0123456789"
	for _, refused := range []struct {
		name    string
		options projectsTestOptions
		login   string
		code    apicode.Code
		says    string
	}{
		{name: "a person who is not the owner", options: projectsTestOptions{privateSwitch: true, rowRules: rowRulesHold},
			login: accessFull, code: apicode.ProjectOwnerRequired, says: "only the project's owner"},
		{name: "the feature off", options: projectsTestOptions{rowRules: rowRulesHold},
			login: accessOwner, code: apicode.PrivateSwitchUnavailable, says: "not turned on"},
		{name: "no row rules", options: projectsTestOptions{privateSwitch: true},
			login: accessOwner, code: apicode.PrivateSwitchRowRules, says: "row rules are off"},
		{name: "a table without its rule", options: projectsTestOptions{privateSwitch: true,
			rowRules: func(context.Context, pgx.Tx) (string, error) { return "the table messages has no row rule", nil }},
			login: accessOwner, code: apicode.PrivateSwitchRowRules, says: "the table messages has no row rule"},
		{name: "a Slack channel of another private project", options: projectsTestOptions{privateSwitch: true, rowRules: rowRulesHold},
			login: accessOwner, code: apicode.PrivateSwitchSlackChannel, says: channel},
	} {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			f := newAccessFixture(t, testServerOptions{projectsTestOptions: refused.options})
			f.project(t, "CLICKED")
			if refused.code == apicode.PrivateSwitchSlackChannel {
				f.project(t, "HOLDER")
				f.listChannel(t, "HOLDER", channel)
				f.listChannel(t, "CLICKED", channel)
				f.makePrivate(t, "HOLDER")
			}
			before := f.switchRows(t, "CLICKED")
			for _, version := range []string{"/api/v1", "/api/v2"} {
				response := f.click(t, version, "CLICKED", model.ProjectPrivate, refused.login)
				wantAccess(t, version+" the click", response, refused.code.Status(), refused.code)
				if said := gateRefusalOf(response).Error; !strings.Contains(said, refused.says) || strings.Contains(said, "HOLDER") {
					t.Errorf("%s refuses the click with %q, want %q and no other project's name", version, said, refused.says)
				}
			}
			if after := f.switchRows(t, "CLICKED"); !after.same(before) {
				t.Errorf("the refused clicks left %+v, want %+v", after, before)
			}
		})
	}
}

func TestTheNewestClickCountsAndARepeatedOneChangesNothing(t *testing.T) {
	t.Parallel()
	switches := &switchesStandIn{compared: true}
	f := newClickFixture(t, testServerOptions{projectsTestOptions: projectsTestOptions{privateSwitches: switches}})
	issue := f.project(t, "CLICKED")
	reads := func(login string) int { return f.send(t, http.MethodGet, "/api/v2/issues/"+issue, nil, login).Code }
	clicked := f.click(t, "/api/v2", "CLICKED", model.ProjectPrivate, accessOwner)
	wantAccess(t, "the owner's click", clicked, http.StatusOK, apicode.Code{})
	first := decodeBody[model.ProjectAccess](t, clicked)
	if first.Visibility != model.ProjectPrivate || first.Closing == nil || first.Closing.ClickedAt == nil || len(first.Closing.Missing) != 0 {
		t.Fatalf("the answer to the click = %+v (closing %+v), want private and closing, waiting for no name", first, first.Closing)
	}
	if outsider, owner := reads(accessFull), reads(accessOwner); outsider != http.StatusNotFound || owner != http.StatusOK {
		t.Errorf("after the click an outsider reads the issue %d and the owner %d, want 404 and 200", outsider, owner)
	}
	after := f.switchRows(t, "CLICKED")
	if !slices.Equal(after.switches, []string{"preparing"}) {
		t.Fatalf("the click left the switches %v, want one preparing", after.switches)
	}
	again := decodeBody[model.ProjectAccess](t, f.click(t, "/api/v1", "CLICKED", model.ProjectPrivate, accessAdmin))
	if again.Closing == nil || again.Closing.ClickedAt == nil || !again.Closing.ClickedAt.Equal(*first.Closing.ClickedAt) {
		t.Errorf("a second click answers closing %+v, want the first click's time %s", again.Closing, first.Closing.ClickedAt)
	}
	if now := f.switchRows(t, "CLICKED"); !now.same(after) {
		t.Errorf("a second click left %+v, want %+v", now, after)
	}
	opened := decodeBody[model.ProjectAccess](t, f.click(t, "/api/v2", "CLICKED", model.ProjectPublic, accessOwner))
	if opened.Visibility != model.ProjectPublic || opened.Closing != nil || reads(accessFull) != http.StatusOK {
		t.Errorf("turning it off answers %+v (closing %+v), want public at once", opened, opened.Closing)
	}
	after = f.switchRows(t, "CLICKED")
	if !slices.Equal(after.switches, []string{"preparing", "cancelled"}) {
		t.Errorf("turning it off left the switches %v, want the click cancelled", after.switches)
	}
	wantAccess(t, "a second click on public", f.click(t, "/api/v2", "CLICKED", model.ProjectPublic, accessOwner), http.StatusOK, apicode.Code{})
	if now := f.switchRows(t, "CLICKED"); !now.same(after) {
		t.Errorf("a second click on public left %+v, want %+v", now, after)
	}
	wantAccess(t, "a new click on private", f.click(t, "/api/v2", "CLICKED", model.ProjectPrivate, accessOwner), http.StatusOK, apicode.Code{})
	var newest int64
	if err := f.database.Pool.QueryRow(t.Context(), `
		select max(revision) from project_privacy_preparations where project_key = 'CLICKED'`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	switches.mu.Lock()
	asked := switches.revision
	switches.mu.Unlock()
	if asked != newest {
		t.Errorf("what the new click waits for was asked of the switch %d, want its own, %d", asked, newest)
	}
}

func TestClosingStandsUntilTheSwitchHasEndedAndTheListIsCompared(t *testing.T) {
	t.Parallel()
	switches := &switchesStandIn{}
	f := newAccessFixture(t, testServerOptions{projectsTestOptions: projectsTestOptions{privateSwitches: switches}})
	f.project(t, "GOING")
	accessWrite(t, f.database, "list GOING's readers", func(tx pgx.Tx) error {
		for _, person := range []string{accessFull, accessRestricted} {
			if _, _, err := access.AddPrincipal(t.Context(), tx, f.deps.Events, "GOING", "person", person, model.Actor{Kind: "user", ID: accessOwner}); err != nil {
				return err
			}
		}
		return nil
	})
	answers := func(t *testing.T) map[string]*model.ProjectClosing {
		t.Helper()
		answered := map[string]*model.ProjectClosing{}
		for _, version := range []string{"/api/v1", "/api/v2"} {
			path := version + "/projects/GOING/access"
			for name, response := range map[string]*httptest.ResponseRecorder{
				"the owner's read":          f.send(t, http.MethodGet, path, nil, accessOwner),
				"an administrator's read":   f.send(t, http.MethodGet, path, nil, accessAdmin),
				"the limited member's read": f.send(t, http.MethodGet, path, nil, accessRestricted),
				"a transfer to the owner":   f.send(t, http.MethodPut, path, map[string]any{"owner": accessOwner}, accessOwner),
				"a person added":            f.send(t, http.MethodPut, path+"/persons/"+accessFull, nil, accessOwner),
				"a person taken off":        f.send(t, http.MethodDelete, path+"/persons/nobody@example.com", nil, accessOwner),
			} {
				wantAccess(t, version+" "+name, response, http.StatusOK, apicode.Code{})
				answered[version+" "+name] = decodeBody[model.ProjectAccess](t, response).Closing
			}
		}
		return answered
	}
	want := func(t *testing.T, clicked *time.Time, missing ...string) {
		t.Helper()
		for name, closing := range answers(t) {
			switch {
			case closing == nil:
				t.Errorf("%s has no closing, want one that waits for %v", name, missing)
			case !slices.Equal(closing.Missing, missing):
				t.Errorf("%s waits for %v, want %v", name, closing.Missing, missing)
			case (closing.ClickedAt == nil) != (clicked == nil) || clicked != nil && !closing.ClickedAt.Equal(*clicked):
				t.Errorf("%s was clicked at %v, want %v", name, closing.ClickedAt, clicked)
			}
		}
	}
	wantNone := func(t *testing.T) {
		t.Helper()
		for name, closing := range answers(t) {
			if closing != nil {
				t.Errorf("%s has closing %+v, want none", name, closing)
			}
		}
	}
	wantNone(t)

	f.makePrivate(t, "GOING")
	seedExec(t, f.database, "age GOING's click", `update project_privacy_preparations set asked_at = asked_at - interval '29 minutes'`)
	var clicked time.Time
	var revision int64
	if err := f.database.Pool.QueryRow(t.Context(), `
		select asked_at, revision from project_privacy_preparations where project_key = 'GOING'`).Scan(&clicked, &revision); err != nil {
		t.Fatal(err)
	}
	want(t, &clicked)
	switches.mu.Lock()
	since := switches.since
	switches.mu.Unlock()
	if since < 29*time.Minute || since > time.Hour {
		t.Errorf("what is missing was asked %s after the click, want at least 29 minutes by the database's time", since)
	}
	switches.say(true, "archive", "Dispatch's own check")
	want(t, &clicked, "archive", "Dispatch's own check")

	switches.say(false, "archive")
	seedPrivacyPreparation(t, f, "GOING", "committed", revision+1)
	want(t, &clicked, "Envoy")
	switches.say(true, "archive")
	wantNone(t)

	seedExec(t, f.database, "lose GOING's switches", `delete from project_privacy_preparations`)
	switches.say(true)
	want(t, nil)
}

func TestAClickGoesOnWithoutTheRestrictionsLockWhileAnotherHoldsIt(t *testing.T) {
	t.Parallel()
	f := newClickFixture(t, testServerOptions{})
	f.project(t, "CLICKED")
	ctx := context.Background()
	holder, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, restrictionLock); err != nil {
		t.Fatal(err)
	}
	clicked := time.Now()
	wantAccess(t, "a click while another transaction holds the restriction's lock",
		f.click(t, "/api/v2", "CLICKED", model.ProjectPrivate, accessOwner), http.StatusOK, apicode.Code{})
	if waited := time.Since(clicked); waited < restrictionLockWait {
		t.Errorf("the click went on after %s, want it to wait %s for the restriction's lock", waited, restrictionLockWait)
	}
	if rows := f.switchRows(t, "CLICKED"); rows.visibility != model.ProjectPrivate {
		t.Errorf("the click without the lock left %+v, want the project private", rows)
	}
}

func TestOfTwoClicksThatShareASlackChannelOneIsRefused(t *testing.T) {
	t.Parallel()
	const channel = "C0123456789"
	f := newClickFixture(t, testServerOptions{})
	keys := []string{"LEFT", "RIGHT"}
	for _, key := range keys {
		f.project(t, key)
		f.listChannel(t, key, channel)
	}
	ctx := context.Background()
	holder, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, restrictionLock); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, len(keys))
	for _, key := range keys {
		go func() { answered <- f.click(t, "/api/v2", key, model.ProjectPrivate, accessOwner) }()
	}
	var codes []int
	for range keys {
		answer := testwait.Receive(t, "a click's answer", answered)
		codes = append(codes, answer.Code)
		if answer.Code == http.StatusConflict {
			wantAccess(t, "the click that lost", answer, http.StatusConflict, apicode.PrivateSwitchSlackChannel)
		}
	}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{http.StatusOK, http.StatusConflict}) {
		t.Errorf("two clicks that share a Slack channel answer %v, want one 200 and one 409", codes)
	}
	if private := countRows(t, f.database, `select count(*) from projects where visibility = 'private'`); private != 1 {
		t.Errorf("the two clicks left %d projects private, want one", private)
	}
}

func TestTheRestrictionsLockAndTheRowRulesComeBeforeTheProjectsLock(t *testing.T) {
	t.Parallel()
	judged := make(chan struct{}, 1)
	f := newClickFixture(t, testServerOptions{projectsTestOptions: projectsTestOptions{
		rowRules: func(context.Context, pgx.Tx) (string, error) {
			judged <- struct{}{}
			return "", nil
		},
	}})
	f.project(t, "CLICKED")
	ctx := context.Background()
	holder, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.ProjectOwner("CLICKED")); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- f.click(t, "/api/v2", "CLICKED", model.ProjectPrivate, accessOwner) }()
	waitForDatabaseLocks(t, holder, 1)
	select {
	case <-judged:
	default:
		t.Error("the click waits for the project's lock before judging the row rules")
	}
	var free bool
	if err := f.database.Pool.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext('dispatch-privacy-answer'), 0)`).Scan(&free); err != nil {
		t.Fatal(err)
	}
	if free {
		t.Error("the click waits for the project's lock without the restriction's lock")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	wantAccess(t, "the click once the project's lock is free",
		testwait.Receive(t, "the click's answer", answered), http.StatusOK, apicode.Code{})
}
