package api

import (
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// 20270101132254 actor-runtime: the daemon runs its roles and its controller in Agent Substrate
// actors. `runtime: {actors: ...}` no longer refuses to start; it needs `tls_cert_file` and
// `tls_key_file`, since each actor's launcher dials the worker stream over WSS and the daemon serves
// that stream on its TLS API listener alone. Two surfaces move.
//
// On the actor link, `launcher_drain` carries an `id` (shimwire.LauncherDrain.ID), and the launcher
// keeps the notice, sending it again on each actor connection whose daemon takes the actor's frames,
// until the daemon answers with the new `launcher_drain_taken` frame of the same id
// (shimwire.LauncherDrainTaken). The daemon answers once it has recorded the notice, so a daemon
// that ends before then does not lose it. A kept notice counts its active turns when it is written.
// `launcher_drain` also carries `activationUid`, the actor's activation the SIGTERM came in, and the
// launcher drops a kept notice once the actor runs another activation; and `signaled`, when the
// launcher got the SIGTERM, which a notice sent again keeps. `launcher_adopt` carries
// `cipherTokenUrl`, the https origin of the route that gives the actor its token for Cipher's
// audience. An actor's launcher answers `launcher_saved_list` with an `error` and no list until the
// issue volume is mounted at /legion, and the daemon holds the actor and its volume on that error.
// No daemon before this entry takes an actor link: such a daemon refuses `runtime: actors`, so no
// launcher of this entry meets one that lacks the frame.
// While the daemon confirms, for a recovery, that an activation stopped, it may send the new
// `launcher_end_children` frame (shimwire.LauncherEndChildren) with the activation's UID on the
// actor link; the actor's PID 1 answers `launcher_children_ended` of the same id
// (shimwire.LauncherChildrenEnded). When it ended every other process of that activation, PID 1
// starts nothing and refuses each adoption, answers each later `launcher_end_children` of that
// activation the same way, also on a later connection, and exits at the daemon's new
// `launcher_children_ended_taken` frame of that activation (shimwire.LauncherChildrenEndedTaken),
// which the daemon sends once it has recorded the stop. A launcher that lacks these frames ends
// the connection at the request, which confirms nothing.
//
// A claim that runs in an actor has a locator of the runtime `actors` (runtime.RuntimeActors) with
// the key `actor`: its atespace, name, UID, role and role generation (runtime.ActorLocator). It is
// the locator of each claim view of `GET /legion/v1/state` and of `GET /legion/v1/issues/{key}/record`
// (`api.ClaimView.Locator`), and of the claim the operator's claim routes answer
// (`api.OperatorClaim.Locator`). A reader before this entry parses a locator as a union of a `tmux`
// and a `sandbox` member (packages/contracts' legionLocator) and refuses the whole body for another,
// so a caller whose contract is below this entry is served each claim view of both state routes
// without the locator of a claim in an actor (the entry's band, `withoutActorLocators`), and the
// operator's claim routes leave that locator out for a caller that states no contract or one below
// this entry (`operatorClaimLocator`). A claim view with no locator is one those readers take already:
// the daemon leaves the locator out until a claim is launched. legionLocator gains the `actors`
// member.
//
// `controllerLocator.runtime` of `GET /legion/v1/state` gains `actors` (config.RuntimeActors), the
// runtime name of a daemon whose controller runs in an actor. A reader before this entry parses the
// field with a `z.enum` of `tmux` and `kubernetes` (packages/contracts' legionControllerLocator) and
// refuses the whole body for a third word, so a caller that states a contract below this entry is
// served the state without the controller locator when its runtime is `actors`
// (withoutUnadmittedControllerRuntime, this entry's value strip). No older word stands for
// `actors`: `kubernetes` would tell an operator, whom docs/kubernetes/operator-launched-controller.md
// tells that `runtime` is the daemon's own, or an agent that reads the state, to look for the
// controller in a Kubernetes pod that does not exist. A locator left out is a state those readers
// take already, since the daemon leaves it out while no controller is registered, and no reader
// that states a contract reads the locator: pi-shared's daemon client parses the state, and
// pi-legion's read_state gives its agent a summary, the settings or issues from it, never the
// locator. The readers that act on the locator read `controllerLocator.sessionId` to keep the
// controller's session (scripts/wake-windows.py, agent-infra's transcript-store and its movejob
// guard); they state no contract, so they are served the daemon's own body, the locator with it.
// One route is new: `POST /v1/requests` on the worker stream's host, served only when
// `runtime.actors.operators` is set, takes an operator's suspend, resume or rescue of one of the
// daemon's own actors (actorrequests.Handler). It has Agent Substrate's operator request shape, it
// is no `/legion/v1` route, and no caller that states a contract calls it. No other route, request
// or key moves, and the floor does not rise.
const actorRuntimeContract = 20270101132254

func init() {
	registerEntry(contractEntry{
		id: actorRuntimeContract, slug: "actor-runtime",
		bands: []stateNarrowing{{
			contract: actorRuntimeContract, issue: withoutActorLocators,
			dropped: "the claim views' locator of a claim that runs in an Agent Substrate actor",
		}},
		valueStrips: []valueStrip{{state: withoutUnadmittedControllerRuntime, dropped: droppedControllerRuntime}},
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: "controllerLocator.runtime", values: []EnumeratedValue{
				{Value: config.RuntimeActors, Since: actorRuntimeContract},
			}},
		},
	})
}

const droppedControllerRuntime = "the controller locator of a controller whose runtime this caller does not admit"

func withoutUnadmittedControllerRuntime(state State, restore int) (State, bool) {
	if state.ControllerLocator == nil || !arrivalsAt("controllerLocator.runtime").heldBack(state.ControllerLocator.Runtime, restore) {
		return state, false
	}
	state.ControllerLocator = nil
	return state, true
}

func withoutActorLocators(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.Locator = locatorWithoutActor(view.Locator)
		return view
	})
}

// locatorWithoutActor leaves out the locator of a claim that runs in an actor: an older reader's
// schema admits only a `tmux` or a `sandbox` locator and refuses the whole body for another, and no
// older runtime stands for an actor.
func locatorWithoutActor(locator *runtime.Locator) *runtime.Locator {
	if locator == nil || (locator.Runtime != runtime.RuntimeActors && locator.Actor == nil) {
		return locator
	}
	return nil
}
