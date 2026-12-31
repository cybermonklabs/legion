package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/startup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type refusingTx struct {
	pgx.Tx
	savepoints int
}

func (tx *refusingTx) Begin(context.Context) (pgx.Tx, error) {
	tx.savepoints++
	return nil, errors.New("refused")
}

// The announcer's transaction tries the requeue of the search items named with a '/' first. A
// requeue that fails still leaves the transaction to the delivery-rank cutover, whose run after the
// commit is answered, and its error wraps startup.ErrAgreedUndone, so the announcer commits and
// passes again. Where neither queued a row nor answered a func, agreedOnBuild answers none. An error
// of the cutover is answered as it is.
func TestTheFleetsAgreementRequeuesSlashNamesThenCutsTheDeliveryRankOver(t *testing.T) {
	tx := &refusingTx{}
	ran, handed := false, false
	cutover := func(_ context.Context, got pgx.Tx) (func(), error) {
		if got != pgx.Tx(tx) {
			t.Errorf("the cutover runs in %v, want the announcer's transaction", got)
		}
		ran = true
		return func() { handed = true }, nil
	}
	committed, err := agreedOnBuild("abc123", cutover)(context.Background(), tx)
	if tx.savepoints != 1 {
		t.Errorf("the requeue set %d savepoints, want 1", tx.savepoints)
	}
	if !errors.Is(err, startup.ErrAgreedUndone) || committed == nil || !ran {
		t.Fatalf("agreedOnBuild answered a func: %v, error %v, and ran the cutover: %v; want the cutover's func and an error that wraps startup.ErrAgreedUndone",
			committed != nil, err, ran)
	}
	if committed(); !handed {
		t.Error("what agreedOnBuild answers to run after the commit is not the cutover's")
	}

	committed, err = agreedOnBuild("abc123", func(context.Context, pgx.Tx) (func(), error) { return nil, nil })(context.Background(), &refusingTx{})
	if committed != nil || !errors.Is(err, startup.ErrAgreedUndone) {
		t.Errorf("with no row queued and no cutover to hand, agreedOnBuild answered a func: %v, error %v; want no func", committed != nil, err)
	}

	failed := errors.New("cutover failed")
	committed, err = agreedOnBuild("abc123", func(context.Context, pgx.Tx) (func(), error) { return nil, failed })(context.Background(), &refusingTx{})
	if committed != nil || !errors.Is(err, failed) || errors.Is(err, startup.ErrAgreedUndone) {
		t.Errorf("with the cutover failing agreedOnBuild answered a func: %v, error %v; want no func and the cutover's error alone", committed != nil, err)
	}
}

// The fleet's agreement requeues the search items named with a '/' through the store's own pool,
// whose sessions stamp each searchable write, and logs one line for the whole requeue, with its
// count, after the commit: no store.SearchWriteCommittedLine and no other line that names an item it
// queued. The control is the seeded issues' own writes, which log that line.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault), which the store writes its lines to.
func TestTheSlashRequeueLogsOneLineWithItsCount(t *testing.T) {
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	const titled = 3
	seed := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed %s: %v", what, err)
		}
	}
	seed("the project", `insert into projects (key, name, default_assignee) values ('SLSH', 'Slash', 'alice@d.example')`)
	for n := 1; n <= titled; n++ {
		seed(fmt.Sprintf("issue %d", n), `insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'SLSH', $2, $3, '{"kind":"user","id":"alice"}', $4)`,
			fmt.Sprintf("SLSH-%d", n), n, fmt.Sprintf("Dispatch/Legion/Envoy %d", n), fmt.Sprintf("%08d", n))
	}
	before := len(logged.String())
	if seeded := logged.Lines(store.SearchWriteCommittedLine); !strings.Contains(seeded, `"id":"SLSH-1"`) {
		t.Fatalf("control: the seeded issue SLSH-1 logged no committed-write line, so this pool stamps no write; logged %q", seeded)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	committed, err := agreedOnBuild("abc123", func(context.Context, pgx.Tx) (func(), error) { return nil, nil })(ctx, tx)
	if err != nil || committed == nil {
		t.Fatalf("agreedOnBuild answered a func: %v, error %v; want a func and no error", committed != nil, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	committed()

	var counts []float64
	var naming []string
	stamped := 0
	for _, line := range strings.Split(strings.TrimSpace(logged.String()[before:]), "\n") {
		var entry struct {
			Msg  string   `json:"msg"`
			Rows *float64 `json:"rows"`
		}
		if line == "" || json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		if strings.Contains(line, "SLSH-") {
			naming = append(naming, line)
		}
		switch entry.Msg {
		case store.SearchWriteCommittedLine:
			stamped++
		case slashRequeueLine:
			if entry.Rows != nil {
				counts = append(counts, *entry.Rows)
			}
		}
	}
	if stamped != 0 || len(naming) != 0 || len(counts) != 1 || counts[0] != titled {
		t.Errorf("the requeue logged %d committed-write lines, %d lines naming a queued item %v, and its own line with counts %v; want one line with %d rows and no other",
			stamped, len(naming), naming, counts, titled)
	}
}
