package actors

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/actorrequests"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

// The route serves an operator's request only for a live actor of the daemon's own project: the
// actor its owner record holds, in the project's atespace, and not intended deleted.
func TestTheOperatorRouteFindsOnlyTheDaemonsOwnLiveActors(t *testing.T) {
	t.Parallel()
	g, owner, _ := spawned(t)
	if err := g.r.Owned(g.ctx, owner.Atespace, owner.UID); err != nil {
		t.Fatalf("Owned of the issue's actor = %v, want nil", err)
	}
	for name, ref := range map[string][2]string{
		"an actor of another project's atespace": {"legion-bet", owner.UID},
		"a UID the daemon holds no record of":    {owner.Atespace, "0b1c2d3e-4f50-4a6b-8c7d-9e0f1a2b3c4d"},
	} {
		if err := g.r.Owned(g.ctx, ref[0], ref[1]); !errors.Is(err, actorrequests.ErrNotOwned) {
			t.Errorf("Owned of %s = %v, want ErrNotOwned", name, err)
		}
	}
	if _, err := g.owners.MarkDeleting(g.ctx, owner.UID, owner.Revision, DeleteRescued); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Owned(g.ctx, owner.Atespace, owner.UID); !errors.Is(err, actorrequests.ErrNotOwned) {
		t.Errorf("Owned of an actor intended deleted = %v, want ErrNotOwned", err)
	}
}

// An admitted suspend suspends the actor at Agent Substrate; an admitted resume resumes it and waits
// for its launcher; a move and a return are refused, since a Legion actor holds no session; a
// request with a body is a bad request.
func TestAnAdmittedSuspendAndResumeActOnTheActor(t *testing.T) {
	t.Parallel()
	g, owner, _ := spawned(t)
	got, err := g.r.Serve(g.ctx, actorrequests.OpSuspend, owner.Atespace, owner.UID, nil)
	if err != nil || got != (Outcome{Actor: owner.Name, UID: owner.UID, State: "SUSPENDED"}) {
		t.Fatalf("Serve(suspend) = %+v, %v, want the actor SUSPENDED", got, err)
	}
	if actor, held := g.actorState(owner); !held || actor.State != substrate.StateSuspended {
		t.Fatalf("Agent Substrate's actor after the suspend = %+v (held %t), want SUSPENDED", actor, held)
	}
	// The fake launcher's link outlives the fake process; a real launcher's ends with its actor.
	if link := g.r.links.Link(owner.UID, owner.UID); link != nil {
		link.Close()
	}
	g.mu.Lock()
	g.launched[owner.UID] = false
	g.mu.Unlock()

	got, err = g.r.Serve(g.ctx, actorrequests.OpResume, owner.Atespace, owner.UID, nil)
	if err != nil || got != (Outcome{Actor: owner.Name, UID: owner.UID, State: "RUNNING"}) {
		t.Fatalf("Serve(resume) = %+v, %v, want the actor RUNNING", got, err)
	}
	if actor, held := g.actorState(owner); !held || actor.State != substrate.StateRunning {
		t.Fatalf("Agent Substrate's actor after the resume = %+v (held %t), want RUNNING", actor, held)
	}
	if link := g.r.links.Link(owner.UID, owner.UID); link == nil || link.Closed() {
		t.Fatal("the resumed actor has no launcher link")
	}

	for _, op := range []actorrequests.Op{actorrequests.OpMove, actorrequests.OpReturn} {
		if _, err := g.r.Serve(g.ctx, op, owner.Atespace, owner.UID, nil); !errors.Is(err, actorrequests.ErrRefused) {
			t.Errorf("Serve(%s) = %v, want ErrRefused", op, err)
		}
	}
	if _, err := g.r.Serve(g.ctx, actorrequests.OpSuspend, owner.Atespace, owner.UID, json.RawMessage(`{"hold":true}`)); !errors.Is(err, actorrequests.ErrBadRequest) {
		t.Errorf("Serve(suspend) with a body = %v, want ErrBadRequest", err)
	}
}

type claimSpy struct {
	mu   sync.Mutex
	asks []actorrequests.ClaimRequest
}

func (c *claimSpy) Issue(_ context.Context, req actorrequests.ClaimRequest) (actorrequests.IssuedClaim, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asks = append(c.asks, req)
	return actorrequests.IssuedClaim{ActorUID: req.ActorUID, ExternalVolumeUID: "5e6f7a8b-9c0d-4e1f-a2b3-c4d5e6f7a8b9", Namespace: actorrequests.RescueNamespace,
		ClaimName: "actor-" + req.ActorUID, ClaimUID: "11111111-2222-4333-8444-555555555555", VolumeName: actorrequests.RescueNamespace + "-" + req.ActorUID, ReadOnly: true}, nil
}

// An admitted rescue copies a suspended actor's work out through the read-only claim that the
// claim writer issues for the work volume Agent Substrate lists, and holds the actor's key lock
// during the copy, so no spawn resumes the actor. It refuses an actor that runs, and a daemon with
// no rescue set up.
func TestAnAdmittedRescueCopiesASuspendedActorsWorkUnderItsLock(t *testing.T) {
	t.Parallel()
	claims := &claimSpy{}
	var lockHeld bool
	var g *rig
	g = newRig(t, func(o *Options) {
		o.Rescue = &Rescue{Claims: claims, Copy: func(_ context.Context, claim actorrequests.IssuedClaim, out io.Writer) error {
			held, _ := g.r.keys.Load(testIssue)
			if mu, ok := held.(*sync.Mutex); ok && !mu.TryLock() {
				lockHeld = true
			} else if ok {
				mu.Unlock()
			}
			_, err := io.WriteString(out, "archive of "+claim.ClaimName)
			return err
		}}
	})
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	rescue := func() (string, error) {
		result, err := g.r.Serve(g.ctx, actorrequests.OpRescue, owner.Atespace, owner.UID, nil)
		if err != nil {
			return "", err
		}
		stream, ok := result.(actorrequests.StreamResult)
		if !ok {
			t.Fatalf("Serve(rescue) = %T, want a StreamResult", result)
		}
		var out bytes.Buffer
		err = stream(&out)
		return out.String(), err
	}
	if _, err := rescue(); !errors.Is(err, actorrequests.ErrRefused) || !strings.Contains(err.Error(), "RUNNING") {
		t.Fatalf("a rescue of an actor that runs = %v, want ErrRefused naming RUNNING", err)
	}
	if _, err := g.r.Serve(g.ctx, actorrequests.OpSuspend, owner.Atespace, owner.UID, nil); err != nil {
		t.Fatal(err)
	}
	actor, _ := g.actorState(owner)
	out, err := rescue()
	if err != nil || out != "archive of actor-"+owner.UID {
		t.Fatalf("a rescue of the suspended actor = %q, %v, want its archive", out, err)
	}
	if !lockHeld {
		t.Error("the copy ran without the actor's key lock held: a spawn could resume the actor during the rescue")
	}
	want := actorrequests.ClaimRequest{ActorUID: owner.UID, Atespace: owner.Atespace, ActorName: owner.Name, Purpose: actorrequests.ClaimRescue}
	if len(actor.Volumes) == 1 {
		want.ExternalVolume = actor.Volumes[0]
	}
	if len(claims.asks) != 1 || claims.asks[0] != want || want.ExternalVolume == "" {
		t.Errorf("the claim writer was asked %+v, want once %+v with the actor's work volume %v", claims.asks, want, actor.Volumes)
	}

	plain, other, _ := spawned(t)
	if _, err := plain.r.Serve(plain.ctx, actorrequests.OpRescue, other.Atespace, other.UID, nil); !errors.Is(err, actorrequests.ErrRefused) {
		t.Errorf("a rescue by a daemon with no rescue set up = %v, want ErrRefused", err)
	}
}
