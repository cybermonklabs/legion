package actors

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
)

// helloBound bounds a hello's token check and owner read.
const helloBound = 10 * time.Second

// The resolver's refusals, which the stream writes to the launcher and logs.
const (
	refuseToken   = "launcher token is not a valid actor token"
	refuseSpace   = "launcher actor token is not of this project's atespace"
	refuseActor   = "launcher hello names another actor"
	refuseUnowned = "actor is not one this daemon owns"
	refuseRole    = "launcher role is not one of its actor's roles"
	refuseOwner   = "actor owner record is unavailable"
)

// LauncherResolver authenticates each launcher hello by its actor token, verified for the launcher
// audience: the token proves the actor (its atespace, name and UID), never a role. The hello must
// name that actor, and the actor must be one this daemon owns, by its live owner record. An actor
// hello takes the actor link; a role hello is admitted only for a slot that the daemon adopts into
// an actor of the record's kind, and its claim is the record's: the issue's role, or the
// project's controller.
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
			r.keep(owner)
			return r.links.Accept(owner.UID, hello, true), ack, ""
		}
		token, issue, err := r.roleClaim(owner, claim.Agent(hello.Role))
		if err != nil {
			r.log.Info("actor runtime: a launcher hello is refused: its role is none of its actor's", "actor", actor.Name, "role", hello.Role, "error", err)
			return nil, shimwire.LauncherHelloAck{}, refuseRole
		}
		return r.launchers.Accept(token, issue, owner.CreatedAt, hello), ack, ""
	}
}

// roleClaim is the claim of the slot in the owner's actor, and its issue: a slot the daemon adopts
// into an actor of the owner's kind, or an error.
func (r *Runtime) roleClaim(owner Owner, slot claim.Agent) (claim.Token, string, error) {
	adopted := false
	for _, s := range r.slots(owner.Kind) {
		adopted = adopted || s == slot
	}
	if !adopted {
		return "", "", fmt.Errorf("slot %q is not adopted into an actor of kind %s", slot, owner.Kind)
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
// suspends no actor in this runtime, so it logs the drain and alerts, naming the issue, and the
// launcher forgets the notice.
func (r *Runtime) drain(link *launcherconn.Link, drain shimwire.LauncherDrain) error {
	ctx, cancel := context.WithTimeout(context.Background(), helloBound)
	defer cancel()
	issue := ""
	if owner, ok, err := r.owners.ByUID(ctx, link.PodUID); err == nil && ok && owner.Kind == OwnerIssue {
		issue = owner.Key
	}
	r.log.Warn("actor runtime: an actor's launcher reports a drain", "actor", link.PodUID, "issue", issue,
		"drain", drain.ID, "reason", drain.Reason, "activeTurns", drain.ActiveTurns, "activation", drain.ActivationUID)
	r.alert(ctx, "actor-drain", issue, "actor-drain/"+link.PodUID+"/"+drain.ID,
		fmt.Sprintf("The launcher of actor %s reports a drain (%s) with %d turns running: Agent Substrate is stopping the actor, and the daemon did not ask for it.",
			link.PodUID, drain.Reason, drain.ActiveTurns))
	return nil
}
