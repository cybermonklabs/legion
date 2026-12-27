package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestProjectListedDeliveryRankKeepsItsDecisionUnderIssueRLS(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	lower := rig.issue(t, privateTestProject, "The lower listed candidate", nil)
	higher := rig.issue(t, privateTestProject, "The higher listed candidate", nil)
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": otherTestProject, "name": "Unlisted Private"}); created.Code != http.StatusCreated {
		t.Fatalf("create second private project: %d %s", created.Code, created.Body)
	}
	hidden := rig.issue(t, otherTestProject, "An unlisted lender", map[string]any{"blocked_by": []string{lower}})
	for key, rank := range map[string]string{lower: "z", higher: "m", hidden: "a"} {
		setBoardRank(t, rig.database, key, rank)
	}
	rig.makePrivate(t)
	accessWrite(t, rig.database, "make the unlisted lender's project private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, otherTestProject, model.ProjectPrivate, model.Actor{Kind: "user", ID: brokerTestPerson}, noWaitRestriction)
		return err
	})
	token := rig.namingTokenOf(unlistedPerson)
	deps := rig.deps
	deps.Store, deps.System = storetest.RequestAsOwner(t, rig.database), rig.database
	if deps.MergeBot != nil {
		deps.MergeBot = mergebotstore.New(deps.Store.Pool)
	}
	mux := http.NewServeMux()
	ownerServer := register(mux, t.Context(), deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, ownerServer) })
	path := "/api/v2/projects/" + privateTestProject + "/delivery-rank"
	body := deliveryRankRequest{Returned: []string{}, Starting: []string{lower, higher}, Holding: []string{lower}, Waiting: []string{higher}}
	want := serveAnswer(t, mux, rig.caller.presenting(t, http.MethodPost, path, token, body))
	got := rig.send(t, token, http.MethodPost, path, body)
	requireDeliveryRank(t, want, privateTestProject, []deliveryrank.BandEntries{{Band: deliveryrank.All, Returned: []string{}, Starting: []string{higher, lower}}})
	answer := requireDeliveryRank(t, got, privateTestProject, []deliveryrank.BandEntries{{Band: deliveryrank.All, Returned: []string{}, Starting: []string{higher, lower}}})
	if !reflect.DeepEqual(deliveryRankBodyWithoutTime(t, got), deliveryRankBodyWithoutTime(t, want)) {
		t.Fatalf("listed rank changed its admitted decision in current-source owner/request parity:\nrequest %s\nowner %s", got.Body, want.Body)
	}
	if _, read := answer.ReadSet.Issues[hidden]; read || answer.HiddenInputs {
		t.Fatalf("rank read an unlisted lender: %+v", answer)
	}
	for _, key := range []string{hidden, "PRIV-999999"} {
		invalid := deliveryRankRequest{Returned: []string{}, Starting: []string{key}}
		owner := serveAnswer(t, mux, rig.caller.presenting(t, http.MethodPost, path, token, invalid))
		request := rig.send(t, token, http.MethodPost, path, invalid)
		for _, answer := range []*httptest.ResponseRecorder{owner, request} {
			if answer.Code != http.StatusOK {
				t.Fatalf("candidate %s refused with %d %s, want 200 RANK_INPUT_MISSING", key, answer.Code, answer.Body)
			}
			unread := decodeStrict[deliveryRankUnread](t, answer)
			if unread.Project != privateTestProject || unread.Unread.Code != deliveryrank.RankInputMissing || unread.Unread.Reason == "" || unread.ReadAt.IsZero() {
				t.Fatalf("candidate %s lost its complete missing-input answer: %s", key, answer.Body)
			}
		}
		if !reflect.DeepEqual(deliveryRankBodyWithoutTime(t, request), deliveryRankBodyWithoutTime(t, owner)) {
			t.Fatalf("candidate %s changed its hidden/missing refusal: request %s, owner %s", key, request.Body, owner.Body)
		}
	}

	request := rig.caller.presenting(t, http.MethodPost, path, token, body)
	actor, _, err := rig.served.optionalActor(request)
	if err != nil {
		t.Fatal(err)
	}
	ctx := withRequestViewer(rig.served.requestContext(t.Context()), actor)
	ctx = store.WithOwnerRules(ctx, "listed rank test", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerComputesAdmittedDeliveryRank})
	tx, err := rig.served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	ctx, raw, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(raw.Sees, privateTestProject) || raw.HeldTo != privateTestProject {
		t.Fatalf("repeatable-read viewer widened to the listed project: %+v", raw)
	}
	readSettings := func() []string {
		t.Helper()
		values := make([]string, 6)
		if err := tx.QueryRow(ctx, `select current_user::text,
			current_setting('dispatch.viewer_sees', true), current_setting('dispatch.viewer_person', true),
			current_setting('dispatch.viewer_session', true), current_setting('dispatch.viewer_project', true),
			current_setting('dispatch.viewer_open', true)`).Scan(&values[0], &values[1], &values[2], &values[3], &values[4], &values[5]); err != nil {
			t.Fatal(err)
		}
		if values[0] != store.RequestRole {
			t.Fatalf("content reads as %s, want %s", values[0], store.RequestRole)
		}
		var found int
		if err := tx.QueryRow(ctx, `select count(*) from issues where key = any($1)`, []string{lower, higher}).Scan(&found); err != nil || found != 0 {
			t.Fatalf("raw SQL sees %d listed-only candidates: %v", found, err)
		}
		return values
	}
	before := readSettings()
	readable := deliveryrank.ReadableBy(append(slices.Clone(raw.Sees), privateTestProject))
	loaded, err := loadProjectDeliveryRank(ctx, tx, privateTestProject, body, readable, true)
	if err != nil || loaded.Unread != nil {
		t.Fatalf("declared rank computation lost the decision: %+v, %v", loaded.Unread, err)
	}
	if after := readSettings(); !slices.Equal(after, before) {
		t.Fatalf("owner computation changed raw settings: before %v, after %v", before, after)
	}
	control, err := loadProjectDeliveryRank(ctx, tx, privateTestProject, body, readable, false)
	if err != nil || control.Unread == nil || control.Unread.Code != deliveryrank.RankInputMissing {
		t.Fatalf("removal control: %+v, %v; want RANK_INPUT_MISSING", control.Unread, err)
	}
}
