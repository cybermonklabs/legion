//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// claimScopeWrite is the claim route's write of the claim's scope on the claimant's known
// record. A leader read of that record made beneath it is the write's own read of the record it
// writes over, made after the claim's admission judged the record.
const claimScopeWrite = "session.(*KnownSessions).RecordClaimScopeWithin"

// readUnder answers whether function is on the calling goroutine's stack, inlined or not.
func readUnder(function string) bool {
	pcs := make([]uintptr, 128)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, function) {
			return true
		}
		if !more {
			return false
		}
	}
}

// A bound session's own claim judges its known record (refreshedClaimAdmitted), and the claim's
// scope write lands only on a record of the authority that judgement read: the admitted record's
// principal, key, key holder and recorded mark (ClaimRegistration.WithAuthority). Between the
// judgement and the scope write, each row puts a record in the claimant's place: one of another
// principal and key, on which the claim's scope must not land, and, as the control row, one of the
// judged principal and key with another scope, on which it must.
func TestAClaimsKnownScopeKeepsTheAuthorityOfTheRecordItsAdmissionJudged(t *testing.T) {
	t.Parallel()
	const (
		role           = "_.tester-claim-authority"
		otherPrincipal = "person:grace@example.com"
		otherKey       = "tester-grace-key-thumbprint"
	)
	for _, row := range []struct {
		name  string
		other bool
	}{
		{"another principal and key hold the record when the claim's scope write reads it", true},
		{"control: the judged principal and key hold the record when the claim's scope write reads it", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			token := rig.personToken(privOwner, "PUB")
			if registered := rig.call(t, http.MethodPost, token, subscribeRoute, consumerRegistration(privOwner, "epoch-1", "notifications.team.tester-authority")); registered.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: the claimant's registration answered %d %s", registered.Code, strings.TrimSpace(registered.Body.String()))
			}
			ctx := testwait.Context(t)

			kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatalf("UNKNOWN: open the known-session bucket: %v", err)
			}
			stored, err := kv.Get(privOwner)
			if err != nil {
				t.Fatalf("UNKNOWN: read the claimant's known record: %v", err)
			}
			if kvchunk.IsManifest(stored.Value()) {
				t.Fatal("UNKNOWN: the claimant's known record is stored in chunks; the row puts a record held in one value in its place")
			}
			var judged session.KnownSession
			if err := json.Unmarshal(stored.Value(), &judged); err != nil {
				t.Fatalf("UNKNOWN: decode the claimant's known record: %v", err)
			}
			if !judged.PrincipalRecorded || judged.Principal == "" || judged.KeyThumbprint == "" || judged.Principal == otherPrincipal || judged.KeyThumbprint == otherKey {
				t.Fatalf("UNKNOWN: the claimant's known record names principal %q (recorded %t) and key %q; the row needs the claimant's own recorded principal and key on the record the claim judges",
					judged.Principal, judged.PrincipalRecorded, judged.KeyThumbprint)
			}

			replacement := judged
			replacement.LastSeen = time.Now().UnixMilli()
			if row.other {
				replacement.Principal, replacement.KeyThumbprint = otherPrincipal, otherKey
				replacement.KeyPrincipal, replacement.KeyPrincipalThumbprint, replacement.ProofHash = "", "", ""
			}
			replacement.Scope = session.NewKnownScope(replacement.Principal, session.TokenProjects{Named: []string{"OPEN"}}).WithCredential(true)
			value, err := json.Marshal(replacement)
			if err != nil {
				t.Fatalf("UNKNOWN: encode the record put in the claimant's place: %v", err)
			}

			reads := &knownLeaderReads{}
			rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(reads.wrap))
			reads.open(t, rig.url)
			rig.rebuildRoutes()
			var once atomic.Bool
			placed := make(chan error, 1)
			reads.arm(privOwner, func(context.Context, int) error {
				if readUnder(claimScopeWrite) && once.CompareAndSwap(false, true) {
					_, err := kv.Put(privOwner, value)
					placed <- err
				}
				return nil
			}, nil)
			answer := rig.claimAs(t, token, privOwner, role)
			reads.disarm()
			select {
			case err := <-placed:
				if err != nil {
					t.Fatalf("UNKNOWN: put the record in the claimant's place when the claim's scope write read it: %v", err)
				}
			default:
				t.Fatalf("UNKNOWN: the claim answered %d %s, and no scope write of the claim read the known record of %s; the row puts its record in place at that read",
					answer.Code, strings.TrimSpace(answer.Body.String()), privOwner)
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: the claim answered %d %s; the row needs a claim that lands", answer.Code, strings.TrimSpace(answer.Body.String()))
			}
			entry, found, err := rig.deps.sessions.StoredByWriter(ctx, privOwner)
			if err != nil || !found || entry.AdmissionToken == "" {
				t.Fatalf("UNKNOWN: the claimant's entry after the claim is %+v (found %t, %v); the row needs it under an admission token", entry, found, err)
			}
			after, found, err := rig.deps.known.Read(ctx, privOwner)
			if err != nil || !found {
				t.Fatalf("UNKNOWN: read the claimant's known record after the claim: found %t, %v", found, err)
			}
			registration := ""
			if after.Scope != nil {
				registration = after.Scope.Registration()
			}

			if row.other {
				if after.Principal != otherPrincipal || after.KeyThumbprint != otherKey || !slices.Equal(after.ScopeProjects(), []string{"OPEN"}) {
					t.Errorf("the claim judged the record of %s (key %s), and its scope write changed the record of %s (key %s) that took its place before the write: the record names %q, key %q, projects %v, registration %q; want %q, %q, [OPEN] as the other registration left it",
						judged.Principal, judged.KeyThumbprint, otherPrincipal, otherKey, after.Principal, after.KeyThumbprint, after.ScopeProjects(), registration, otherPrincipal, otherKey)
				}
				return
			}
			if after.Principal != judged.Principal || after.KeyThumbprint != judged.KeyThumbprint || !after.ScopeRecorded() || !slices.Equal(after.ScopeProjects(), []string{"PUB"}) || registration != entry.AdmissionToken {
				t.Errorf("the claim judged the record of %s (key %s), and a record of the same principal and key stood at its scope write: the record names %q, key %q, projects %v (recorded %t), registration %q; want the claim's scope [PUB] under its registration %q",
					judged.Principal, judged.KeyThumbprint, after.Principal, after.KeyThumbprint, after.ScopeProjects(), after.ScopeRecorded(), registration, entry.AdmissionToken)
			}
		})
	}
}
