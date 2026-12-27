package daemon

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const imageDrift = "image legion-worker:v22.16.2, now legion-worker:v22.17.0"

func (r *podUpdateRig) answerRoundOver(reasons []runtime.DriftReason, answering ...claim.Role) {
	r.t.Helper()
	r.driftsBy(reasons...)
	r.tick()
	r.answerAskedRound(answering...)
}

func (r *podUpdateRig) answerAskedRound(answering ...claim.Role) {
	r.t.Helper()
	for _, role := range answering {
		r.awaitAsked(role, podUpdateRound)
	}
	for _, role := range answering {
		r.signal(role, "a1b2c3d")
	}
	r.settleAll()
}

func (r *podUpdateRig) keptByTheControllersRound(roles ...claim.Role) {
	r.t.Helper()
	r.answerControllersRound(roles...)
	r.roundEndsKept("over the controller's round", roles...)
	if reason, _ := r.keptReason(); reason != pods.DeclineUnpushedWork {
		r.t.Fatalf("the decline row reads %q, want %s: this case needs the keep", reason, pods.DeclineUnpushedWork)
	}
}

func (r *podUpdateRig) wantReplacedAndTold(what string) {
	r.t.Helper()
	r.awaitReplacement(1, what)
	r.wantToldOnceNaming(what, roundChangeHead)
}
