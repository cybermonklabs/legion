package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestATakeoverRecordThatNothingMovesIsWrittenOncePerRefresh(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, b, role = "ses_rw_a", "ses_rw_b", "rw"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	first := rig.sendTo(a, role, 1, "before the takeover")
	next := rig.relayed(b, answerDone)
	rig.claim(rig.mux, b, role)
	crashAwaitEvents(t, next, first, nil, "the new holder, from the claim's own pass")
	rig.idle(rig.cfg(), role)
	records, err := rig.harness.client.TakeoverRecords(rig.ctx, role)
	if err != nil || len(records) != 1 {
		t.Fatalf("the takeover records of %s: %d, %v; want one", role, len(records), err)
	}
	latest := records[0]
	latest.Written = rig.clock.Now()
	var writes atomic.Int32
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{beforeRecordWrite: func(r, previous string, _ uint64, _ bool) {
		if r == role && previous == a {
			writes.Add(1)
		}
	}})
	listeners := []listenerDeliveryHandlerConfig{rig.cfg(), rig.anotherListener()}
	pass := func(cfg listenerDeliveryHandlerConfig) {
		t.Helper()
		result, err := runTakeoverPass(rig.ctx, cfg, latest)
		if err != nil {
			t.Fatalf("a pass of %s's record: %v", role, err)
		}
		latest = result.record
	}

	t.Run("control: a pass that copies writes the record at once", func(t *testing.T) {
		before, at := writes.Load(), latest.Record.Next
		rig.lateForward(a, role, "stored after the record's last write")
		pass(listeners[0])
		if got := writes.Load() - before; got != 1 {
			t.Fatalf("the pass that copied wrote the record %d times; want 1", got)
		}
		if latest.Record.Next <= at {
			t.Fatalf("the record's sequence is %d after the copy; want past %d", latest.Record.Next, at)
		}
	})

	t.Run("a record nothing moves, two listeners sweeping every five minutes for an hour: four writes", func(t *testing.T) {
		const hour = time.Hour
		before := writes.Load()
		for elapsed := time.Duration(0); elapsed < hour; elapsed += roleWakeInterval {
			rig.clock.advance(roleWakeInterval)
			for _, cfg := range listeners {
				pass(cfg)
			}
		}
		if got, want := writes.Load()-before, int32(hour/takeoverRecordRefresh); got != want {
			t.Fatalf("the record was written %d times in the hour; want %d, once per takeoverRecordRefresh", got, want)
		}
	})
}

func TestEveryRoleTakeoverReconcilesTheFormerHoldersKnownTopics(t *testing.T) {
	t.Parallel()
	const holder, taker, kept = "ses_record_former", "ses_record_taker", "notifications.team.former-kept"
	for _, row := range []struct {
		name, role string
		takeover   bool
	}{
		{"an ordinary role takeover", "reviewer", true},
		{"control: no takeover", "reviewer", false},
		{"control: a controller role takeover", contracts.ControllerRoleToken("infra"), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			rig.relays.clearOwned(nil)
			token := rig.namedToken(holder, "INFRA")
			requireStatus(t, rig.subscribe(t, token, holder, kept), http.StatusOK, "the former holder's registration")
			requireStatus(t, rig.claimAs(t, token, holder, row.role), http.StatusOK, "the original role claim")
			lane := contracts.RoleTopicPrefix + row.role
			body := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"title":"the full registration while holding a role","capabilities":["aside"],"topics":[%q,%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, holder, kept, lane)
			requireStatus(t, rig.call(t, http.MethodPost, token, subscribeRoute, body), http.StatusOK, "the full registration while holding the role")
			before, found, err := rig.deps.known.Read(testwait.Context(t), holder)
			if err != nil || !found || !slices.Contains(before.Topics, lane) {
				t.Fatalf("the full registration did not record the held role: %+v, found %t, %v", before, found, err)
			}
			if row.takeover {
				claiming := rig.namedToken(taker, "INFRA")
				requireStatus(t, rig.subscribe(t, claiming, taker, kept), http.StatusOK, "the claimant's registration")
				requireStatus(t, rig.claimAs(t, claiming, taker, row.role), http.StatusOK, "the takeover")
			}
			claim, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), row.role)
			wantHolder := holder
			if row.takeover {
				wantHolder = taker
			}
			if err != nil || claim.HolderSessionID != wantHolder {
				t.Fatalf("the authoritative claim names %q, %v; want %s", claim.HolderSessionID, err, wantHolder)
			}
			interest, _, err := rig.deps.registry.FromLeader(testwait.Context(t), holder)
			if err != nil {
				t.Fatal(err)
			}
			record, found, err := rig.deps.known.Read(testwait.Context(t), holder)
			if err != nil || !found {
				t.Fatalf("read the former holder's record: found %t, %v", found, err)
			}
			if slices.Contains(interest.Topics, lane) == row.takeover || slices.Contains(record.Topics, lane) == row.takeover {
				t.Errorf("takeover %t left former holder row %v and known topics %v", row.takeover, interest.Topics, record.Topics)
			}
			if !slices.Contains(interest.Topics, kept) || !slices.Contains(record.Topics, kept) || record.Title != before.Title || !slices.Equal(record.Capabilities, before.Capabilities) || record.Principal != before.Principal || record.KeyThumbprint != before.KeyThumbprint || record.ProofHash != before.ProofHash || !slices.Equal(record.ScopeProjects(), before.ScopeProjects()) {
				t.Errorf("the takeover changed unrelated registration fields: before %+v, after %+v, row %v", before, record, interest.Topics)
			}
			sessions, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			if err := sessions.Delete(holder); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the registry route to use the durable stopped record", func() bool {
				_, err := rig.deps.sessions.Get(holder)
				return errors.Is(err, natsgo.ErrKeyNotFound)
			})
			reader := rig.personToken("ses_former_reader", "INFRA")
			answer := rig.call(t, http.MethodGet, reader, "/v1/registry/"+holder+"?include=stopped", "")
			requireStatus(t, answer, http.StatusOK, "the authorized stopped-record read")
			var shown listenerwire.StoppedSessionInfo
			if err := json.Unmarshal(answer.Body.Bytes(), &shown); err != nil {
				t.Fatal(err)
			}
			if !shown.FromRecord || slices.Contains(shown.Topics, lane) == row.takeover || !slices.Contains(shown.Topics, kept) {
				t.Errorf("the stopped registry answer exposes incorrect former-holder topics: %+v", shown)
			}
		})
	}
}

func TestARoleClaimCompletesTheClaimantsKnownTopicReconciliation(t *testing.T) {
	t.Parallel()
	const target, kept, removed, role = "ses_claimant_reconcile", "notifications.team.claimant-kept", "notifications.team.claimant-removed", "reviewer"
	rig := newPrivateRig(t)
	rig.relays.clearOwned(nil)
	token := rig.namedToken(target, "INFRA")
	requireStatus(t, rig.subscribe(t, token, target, kept, removed), http.StatusOK, "the claimant's full registration")
	before, found, err := rig.deps.known.Read(testwait.Context(t), target)
	if err != nil || !found {
		t.Fatalf("read the claimant's original record: found %t, %v", found, err)
	}
	if _, err := rig.deps.registry.Remove(testwait.Context(t), target, []string{removed}, store.RoleReleaseAuthority{}, nil); err != nil {
		t.Fatalf("remove the topic before the claimant's row write: %v", err)
	}
	requireStatus(t, rig.claimAs(t, token, target, role), http.StatusOK, "the role claim after a missed earlier reconciliation")
	interest, _, err := rig.deps.registry.RefreshAtLeader(testwait.Context(t), target)
	if err != nil {
		t.Fatal(err)
	}
	record, found, err := rig.deps.known.Read(testwait.Context(t), target)
	if err != nil || !found || slices.Contains(interest.Topics, removed) || slices.Contains(record.Topics, removed) || !slices.Contains(record.Topics, kept) {
		t.Errorf("the answered row writer left row %v and record %v, found %t, error %v", interest.Topics, record.Topics, found, err)
	}
	if slices.Contains(record.Topics, contracts.RoleTopicPrefix+role) || record.Title != before.Title || !slices.Equal(record.Capabilities, before.Capabilities) || record.Principal != before.Principal {
		t.Errorf("the claim added a non-registration topic or replaced registration fields: before %+v, after %+v", before, record)
	}
}
