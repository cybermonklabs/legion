package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type storedOrderRig struct {
	accessFixture
	served *server
}

func newStoredOrderRig(t *testing.T) storedOrderRig {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{admins: []string{accessAdmin}})
	for email, kind := range map[string]string{"alice": "full", accessOwner: "full", accessFull: "full", accessRestricted: "restricted"} {
		seedMember(t, database, deps, email, kind, "")
	}
	return storedOrderRig{accessFixture: accessFixture{handler: handler, database: database, deps: deps}, served: served}
}

func (r storedOrderRig) issues(t *testing.T, project string, ranks ...string) []string {
	t.Helper()
	requireTaken(t, "create "+project, r.send(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": project, "name": project}, accessOwner), http.StatusCreated)
	accessWrite(t, r.database, "give "+project+" to its owner", func(tx pgx.Tx) error {
		_, _, err := access.SetOwner(t.Context(), tx, r.deps.Events, project, accessOwner, model.Actor{Kind: "user", ID: accessOwner})
		return err
	})
	keys := make([]string, len(ranks))
	for index, rank := range ranks {
		keys[index] = createdIssue(t, "file an issue of "+project, r.send(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": fmt.Sprintf("%s work %d", project, index), "force": true}, accessOwner)).Key
		setBoardRank(t, r.database, keys[index], rank)
	}
	seedExec(t, r.database, project+"'s issues to do", `update issues set status = 'todo' where key = any($1)`, keys)
	return keys
}

func (r storedOrderRig) patch(t *testing.T, login, key string, body map[string]any) {
	t.Helper()
	requireTaken(t, fmt.Sprintf("PATCH %s %v as %s", key, body, login),
		r.send(t, http.MethodPatch, "/api/v1/issues/"+key, body, login), http.StatusOK)
}

func (r storedOrderRig) publishOrders(t *testing.T) {
	t.Helper()
	for more := true; more; {
		var err error
		if more, err = r.served.publishPendingRankOrder(t.Context()); err != nil {
			t.Fatalf("publish the orders that a commit woke: %v", err)
		}
	}
}

func (r storedOrderRig) turnPrivate(t *testing.T, project string) {
	t.Helper()
	r.makePrivate(t, project)
	r.publishOrders(t)
}

func (r storedOrderRig) turnPublic(t *testing.T, project string) {
	t.Helper()
	requireTaken(t, "make "+project+" public", r.send(t, http.MethodPut, "/api/v2/projects/"+project+"/access",
		map[string]any{"visibility": model.ProjectPublic}, accessOwner), http.StatusOK)
	r.publishOrders(t)
}

func (r storedOrderRig) order(t *testing.T, project, login string) projectRankOrderAnswer {
	t.Helper()
	response := r.send(t, http.MethodGet, "/api/v2/projects/"+project+"/rank-order", nil, login)
	requireTaken(t, "read "+project+"'s order as "+login, response, http.StatusOK)
	return decodeBody[projectRankOrderAnswer](t, response)
}

func (r storedOrderRig) requireStoredOrder(t *testing.T, what, project string, count int, keys ...string) {
	t.Helper()
	published := rankOrderPublications(t, r.database, project)
	if len(published) != count {
		t.Fatalf("after %s, %s holds %d order events %+v, want %d", what, project, len(published), published, count)
	}
	if newest := published[count-1].Payload; !slices.Equal(newest.RankOrder.Keys, keys) || newest.RankRevision != newest.RankOrder.Revision {
		t.Errorf("after %s, %s stored %+v, want the keys %v at the event's revision", what, project, newest, keys)
	}
	if read := r.order(t, project, accessOwner); !slices.Equal(read.Keys, keys) {
		t.Errorf("after %s, the owner of every project reads %s's order %v, want %v", what, project, read.Keys, keys)
	}
}

func TestAHiddenIssueMovesNoStoredOrder(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n", "o")
	h := r.issues(t, "HIDE", "a", "b")
	r.patch(t, accessOwner, h[0], map[string]any{"needs_add": []string{q[2]}})
	requirePublishedOrder(t, r.handler, r.database, "the link of a public issue", "QUEUE", 1, q[2], q[0], q[1])

	r.turnPrivate(t, "HIDE")
	requirePublishedOrder(t, r.handler, r.database, "the switch of HIDE to private", "QUEUE", 2, q[0], q[1], q[2])
	for _, reader := range []string{accessOwner, accessFull} {
		if read := r.order(t, "QUEUE", reader); !slices.Equal(read.Keys, q) {
			t.Errorf("%s reads QUEUE's order %v beside the private HIDE, want %v", reader, read.Keys, q)
		}
	}
	var stored string
	if err := r.database.Pool.QueryRow(t.Context(), `select row_to_json(e)::text from events e
		where project_key = 'QUEUE' and payload ? 'rank_order' order by seq desc limit 1`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, "HIDE") {
		t.Errorf("the event of QUEUE's order names the hidden project: %s", stored)
	}

	revision := r.order(t, "QUEUE", accessFull).Revision
	for _, change := range []map[string]any{
		{"needs_remove": []string{q[2]}},
		{"needs_add": []string{q[2]}},
		{"rank": map[string]string{"after": h[1]}},
		{"status": "done"},
		{"status": "todo"},
	} {
		r.patch(t, accessOwner, h[0], change)
		r.publishOrders(t)
		r.requireStoredOrder(t, fmt.Sprintf("the hidden change %v", change), "QUEUE", 2, q...)
		if read := r.order(t, "QUEUE", accessFull); read.Revision != revision {
			t.Errorf("the hidden change %v raised QUEUE's revision from %d to %d", change, revision, read.Revision)
		}
	}

	r.turnPublic(t, "HIDE")
	requirePublishedOrder(t, r.handler, r.database, "the switch of HIDE to public", "QUEUE", 3, q[2], q[0], q[1])
	r.publishOrders(t)
	r.patch(t, accessOwner, h[0], map[string]any{"status": "done"})
	requirePublishedOrder(t, r.handler, r.database, "the same change of a public issue", "QUEUE", 4, q[0], q[1], q[2])
}

func TestAPrivateProjectsStoredOrderCountsNoSecondPrivateProject(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n", "o")
	open := r.issues(t, "OPEN", "b")
	h := r.issues(t, "HIDE", "a")
	r.turnPrivate(t, "QUEUE")
	r.turnPrivate(t, "HIDE")
	r.patch(t, accessOwner, open[0], map[string]any{"needs_add": []string{q[2]}})
	r.requireStoredOrder(t, "the link of a public issue", "QUEUE", 1, q[2], q[0], q[1])

	revision := r.order(t, "QUEUE", accessOwner).Revision
	r.patch(t, accessOwner, h[0], map[string]any{"needs_add": []string{q[1]}})
	r.publishOrders(t)
	r.requireStoredOrder(t, "the link of a second private project's issue", "QUEUE", 1, q[2], q[0], q[1])
	if read := r.order(t, "QUEUE", accessOwner); read.Revision != revision {
		t.Errorf("a second private project raised QUEUE's revision from %d to %d", revision, read.Revision)
	}

	r.turnPublic(t, "HIDE")
	r.requireStoredOrder(t, "the switch of HIDE to public", "QUEUE", 2, q[1], q[2], q[0])
}

func TestARestoredPrivateProjectStoresTheOrderItMovesOnce(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n")
	h := r.issues(t, "HIDE", "a")
	r.patch(t, accessOwner, h[0], map[string]any{"needs_add": []string{q[1]}})
	requirePublishedOrder(t, r.handler, r.database, "the link of a public issue", "QUEUE", 1, q[1], q[0])
	for _, want := range []access.Restoration{access.PrivacyRestored, access.PrivacyStands} {
		accessWrite(t, r.database, "restore HIDE", func(tx pgx.Tx) error {
			restored, err := access.RestorePrivate(t.Context(), tx, r.deps.Events,
				access.LostPrivacy{Project: "HIDE", Revision: 1, State: "committed"}, nil)
			if err == nil && restored.Did != want {
				return fmt.Errorf("the repair did %d, want %d", restored.Did, want)
			}
			return err
		})
		r.publishOrders(t)
		requirePublishedOrder(t, r.handler, r.database, "the repair of HIDE", "QUEUE", 2, q[0], q[1])
	}
}

func TestASwitchCountsConnectedOrdersBeforePublication(t *testing.T) {
	t.Parallel()
	for _, plainSQL := range []bool{false, true} {
		for _, blocker := range []int{0, 1} {
			t.Run(fmt.Sprintf("plain SQL %t, blocker %d", plainSQL, blocker), func(t *testing.T) {
				t.Parallel()
				r := newStoredOrderRig(t)
				q := r.issues(t, "QUEUE", "m", "n")
				h := r.issues(t, "HIDE", "a")
				r.issues(t, "UNLINKED", "z")
				seedExec(t, r.database, "the link, before any order is announced",
					`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, h[0], q[blocker])
				before := r.order(t, "QUEUE", accessFull)
				unlinked := r.order(t, "UNLINKED", accessFull)
				if plainSQL {
					seedExec(t, r.database, "make HIDE private with SQL", `update projects set visibility = 'private' where key = 'HIDE'`)
				} else {
					r.makePrivate(t, "HIDE")
				}
				after := r.order(t, "QUEUE", accessFull)
				if after.Revision != before.Revision+1 || !slices.Equal(after.Keys, q) {
					t.Fatalf("the committed switch left QUEUE at %+v, was %+v; want the keys %v at the next revision", after, before, q)
				}
				if published := rankOrderPublications(t, r.database, "QUEUE"); len(published) != 0 {
					t.Fatalf("the paused publisher left %d order events, want none", len(published))
				}
				if got := r.order(t, "UNLINKED", accessFull); got.Revision != unlinked.Revision {
					t.Errorf("the switch raised an unconnected project's revision from %d to %d", unlinked.Revision, got.Revision)
				}
				r.publishOrders(t)
				requirePublishedOrder(t, r.handler, r.database, "the switch", "QUEUE", 1, q...)
				r.publishOrders(t)
				r.requireStoredOrder(t, "a second publisher pass", "QUEUE", 1, q...)
			})
		}
	}
}

func (r storedOrderRig) hiddenBesideQueue(t *testing.T) (queue []string, hidden string) {
	t.Helper()
	queue = r.issues(t, "QUEUE", "m", "n")
	hidden = r.issues(t, "HIDE", "a")[0]
	r.turnPrivate(t, "HIDE")
	seedExec(t, r.database, "a revision row for each project", `select delivery_rank_advance_project(key) from unnest(array['HIDE', 'QUEUE']) key`)
	return queue, hidden
}

func TestASwitchUnderAFixedSnapshotStoresNothing(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q, hidden := r.hiddenBesideQueue(t)
	fixed, err := r.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fixed.Rollback(context.WithoutCancel(t.Context())) }()
	var links int
	if err := fixed.QueryRow(t.Context(), `select count(*) from issue_links`).Scan(&links); err != nil || links != 0 {
		t.Fatalf("the snapshot holds %d links (%v), want none", links, err)
	}
	r.patch(t, accessOwner, hidden, map[string]any{"needs_add": []string{q[1]}})
	before, head := r.order(t, "QUEUE", accessFull), eventHead(t, r.database)

	_, err = fixed.Exec(t.Context(), `update projects set visibility = 'public' where key = 'HIDE'`)
	if !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
		t.Errorf("the switch of HIDE: %v, want SQLSTATE %s", err, pgerrcode.ObjectNotInPrerequisiteState)
	}
	if err := fixed.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.publishOrders(t)
	var visibility string
	if err := r.database.Pool.QueryRow(t.Context(), `select visibility from projects where key = 'HIDE'`).Scan(&visibility); err != nil {
		t.Fatal(err)
	}
	after := r.order(t, "QUEUE", accessFull)
	if visibility != model.ProjectPrivate || after.Revision != before.Revision || !slices.Equal(after.Keys, q) || eventHead(t, r.database) != head {
		t.Errorf("the refused switch left HIDE %s, QUEUE at %+v and event head %d; want private, the keys %v at revision %d and head %d",
			visibility, after, eventHead(t, r.database), q, before.Revision, head)
	}
}

func TestASwitchCountsALinkCommittedWhileItWaits(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q, hidden := r.hiddenBesideQueue(t)
	before := r.order(t, "QUEUE", accessFull)
	gate, err := r.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := gate.Exec(t.Context(), `select 1 from delivery_rank_project_revisions where project_key = 'HIDE' for update`); err != nil {
		t.Fatal(err)
	}
	linked := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		linked <- r.send(t, http.MethodPatch, "/api/v1/issues/"+hidden, map[string]any{"needs_add": []string{q[1]}}, accessOwner)
	}()
	waitForDatabaseLocks(t, gate, 1)
	switched := make(chan error, 1)
	go func() {
		_, err := r.database.Pool.Exec(context.WithoutCancel(t.Context()), `update projects set visibility = 'public' where key = 'HIDE'`)
		switched <- err
	}()
	waitForDatabaseLocks(t, gate, 2)
	if err := gate.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireTaken(t, "link "+hidden+" to "+q[1], awaitResponse(t, linked), http.StatusOK)
	if err := testwait.Receive(t, "the switch of HIDE", switched); err != nil {
		t.Fatal(err)
	}
	if after := r.order(t, "QUEUE", accessFull); after.Revision != before.Revision+1 || !slices.Equal(after.Keys, []string{q[1], q[0]}) {
		t.Errorf("the switch left QUEUE at %+v, was %+v; want the keys [%s %s] at the next revision", after, before, q[1], q[0])
	}
	r.publishOrders(t)
	r.requireStoredOrder(t, "the switch that waited for the link", "QUEUE", 1, q[1], q[0])
}

func limitedToQueue(ctx context.Context, route string, rules ...store.OwnerRule) context.Context {
	return store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{Person: accessRestricted, Sees: []string{"QUEUE"}}), route, rules)
}

func (r storedOrderRig) storeStatus(ctx context.Context, pool *store.Pool, actor model.Actor, key, status string, meanwhile ...func()) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		project, _, _ := strings.Cut(key, "-")
		orders, err := selectRankOrders(ctx, tx, rankOrderInputs{project: project, issues: []string{key}})
		if err != nil {
			return err
		}
		if err := r.deps.Events.LockOwners(ctx, tx, rankOrderOwners(orders.projects, actor)...); err != nil {
			return err
		}
		if err := orders.readBefore(ctx, tx); err != nil {
			return err
		}
		for _, act := range meanwhile {
			act()
		}
		if _, err := tx.Exec(ctx, `update issues set status = $2 where key = $1`, key, status); err != nil {
			return err
		}
		return store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
			return r.served.queueMovedRankOrders(ctx, tx, batch, actor, orders, func(model.Event) {})
		})
	})
}

func TestEveryWriterStoresTheOrderOfEveryCountedIssue(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct {
		name  string
		write func(t *testing.T, r storedOrderRig, key string)
	}{
		{"a full member", func(t *testing.T, r storedOrderRig, key string) {
			r.patch(t, accessOwner, key, map[string]any{"status": "backlog"})
		}},
		{"a limited member's request", func(t *testing.T, r storedOrderRig, key string) {
			r.patch(t, accessRestricted, key, map[string]any{"status": "backlog"})
		}},
		{"a limited member under row security", func(t *testing.T, r storedOrderRig, key string) {
			ctx := limitedToQueue(t.Context(), "PATCH /api/v1/issues/{key}", store.OwnerReadsProjectOrderInputs, store.OwnerRecordsProjectOrder)
			if err := r.storeStatus(ctx, storetest.Request(t, r.database).Pool,
				model.Actor{Kind: "user", ID: accessRestricted}, key, "backlog"); err != nil {
				t.Fatal(err)
			}
		}},
		{"Dispatch itself", func(t *testing.T, r storedOrderRig, key string) {
			if err := r.storeStatus(t.Context(), r.database.Pool, model.Actor{Kind: "system", ID: "dispatch"}, key, "backlog"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			r := newStoredOrderRig(t)
			q := r.issues(t, "QUEUE", "m", "n", "o")
			open := r.issues(t, "OPEN", "b")
			r.turnPrivate(t, "QUEUE")
			seedMember(t, r.database, r.deps, accessRestricted, string(model.MemberRestricted), "QUEUE")
			r.patch(t, accessOwner, open[0], map[string]any{"needs_add": []string{q[2]}})
			r.requireStoredOrder(t, "the public lift", "QUEUE", 1, q[2], q[0], q[1])

			before := r.order(t, "QUEUE", accessOwner).Revision
			writer.write(t, r, q[1])
			r.requireStoredOrder(t, "the write of "+writer.name, "QUEUE", 2, q[2], q[0])
			if after := r.order(t, "QUEUE", accessOwner).Revision; after != before+1 {
				t.Errorf("%s moved QUEUE's revision from %d to %d, want one more", writer.name, before, after)
			}
		})
	}
}

func TestTheOrderReadRuleGrantsNoOrderWrite(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n")
	r.turnPrivate(t, "QUEUE")
	before := r.order(t, "QUEUE", accessOwner)
	head := eventHead(t, r.database)
	ctx := limitedToQueue(t.Context(), "PATCH /api/v1/issues/{key}", store.OwnerReadsProjectOrderInputs)
	err := r.storeStatus(ctx, storetest.Request(t, r.database).Pool,
		model.Actor{Kind: "user", ID: accessRestricted}, q[1], "backlog")
	if !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("a reader-only declaration answered %v, want an undeclared writer refusal", err)
	}
	var status string
	if err := r.database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, q[1]).Scan(&status); err != nil {
		t.Fatal(err)
	}
	after := r.order(t, "QUEUE", accessOwner)
	if status != "todo" || after.Revision != before.Revision || !slices.Equal(after.Keys, before.Keys) ||
		eventHead(t, r.database) != head {
		t.Errorf("the refused writer left status %s, order %+v and event head %d; want todo, %+v and %d",
			status, after, eventHead(t, r.database), before, head)
	}
}

func TestAHiddenWriteRecordsNoMoveOfAnotherWriter(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n")
	h := r.issues(t, "HIDE", "a")
	open := r.issues(t, "OPEN", "b")
	r.turnPrivate(t, "HIDE")
	r.patch(t, accessOwner, h[0], map[string]any{"needs_add": []string{q[1]}})
	r.patch(t, accessOwner, open[0], map[string]any{"needs_add": []string{q[1]}})
	r.requireStoredOrder(t, "the public lift", "QUEUE", 1, q[1], q[0])

	before := r.order(t, "QUEUE", accessOwner).Revision
	if err := r.storeStatus(t.Context(), r.database.Pool, model.Actor{Kind: "user", ID: accessOwner}, h[0], "in_progress", func() {
		seedExec(t, r.database, "OPEN turns private during the hidden write", `update projects set visibility = 'private' where key = 'OPEN'`)
	}); err != nil {
		t.Fatal(err)
	}
	if published := rankOrderPublications(t, r.database, "QUEUE"); len(published) != 1 {
		t.Errorf("the hidden write left QUEUE with %d order events, want the 1 before it", len(published))
	}
	if after := r.order(t, "QUEUE", accessOwner).Revision; after != before+1 {
		t.Errorf("the switch and the hidden write moved QUEUE's revision from %d to %d, want the switch's one more", before, after)
	}
	r.publishOrders(t)
	r.requireStoredOrder(t, "the switch of OPEN", "QUEUE", 2, q...)
}

func TestAPendingNewRevisionPublishesEvenWhenTheOrderReturned(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n")
	h := r.issues(t, "HIDE", "a")
	r.patch(t, accessOwner, h[0], map[string]any{"needs_add": []string{q[1]}})
	announced := r.order(t, "QUEUE", accessOwner)
	count := len(rankOrderPublications(t, r.database, "QUEUE"))
	seedExec(t, r.database, "the first move before publication", `update projects set visibility = 'private' where key = 'HIDE'`)
	middle := r.order(t, "QUEUE", accessOwner)
	if !slices.Equal(middle.Keys, q) || middle.Revision <= announced.Revision {
		t.Fatalf("the reader at B got %+v after A %+v", middle, announced)
	}
	seedExec(t, r.database, "the return move before publication", `update projects set visibility = 'public' where key = 'HIDE'`)
	newest := r.order(t, "QUEUE", accessOwner)
	if !slices.Equal(newest.Keys, announced.Keys) || newest.Revision <= middle.Revision {
		t.Fatalf("the return to A got %+v after B %+v", newest, middle)
	}
	r.publishOrders(t)
	publications := rankOrderPublications(t, r.database, "QUEUE")
	if len(publications) != count+1 {
		t.Fatalf("the return to A has %d events, want %d", len(publications), count+1)
	}
	event := publications[count].Payload
	if event.RankRevision != newest.Revision || event.RankOrder.Revision != newest.Revision ||
		!slices.Equal(event.RankOrder.Keys, announced.Keys) {
		t.Errorf("the reader at B receives %+v, want A %v at revision %d", event, announced.Keys, newest.Revision)
	}
	r.publishOrders(t)
	if got := len(rankOrderPublications(t, r.database, "QUEUE")); got != count+1 {
		t.Errorf("a second pass published %d order events, want %d", got, count+1)
	}
}

func TestALimitedMembersOrderHoldsNoLiftItCannotSee(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n", "o")
	open := r.issues(t, "OPEN", "b")
	r.turnPrivate(t, "QUEUE")
	r.patch(t, accessOwner, open[0], map[string]any{"needs_add": []string{q[2]}})
	stored := []string{q[2], q[0], q[1]}
	r.requireStoredOrder(t, "the public lift", "QUEUE", 1, stored...)

	requests := &server{deps: Deps{Store: storetest.Request(t, r.database)}}
	revision := r.order(t, "QUEUE", accessOwner).Revision
	for _, reader := range []struct {
		name string
		ctx  context.Context
		keys []string
	}{
		{"a limited member", limitedToQueue(t.Context(), "GET /projects/{key}/rank-order"), q},
		{"a full member", store.WithOwnerRules(store.WithViewer(t.Context(),
			store.Viewer{Person: accessOwner, Sees: []string{"OPEN", "QUEUE"}, Open: true}), "GET /projects/{key}/rank-order", nil), stored},
	} {
		request := httptest.NewRequest(http.MethodGet, "/api/v2/projects/QUEUE/rank-order", nil).WithContext(reader.ctx)
		request.SetPathValue("key", "QUEUE")
		response := httptest.NewRecorder()
		requests.getProjectRankOrder(response, request)
		requireTaken(t, "read QUEUE's order as "+reader.name, response, http.StatusOK)
		if read := decodeBody[projectRankOrderAnswer](t, response); read.Revision != revision || !slices.Equal(read.Keys, reader.keys) {
			t.Errorf("%s reads %+v, want revision %d and the keys %v", reader.name, read, revision, reader.keys)
		}
	}
}

type liveFrames struct{ sent []queuedLiveEvent }

func (f *liveFrames) SendWait(_ context.Context, frame any) error {
	event, ok := frame.(queuedLiveEvent)
	if !ok {
		return fmt.Errorf("the events view sent %T", frame)
	}
	f.sent = append(f.sent, event)
	return nil
}

func (*liveFrames) Holds(string) bool { return true }

func TestAMovedOrdersEventIsCutForItsReader(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n", "o")
	r.issues(t, "HIDE", "a")
	r.turnPrivate(t, "QUEUE")
	r.turnPrivate(t, "HIDE")
	first := eventHead(t, r.database)
	r.patch(t, accessOwner, q[1], map[string]any{"status": "backlog"})
	hide := "HIDE"
	agent := model.Actor{Kind: "session", ID: "hidden-agent", Project: &hide, Proven: true}
	if err := r.storeStatus(t.Context(), r.database.Pool, agent, q[2], "backlog"); err != nil {
		t.Fatal(err)
	}

	type orderEvent struct {
		ID      int64       `json:"id"`
		Actor   model.Actor `json:"actor"`
		Payload struct {
			Key          string                  `json:"key"`
			Changed      []string                `json:"changed"`
			RankRevision int64                   `json:"rank_revision"`
			RankOrder    *model.ProjectRankOrder `json:"rank_order"`
			Withheld     []string                `json:"withheld"`
		} `json:"payload"`
	}
	listed := func(t *testing.T, viewer model.Viewer) []model.Event {
		t.Helper()
		rows, err := r.served.readEventRows(withHeldViewer(t.Context(), viewer), model.Actor{}, eventSelect+`
			where e.id > $1 and e.project_key = 'QUEUE' and e.type = 'project.updated' order by e.id`, first)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	live := func(t *testing.T, viewer model.Viewer) []json.RawMessage {
		t.Helper()
		stored := listed(t, *model.ServerViewer)
		page := make([]relayedEvent, len(stored))
		for index, event := range stored {
			encoded, err := encodeLiveEvent(event)
			if err != nil {
				t.Fatal(err)
			}
			page[index] = relayedEvent{Event: event, Encoded: encoded}
		}
		stream := &liveFrames{}
		delivery := socketEventDelivery{server: r.served, stream: stream, sub: "events", ctx: withHeldViewer(t.Context(), viewer)}
		if !delivery.sendPage(t.Context(), first, page) {
			t.Fatal("the events view ended")
		}
		frames := make([]json.RawMessage, len(stream.sent))
		for index, frame := range stream.sent {
			frames[index] = frame.wire.Event
		}
		return frames
	}
	system := model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
	revision := r.order(t, "QUEUE", accessOwner).Revision
	want := []model.ProjectRankOrder{{Revision: revision - 1, Keys: []string{q[0], q[2]}}, {Revision: revision, Keys: []string{q[0]}}}
	for _, reader := range []struct {
		name   string
		viewer model.Viewer
		whole  bool
		agent  string
	}{
		{"a limited member", model.Viewer{Person: accessRestricted, Restricted: true, AnyPrivate: true, Sees: []string{"QUEUE"}}, false, system.ID},
		{"a full member outside the writer's project", model.Viewer{Person: accessFull, Open: true, AnyPrivate: true, Sees: []string{"QUEUE"}}, true, system.ID},
		{"a member of both projects", model.Viewer{Person: accessOwner, Open: true, AnyPrivate: true, Sees: []string{"HIDE", "QUEUE"}}, true, agent.ID},
	} {
		check := func(t *testing.T, frames []json.RawMessage) {
			t.Helper()
			if len(frames) != len(want) {
				t.Fatalf("%s got %d order events, want %d", reader.name, len(frames), len(want))
			}
			for index, frame := range frames {
				var event orderEvent
				if err := json.Unmarshal(frame, &event); err != nil {
					t.Fatal(err)
				}
				payload := event.Payload
				if payload.Key != "QUEUE" || !slices.Equal(payload.Changed, []string{"rank_order"}) || payload.RankRevision != want[index].Revision {
					t.Errorf("%s got %s, want QUEUE's changed rank_order at revision %d", reader.name, frame, want[index].Revision)
				}
				if reader.whole {
					if payload.RankOrder == nil || payload.RankOrder.Revision != want[index].Revision ||
						!slices.Equal(payload.RankOrder.Keys, want[index].Keys) || payload.Withheld != nil {
						t.Errorf("%s got %s, want the whole order %+v", reader.name, frame, want[index])
					}
				} else if payload.RankOrder != nil || !slices.Equal(payload.Withheld, []string{"rank_order"}) || strings.Contains(string(frame), q[0]) {
					t.Errorf("%s got %s, want rank_order withheld by name", reader.name, frame)
				}
				actor := accessOwner
				if index == 1 {
					actor = reader.agent
				}
				if event.Actor.ID != actor || (actor == system.ID) != (event.Actor.Kind == system.Kind) || actor == system.ID && event.Actor.Project != nil {
					t.Errorf("%s got the writer %+v of event %d, want %s", reader.name, event.Actor, index, actor)
				}
			}
		}
		t.Run(reader.name+", listed", func(t *testing.T) {
			rows := listed(t, reader.viewer)
			frames := make([]json.RawMessage, len(rows))
			for index, row := range rows {
				encoded, err := json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				frames[index] = encoded
			}
			check(t, frames)
		})
		t.Run(reader.name+", live", func(t *testing.T) { check(t, live(t, reader.viewer)) })
	}
}

func (r storedOrderRig) deliver(t *testing.T, issue string) {
	t.Helper()
	const number = 71
	seedExec(t, r.database, "the planned merge of "+issue, `insert into workflow_task_slots (issue_key, task_key, task_id, merges)
		values ($1, 'default/one', 'one', true)`, issue)
	seedExec(t, r.database, "the pull request of the planned merge", `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		values ($1, $2, $3, 'default/one')`, protectedDeliveryRepo, number, issue)
	head, merge := deliveryHeadSHA(number), fmt.Sprintf("%040d", 900000+number)
	seedExec(t, r.database, "its merge", `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, merge_commit_sha)
		values ($1, $2, $3, 'legion/work-71', 'main', 'merged', $4, 'title', $5)`, protectedDeliveryRepo, number, head, issue, merge)
	r.publishOrders(t)
	accessWrite(t, r.database, "finalize the merge of "+issue, func(tx pgx.Tx) error {
		_, err := r.deps.Events.Append(t.Context(), tx, issueOwner(issue).event("pull_request.finalized", model.Actor{Kind: "system", ID: "delivery"},
			map[string]any{"repository": protectedDeliveryRepo, "number": number, "base": "main", "state": "merged", "protected": true,
				"head": head, "merge": merge}))
		return err
	})
	r.publishOrders(t)
}

func TestADeliveredBlockerMovesOnlyTheOrdersThatCountIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		private bool
	}{{"a private blocker", true}, {"a public blocker", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStoredOrderRig(t)
			enablePlannedBlockerDelivery(t, r.database)
			q := r.issues(t, "QUEUE", "m", "m")
			waiting, active := q[0], q[1]
			blocker := r.issues(t, "SIDE", "b")[0]
			r.patch(t, accessOwner, active, map[string]any{"status": "in_progress"})
			r.patch(t, accessOwner, active, map[string]any{"needs_add": []string{blocker}})
			requirePublishedOrder(t, r.handler, r.database, "the open public blocker", "QUEUE", 2, waiting, active)
			count := 2
			if row.private {
				r.turnPrivate(t, "SIDE")
				count = 3
				requirePublishedOrder(t, r.handler, r.database, "the blocker's switch to private", "QUEUE", count, active, waiting)
			}
			var unmet []string
			if err := r.database.Pool.QueryRow(t.Context(), `select `+store.IssueUnmetBlockersOf("$1"), active).Scan(&unmet); err != nil ||
				!slices.Equal(unmet, []string{blocker}) {
				t.Errorf("%s waits on %v (%v) while its blocker is open, want %s", active, unmet, err, blocker)
			}

			before := r.order(t, "QUEUE", accessFull).Revision
			r.deliver(t, blocker)
			after := r.order(t, "QUEUE", accessFull).Revision
			if row.private {
				requirePublishedOrder(t, r.handler, r.database, "the delivery of a private blocker", "QUEUE", count, active, waiting)
				if after != before {
					t.Errorf("the delivery of a private blocker raised QUEUE's revision from %d to %d", before, after)
				}
				return
			}
			requirePublishedOrder(t, r.handler, r.database, "the delivery of a public blocker", "QUEUE", count+2, active, waiting)
			if after <= before {
				t.Errorf("the delivery of a public blocker left QUEUE's revision at %d, was %d", after, before)
			}
		})
	}
}
