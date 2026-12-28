package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// refusingTx answers every row it is asked for with an error, and keeps the statements.
type refusingTx struct {
	pgx.Tx
	statements []string
}

func (tx *refusingTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	tx.statements = append(tx.statements, sql)
	return refusedRow{}
}

type refusedRow struct{}

func (refusedRow) Scan(...any) error { return errors.New("refused") }

// The announcer's transaction tries the requeue of the search items named with a '/' first, and a
// requeue that fails still leaves it to the delivery-rank cutover, whose answer it answers.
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
	if err != nil || committed == nil || !ran {
		t.Fatalf("agreedOnBuild answered a func: %v, error %v, and ran the cutover: %v; want the cutover's answer", committed != nil, err, ran)
	}
	if committed(); !handed {
		t.Error("what agreedOnBuild answers to run after the commit is not the cutover's")
	}
	if len(tx.statements) == 0 || !strings.Contains(tx.statements[0], "release_pass_receipts") {
		t.Errorf("the transaction's first statements were %q, want the read of %s's receipt", tx.statements, store.SlashNamesRequeuePass)
	}
}
