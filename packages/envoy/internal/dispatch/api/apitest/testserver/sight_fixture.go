//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type SightFixture struct {
	Rig                       *BrokerTokenRig
	Seen, Hidden, Empty       apitest.ProjectFixture
	HiddenChild, SeenWaiting  string
	HiddenSession, HiddenFile string
	HiddenHandoff             string
	WalkValues, seenValues    map[string]string
	WalkMarkers               []string
	WalkReadAs                map[string]TourCaller
	RunReport                 SightRunReport
	HiddenNoLonger            func(t *testing.T)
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
	fixture := &SightFixture{Rig: rig, HiddenSession: apitest.SightHiddenSession, WalkValues: map[string]string{}, seenValues: map[string]string{}}
	fixture.Seen = SeedProject(t, rig, apitest.SightSeen, "Seen")
	fixture.Hidden = SeedCheckResult(t, rig, SeedProject(t, rig, apitest.SightHidden, "Hidden"))
	fixture.HiddenChild = apitest.CreatedIssue(t, "file HIDDEN's child of SEEN's issue", rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightHidden, "title": "A HIDDEN child", "parent": fixture.Seen.Issue, "force": true})).Key
	fixture.SeenWaiting = apitest.CreatedIssue(t, "file SEEN's issue blocked by HIDDEN's", rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Waiting on another", "blocked_by": []string{fixture.Hidden.Issue}, "force": true})).Key
	apitest.SeedExec(t, rig.Database, "label HIDDEN's issue", `update issues set labels = array['HIDDEN''s label'] where key = $1`, fixture.Hidden.Issue)
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'hidden-png', 'HIDDEN.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, apitest.SightHiddenSession).Scan(&fixture.HiddenFile); err != nil {
		t.Fatalf("store HIDDEN's session's file: %v", err)
	}
	apitest.SeedExec(t, rig.Database, "place the session in HIDDEN", `insert into session_projects (session_id, project_key) values ($1, $2)`,
		apitest.SightHiddenSession, apitest.SightHidden)
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	// A check-in read of HIDDEN's issue or comment then answers something an empty project does not.
	apitest.SeedExec(t, rig.Database, "turn a check-in on for HIDDEN's comment", `insert into check_ins
		(issue_key, thread_id, owner_login, session_id, state, anchor_at, created_at, updated_at)
		values ($1, $2, 'alice', $3, 'active', now(), now(), now())`, fixture.Hidden.Issue, fixture.Hidden.Comment, apitest.SightHiddenSession)
	if seed != nil {
		seed(fixture)
	}
	ctx := context.Background()
	by := model.Actor{Kind: "user", ID: "alice"}
	apitest.AccessWrite(t, rig.Database, "make HIDDEN private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(ctx, tx, rig.Deps.Events, apitest.SightHidden, "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, rig.Deps.Events, apitest.SightHidden, model.ProjectPrivate, by)
		return err
	})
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
		if route.ProjectOf == core.ProjectPathProjectForTest {
			return of.Key
		}
		return of.Issue
	case "id":
		kind := ""
		if route.IDs != nil {
			kind = route.IDs.Kind
		}
		switch {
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
		return f.Lookup(`select block_id from document_blocks where artifact_id::text = $1 order by block_id limit 1`, of.Document)
	case "number":
		return "1"
	case "phase":
		return apitest.SightHandoffPhase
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
