package api_test

import (
	"context"
	"net/http"
	"testing"
)

func TestHoldReaderKeepsTheSelectedRowsTransactionClock(t *testing.T) {
	rig := newHoldRig(t)
	issuer, key := rig.withGoogleReader()
	rig.bootstrap()
	if _, err := rig.pool.Exec(context.Background(), `alter table nats_hold rename to nats_hold_stored;
		create view nats_hold as select id, gen, phase, hold_id, reason, now() as updated_at, updated_by, signed_at, sig from nats_hold_stored`); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{issuer.Mint(t, key, holdReaderClaims(issuer)), rig.operator()} {
		answer := rig.do(http.MethodGet, "/v1/nats-hold", token, nil).require(t, "transaction-clock view", http.StatusOK, "")
		if answer.str("now") == "" || answer.str("now") != answer.str("updated_at") || answer.str("now") != answer.str("effective_at") {
			t.Fatalf("route paired selected row with another transaction's clock: %s", answer.body)
		}
	}
}
