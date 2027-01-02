package actors

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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
	refuseFenced     = "actor's admission is closed while its delete reads it"
)

// fencePoll is how often a readopt looks again whether a delete still reads the actor (fence).
const fencePoll = 50 * time.Millisecond

// LauncherResolver authenticates each launcher hello by its actor token, verified for the launcher
// audience: the token proves the actor (its atespace, name and UID), never a role. The hello must
// name that actor, and the actor must be one this daemon owns, by its live owner record. An actor
// hello takes the actor link; one whose launcher says it is adopted for the record's key, as after
// the daemon's restart, has the adoption sent again on its link (readopt). A role hello is admitted
// only for a slot that the daemon adopts into an actor of the record's kind, only in the activation
// of the actor's open link, only when that is the activation the owner record holds
// (Owner.Activation: the UID Agent Substrate answered the daemon's last resume with, which the
// daemon writes before it waits for the link), and only once that link's launcher has answered an
// adoption OK on that connection: the adoption its launcher names in its hello is no proof of one.
// A record that holds no activation while the link serves has the resume sent again for it
// (activationFor), and the hello is judged by the record that answer leaves: one that still holds
// none admits no role. Its claim is the record's: the issue's role, or the project's controller.
// While a delete reads the actor (fence), no role hello is admitted, as none is once the record is
// intended deleted.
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
			r.keep(owner)
			link := r.links.Accept(owner.UID, hello, true)
			if hello.AdoptedIssue == owner.Key {
				go r.readopt(link, owner)
			}
			return link, ack, ""
		}
		if r.isFenced(owner.UID) {
			r.log.Info("actor runtime: a role hello is refused: a delete of its actor reads it", "actor", actor.Name, "role", hello.Role)
			return nil, shimwire.LauncherHelloAck{}, refuseFenced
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
		case !r.awaitAdopted(ctx, link):
			return nil, shimwire.LauncherHelloAck{}, refuseUnadopted
		case r.isFenced(owner.UID):
			r.log.Info("actor runtime: a role hello is refused: a delete of its actor reads it", "actor", actor.Name, "role", hello.Role)
			return nil, shimwire.LauncherHelloAck{}, refuseFenced
		}
		return r.launchers.Accept(token, issue, owner.CreatedAt, hello), ack, ""
	}
}

func (r *Runtime) awaitAdopted(ctx context.Context, link *launcherconn.Link) bool {
	waiting, cancel := context.WithTimeout(ctx, r.adoptionWait)
	defer cancel()
	return link.AwaitAdopted(waiting)
}

// adoptedOn says whether the launcher has answered an adoption OK on link's connection already.
func adoptedOn(link *launcherconn.Link) bool {
	now, cancel := context.WithCancel(context.Background())
	cancel()
	return link.AwaitAdopted(now)
}

// readopt sends the owner's adoption again on the new link of a launcher that says it is adopted for the owner's
// key, as after the daemon's restart or a connection that ended: no role's hello is admitted until the launcher has
// answered an adoption on its live connection. The adoption is built as a spawn builds it (adoption), with each slot
// the launcher serves, from the place this runtime last adopted the actor into, or, when it adopted nothing into it,
// from the issue's repository and default branch (Options.IssueRepository); a controller's adoption names no place.
// The launcher, whose workspace is provisioned, writes the adoption's files and runs no provision again. Nothing is
// sent while a delete reads the actor (fence), which it waits out, once an adoption on the link was answered, as a
// spawn's, or to a record that is intended deleted.
func (r *Runtime) readopt(link *launcherconn.Link, owner Owner) {
	ctx, cancel := context.WithTimeout(context.Background(), launchBound)
	defer cancel()
	if served, err := r.links.Await(ctx, owner.UID, owner.UID); err != nil || served != link || adoptedOn(link) {
		return
	}
	for r.isFenced(owner.UID) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(fencePoll):
		}
	}
	warn := func(msg string, err error) {
		r.log.Warn("actor runtime: "+msg+"; the roles' hellos on the link wait for a spawn's adoption", "key", owner.Key, "actor", owner.Name, "uid", owner.UID, "error", err)
	}
	current, ok, err := r.owners.ByUID(ctx, owner.UID)
	switch {
	case err != nil:
		warn("the adoption of a reconnected launcher cannot read its owner record", err)
		return
	case !ok || current.Deleting() || current.Key != owner.Key:
		return
	}
	place, err := r.placeOf(ctx, current)
	if err != nil {
		warn("the adoption of a reconnected launcher has no place", err)
		return
	}
	frame, err := r.adoption(ctx, current, place, withServed(r.slots(current.Kind), link.Roles()))
	if err != nil {
		warn("the adoption of a reconnected launcher cannot be built", err)
		return
	}
	if adoptedOn(link) {
		return
	}
	result, err := link.Adopt(ctx, frame)
	switch {
	case err != nil:
		warn("the adoption sent again to a reconnected launcher got no answer", err)
	case !result.OK:
		warn("the reconnected launcher refused the adoption sent again", errors.New(result.Error))
	default:
		r.log.Info("actor runtime: a reconnected launcher answered the adoption sent again", "key", owner.Key, "actor", owner.Name, "uid", owner.UID)
	}
}

// placeOf is the place an adoption into the owner's actor names: the last this runtime adopted it into, or the issue's
// repository and default branch. A controller's adoption names none.
func (r *Runtime) placeOf(ctx context.Context, owner Owner) (runtime.SpawnSpec, error) {
	if owner.Kind == OwnerController {
		return runtime.SpawnSpec{}, nil
	}
	r.mu.Lock()
	place, ok := r.places[owner.Key]
	r.mu.Unlock()
	if ok {
		return place, nil
	}
	if r.issueRepo == nil {
		return runtime.SpawnSpec{}, fmt.Errorf("this runtime adopted nothing into the actor of %s and reads no issue's repository", owner.Key)
	}
	repo, branch, err := r.issueRepo(ctx, owner.Key)
	if err != nil {
		return runtime.SpawnSpec{}, fmt.Errorf("read the repository of %s: %w", owner.Key, err)
	}
	return runtime.SpawnSpec{Issue: owner.Key, Repository: repo, DefaultBranch: branch}, nil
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

// drain takes an actor launcher's SIGTERM drain: Agent Substrate is stopping the actor. The drain is judged by the
// actor's owner record, not by the link it came on. A drain the daemon asked for is taken with no alert: that of an
// actor the record holds suspended or suspending, as the daemon's own suspend or rescue does (a resume it records
// beside the suspend is no such ask), or intended deleted.
// So is a drain of another activation than the one the record holds: it came before a resume, which the SIGTERM no
// longer stops. Any other drain is one the daemon did not ask for, and it is taken only once its alert is delivered,
// so the launcher keeps and resends a notice whose alert failed or that no alert topic took: a daemon with no alert
// route takes none.
func (r *Runtime) drain(link *launcherconn.Link, drain shimwire.LauncherDrain) error {
	ctx, cancel := context.WithTimeout(context.Background(), helloBound)
	defer cancel()
	owner, ok, err := r.owners.ByUID(ctx, link.PodUID)
	if err != nil {
		return fmt.Errorf("read the owner record of actor %s, whose launcher reports a drain: %w", link.PodUID, err)
	}
	taken := func(why string) error {
		r.log.Info("actor runtime: an actor's launcher reports a drain the daemon asked for; it is taken with no alert",
			"actor", link.PodUID, "drain", drain.ID, "activation", drain.ActivationUID, "why", why)
		return nil
	}
	if !ok || owner.Deleting() {
		return taken("the actor's owner record is intended deleted, or closed")
	}
	records, err := r.sleepRecords()
	if err != nil {
		return err
	}
	sleep, err := sleepOf(ctx, records, owner.UID)
	if err != nil {
		return err
	}
	switch {
	case sleep.Suspended && sleep.Phase != SleepResuming:
		return taken(fmt.Sprintf("the owner record holds the actor suspended (transition %q, phase %q)", sleep.Transition, sleep.Phase))
	case drain.ActivationUID != "" && owner.Activation != "" && drain.ActivationUID != owner.Activation:
		return taken("the drain is of activation " + drain.ActivationUID + ", before the activation " + owner.Activation + " the owner record holds")
	}
	issue := ""
	if owner.Kind == OwnerIssue {
		issue = owner.Key
	}
	activation := drain.ActivationUID
	if activation == "" {
		activation = "UNKNOWN (the launcher could not read it)"
	}
	r.log.Warn("actor runtime: an actor's launcher reports a drain the daemon did not ask for", "actor", link.PodUID, "issue", issue,
		"drain", drain.ID, "reason", drain.Reason, "activeTurns", drain.ActiveTurns, "activation", activation)
	return r.deliver(ctx, alertline.Alert{Project: r.project, Kind: "actor-drain", Issue: issue, Key: "actor-drain/" + link.PodUID + "/" + drain.ID,
		Text: fmt.Sprintf("The launcher of actor %s reports a drain (%s) with %d turns running in activation %s: Agent Substrate is stopping the actor, and the daemon did not ask for it.",
			link.PodUID, drain.Reason, drain.ActiveTurns, activation)})
}
