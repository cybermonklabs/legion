package main

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/startup"
)

// refusingTx refuses the requeue's savepoint, and counts the tries.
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
// passes again. Where neither queued a row nor answered a func, agreedOnBuild answers none, so a
// testhooks build that holds the cutover holds at no such pass. An error of the cutover is answered
// as it is.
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
