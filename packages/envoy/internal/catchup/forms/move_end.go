package forms

import "github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"

// MoveEnd is the text of an entry that ends the list of last's session by the move with the number move. It repeats all
// that last says, its topics too. It is a first writing and no sign-in, and it gives the mail to nobody.
func MoveEnd(last listentry.List, move uint64) listentry.List {
	list := last
	list.FirstSeq, list.FirstWrite, list.SignIn = nil, "", false
	list.Handover, list.Ended, list.LeftBy = nil, "move", &move
	if list.Topics == nil {
		list.Topics = []string{}
	}
	return list
}
