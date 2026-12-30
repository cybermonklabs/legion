package calls

import (
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/topics"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// told is what an answer to a call says beside its decision.
type told struct {
	// Scope holds the rights of the list that the answer shows.
	Scope native.CanonicalScope
	// Replaces are the names that the call stated, or nil where it had none.
	Replaces []string
	// Saved is the word by which the host shows later that it has this answer.
	Saved string
}

// resultOf is the answer to a decision. at holds the list that the answer shows: after stored the new one.
func resultOf(d mailrules.ListDecision, at lists.State, beside told) native.SessionListResult {
	result := native.SessionListResult{Status: d.Status}
	switch d.Status {
	case native.SessionListStatusNoList:
		result.LastWrite, result.CameBy, result.Lacks = d.LastWrite, d.CameBy, lacksOf(d.Lacks)
	case native.SessionListStatusChanged:
		result.List, result.ContextID, result.Lacks, result.Gap = listOf(at, beside.Scope), d.ContextID, lacksOf(d.Lacks), gapOf(d.Gap)
	case native.SessionListStatusStored:
		result.List, result.Gap, result.Added, result.PathChangeSaved = listOf(at, beside.Scope), gapOf(d.Gap), d.Added, beside.Saved
		for _, refusal := range d.Refused {
			result.Refused = append(result.Refused, native.SessionTopicRefusal(refusal))
		}
		if len(d.Later) != 0 {
			result.Later = &native.SessionTopicsLater{Topics: d.Later, RetryAfterMs: retryAfterMs()}
		}
		result.Replaced = replacedOf(beside.Replaces)
	}
	return result
}

func listOf(at lists.State, scope native.CanonicalScope) *native.SessionList {
	entry := lastEntry(at, mailrules.ListRights{})
	list := &native.SessionList{
		SessionListBase: native.SessionListBase{LogID: at.Log.Name, ListSeq: valueOf(mailrules.HeartbeatListSequence(entry)), Write: mailrules.HeartbeatListWrite(entry)},
		ListID:          at.NewestList.ListID,
		Topics:          at.NewestList.Topics,
		LeavesOut:       leavesOut(at.Session, scope, at.NewestList),
		TakenOff:        at.NewestList.TakenOff,
		LeftOut:         at.NewestList.LeftOut,
		CameBy:          valueOf(at.NewestList.CameBy),
	}
	if since := at.NewestList.LeftOutSince; since != nil && list.LeftOut != 0 {
		list.LeftOutSince = uint64(*since)
	}
	return list
}

// leavesOut goes by the topics' text and the rights alone, so it tells nobody that a private project exists.
func leavesOut(session string, scope native.CanonicalScope, list listentry.List) []native.SessionTopicGap {
	var out []native.SessionTopicGap
	noneIsPrivate := visible.PrivateList{State: visible.ListWhole}
	for _, verdict := range topics.Judge(session, scope, []string{topics.EveryTopic}, noneIsPrivate, list.Topics) {
		if len(verdict.LeavesOut) != 0 {
			out = append(out, native.SessionTopicGap{Topic: verdict.Topic, What: verdict.LeavesOut})
		}
	}
	return out
}

func lacksOf(lacks *mailrules.MissingRights) *native.SessionListLacks {
	if lacks == nil {
		return nil
	}
	return &native.SessionListLacks{Projects: lacks.Projects, Others: lacks.Others}
}

func gapOf(gap *mailrules.Gap) *native.SessionMailPageGap {
	if gap == nil {
		return nil
	}
	return &native.SessionMailPageGap{
		GapID: gap.ID, Kind: gap.Kind, Session: gap.Session, MailboxID: gap.MailboxID,
		LastLost: gap.LastLost, Since: uint64(gap.Since), To: gap.To, OpenStart: gap.OpenStart,
	}
}

// replacedOf gives each name the one word that needs no handover: this build writes none.
func replacedOf(names []string) map[string]native.SessionReplaced {
	if names == nil {
		return nil
	}
	replaced := make(map[string]native.SessionReplaced, len(names))
	for _, name := range names {
		replaced[name] = native.SessionReplaced{Status: native.SessionReplacedStatusTryAgain, RetryAfterMs: retryAfterMs()}
	}
	return replaced
}
