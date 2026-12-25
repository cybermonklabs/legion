package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
)

func (r *holdRig) listing(body map[string]any, gen uint64, paused ...signedrecord.PausedConsumer) map[string]any {
	r.t.Helper()
	at, err := time.Parse(time.RFC3339Nano, body["signed_at"].(string))
	if err != nil {
		r.t.Fatal(err)
	}
	body["paused_consumers"] = paused
	body["sig"] = r.sign(signedrecord.HoldRow(gen, body["phase"].(string), body["hold_id"].(string), at, paused...))
	return body
}

func (r *holdRig) requireListed(what string, fields map[string]json.RawMessage, paused ...signedrecord.PausedConsumer) {
	r.t.Helper()
	row := holdAnswer{fields: fields}
	at, err := time.Parse(time.RFC3339Nano, row.str("signed_at"))
	if err != nil {
		r.t.Fatalf("%s: signed_at %q: %v", what, row.str("signed_at"), err)
	}
	var listed []signedrecord.PausedConsumer
	if raw, ok := fields["paused_consumers"]; ok {
		if err := json.Unmarshal(raw, &listed); err != nil {
			r.t.Fatalf("%s: paused_consumers %s: %v", what, raw, err)
		}
	} else if len(paused) > 0 {
		r.t.Fatalf("%s lists no paused consumers", what)
	}
	if !signedrecord.SamePausedConsumers(listed, paused) {
		r.t.Fatalf("%s lists %v, want %v", what, listed, paused)
	}
	r.requireSigned(what, fields, signedrecord.HoldRow(uint64(row.num("gen")), row.str("phase"), row.str("hold_id"), at, listed...))
}

func TestTheRoutesCarryAHeldRowsPausedConsumers(t *testing.T) {
	t.Parallel()
	rig := newHoldRig(t)
	op := rig.operator()
	a := signedrecord.PausedConsumer{Stream: "ENVOY_CONTROL", Consumer: "dispatch"}
	b := signedrecord.PausedConsumer{Stream: "ENVOY_NOTIFICATIONS", Consumer: "clickhouse-notifications"}
	move := func(body map[string]any) holdAnswer { return rig.do(http.MethodPut, "/v1/nats-hold", op, body) }
	restore := func(body map[string]any) holdAnswer {
		return rig.do(http.MethodPost, "/v1/nats-hold/restore", op, body)
	}
	if _, listed := rig.bootstrap().fields["paused_consumers"]; listed {
		t.Error("a row with no paused consumers is answered with the field, which a build from before it does not send")
	}
	move(rig.listing(rig.moveBody(1, "prepare", "hold-p"), 2, a)).require(t, "a prepare row that lists a consumer", http.StatusBadRequest, "bad_request")
	rig.move(1, "prepare", "hold-p")
	move(rig.listing(rig.moveBody(2, "held", "hold-p"), 3, signedrecord.PausedConsumer{Stream: a.Stream, Consumer: "*"})).
		require(t, "a held row that lists every consumer of a stream", http.StatusBadRequest, "bad_request")
	unsigned := rig.moveBody(2, "held", "hold-p")
	unsigned["paused_consumers"] = []signedrecord.PausedConsumer{a}
	move(unsigned).require(t, "a list the signature does not cover", http.StatusBadRequest, "bad_signature")
	dropped := rig.listing(rig.moveBody(2, "held", "hold-p"), 3, a)
	delete(dropped, "paused_consumers")
	move(dropped).require(t, "a signed list left out of the body", http.StatusBadRequest, "bad_signature")

	rig.requireListed("the held row's move", move(rig.listing(rig.moveBody(2, "held", "hold-p"), 3, b, a)).require(t, "the held row that lists two", http.StatusOK, "").fields, a, b)
	rig.requireListed("GET /v1/nats-hold", rig.do(http.MethodGet, "/v1/nats-hold", op, nil).require(t, "GET /v1/nats-hold", http.StatusOK, "").fields, a, b)

	if _, err := rig.pool.Exec(context.Background(), `delete from nats_hold`); err != nil {
		t.Fatal(err)
	}
	before := rig.holdTables()
	for what, body := range map[string]map[string]any{
		"a restored held row that lists none":           rig.restoreBody(4, "held", "hold-p"),
		"a restored held row that lists one of the two": rig.listing(rig.restoreBody(4, "held", "hold-p"), 4, a),
	} {
		refused := restore(body).require(t, what, http.StatusConflict, "paused_mismatch")
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(refused.fields["held_entry"], &entry); err != nil {
			t.Fatalf("%s: held_entry %s: %v", what, refused.fields["held_entry"], err)
		}
		rig.requireListed(what+": the refusal's held_entry", entry, a, b)
	}
	if after := rig.holdTables(); after != before {
		t.Fatalf("the refused restores changed the hold's tables:\n%s\nwant\n%s", after, before)
	}
	rig.requireListed("the restored row", restore(rig.listing(rig.restoreBody(4, "held", "hold-p"), 4, a, b)).require(t, "the restored held row that lists both", http.StatusOK, "").fields, a, b)
	rig.move(4, "released", "hold-p")
}

func TestAHeldRowRestoredAfterItsPrepareListsNoConsumer(t *testing.T) {
	t.Parallel()
	rig := newHoldRig(t)
	rig.bootstrap()
	rig.move(1, "prepare", "hold-p")
	if _, err := rig.pool.Exec(context.Background(), `delete from nats_hold`); err != nil {
		t.Fatal(err)
	}
	listed := rig.listing(rig.restoreBody(3, "held", "hold-p"), 3, signedrecord.PausedConsumer{Stream: "ENVOY_CONTROL", Consumer: "dispatch"})
	refused := rig.do(http.MethodPost, "/v1/nats-hold/restore", rig.operator(), listed).require(t, "a held row restored after its prepare with a list", http.StatusConflict, "paused_mismatch")
	if entry, named := refused.fields["held_entry"]; named {
		t.Errorf("the refusal names the held entry %s of a hold that has none", entry)
	}
	rig.do(http.MethodPost, "/v1/nats-hold/restore", rig.operator(), rig.restoreBody(3, "held", "hold-p")).
		require(t, "a held row restored after its prepare with no list", http.StatusOK, "")
}
