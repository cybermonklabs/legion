package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

func TestAKelvinLoginIsRefusedNotFoldedOntoAnother(t *testing.T) {
	st := storetest.Open(t)
	err := record(t, st, "\u212aate@example.com", signInBoxOne, signInMachine)
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "23514" || refused.ConstraintName != "person_signins_person_check" {
		t.Errorf("recording a login holding U+212A answered %v, want the table's person check (23514 person_signins_person_check) to refuse it", err)
	}
	live, err := st.PersonSignIns(context.Background(), "kate@example.com")
	if err != nil || len(live) != 0 {
		t.Fatalf("kate@example.com's sign-ins = %+v, %v; want none, since the Kelvin login names someone else", live, err)
	}
}
