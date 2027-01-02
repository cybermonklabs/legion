//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const sightMuteStatusPattern = "/me/inbox/dismissed/{kind}/{id}"

type SightFixture struct {
	Rig                       *BrokerTokenRig
	Seen, Hidden, Empty       apitest.ProjectFixture
	HiddenChild, SeenWaiting  string
	HiddenSession, HiddenFile string
	HiddenHandoff             string
	HiddenLinks               []string
	OwnRuns                   []string
	WalkValues, seenValues    map[string]string
	WalkMarkers               []string
	WalkReadAs                map[string]TourCaller
	RunReport                 SightRunReport
	Planted                   []SightPlanted
	Shown                     []string
	PlantedIDs                map[string][]string
	DriveValues               map[string]string
	WalkCalls                 map[string][]apitest.SightCall
	walked, whilePublic       time.Time
	HiddenAgent, SeenAgent    TourCaller
	SeenMore                  []apitest.ProjectFixture
	RoleHolders               sync.Map
	Typed                     []string
	nobodys, nobodysEach      *strings.Replacer
	nobodysAgents             int
	HiddenNoLonger            func(t *testing.T)
	kinds                     map[string][]string
	t                         *testing.T
	listing                   sync.Once
	table                     []core.ApiRouteForTest
}

// At is a request of a walk over core.RoutesAndEntries for target, an address of route, as a client
// sends it to the fixture's server.
func (f *SightFixture) At(route core.ApiRouteForTest, target string, body any) Asked {
	f.listing.Do(func() { f.table = ServedRoutes(f.Rig.Served) })
	return AtPublicAddress(f.t, f.table, route, target, body)
}

type SightPlanted struct{ Word, What, Where string }

const (
	SightHiddenSessionTitle   = "An agent at work planted05sessiontitle"
	SightHiddenSessionFolder  = "/w/planted05sessionfolder"
	SightHiddenSessionMachine = "planted05sessionmachine"
	SightHiddenAgentSession   = "session-of-control-in-HIDDEN"
	SightHiddenAgentTitle     = "An agent of the member planted90sessiontitle"
	SightHiddenAgentFolder    = "/w/planted90sessionfolder"
	SightHiddenAgentMachine   = "planted90sessionmachine"
	SightSeenAgentSession     = "session-of-control-in-SEEN"
)

func (f *SightFixture) Plant(word, what, where string) string {
	f.Planted = append(f.Planted, SightPlanted{Word: word, What: what, Where: where})
	f.WalkMarkers = append(f.WalkMarkers, word)
	return " Hidden words " + word
}

func (f *SightFixture) show(word, _, _ string) string {
	word = "shown" + strings.TrimPrefix(word, "planted")
	f.Shown = append(f.Shown, word)
	return " Visible words " + word
}

func (f *SightFixture) PlantOf(kind, word, what, where string) string {
	if f.kinds == nil {
		f.kinds = map[string][]string{}
	}
	f.kinds[kind] = append(f.kinds[kind], word)
	return f.Plant(word, what, where)
}

// HiddenAgents is each hidden agent of the fixture. OfKind leaves out of its agents those that did nothing on a visible thing.
func (f *SightFixture) HiddenAgents() []string {
	return append([]string{f.HiddenSession}, f.PlantedIDs["session"]...)
}

func (f *SightFixture) OfKind(kind string) []string {
	values := f.kinds[kind]
	switch kind {
	case "agent", "collaborator":
		values = slices.DeleteFunc(f.HiddenAgents(), func(id string) bool { return slices.Contains(f.PlantedIDs["unmet"], id) })
	case "item":
		agents := f.HiddenAgents()
		_, ids := f.hiddenIDs()
		for _, marker := range f.WalkMarkers {
			if uuid.Validate(marker) == nil {
				ids = append(ids, marker)
			}
		}
		values = slices.DeleteFunc(ids, func(id string) bool { return slices.Contains(agents, id) })
	case "broadcast", "definition":
		values = append([]string{f.DriveValues[kind]}, f.PlantedIDs[kind]...)
	}
	return slices.DeleteFunc(slices.Clone(values), func(value string) bool { return value == "" })
}

type SightRunReport struct {
	Worker, Outsider TourCaller
	Receipt          report.Receipt
	Launch           SightLaunch
}

// sightLaunch is a confirmed launch whose attempt holds no report. A launch whose attempt holds a
// report is no longer current (authorizeTaskLaunch), so the launch row reads this one.
type SightLaunch struct {
	Run    string
	Worker TourCaller
}

func NewSightFixture(t *testing.T) *SightFixture {
	t.Helper()
	return NewSightFixtureServing(t, nil)
}

func NewSightFixtureServing(t *testing.T, register RegisterServer) *SightFixture {
	t.Helper()
	return SightFixtureOn(t, NewBrokerTokenRigOn(t, TestServerOptions{TestHooks: true, Register: register}), nil)
}

func SightFixtureOn(t *testing.T, rig *BrokerTokenRig, seed func(*SightFixture)) *SightFixture {
	t.Helper()
	return sightFixtureOn(t, rig, seed, true)
}

// SightFixtureWhilePublicOn holds the world of SightFixtureOn but for one thing: HIDDEN never turns
// private. It keeps its list, which names the member, so no project is private, and of the
// people only a limited member who is not on that list may not see it.
func SightFixtureWhilePublicOn(t *testing.T, rig *BrokerTokenRig, seed func(*SightFixture)) *SightFixture {
	t.Helper()
	return sightFixtureOn(t, rig, seed, false)
}

func sightFixtureOn(t *testing.T, rig *BrokerTokenRig, seed func(*SightFixture), private bool) *SightFixture {
	t.Helper()
	fixture := &SightFixture{t: t, Rig: rig, HiddenSession: apitest.SightHiddenSession, WalkValues: map[string]string{}, seenValues: map[string]string{},
		PlantedIDs: map[string][]string{}, DriveValues: map[string]string{}, WalkCalls: map[string][]apitest.SightCall{}}
	plant := func(string, string, string) string { return "" }
	show := plant
	file := "HIDDEN.png"
	if seed != nil {
		plant, show = fixture.Plant, fixture.show
		file = "HIDDEN planted04file.png"
		fixture.Plant("planted04file", "the name of a file of the hidden agent's conversation", "artifacts, session "+apitest.SightHiddenSession)
		SeedMember(t, rig.Database, rig.Deps, apitest.SightOutsider, "full", "")
		SeedMember(t, rig.Database, rig.Deps, apitest.SightControl, "full", "")
	}
	fixture.Seen = seedProjectWith(t, rig, apitest.SightSeen, "Seen", show)
	fixture.Hidden = seedCheckResultWith(t, rig, seedProjectWith(t, rig, apitest.SightHidden, "Hidden", plant), plant)
	fixture.HiddenChild = apitest.CreatedIssue(t, "file HIDDEN's child of SEEN's issue", rig.AsPerson(t, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": apitest.SightHidden, "title": "A HIDDEN child" + plant("planted11child", "the title of a hidden child of a visible issue", "a HIDDEN issue under SEEN's first issue"), "parent": fixture.Seen.Issue, "force": true})).Key
	fixture.SeenWaiting = apitest.CreatedIssue(t, "file SEEN's issue blocked by HIDDEN's", rig.AsPerson(t, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Waiting on another", "blocked_by": []string{fixture.Hidden.Issue}, "force": true})).Key
	apitest.SeedExec(t, rig.Database, "label HIDDEN's issue", `update issues set labels = array['HIDDEN''s label'] where key = $1`, fixture.Hidden.Issue)
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'hidden-png', $2, 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, apitest.SightHiddenSession, file).Scan(&fixture.HiddenFile); err != nil {
		t.Fatalf("store HIDDEN's session's file: %v", err)
	}
	apitest.SeedExec(t, rig.Database, "place the session in HIDDEN", `insert into session_projects (session_id, project_key) values ($1, $2)`,
		apitest.SightHiddenSession, apitest.SightHidden)
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	apitest.SeedExec(t, rig.Database, "turn a check-in on for HIDDEN's comment", `insert into check_ins
		(issue_key, thread_id, owner_login, session_id, prompt, interval_hours, state, anchor_at, created_at, updated_at)
		values ($1, $2, 'alice', $3, 'Report here.', 2, 'active', now(), now(), now())`, fixture.Hidden.Issue, fixture.Hidden.Comment, apitest.SightHiddenSession)
	if seed != nil {
		seed(fixture)
		fixture.whilePublic = time.Now().UTC()
	}
	ctx := context.Background()
	by := model.Actor{Kind: "user", ID: "alice"}
	if private {
		apitest.AccessWrite(t, rig.Database, "make HIDDEN private", func(tx pgx.Tx) error {
			if _, _, err := access.SetOwner(ctx, tx, rig.Deps.Events, apitest.SightHidden, "alice", by); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(ctx, tx, rig.Deps.Events, apitest.SightHidden, model.ProjectPrivate, by)
			return err
		})
	}
	SeedMember(t, rig.Database, rig.Deps, apitest.SightControl, "full", apitest.SightHidden)
	SeedMember(t, rig.Database, rig.Deps, apitest.SightOutsider, "full", "")
	SeedMember(t, rig.Database, rig.Deps, apitest.SightRestricted, "restricted", apitest.SightSeen)
	fixture.HiddenNoLonger = func(t *testing.T) {
		t.Helper()
		apitest.AccessWrite(t, rig.Database, "make HIDDEN public", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(ctx, tx, rig.Deps.Events, apitest.SightHidden, model.ProjectPublic, by)
			return err
		})
	}
	return fixture
}

func (f *SightFixture) Value(route core.ApiRouteForTest, wildcard string, of apitest.ProjectFixture) string {
	if set, held := f.valuesAt(of)[route.Method+" "+route.Pattern+" {"+wildcard+"}"]; held {
		return set
	}
	switch wildcard {
	case "session_id":
		if of.Key == apitest.SightHidden {
			return f.HiddenSession
		}
	case "key":
		if strings.Contains(route.Pattern, "/projects/{key}") {
			return of.Key
		}
		return of.Issue
	case "kind":
		if strings.HasSuffix(route.Pattern, sightMuteStatusPattern) {
			return api.MyReplyKindReplyForTest
		}
	case "id":
		kind := ""
		if route.IDs != nil {
			kind = route.IDs.Kind
		}
		switch {
		case strings.HasSuffix(route.Pattern, sightMuteStatusPattern):
			return of.Comment
		case (route.ProjectOf == core.ProjectPathArtifactForTest || kind == "artifact") && apitest.SightSpecOnly(route.Pattern):
			return f.Lookup(`select id::text from artifacts where issue_key = $1 order by created_at limit 1`, of.Issue)
		case route.ProjectOf == core.ProjectPathArtifactForTest || kind == "artifact":
			return of.Document
		case route.ProjectOf == core.ProjectPathAskForTest || kind == "ask":
			return of.Ask
		case route.ProjectOf == core.ProjectPathCommentForTest || kind == "comment":
			return of.Comment
		case route.ProjectOf == core.ProjectPathMessageForTest || kind == "message":
			return of.Message
		case route.ProjectOf == core.ProjectPathResultForTest:
			return of.Result
		}
	case "slug":
		if strings.Contains(route.Pattern, "/issues/{key}/artifacts/") {
			return f.Lookup(`select slug from artifacts where issue_key = $1 order by created_at limit 1`, of.Issue)
		}
		return f.Lookup(`select slug from artifacts where id::text = $1`, of.Document)
	case "block_id":
		return f.Lookup(`select block_id from document_blocks where artifact_id::text = $1 order by parent_block_id is null, position, block_id limit 1`, of.Document)
	case "number":
		return "1"
	case "phase":
		return apitest.SightHandoffPhase
	case "login":
		return "alice"
	}
	return "x"
}

func (f *SightFixture) Lookup(query, arg string) string {
	var value string
	if err := f.Rig.Database.Pool.QueryRow(context.Background(), query, arg).Scan(&value); err != nil {
		return "x"
	}
	return value
}

func (f *SightFixture) Path(route core.ApiRouteForTest, of apitest.ProjectFixture, short bool) string {
	path := route.Pattern
	for _, name := range core.PatternWildcards(route.Pattern) {
		value := f.Value(route, name, of)
		if short && name == "id" {
			value = apitest.SightPrefix(value)
		}
		path = strings.ReplaceAll(path, "{"+name+"}", value)
		path = strings.ReplaceAll(path, "{"+name+"...}", value)
	}
	return path
}
