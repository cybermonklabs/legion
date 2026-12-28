package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type constraintPlacementRead struct {
	store.Queryer
	t              *testing.T
	calls          *int
	owner          bool
	fail           bool
	projectedIssue string
}

func (q constraintPlacementRead) WithOwnerReads(ctx context.Context, rule store.OwnerRule, read func(store.Queryer) error) error {
	if rule != store.OwnerChecksConstraintPlacement {
		q.t.Fatalf("constraint admission requested unrelated owner authority %q", rule)
	}
	(*q.calls)++
	return store.AsOwnerIn(ctx, q.Queryer, rule, func(owner store.Queryer) error {
		return read(constraintPlacementRead{Queryer: owner, t: q.t, calls: q.calls, owner: true, fail: q.fail})
	})
}

func (q constraintPlacementRead) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := q.Queryer.Query(ctx, sql, args...)
	if err != nil || q.projectedIssue == "" || q.owner {
		return rows, err
	}
	return constraintPlacementProjection{Rows: rows, issue: q.projectedIssue}, nil
}

type constraintPlacementProjection struct {
	pgx.Rows
	issue string
}

func (rows constraintPlacementProjection) Scan(values ...any) error {
	if err := rows.Rows.Scan(values...); err != nil {
		return err
	}
	if len(values) == 9 {
		if issue, ok := values[7].(**string); ok {
			*issue = new(rows.issue)
		}
		if seen, ok := values[8].(*bool); ok {
			*seen = true
		}
	}
	return nil
}

func (q constraintPlacementRead) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if q.owner {
		if q.fail {
			return q.Queryer.QueryRow(ctx, `select 1 / 0`)
		}
		return constraintPlacementBool{Row: q.Queryer.QueryRow(ctx, sql, args...), t: q.t}
	}
	return q.Queryer.QueryRow(ctx, sql, args...)
}

type constraintPlacementBool struct {
	pgx.Row
	t *testing.T
}

func (row constraintPlacementBool) Scan(values ...any) error {
	if len(values) != 1 {
		row.t.Fatalf("constraint admission takes %d fields, want one boolean", len(values))
	}
	if _, ok := values[0].(*bool); !ok {
		row.t.Fatalf("constraint admission takes %T, want a boolean", values[0])
	}
	return row.Row.Scan(values...)
}

func seedPointerConstraint(t *testing.T, database *store.Store, project, name string, placements ...string) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, project_key, made_at, made_by, source_event)
		values ('constraint', $1, 'constraint', 'project', 'live', '{"standard":"A rule","reference":"The source"}', $2, now(), '{"kind":"user","id":"alice"}', 0)
	`, id, project); err != nil {
		t.Fatalf("seed %s: %v", name, err)
	}
	for _, placement := range placements {
		asserted := !strings.HasPrefix(placement, "!")
		if _, err := database.Pool.Exec(t.Context(), `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('constraint', $1, 'part_of', 'issue', $2, now(), '{"kind":"user","id":"alice"}', 0, $3)
		`, id, strings.TrimPrefix(placement, "!"), asserted); err != nil {
			t.Fatalf("place %s: %v", name, err)
		}
	}
	return id
}

func TestConstraintPointerAdmissionRequiresCompletePlacement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, sql := range []string{
		`insert into projects (key, name, default_assignee, owner, visibility) values
			('CORE', 'Visible', 'alice', 'alice', 'public'), ('HIDDEN', 'Hidden', 'bob', 'bob', 'private'), ('AHIDDEN', 'Hidden and first', 'bob', 'bob', 'private')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'Requested', '{"kind":"user","id":"alice"}', 'a'),
			('CORE-2', 'CORE', 2, 'Other', '{"kind":"user","id":"alice"}', 'b'),
			('AHIDDEN-1', 'AHIDDEN', 1, 'Hidden and first', '{"kind":"user","id":"bob"}', 'a'),
			('HIDDEN-1', 'HIDDEN', 1, 'Hidden', '{"kind":"user","id":"bob"}', 'a')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name       string
		placements []string
		want       bool
	}{
		{"same", []string{"CORE-1"}, true},
		{"elsewhere", []string{"CORE-2"}, false},
		{"hidden", []string{"HIDDEN-1"}, false},
		{"unplaced", nil, true},
		{"retracted", []string{"HIDDEN-1", "!HIDDEN-1"}, true},
		{"moved", []string{"HIDDEN-1", "!HIDDEN-1", "CORE-1"}, true},
		{"restated", []string{"HIDDEN-1", "!HIDDEN-1", "HIDDEN-1"}, false},
		{"placed again on a later issue", []string{"CORE-2", "CORE-1"}, true},
		{"a hidden first placement", []string{"AHIDDEN-1", "CORE-1"}, false},
		{"catalogue", nil, true},
	}
	ids := make(map[string]string, len(cases))
	for _, test := range cases {
		ids[test.name] = seedPointerConstraint(t, database, "CORE", test.name, test.placements...)
	}
	hiddenConstraint := seedPointerConstraint(t, database, "HIDDEN", "hidden constraint")
	authorConstraint := seedPointerConstraint(t, database, "CORE", "another author's constraint")
	goneConstraint := seedPointerConstraint(t, database, "CORE", "gone constraint")
	if _, err := database.Pool.Exec(t.Context(), `update graph_nodes set visibility = 'author', made_by = '{"kind":"user","id":"bob"}'
		where kind = 'constraint' and id = $1`, authorConstraint); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update graph_nodes set state = 'gone' where kind = 'constraint' and id = $1`, goneConstraint); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('lens_kind', 'placement-test', 'lens_kind', 'project', 'live', now(), '{"kind":"system","id":"catalogue"}', 0);
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('lens_kind', 'placement-test', 'constrained_by', 'constraint', '`+ids["catalogue"]+`', now(), '{"kind":"system","id":"catalogue"}', 0, true)`); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)
	for _, open := range []bool{true, false} {
		viewer := store.Viewer{Sees: []string{"CORE"}, Person: "alice", Session: "placement-session", Open: open}
		ctx := store.WithOwnerRules(store.WithViewer(t.Context(), viewer), "POST /constraint-pointer", []store.OwnerRule{store.OwnerChecksConstraintPlacement})
		ctx = withHeldViewer(ctx, model.Viewer{Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: open, Restricted: !open})
		for name, id := range map[string]string{"hidden": hiddenConstraint, "author": authorConstraint, "gone": goneConstraint, "absent": uuid.NewString()} {
			t.Run(fmt.Sprintf("open=%t/%s constraint", open, name), func(t *testing.T) {
				calls := 0
				q := constraintPlacementRead{Queryer: request.Pool, t: t, calls: &calls}
				address := "dispatch://constraint/" + id
				if _, _, err := pointerEnd(ctx, q, model.Actor{Kind: "user", ID: "alice"}, "CORE-1", graphstore.TupleConstrainedBy, address); err == nil || err.Error() != nodeNotFound("CORE-1", address).Error() {
					t.Errorf("an unreadable constraint answers %v, want the missing-target refusal", err)
				}
				if calls != 0 {
					t.Errorf("made %d owner reads for a constraint the caller may not see, want none", calls)
				}
			})
		}
		for _, test := range cases {
			t.Run(fmt.Sprintf("open=%t/%s", open, test.name), func(t *testing.T) {
				tx, err := request.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.WithoutCancel(ctx))
				calls := 0
				q := constraintPlacementRead{Queryer: tx, t: t, calls: &calls}
				id := ids[test.name]
				address := "dispatch://constraint/" + id
				node, end, err := pointerEnd(ctx, q, model.Actor{Kind: "user", ID: "alice"}, "CORE-1", graphstore.TupleConstrainedBy, address)
				if test.want {
					if err != nil || node.ID != id || end.id != id {
						t.Fatalf("admit %s: node=%+v end=%+v error=%v", test.name, node, end, err)
					}
				} else if err == nil || err.Error() != nodeNotFound("CORE-1", address).Error() {
					t.Fatalf("refuse %s: node=%+v error=%v, want missing-target refusal", test.name, node, err)
				}
				if calls != 1 {
					t.Errorf("made %d canonical owner reads for an admitted visible node, want one", calls)
				}
				opposite := "CORE-1"
				if test.want {
					opposite = "OTHER-99"
				}
				mutatedCalls := 0
				mutatedQ := constraintPlacementRead{Queryer: tx, t: t, calls: &mutatedCalls, projectedIssue: opposite}
				mutatedNode, mutatedEnd, mutatedErr := pointerEnd(ctx, mutatedQ, model.Actor{Kind: "user", ID: "alice"}, "CORE-1", graphstore.TupleConstrainedBy, address)
				if test.want {
					if mutatedErr != nil || mutatedNode.ID != id || mutatedEnd.id != id {
						t.Fatalf("mutated projected issue key changed admission for %s: node=%+v end=%+v error=%v", test.name, mutatedNode, mutatedEnd, mutatedErr)
					}
				} else if mutatedErr == nil || mutatedErr.Error() != nodeNotFound("CORE-1", address).Error() {
					t.Fatalf("mutated projected issue key changed refusal for %s: node=%+v error=%v", test.name, mutatedNode, mutatedErr)
				}
				if mutatedCalls != 1 {
					t.Errorf("mutated projection made %d canonical owner reads, want one", mutatedCalls)
				}
				assertSnapshotSettings(t, ctx, tx, "CORE", "alice", "placement-session", "", open)
				var hidden int
				if err := tx.QueryRow(ctx, `select count(*) from issues where key = 'HIDDEN-1'`).Scan(&hidden); err != nil || hidden != 0 {
					t.Fatalf("owner read widened later SQL: count=%d error=%v", hidden, err)
				}
				undeclared := store.WithOwnerRules(ctx, "POST /constraint-pointer", nil)
				_, _, err = pointerEnd(undeclared, tx, model.Actor{Kind: "user", ID: "alice"}, "CORE-1", graphstore.TupleConstrainedBy, address)
				if !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
					t.Errorf("readable node bypassed undeclared authority: %v", err)
				}
				assertSnapshotSettings(t, ctx, tx, "CORE", "alice", "placement-session", "", open)
				if test.want {
					q.fail = true
					if _, _, err := pointerEnd(ctx, q, model.Actor{Kind: "user", ID: "alice"}, "CORE-1", graphstore.TupleConstrainedBy, address); err == nil || !store.ReadSQLState(err).Is("22012") {
						t.Fatalf("canonical metadata failure became an unplaced constraint: %v", err)
					}
				}
			})
		}
	}
}

func TestConstraintPointerWritesCheckBothRetargetEnds(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	otherAnswer := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]string{"project": "RSN", "title": "Another issue", "spec": "Other text."}, "alice")
	if otherAnswer.Code != http.StatusCreated {
		t.Fatalf("create the other issue: %d %s", otherAnswer.Code, otherAnswer.Body.String())
	}
	other := decodeBody[struct {
		Key string `json:"key"`
	}](t, otherAnswer)
	privateIssue := createInteractionIssue(t, rig.handler, "PRIV", "Private issue", "Private text.")
	good := seedPointerConstraint(t, rig.database, "RSN", "good", rig.issue)
	second := seedPointerConstraint(t, rig.database, "RSN", "second", rig.issue)
	unplaced := seedPointerConstraint(t, rig.database, "RSN", "unplaced")
	catalogue := seedPointerConstraint(t, rig.database, "RSN", "catalogue")
	if _, err := rig.database.Pool.Exec(t.Context(), `with kind as (
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('lens_kind', 'http-placement-test', 'lens_kind', 'project', 'live', now(), '{"kind":"system","id":"catalogue"}', 0)
		returning id
	) insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'lens_kind', id, 'constrained_by', 'constraint', $1, now(), '{"kind":"system","id":"catalogue"}', 0, true from kind`, catalogue); err != nil {
		t.Fatal(err)
	}
	wrong := seedPointerConstraint(t, rig.database, "RSN", "wrong", other.Key)
	hiddenPlaced := seedPointerConstraint(t, rig.database, "RSN", "hidden-placed", privateIssue.Key)
	hiddenNode := seedPointerConstraint(t, rig.database, "PRIV", "hidden-node")
	seedExec(t, rig.database, "make PRIV private", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	seedMember(t, rig.database, rig.deps, "pointer-full@example.com", "full", "RSN")
	seedMember(t, rig.database, rig.deps, "limited@example.com", "restricted", "RSN")
	address := func(id string) string { return "dispatch://constraint/" + id }
	for _, login := range []string{"pointer-full@example.com", "limited@example.com"} {
		t.Run(login, func(t *testing.T) {
			write := func(action, from, to string) {
				t.Helper()
				body := map[string]any{"kind": graphstore.TupleConstrainedBy, "action": action, "to": address(to)}
				if from != "" {
					body["from"] = address(from)
				}
				answer := rig.post(nodePath(rig.requirementNode, "pointers"), body, login)
				if answer.Code != http.StatusOK {
					t.Fatalf("%s from %s to %s: %d %s", action, from, to, answer.Code, answer.Body.String())
				}
			}
			write(pointerAppend, "", good)
			write(pointerAppend, "", unplaced)
			write(pointerAppend, "", catalogue)
			absent := uuid.NewString()
			for _, target := range []struct{ name, id string }{
				{"visible-other-issue", wrong},
				{"hidden-other-issue", hiddenPlaced},
				{"hidden-constraint", hiddenNode},
			} {
				for _, test := range []struct{ name, action, from, to string }{
					{"append", pointerAppend, "", target.id},
					{"retract", pointerRetract, "", target.id},
					{"retarget-to", pointerRetarget, good, target.id},
					{"retarget-from", pointerRetarget, target.id, second},
				} {
					t.Run(target.name+"/"+test.name, func(t *testing.T) {
						before := rig.current(refs.BlockNodeKind, rig.requirementNode, graphstore.TupleConstrainedBy)
						_, tuples := rig.counts(graphstore.KindConstraint, graphstore.TupleConstrainedBy)
						send := func(from, to string) *httptest.ResponseRecorder {
							body := map[string]any{"kind": graphstore.TupleConstrainedBy, "action": test.action, "to": address(to)}
							if from != "" {
								body["from"] = address(from)
							}
							return rig.post(nodePath(rig.requirementNode, "pointers"), body, login)
						}
						answer := send(test.from, test.to)
						missingFrom, missingTo := test.from, test.to
						if missingFrom == target.id {
							missingFrom = absent
						}
						if missingTo == target.id {
							missingTo = absent
						}
						missing := send(missingFrom, missingTo)
						if answer.Code != http.StatusNotFound || missing.Code != http.StatusNotFound {
							t.Fatalf("%s %s: status=%d (%s) versus missing %d (%s)", target.name, test.action, answer.Code, answer.Body.String(), missing.Code, missing.Body.String())
						}
						gotBody := strings.ReplaceAll(answer.Body.String(), address(target.id), "<address>")
						wantBody := strings.ReplaceAll(missing.Body.String(), address(absent), "<address>")
						if gotBody != wantBody {
							t.Errorf("%s %s refusal differs from missing:\ngot:  %s\nwant: %s", target.name, test.action, answer.Body.String(), missing.Body.String())
						}
						if after := rig.current(refs.BlockNodeKind, rig.requirementNode, graphstore.TupleConstrainedBy); !slices.Equal(before, after) {
							t.Errorf("refusal changed endpoints: %v -> %v", before, after)
						}
						if _, after := rig.counts(graphstore.KindConstraint, graphstore.TupleConstrainedBy); after != tuples {
							t.Errorf("refusal changed tuple history: %d -> %d", tuples, after)
						}
					})
				}
			}
			write(pointerRetarget, good, second)
			write(pointerRetract, "", second)
			write(pointerRetract, "", unplaced)
			write(pointerRetract, "", catalogue)
			if got := rig.current(refs.BlockNodeKind, rig.requirementNode, graphstore.TupleConstrainedBy); len(got) != 0 {
				t.Fatalf("successful retarget/retract left %v", got)
			}
		})
	}
}
