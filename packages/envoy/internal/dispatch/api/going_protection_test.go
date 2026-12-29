package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const keepResultProtection = `update check_results set ` + goingCopiedAssignments + ` where id = $1::uuid returning id::text`

// A copyRig holds a check result, which takes copies, and a comment in another project, whose words it copies.
type copyRig struct {
	*privateProjectRig
	issue, result, comment string
}

func newCopyRig(t *testing.T) *copyRig {
	t.Helper()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "The issue that takes the copy", nil)
	uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	recorded := recordResult(t, rig.handler, issue, resultBody("k1", "pass", headCommit, nil))
	requireTaken(t, "record the result", recorded, http.StatusCreated)
	source := rig.issue(t, privateTestProject, "The issue of the source", nil)
	comment := createThreadComment(t, rig.handler, source, map[string]any{"body": "The words that are copied."}, "alice").ID
	return &copyRig{privateProjectRig: rig, issue: issue, result: decodeBody[recordedResult](t, recorded).Result.ID, comment: comment}
}

func (rig *copyRig) results(t *testing.T) string {
	t.Helper()
	answer := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue+"/results", nil, "alice")
	requireTaken(t, "read the results", answer, http.StatusOK)
	return answer.Body.String()
}

// oldSource is the comment as a server that knew no keys left it.
func (rig *copyRig) oldSource(t *testing.T) displaymodel.SearchProtection {
	t.Helper()
	columns := store.RowSecurityClasses.KeyColumns("comments")
	if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		emptied, err := tx.Exec(t.Context(), `update comments set `+strings.Join(columns, " = null, ")+` = null where id = $1::uuid`, rig.comment)
		if err == nil && emptied.RowsAffected() != 1 {
			err = fmt.Errorf("emptied the keys of %d comments, want one", emptied.RowsAffected())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return store.SourceOf("comments", rig.comment, displaymodel.SearchProtection{})
}

// copySources fills the sources and then stores the copy, as every writer of a copy does.
func (rig *copyRig) copySources(ctx context.Context, sources ...displaymodel.SearchProtection) error {
	var protection goingCopyProtection
	for _, source := range sources {
		protection.add(source)
	}
	if err := rig.served.fillGoingSources(ctx, &protection); err != nil {
		return err
	}
	return rig.keep(ctx, protection)
}

func (rig *copyRig) keep(ctx context.Context, protection goingCopyProtection) error {
	return keepGoingCopyProtection(ctx, rig.database.Pool, keepResultProtection, rig.result, protection)
}

func (rig *copyRig) requireCopied(t *testing.T, what string, want ...string) {
	t.Helper()
	var got []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(copied_project_keys, '{}') from check_results where id = $1::uuid`, rig.result).Scan(&got); err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s: the copy names the projects %q, want %q", what, got, want)
	}
}

func requireUnfilledRefusal(t *testing.T, what string, err error) {
	t.Helper()
	var refused *goingUnfilledSources
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "try again") {
		t.Errorf("%s: the copy answers %v, want a refusal that says to try again", what, err)
	}
}

// hiddenRows are the two states in which a row can be hidden from a reader.
var hiddenRows = []struct {
	name string
	hide func(*testing.T, *copyRig)
}{
	{"a project is private", func(t *testing.T, rig *copyRig) { rig.makePrivate(t) }},
	{"a person is limited", func(t *testing.T, rig *copyRig) {
		seedMember(t, rig.database, rig.deps, "carol@example.com", "restricted", brokerTestProject)
	}},
}

// TestACopyTakesTheRealKeysOfASourceWithoutKeys: the control stores the same copy without the fill.
func TestACopyTakesTheRealKeysOfASourceWithoutKeys(t *testing.T) {
	t.Parallel()
	t.Run("everything is public", func(t *testing.T) {
		t.Parallel()
		rig := newCopyRig(t)
		before := rig.results(t)
		source := rig.oldSource(t)
		if !source.Unfilled {
			t.Fatal("the source has its keys, so there is nothing to fill")
		}
		if err := rig.copySources(t.Context(), source); err != nil {
			t.Fatalf("keep the copy: %v", err)
		}
		rig.requireCopied(t, "after the fill", privateTestProject)
		if after := rig.results(t); after != before {
			t.Errorf("the results read %s after the copy, and %s before it", after, before)
		}
	})
	t.Run("control: without the fill", func(t *testing.T) {
		t.Parallel()
		rig := newCopyRig(t)
		if err := rig.keep(t.Context(), goingCopyProtection{unfilled: []displaymodel.SearchProtection{rig.oldSource(t)}}); err != nil {
			t.Fatalf("keep the copy: %v", err)
		}
		rig.requireCopied(t, "without the fill", store.EveryProjectTarget)
	})
	for _, row := range hiddenRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCopyRig(t)
			row.hide(t, rig)
			if err := rig.copySources(t.Context(), rig.oldSource(t)); err != nil {
				t.Fatalf("keep the copy: %v", err)
			}
			rig.requireCopied(t, "after the fill", privateTestProject)
		})
	}
}

// TestACopyOfASourceThatAnotherWriteHolds: the fill cannot take the row. The control stores the copy once the row is free.
func TestACopyOfASourceThatAnotherWriteHolds(t *testing.T) {
	t.Parallel()
	hold := func(t *testing.T, rig *copyRig) (release func()) {
		t.Helper()
		holder, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) })
		if _, err := holder.Exec(t.Context(), `select from comments where id = $1::uuid for update`, rig.comment); err != nil {
			t.Fatal(err)
		}
		return func() {
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Run("everything is public", func(t *testing.T) {
		t.Parallel()
		rig := newCopyRig(t)
		before := rig.results(t)
		source := rig.oldSource(t)
		release := hold(t, rig)
		if err := rig.copySources(t.Context(), source); err != nil {
			t.Fatalf("a public deployment refuses the copy: %v", err)
		}
		rig.requireCopied(t, "while the source is held", store.EveryProjectTarget)
		if after := rig.results(t); after != before {
			t.Errorf("the results read %s after the copy, and %s before it", after, before)
		}
		release()
		if err := rig.copySources(t.Context(), source); err != nil {
			t.Fatalf("control: keep the copy once the source is free: %v", err)
		}
		rig.requireCopied(t, "control: once the source is free, beside the key that a copy keeps for good", store.EveryProjectTarget, privateTestProject)
	})
	for _, row := range hiddenRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCopyRig(t)
			row.hide(t, rig)
			source := rig.oldSource(t)
			release := hold(t, rig)
			requireUnfilledRefusal(t, "while the source is held", rig.copySources(t.Context(), source))
			rig.requireCopied(t, "after the refusal")
			release()
			if err := rig.copySources(t.Context(), source); err != nil {
				t.Fatalf("control: keep the copy once the source is free: %v", err)
			}
			rig.requireCopied(t, "control: once the source is free", privateTestProject)
		})
	}
}

// A source can hold a reserved key: the words of a pull request that is not read yet are for a reader of every project,
// and the words of an item that is not stored are for nobody.
var reservedKeys = []string{store.EveryProjectTarget, store.NobodyTarget}

func TestACopyKeepsAReservedKeyWhileEverythingIsPublic(t *testing.T) {
	t.Parallel()
	for _, key := range reservedKeys {
		for _, row := range []struct {
			name            string
			sources, copied []string
		}{
			{"beside a project", []string{"NOPE", brokerTestProject, key}, []string{brokerTestProject, key}},
			{"alone", []string{key}, []string{key}},
		} {
			t.Run(key+" "+row.name, func(t *testing.T) {
				t.Parallel()
				rig := newCopyRig(t)
				if err := rig.keep(t.Context(), goingCopyProtection{projects: row.sources}); err != nil {
					t.Errorf("keep the copy: %v", err)
				}
				rig.requireCopied(t, "a public deployment", row.copied...)
			})
		}
	}
}

func TestACopyWithAReservedKeyIsRefusedWhereARowCanBeHidden(t *testing.T) {
	t.Parallel()
	for _, row := range hiddenRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCopyRig(t)
			row.hide(t, rig)
			for _, key := range reservedKeys {
				requireUnfilledRefusal(t, "with the key "+key, rig.keep(t.Context(), goingCopyProtection{projects: []string{brokerTestProject, key}}))
				rig.requireCopied(t, "after the refusal of the key "+key)
			}
			if err := rig.keep(t.Context(), goingCopyProtection{projects: []string{brokerTestProject}}); err != nil {
				t.Errorf("control: without a reserved key the copy is refused: %v", err)
			}
			rig.requireCopied(t, "control: without a reserved key", brokerTestProject)
		})
	}
}

// TestACopyingRouteIsHeldToBothOwnerRules: the source has its keys, so the fill has nothing to do. A route that lacks a rule
// fails at its first copy all the same, and TestMain ends the run with a failure that names the route and the rule.
func TestACopyingRouteIsHeldToBothOwnerRules(t *testing.T) {
	t.Parallel()
	rig := newCopyRig(t)
	project := privateTestProject
	source := displaymodel.SearchProtection{Table: "comments", ID: rig.comment, Project: &project}
	rules := []store.OwnerRule{store.OwnerFillsCopiedSources, store.OwnerFindsCopiedProjects}
	for _, row := range []struct {
		pattern string
		rules   []store.OwnerRule
		want    error
	}{
		{"/copies-with-both-rules", rules, nil},
		{"/copies-without-the-fill", rules[1:], store.ErrOwnerRuleNotDeclared},
		{"/copies-without-the-projects", rules[:1], store.ErrOwnerRuleNotDeclared},
	} {
		var got error
		var heard atomic.Int64
		made := madeUpRow()
		made.Versions, made.Pattern, made.OwnerRules = onlyV2, row.pattern, row.rules
		made.Handler = func(w http.ResponseWriter, r *http.Request) {
			got = rig.copySources(context.WithValue(r.Context(), expectsUndeclaredRules{}, &heard), source)
			w.WriteHeader(http.StatusNoContent)
		}
		mux := http.NewServeMux()
		for _, route := range mountRow(made) {
			mux.HandleFunc(route.Method+" "+route.Pattern, rig.served.routeHandler(route))
		}
		answer := dispatchRequest(t, mux, http.MethodGet, "/api/v2"+row.pattern, nil, "alice")
		requireTaken(t, "copy through "+row.pattern, answer, http.StatusNoContent)
		if !errors.Is(got, row.want) {
			t.Errorf("%s: the copy answers %v, want %v", row.pattern, got, row.want)
		}
		if refused := heard.Load(); refused != 0 != (row.want != nil) {
			t.Errorf("%s: the run's guard heard of %d refusals, want one: %t", row.pattern, refused, row.want != nil)
		}
	}
}
