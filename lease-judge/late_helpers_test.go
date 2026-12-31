package nativeclient_test

import "flag"

const (
	wordClaim   = "claim"
	wordForce   = "claim by force"
	wordRelease = "release"
	wordBack    = "hand back"
)

var everyCall = flag.Bool("every", false, "play many more orders")

func tenureMine(l lease) bool {
	return l.session == mySession && l.process == myProcess && !l.free && !l.handedBack
}

// noStandstill says that what is played is the lease part alone, in a state in which the holder around it tells the standstill.
var noStandstill bool
