package record

// RebindCheckStartRound keeps an owned mark until a different Pod is observed
// clean. A read of no Pod does not remove the owned mark: the runtime may still
// finish that exact replacement. A decision on another Pod never authorizes it.
func RebindCheckStartRound(previous CheckStartRound, pod string, decided, clean bool) (next CheckStartRound, canLaunch bool) {
	switch {
	case pod == "":
		return previous, true
	case decided:
		return previous, previous.PodUID == pod
	case previous.PodUID == "":
		return previous, true
	case previous.PodUID != pod && clean:
		return CheckStartRound{TreeGeneration: previous.TreeGeneration}, true
	default:
		return previous, false
	}
}
