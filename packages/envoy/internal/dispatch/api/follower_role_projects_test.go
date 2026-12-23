package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

func TestControllerClaimCountsLiveAndUnresponsiveHolders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state      string
		handedBack bool
		want       bool
	}{
		{state: "live", want: true},
		{state: "unresponsive", want: true},
		{state: "live", handedBack: true},
		{state: "unresponsive", handedBack: true},
		{state: "gone"},
		{state: "stopped"},
		{state: ""},
	} {
		if got := roleholder.HoldsControllerRole(tc.state, tc.handedBack); got != tc.want {
			t.Errorf("holder state %q, handed back %t: controller claim counts = %t, want %t", tc.state, tc.handedBack, got, tc.want)
		}
	}
}

func TestFollowerRoleReachRequiresEveryImplicatedProject(t *testing.T) {
	t.Parallel()
	const (
		issueRole      = "legion-priv-othr-1-reviewer"
		controllerRole = "legion-ctk-controller"
	)
	f := newFollowerReachFixtureWithRoles(t, false, issueRole, controllerRole)
	seedFollowerRoleProjects(t, f)

	// The issue role names PRIV in its claim and OTHR in its issue key. The controller
	// role names CTK in its claim and both OTHR and PRIV in the configured daemon state.
	viewers := []struct {
		name, actor                 string
		grants                      []string
		claimKey, issue, controller bool
	}{
		{name: "missing PRIV", actor: "without-priv@example.com", grants: []string{"CTK", "OTHR"}},
		{name: "missing OTHR", actor: "without-othr@example.com", grants: []string{"CTK", "PRIV"}, claimKey: true},
		{name: "missing CTK", actor: "without-ctk@example.com", grants: []string{"OTHR", "PRIV"}, claimKey: true, issue: true},
		{name: "sees every implicated project", actor: followerOwner, grants: []string{"CTK", "OTHR"}, claimKey: true, issue: true, controller: true},
	}
	for _, viewer := range viewers {
		for _, project := range viewer.grants {
			seedMember(t, f.database, f.server.deps, viewer.actor, "full", project)
		}
	}

	t.Run("role claim names", func(t *testing.T) {
		for _, tc := range viewers {
			judge, err := f.server.followerRoleJudgeForWriter(t.Context(), model.Actor{Kind: "user", ID: tc.actor}, nil, nil)
			if err != nil || judge == nil {
				t.Fatalf("%s: could not load a restricted role judge: %v", tc.name, err)
			}
			for _, role := range []struct {
				name string
				want bool
			}{
				{issueRole, tc.issue},
				{"PRIV." + issueRole, tc.issue},
				{"OTHR." + issueRole, false},
				{"PRIV.lead-reviewer", tc.claimKey},
				{controllerRole, tc.controller},
				{"legion-nonexistent-controller", true},
			} {
				if got, err := judge(role.name); err != nil || got != role.want {
					t.Errorf("%s: reach of %q = (%t, %v), want (%t, nil)", tc.name, role.name, got, err, role.want)
				}
			}
		}
	})

	t.Run("follower writes and reads", func(t *testing.T) {
		path := f.writePaths()[0]
		for _, session := range []string{privateFollower, publicFollower} {
			f.mustFollow(t, path, session, followerOwner)
		}
		for _, viewer := range viewers {
			for _, target := range []struct {
				session string
				allowed bool
			}{{privateFollower, viewer.issue}, {publicFollower, viewer.controller}} {
				if target.allowed {
					continue
				}
				r := f.change(t, http.MethodDelete, path, target.session, viewer.actor)
				if r.Code != http.StatusNotFound || decodeBody[listenerwire.APIError](t, r).Code != "FOLLOWER_NOT_FOUND" {
					t.Errorf("%s unfollows %s: %d %s; want ordinary absent response", viewer.name, target.session, r.Code, r.Body.String())
				}
			}
		}
		for _, session := range []string{privateFollower, publicFollower} {
			if a, th, adds, removes := f.state(t, session); a != 1 || th != 0 || adds != 1 || removes != 0 {
				t.Errorf("denied unfollows of %s left ask=%d thread=%d adds=%d removes=%d; want the original follow", session, a, th, adds, removes)
			}
		}
		for _, viewer := range viewers {
			var want []string
			if viewer.issue {
				want = append(want, privateFollower)
			}
			if viewer.controller {
				want = append(want, publicFollower)
			}
			if got := f.listed(t, path+"/followers", viewer.actor); !slices.Equal(got, want) {
				t.Errorf("%s lists %v, want %v", viewer.name, got, want)
			}
		}
		for _, session := range []string{privateFollower, publicFollower} {
			r := f.change(t, http.MethodDelete, path, session, followerOwner)
			if r.Code != http.StatusNoContent {
				t.Errorf("authorized unfollow of %s: %d %s", session, r.Code, r.Body.String())
			}
		}
	})
}

func seedFollowerRoleProjects(t *testing.T, f followerReachFixture) {
	t.Helper()
	// Nobody sees SIDE. The all-implicated-projects control still runs the visibility check.
	createTestProject(t, f.handler, "CTK", "SIDE")
	createInteractionIssue(t, f.handler, "OTHR", "Cross-project claim", "before")
	ctx := t.Context()
	by := model.Actor{Kind: "user", ID: "alice"}
	for _, key := range []string{"OTHR", "CTK", "SIDE"} {
		accessWrite(t, f.database, "make "+key+" private", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(ctx, tx, f.server.deps.Events, key, model.ProjectPrivate, by)
			return err
		})
	}
	// The production Legion state reader normalizes both daemon names to ctk.
	for _, mapping := range []struct{ key, daemon string }{{"OTHR", "C/TK"}, {"PRIV", "ct\u212a"}} {
		if _, err := legion.PutSettings(ctx, f.database.Pool, mapping.key, "http://localhost/state", by); err != nil {
			t.Fatal(err)
		}
		seedExec(t, f.database, "controller state for "+mapping.key, `
			insert into legion_observations (project, issue_key, field, value)
			values ($1, $2, $3, jsonb_build_object('project', $4::text))`,
			mapping.key, legion.AdmissionKey, legion.FieldSettings, mapping.daemon)
	}
}
