package actors

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
)

// helloBound bounds a hello's token check and owner read.
const helloBound = 10 * time.Second

const adoptionWait = 5 * time.Second

// The resolver's refusals, which the stream writes to the launcher and logs.
const (
	refuseToken      = "launcher token is not a valid actor token"
	refuseSpace      = "launcher actor token is not of this project's atespace"
	refuseActor      = "launcher hello names another actor"
	refuseUnowned    = "actor is not one this daemon owns"
	refuseRole       = "launcher role is not one of its actor's roles"
	refuseOwner      = "actor owner record is unavailable"
	refuseOtherIssue = "actor launcher is adopted for another issue than its owner record's"
	refuseNoLink     = "actor has no launcher link open"
	refuseActivation = "launcher role hello is of another activation than its actor's launcher link"
	refuseRecorded   = "launcher role hello is not of the activation its actor's owner record holds"
	refuseUnadopted  = "actor is not adopted on its launcher link"
)

// LauncherResolver authenticates each launcher hello by its actor token, verified for the launcher
// audience: the token proves the actor (its atespace, name and UID), never a role. The hello must
// name that actor, and the actor must be one this daemon owns, by its live owner record. An actor
// hello takes the actor link; a role hello is admitted only for a slot that the daemon adopts into
// an actor of the record's kind, only in the activation of the actor's open link, only when that
// is the activation the owner record holds (Owner.Activation: the UID Agent Substrate answered
// the daemon's last resume with, which the daemon writes before it waits for the link), and only
// once that link's launcher is adopted for the record's key: by the daemon's adoption on that
// connection, or by the first adoption the launcher names in its hello. A record that holds no
// activation while the link serves has the resume sent again for it (activationFor), and the hello
// is judged by the record that answer leaves: one that still holds none admits no role. Its claim
// is the record's: the issue's role, or the project's controller. An actor hello whose token names
// another issuer than Options.CallerIssuer (caller_records.issuer) is admitted with a warning: the
// caller record names each actor by that issuer, so it matches none of this actor's model calls.
func (r *Runtime) LauncherResolver() stream.LauncherResolver {
	return func(hello shimwire.LauncherHello) (stream.LauncherHandler, shimwire.LauncherHelloAck, string) {
		ctx, cancel := context.WithTimeout(context.Background(), helloBound)
		defer cancel()
		actor, err := r.verifier.Verify(ctx, hello.Token, r.actors.LauncherAudience())
		if err != nil {
			r.log.Info("actor runtime: a launcher hello is refused: its token is no actor token for the launcher audience",
				"sandbox", hello.Sandbox, "pod", hello.PodUID, "role", hello.Role, "error", err)
			return nil, shimwire.LauncherHelloAck{}, refuseToken
		}
		switch {
		case actor.Atespace != r.atespace:
			return nil, shimwire.LauncherHelloAck{}, refuseSpace
		case hello.Sandbox != actor.Name || hello.PodUID != actor.UID:
			return nil, shimwire.LauncherHelloAck{}, refuseActor
		}
		owner, ok, err := r.owners.ByUID(ctx, actor.UID)
		switch {
		case err != nil:
			r.log.Warn("actor runtime: a launcher hello is refused: its owner record cannot be read", "actor", actor.Name, "uid", actor.UID, "error", err)
			return nil, shimwire.LauncherHelloAck{}, refuseOwner
		case !ok || owner.Atespace != actor.Atespace || owner.Name != actor.Name || owner.Deleting():
			return nil, shimwire.LauncherHelloAck{}, refuseUnowned
		}
		ack := shimwire.LauncherHelloAck{KernelKills: true, AgentRuns: r.launchers.AgentRuns != nil, ActorFrames: true}
		if hello.Actor {
			if hello.AdoptedIssue != "" && hello.AdoptedIssue != owner.Key {
				return nil, shimwire.LauncherHelloAck{}, refuseOtherIssue
			}
			if r.callerIssuer != "" && actor.Issuer != r.callerIssuer {
				r.log.Warn("actor runtime: an actor's token names another issuer than caller_records.issuer, so the caller record matches none of its model calls and each takes class normal",
					"actor", actor.Name, "uid", actor.UID, "issuer", actor.Issuer, "caller_records_issuer", r.callerIssuer)
			}
			r.keep(owner)
			return r.links.Accept(owner.UID, hello, true), ack, ""
		}
		slot := claim.Agent(hello.Role)
		var served []string
		if !slices.Contains(r.slots(owner.Kind), slot) {
			if link, err := r.links.Await(ctx, owner.UID, owner.UID); err == nil {
				served = link.Roles()
			}
		}
		token, issue, err := r.roleClaim(owner, slot, served)
		if err != nil {
			r.log.Info("actor runtime: a launcher hello is refused: its role is none of its actor's", "actor", actor.Name, "role", hello.Role, "error", err)
			return nil, shimwire.LauncherHelloAck{}, refuseRole
		}
		link, err := r.links.Await(ctx, owner.UID, owner.UID)
		switch {
		case err != nil:
			return nil, shimwire.LauncherHelloAck{}, refuseNoLink
		case hello.ActivationUID != link.ActivationUID:
			r.log.Info("actor runtime: a role hello is refused: it is of another activation than the actor's launcher link",
				"actor", actor.Name, "role", hello.Role, "activation", hello.ActivationUID, "linkActivation", link.ActivationUID)
			return nil, shimwire.LauncherHelloAck{}, refuseActivation
		}
		// The record is read again: the wait for the link may span the resume whose answer the daemon records. A
		// record that holds no activation while the link serves has the resume sent again for it, and the hello waits
		// for that answer.
		recorded, ok, err := r.owners.ByUID(ctx, owner.UID)
		if err == nil && ok && !recorded.Deleting() && recorded.Activation == "" {
			recorded, err = r.activationFor(ctx, recorded)
		}
		switch {
		case err != nil:
			r.log.Warn("actor runtime: a role hello is refused: its owner record cannot be read again", "actor", actor.Name, "uid", owner.UID, "error", err)
			return nil, shimwire.LauncherHelloAck{}, refuseOwner
		case !ok || recorded.Deleting():
			return nil, shimwire.LauncherHelloAck{}, refuseUnowned
		case recorded.Activation == "" || hello.ActivationUID != recorded.Activation:
			r.log.Info("actor runtime: a role hello is refused: it is not of the activation its actor's owner record holds",
				"actor", actor.Name, "role", hello.Role, "activation", hello.ActivationUID, "recordedActivation", recorded.Activation)
			return nil, shimwire.LauncherHelloAck{}, refuseRecorded
		case link.AdoptedIssue != owner.Key && !r.awaitAdopted(ctx, link):
			return nil, shimwire.LauncherHelloAck{}, refuseUnadopted
		}
		return r.launchers.Accept(token, issue, owner.CreatedAt, hello), ack, ""
	}
}

func (r *Runtime) awaitAdopted(ctx context.Context, link *launcherconn.Link) bool {
	waiting, cancel := context.WithTimeout(ctx, r.adoptionWait)
	defer cancel()
	return link.AwaitAdopted(waiting)
}

// roleClaim is the claim of the slot in the owner's actor, and its issue: a slot the daemon adopts
// into every actor of the owner's kind, or one of served, the slots an issue actor's launcher
// serves; or an error.
func (r *Runtime) roleClaim(owner Owner, slot claim.Agent, served []string) (claim.Token, string, error) {
	if !slices.Contains(r.slots(owner.Kind), slot) && (owner.Kind != OwnerIssue || !slices.Contains(served, string(slot))) {
		return "", "", fmt.Errorf("slot %q is not adopted into its actor of kind %s", slot, owner.Kind)
	}
	if owner.Kind == OwnerController {
		if owner.Key != r.project {
			return "", "", fmt.Errorf("the controller record is keyed %s, not the project %s", owner.Key, r.project)
		}
		return claim.ControllerToken(r.projectToken), "", nil
	}
	token, err := claim.AgentToken(r.projectToken, owner.Key, slot)
	if err != nil {
		return "", "", err
	}
	return token, owner.Key, nil
}

// drain takes an actor launcher's SIGTERM drain: Agent Substrate is stopping the actor. The daemon
// suspends no actor in this runtime, so every drain is one the daemon did not ask for. A drain of
// another activation than the link's came before a resume, which the SIGTERM no longer stops: the
// daemon takes it with no alert. Any other drain is taken only once its alert is delivered, so the
// launcher keeps and resends a notice whose alert failed.
func (r *Runtime) drain(link *launcherconn.Link, drain shimwire.LauncherDrain) error {
	ctx, cancel := context.WithTimeout(context.Background(), helloBound)
	defer cancel()
	if drain.ActivationUID != "" && link.ActivationUID != "" && drain.ActivationUID != link.ActivationUID {
		r.log.Info("actor runtime: an actor's launcher reports a drain of an earlier activation; it no longer stops the actor",
			"actor", link.PodUID, "drain", drain.ID, "activation", drain.ActivationUID, "linkActivation", link.ActivationUID)
		return nil
	}
	issue := ""
	if owner, ok, err := r.owners.ByUID(ctx, link.PodUID); err == nil && ok && owner.Kind == OwnerIssue {
		issue = owner.Key
	}
	activation := drain.ActivationUID
	if activation == "" {
		activation = "UNKNOWN (the launcher could not read it)"
	}
	r.log.Warn("actor runtime: an actor's launcher reports a drain", "actor", link.PodUID, "issue", issue,
		"drain", drain.ID, "reason", drain.Reason, "activeTurns", drain.ActiveTurns, "activation", activation)
	return r.alert(ctx, "actor-drain", issue, "actor-drain/"+link.PodUID+"/"+drain.ID,
		fmt.Sprintf("The launcher of actor %s reports a drain (%s) with %d turns running in activation %s: Agent Substrate is stopping the actor, and the daemon did not ask for it.",
			link.PodUID, drain.Reason, drain.ActiveTurns, activation))
}
