package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestItemRawViewerKeepsAWriteHoldOutOfItsCandidateStatement(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	rig := newEveryProjectRig(t)
	served, pool := rig.served, rig.served.deps.Store.Pool
	seedExec(t, rig.database, "a result source that needs the private project", `update messages set copied_project_keys = array[$2::text] where id=$1::uuid`, ownProjectMessage, privateTestProject)
	for _, callbackFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("callback_fails_%t", callbackFails), func(t *testing.T) {
			ctx := served.requestContext(withRequestViewer(t.Context(), scopedSnapshotReader(privateTestProject)))
			ctx = store.WithOwnerRules(ctx, "item raw viewer test", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerReadsRepositoryReferences})
			raw, err := served.requestViewer(ctx)
			if err != nil || raw.EveryProject || !slices.Equal(raw.Sees, []string{brokerTestProject}) {
				t.Fatalf("raw grants = %+v, %v, want only %s without every-project authority", raw, err, brokerTestProject)
			}
			holdListedProject(ctx, raw, privateTestProject)
			tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			heldSees := brokerTestProject + "," + privateTestProject
			assertSnapshotSettings(t, ctx, tx, heldSees, snapshotReader, "every-project-session", privateTestProject, true)
			var source bool
			if err := tx.QueryRow(ctx, `select exists(select from messages where id=$1::uuid)`, ownProjectMessage).Scan(&source); err != nil || !source {
				t.Fatalf("authorized held source before candidate = %t, %v, want true", source, err)
			}
			seedExec(t, rig.database, "change grants after their one request resolution", `update people set member_kind='restricted' where email=$1`, snapshotReader)
			defer seedExec(t, rig.database, "restore the reader after the independent request", `update people set member_kind='full' where email=$1`, snapshotReader)
			refused := errors.New("candidate refused")
			err = served.withRawItemViewer(ctx, tx, func(readCtx context.Context) error {
				viewer := viewerFrom(readCtx)
				if !slices.Equal(viewer.Sees, []string{brokerTestProject}) || viewer.EveryProject || viewer.Restricted || viewer.Session != "every-project-session" || viewer.HeldTo != privateTestProject {
					t.Errorf("candidate context changed the once-resolved caller or grants: %+v", viewer)
				}
				assertSnapshotSettings(t, readCtx, tx, brokerTestProject, snapshotReader, "every-project-session", privateTestProject, true)
				var hidden bool
				if err := tx.QueryRow(readCtx, `select exists(select from messages where id=$1::uuid)`, ownProjectMessage).Scan(&hidden); err != nil {
					return err
				}
				if hidden {
					t.Error("the candidate statement read the private source through the write hold")
				}
				if callbackFails {
					return refused
				}
				return nil
			})
			if callbackFails && !errors.Is(err, refused) || !callbackFails && err != nil {
				t.Fatalf("candidate callback returned %v, want callback failure=%t", err, callbackFails)
			}
			assertSnapshotSettings(t, ctx, tx, heldSees, snapshotReader, "every-project-session", privateTestProject, true)
			if viewer := viewerFrom(ctx); !slices.Equal(viewer.Sees, []string{brokerTestProject, privateTestProject}) {
				t.Errorf("candidate discarded the later write's authorized hold: %+v", viewer)
			}
			var written int
			if err := tx.QueryRow(ctx, `with changed as (update messages set body='Authorized held write.' where id=$1::uuid returning 1) select count(*) from changed`, ownProjectMessage).Scan(&written); err != nil || written != 1 {
				t.Fatalf("write after candidate changed %d rows, %v, want the held source row", written, err)
			}
			seedExec(t, rig.database, "restore the reader for the next independent request", `update people set member_kind='full' where email=$1`, snapshotReader)
		})
	}
}

func TestItemRawViewerUsesTheTransactionsSnapshotWithoutTheRequestHold(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	rig := newEveryProjectRig(t)
	served, pool := rig.served, rig.served.deps.Store.Pool
	ctx := served.requestContext(withRequestViewer(t.Context(), scopedSnapshotReader(privateTestProject)))
	ctx = store.WithOwnerRules(ctx, "item snapshot raw viewer test", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerReadsRepositoryReferences})
	original, err := served.requestViewer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	holdListedProject(ctx, original, privateTestProject)
	seedExec(t, rig.database, "a project granted only after the ordinary viewer was resolved", `insert into projects(key,name,default_assignee,owner) values('RAWLATER','Later raw grant',$1,$1)`, brokerTestPerson)
	tx := beginEveryProjectSnapshot(t, ctx, pool)
	err = served.withRawItemViewer(ctx, tx, func(readCtx context.Context) error {
		viewer := viewerFrom(readCtx)
		if !slices.Equal(viewer.Sees, []string{brokerTestProject, "RAWLATER"}) || viewer.EveryProject || viewer.Person != snapshotReader || viewer.Session != "every-project-session" {
			t.Errorf("snapshot candidate used stale grants or the write hold: %+v", viewer)
		}
		assertSnapshotSettings(t, readCtx, tx, brokerTestProject+",RAWLATER", snapshotReader, "every-project-session", privateTestProject, true)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	assertSnapshotSettings(t, ctx, tx, brokerTestProject+",RAWLATER", snapshotReader, "every-project-session", privateTestProject, true)
}

func TestItemRawViewerRefusesMissingOrSyntheticProvenanceBeforeContent(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	rig := newEveryProjectRig(t)
	served := rig.served
	for _, name := range []string{"missing", "unresolved", "held synthetic", "server viewer", "cached error", "another caller", "undeclared metadata"} {
		t.Run(name, func(t *testing.T) {
			ctx := served.requestContext(withRequestViewer(t.Context(), model.BrowserActor(snapshotReader)))
			ctx = store.WithOwnerRules(ctx, "item raw provenance test", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerReadsRepositoryReferences})
			if _, err := served.requestViewer(ctx); err != nil {
				t.Fatal(err)
			}
			tx, err := served.deps.Store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			lazy := ctx.Value(requestViewerKey{}).(*lazyViewer)
			switch name {
			case "missing":
				ctx = context.WithValue(ctx, requestViewerKey{}, (*lazyViewer)(nil))
			case "unresolved":
				lazy.read.Store(false)
			case "held synthetic":
				lazy.held = true
			case "server viewer":
				lazy.viewer.All = true
			case "cached error":
				lazy.err = errors.New("access resolution failed")
			case "another caller":
				ctx = withReadViewer(ctx, &lazyViewer{caller: model.BrowserActor(brokerTestPerson), viewer: lazy.viewer})
			case "undeclared metadata":
				ctx = store.WithOwnerRules(ctx, "item raw provenance test", []store.OwnerRule{store.OwnerReadsAccess})
			}
			called := false
			err = served.withRawItemViewer(ctx, tx, func(readCtx context.Context) error {
				called = true
				var hidden bool
				return tx.QueryRow(readCtx, `select exists(select from messages where id=$1::uuid)`, ownProjectMessage).Scan(&hidden)
			})
			if err == nil || called {
				t.Fatalf("%s provenance ran protected content=%t, error=%v", name, called, err)
			}
			if name == "undeclared metadata" && !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
				t.Errorf("missing declaration returned %v, want ErrOwnerRuleNotDeclared", err)
			}
		})
	}
}

func TestItemRawViewerKeepsAnUninstalledHoldOutOfAReadOnlyTransaction(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	rig := newEveryProjectRig(t)
	served := rig.served
	ctx := served.requestContext(withRequestViewer(t.Context(), scopedSnapshotReader(privateTestProject)))
	ctx = store.WithOwnerRules(ctx, "item read-only raw viewer test", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerReadsRepositoryReferences})
	raw, err := served.requestViewer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	holdListedProject(ctx, raw, privateTestProject)
	tx, err := served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	assertSnapshotSettings(t, ctx, tx, brokerTestProject, snapshotReader, "every-project-session", privateTestProject, true)
	if err := served.withRawItemViewer(ctx, tx, func(readCtx context.Context) error {
		viewer := viewerFrom(readCtx)
		if !slices.Equal(viewer.Sees, []string{brokerTestProject}) {
			t.Errorf("read-only candidate used the cached write hold: %+v", viewer)
		}
		assertSnapshotSettings(t, readCtx, tx, brokerTestProject, snapshotReader, "every-project-session", privateTestProject, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	assertSnapshotSettings(t, ctx, tx, brokerTestProject, snapshotReader, "every-project-session", privateTestProject, true)
}

func TestItemRawViewerReadsUnderEachRoleOfARequest(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	const (
		allPublic  = `update projects set visibility = 'public' where visibility <> 'public'`
		noneBefore = `delete from project_privacy_preparations`
		oneLimited = `insert into people (email, member_kind) values ('limited-beside-owner', 'restricted')`
	)
	for _, test := range []struct {
		name, role string
		world      []string
		reads      bool
	}{
		{"the request role", store.RequestRole, nil, true},
		{"the open role", store.OpenRole, nil, true},
		{"the tables' owner beside a private project", "none", nil, false},
		{"the tables' owner beside a limited member", "none", []string{allPublic, noneBefore, oneLimited}, false},
		{"the tables' owner while everybody sees everything", "none", []string{allPublic, noneBefore}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			rig := newEveryProjectRig(t)
			served := rig.served
			ctx := served.requestContext(withRequestViewer(t.Context(), scopedSnapshotReader(privateTestProject)))
			ctx = store.WithOwnerRules(ctx, "item raw viewer role test", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerReadsRepositoryReferences})
			raw, err := served.requestViewer(ctx)
			if err != nil {
				t.Fatal(err)
			}
			holdListedProject(ctx, raw, privateTestProject)
			if ctx.Value(requestViewerKey{}).(*lazyViewer).hold.Load() == nil {
				t.Fatal("the request holds no listed project, so the read never asks for the role")
			}
			for _, statement := range test.world {
				if _, err := rig.database.Pool.Exec(t.Context(), statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			tx, err := served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			if _, err := tx.Exec(ctx, `select set_config('role', $1, true)`, test.role); err != nil {
				t.Fatal(err)
			}
			read := false
			err = served.withRawItemViewer(ctx, tx, func(context.Context) error {
				read = true
				return nil
			})
			if read != test.reads || (err == nil) != test.reads {
				t.Errorf("as %s the candidate read ran = %t with %v, want %t", test.role, read, err, test.reads)
			}
		})
	}
}

func TestItemRawViewerRollsBackWhenItCannotRestoreTheWriteHold(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	rig := newEveryProjectRig(t)
	served := rig.served
	ctx := served.requestContext(withRequestViewer(t.Context(), scopedSnapshotReader(privateTestProject)))
	ctx = store.WithOwnerRules(ctx, "item restore raw viewer test", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerReadsRepositoryReferences})
	raw, err := served.requestViewer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	holdListedProject(ctx, raw, privateTestProject)
	tx, err := served.deps.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	err = served.withRawItemViewer(ctx, tx, func(readCtx context.Context) error {
		var value int
		return tx.QueryRow(readCtx, `select 1/0`).Scan(&value)
	})
	if err == nil {
		t.Fatal("an aborted candidate and failed hold restoration returned no error")
	}
	var value int
	if later := tx.QueryRow(ctx, `select 1`).Scan(&value); !errors.Is(later, pgx.ErrTxClosed) {
		t.Fatalf("failed hold restoration left a transaction usable: %v, want ErrTxClosed", later)
	}
}

func TestItemRawViewerRefusesAHeldTransactionThatRunsAsTheOwner(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	served := newEveryProjectRig(t).served
	ctx := served.requestContext(withRequestViewer(t.Context(), scopedSnapshotReader(privateTestProject)))
	ctx = store.WithOwnerRules(ctx, "item owner raw viewer test", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerReadsRepositoryReferences})
	raw, err := served.requestViewer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	holdListedProject(ctx, raw, privateTestProject)
	tx, err := served.deps.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	called := false
	read := func(context.Context) error {
		called = true
		return nil
	}
	if err := store.AsOwner(ctx, tx, store.OwnerReadsRepositoryReferences, func(tx pgx.Tx) error {
		return served.withRawItemViewer(ctx, tx, read)
	}); err == nil || called {
		t.Fatalf("a candidate inside the owner's operation ran: %t, error %v; want it refused", called, err)
	}
	if err := served.withRawItemViewer(ctx, tx, read); err != nil || !called {
		t.Fatalf("a candidate after the owner's operation ran: %t, error %v; want it run", called, err)
	}
}

func TestItemRawViewerWithoutAHoldSendsOnlyItsCandidateStatement(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	rig := newEveryProjectRig(t)
	served := rig.served
	ctx := served.requestContext(withRequestViewer(t.Context(), model.BrowserActor(snapshotReader)))
	ctx = store.WithOwnerRules(ctx, "item no-hold raw viewer test", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerReadsRepositoryReferences})
	if _, err := served.requestViewer(ctx); err != nil {
		t.Fatal(err)
	}
	tx, err := served.deps.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	counted := &itemRawViewerStatements{Tx: tx}
	err = served.withRawItemViewer(ctx, counted, func(readCtx context.Context) error {
		var role string
		if err := counted.QueryRow(readCtx, `select current_user::text`).Scan(&role); err != nil {
			return err
		}
		if role != store.RequestRole {
			t.Errorf("candidate ran as %s, want %s", role, store.RequestRole)
		}
		return nil
	})
	if err != nil || len(counted.sent) != 1 || strings.Contains(strings.Join(counted.sent, " "), "set_config") {
		t.Fatalf("no-hold scope sent %v, error=%v, want only the ordinary candidate statement", counted.sent, err)
	}
}

type itemRawViewerStatements struct {
	pgx.Tx
	sent []string
}

func (q *itemRawViewerStatements) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.sent = append(q.sent, sql)
	return q.Tx.Query(ctx, sql, args...)
}

func (q *itemRawViewerStatements) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.sent = append(q.sent, sql)
	return q.Tx.QueryRow(ctx, sql, args...)
}

func (q *itemRawViewerStatements) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q.sent = append(q.sent, sql)
	return q.Tx.Exec(ctx, sql, args...)
}

func (q *itemRawViewerStatements) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, query := range batch.QueuedQueries {
		q.sent = append(q.sent, query.SQL)
	}
	return q.Tx.SendBatch(ctx, batch)
}
