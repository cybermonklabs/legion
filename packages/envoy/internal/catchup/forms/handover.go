package forms

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
)

// Handover is the text of an entry that gives the mail of last's session to the session to, from since on. It repeats the
// topics, the rights and the move of last. It is a first writing and no sign-in.
//
// entry is that of the new writing, so it says which list the text repeats, and whether that one had topics.
func Handover(last listentry.List, entry mailrules.ListEntry, to string, since int64) listentry.List {
	list := last
	list.FirstSeq, list.FirstWrite, list.SignIn, list.Ended = nil, "", false, ""
	var handover listentry.HandoverTo
	if last.Handover != nil {
		handover = *last.Handover
	}
	handover.To, handover.Since = to, since
	handover.OfList, handover.OfWrite, handover.OwnEnd = entry.OfList, entry.OfWrite, entry.OwnEnd
	list.Handover = &handover
	if entry.TopicsMissing {
		list.Topics = nil
	}
	return list
}
