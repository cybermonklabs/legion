package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const withoutKeys = `project_key = null, target_project_keys = null, target_owner_required = null, target_parties = null`

// rewriteStoredResult writes a result as a build from before its triggers would have left it.
func rewriteStoredResult(t *testing.T, database *store.Store, id, assignments string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		written, err := tx.Exec(t.Context(), `update check_results set `+assignments+` where id = $1::uuid`, id)
		if err == nil && written.RowsAffected() != 1 {
			err = fmt.Errorf("rewrote %d results, want one", written.RowsAffected())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestACarryOfAPassWithoutKeys: an earlier build wrote the pass, and the key fill has not reached it. Every full member
// reads a row without keys, also once a project is private, so a copy must not stay without them then.
func TestACarryOfAPassWithoutKeys(t *testing.T) {
	t.Parallel()
	const (
		both    = "{" + brokerTestProject + "," + privateTestProject + "}"
		waiting = "none {" + brokerTestProject + "," + privateTestProject + ",NULL}"
	)
	for _, test := range []struct {
		name                                       string
		private, preparing, limited, held, checked bool
		bob, member                                int
		want                                       string
	}{
		{name: "everything is public", bob: http.StatusCreated, member: http.StatusCreated, want: both + " " + both},
		{name: "a project is private", private: true, bob: http.StatusConflict, member: http.StatusCreated, want: both + " " + both},
		{name: "everything is public and the fill fails", held: true, bob: http.StatusCreated, member: http.StatusCreated, want: waiting},
		{name: "a project is being made private and the fill fails", preparing: true, held: true, member: http.StatusConflict},
		{name: "a member is limited and the fill fails", limited: true, held: true, member: http.StatusConflict},
		{name: "everything is public, the fill fails and the database refuses a row without keys", held: true, checked: true, member: http.StatusConflict},
		{name: "a project is private and the fill fails", private: true, held: true, bob: http.StatusConflict, member: http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig, checkIssue, _, targetIssue, source := newCarryProtectionRig(t)
			seedMember(t, rig.database, rig.deps, "bob", "full", "")
			if test.private {
				rig.makePrivate(t)
			}
			if test.preparing {
				seedExec(t, rig.database, "begin to make the source's project private", `insert into project_privacy_preparations
					(project_key, revision, state, asked_by, asked_at) values ($1, 1, 'preparing', $2, now())`, privateTestProject, brokerTestPerson)
			}
			rewriteStoredResult(t, rig.database, source, withoutKeys)
			if test.limited {
				seedMember(t, rig.database, rig.deps, "carol", "restricted", brokerTestProject)
			}
			if test.checked {
				name, complete, _ := store.RowSecurityKeyCheck(store.RowSecurityClasses, "check_results")
				seedExec(t, rig.database, "refuse new rows without keys", `alter table check_results add constraint `+name+` check (`+complete+`) not valid`)
			}
			release := func() {}
			if test.held {
				tx, err := rig.database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				release = func() { _ = tx.Rollback(context.Background()) }
				defer release()
				if _, err := tx.Exec(t.Context(), `select from check_results where id = $1 for no key update`, source); err != nil {
					t.Fatal(err)
				}
			}

			carry := func(who string, status int, send func(path string) *httptest.ResponseRecorder) {
				t.Helper()
				count := func() (stored int) {
					t.Helper()
					if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key = $1`, targetIssue).Scan(&stored); err != nil {
						t.Fatal(err)
					}
					return stored
				}
				before := count()
				answer := send("/api/v2/issues/" + targetIssue + "/result-carries")
				if answer.Code != status {
					t.Fatalf("%s carries the pass: %d %s, want %d", who, answer.Code, answer.Body, status)
				}
				if status != http.StatusCreated {
					code := "CARRY_SOURCE_HAS_NO_PASS"
					if test.held {
						code = "CHECK_CONTENDED"
						if answer.Header().Get("Retry-After") == "" {
							t.Errorf("%s is not told when to retry", who)
						}
					}
					if got := responseCode(t, answer); got != code {
						t.Errorf("%s is refused with %s, want %s", who, got, code)
					}
					if after := count(); after != before {
						t.Errorf("the refused carry of %s stored %d results", who, after-before)
					}
					return
				}
				id := decodeBody[recordedResult](t, answer).Result.ID
				keys := func() (keys string) {
					t.Helper()
					if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(target_project_keys::text, 'none') || ' ' || copied_project_keys::text
						from check_results where id = $1`, id).Scan(&keys); err != nil {
						t.Fatal(err)
					}
					return keys
				}
				if got := keys(); got != test.want {
					t.Errorf("the copy of %s holds the keys %s, want %s", who, got, test.want)
				}
				if test.held {
					release()
					if _, err := rig.database.FillSources(store.WithSystemWork(t.Context()), []displaymodel.SearchProtection{
						store.SourceOf("check_results", id, displaymodel.SearchProtection{}),
					}); err != nil {
						t.Fatal(err)
					}
					if got, want := keys(), both+" "+both; got != want {
						t.Errorf("once the pass has its keys the copy of %s holds %s, want %s", who, got, want)
					}
				}
			}
			body := carryProtectionBody(checkIssue, formerA)
			if !test.held || test.private {
				carry("a full member outside the source's project", test.bob, func(path string) *httptest.ResponseRecorder {
					return dispatchRequest(t, rig.handler, http.MethodPost, path, body, "bob")
				})
				if !test.held {
					rewriteStoredResult(t, rig.database, source, withoutKeys)
				}
			}
			carry("a member of the source's project", test.member, func(path string) *httptest.ResponseRecorder {
				return rig.asPerson(t, http.MethodPost, path, body)
			})
		})
	}
}

// TestACarryWithoutTheRuleOfItsFillIsNotSaved: a route that does not declare the rule can give no pass its keys. Taken for
// a pass that another save holds, that would store each carry without keys, and nobody would notice.
func TestACarryWithoutTheRuleOfItsFillIsNotSaved(t *testing.T) {
	t.Parallel()
	rig, checkIssue, _, targetIssue, source := newCarryProtectionRig(t)
	caller := model.BrowserActor(brokerTestPerson)
	named := carryProtectionBody(checkIssue, formerA)["check"].(string)
	declared := append(slices.Clone(everyRouteOwnerRules), store.OwnerWalksIssueTree, store.OwnerReadsRepositoryReferences, store.OwnerFindsCopiedProjects)
	save := func(ctx context.Context, rules []store.OwnerRule) (stored int, err error) {
		t.Helper()
		ctx = store.WithOwnerRules(withRequestViewer(rig.served.requestContext(ctx), caller), "POST /issues/{key}/result-carries", rules)
		check, err := rig.served.resolveCheck(ctx, rig.served.deps.Store.Pool, targetIssue, "", named)
		if err != nil {
			t.Fatal(err)
		}
		_, err = rig.served.recordResultWithFreshWords(ctx, &resultRequest{issueKey: targetIssue, actor: caller, check: check, input: resultWrite{
			checkResultInput: checkResultInput{Check: named, Commit: formerB, Verdict: "pass"}, CarriedFrom: new(formerA), Reason: carryReason,
		}})
		if countErr := rig.database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key = $1`, targetIssue).Scan(&stored); countErr != nil {
			t.Fatal(countErr)
		}
		return stored, err
	}
	rewriteStoredResult(t, rig.database, source, withoutKeys)
	if stored, err := save(expectRuleRefusal(t, t.Context(), store.OwnerFillsCopiedSources), declared); !errors.Is(err, store.ErrOwnerRuleNotDeclared) || stored != 0 {
		t.Errorf("without the rule the save answers %v and stores %d results, want ErrOwnerRuleNotDeclared and none", err, stored)
	}
	if stored, err := save(t.Context(), append(declared, store.OwnerFillsCopiedSources)); err != nil || stored != 1 {
		t.Errorf("control: with the rule the save answers %v and stores %d results, want one", err, stored)
	}
}

// TestACarryWhosePassesCannotBeReadIsNotSaved: the fill answers which passes still have no keys. Without that answer
// nobody knows whether the carry would have any.
func TestACarryWhosePassesCannotBeReadIsNotSaved(t *testing.T) {
	t.Parallel()
	lost := &failingStatement{marker: "with ordinality named(id, place) join public.check_results t"}
	rig, checkIssue, _, targetIssue, source := newCarryProtectionRigOn(t, testServerOptions{tracer: lost})
	rewriteStoredResult(t, rig.database, source, withoutKeys)
	answer := rig.asPerson(t, http.MethodPost, "/api/v2/issues/"+targetIssue+"/result-carries", carryProtectionBody(checkIssue, formerA))
	if lost.failed.Load() == 0 {
		t.Fatal("the fill did not read the passes")
	}
	var stored int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key = $1`, targetIssue).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if answer.Code == http.StatusCreated || stored != 0 {
		t.Errorf("the carry answers %d %s and stores %d results, want none", answer.Code, answer.Body, stored)
	}
}
