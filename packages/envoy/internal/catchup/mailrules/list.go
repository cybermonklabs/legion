package mailrules

import (
	"cmp"
	"slices"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// List is the currently counting list supplied after the caller's recovery checks.
type List struct {
	TopicList
	LogID         string
	Name          uint64
	ListID        string
	WriteID       string
	FirstWrite    string
	OfWrite       string
	Kind          string
	ContextID     string
	OfList        uint64
	Rights        ListRights
	CameBack      *RightsReturn
	TopicsMissing bool
	OwnEnd        bool
	BeforeMove    bool
	CameBy        uint64
	From          *LogPosition
}

func (list *List) entry() ListEntry {
	return ListEntry{LogID: list.LogID, Number: list.Name, WriteID: list.WriteID, FirstWrite: list.FirstWrite, OfWrite: list.OfWrite, OfList: list.OfList, Kind: list.Kind, TopicsMissing: list.TopicsMissing, OwnEnd: list.OwnEnd, BeforeMove: list.BeforeMove}
}

// LastListWrite names the first writing of the session's last entry, not a handover's repeated list.
// An empty result represents null at the validated rule boundary.
func LastListWrite(entry *ListEntry) string {
	if entry == nil {
		return ""
	}
	return firstWrite(*entry)
}

// ListFacts supplies the reconciled list and the facts needed for a change.
// FirstAfterMove is true until the first list of the current stay stands.
// LastWrite names the last entry even when Current is nil; empty means no entry.
// OldTopics holds the topics of the old path at each sign-in whose path_change_saved is not of this stay's move.
type ListFacts struct {
	Current         *List
	LastWrite       string
	LogID           string
	NewListID       string
	AllSlicesPlaced bool
	NewSession      bool
	At              int64
	OldTopics       []string
	ContextID       string
	WholeWanted     *WholeWanted
	Rights          ListRights
	FirstAfterMove  bool
	Writing         bool
	CameBy          uint64
	BaseLost        bool
	Gap             *Gap
}

// ListChange is an ordinary base-checked change, sign-in or session end.
// LastWrite and CameBy are empty for wire null; whole inputs have passed missing-field validation.
// A whole list names in CameBy the stay for which it was made.
type ListChange struct {
	Base       *LogPosition
	BaseWrite  string
	LastWrite  string
	CameBy     uint64
	Add        []string
	Remove     []string
	Saved      []string
	Whole      bool
	Start      bool
	NewSession bool
	End        bool
	ListID     string
}

// ListDecision says what to store only after the caller's conditional writes stand.
// Added names the topics of the old path that List follows, without those that the call named itself.
type ListDecision struct {
	Status     string
	LastWrite  string
	Write      bool
	List       *List
	Added      []string
	Refused    []TopicRefusal
	Later      []string
	GapSince   int64
	NewSession bool
	ContextID  string
	Lacks      *MissingRights
	Gap        *Gap
	CameBy     uint64
	BaseLost   bool
}

// CheckListRequestSize runs before topic judgment; whole lists are never refused here.
func CheckListRequestSize(r ListChange) string {
	if !r.Whole && (topicBytes(TopicList{Topics: r.Add}) > topicListMaxBytes || topicBytes(TopicList{Topics: r.Remove}) > topicListMaxBytes || topicBytes(TopicList{Topics: r.Saved}) > topicListMaxBytes) {
		return "list_too_large"
	}
	return ""
}

// ChangeList uses the base already judged by ClassifyListBase or ReconcileList.
// Only the first list after a move takes the topics of the old path; each later one says how each of them stands.
// One that the service took off is named in TakenOff alone, or in Refused by a whole list, which takes no TakenOff over.
// Once the host has saved that reason, it is named nowhere.
//
// Write is false for a stored change of which nothing is taken: it only adds topics, none of them can be judged now, and
// the list stays as it stands. Its List is not to be stored, and the answer names the one that stands. Each other stored
// change writes, also where nothing differs, so that an older call on the same base is not taken after it.
func ChangeList(f ListFacts, r ListChange, verdicts []TopicVerdict) ListDecision {
	if !f.AllSlicesPlaced {
		return ListDecision{Status: "unavailable"}
	}
	if f.Writing {
		return ListDecision{Status: "unavailable"}
	}
	current := f.Current
	if r.End {
		out := ListDecision{Status: "ended"}
		if current != nil && current.Kind == "list" && current.ListID == r.ListID {
			next := *current
			next.TopicList = cloneTopics(current.TopicList)
			next.Topics = nil
			next.Kind = "session_end"
			next.WriteID, next.FirstWrite = "", ""
			out.Write = true
			out.List = &next
		}
		return out
	}
	if refusal := CheckListRequestSize(r); refusal != "" {
		return ListDecision{Status: refusal}
	}
	var entry *ListEntry
	if current != nil {
		converted := current.entry()
		entry = &converted
	}
	base := listBaseAnswer(ListBaseFacts{LogID: f.LogID, BaseWrite: r.BaseWrite, Whole: r.Whole}, ListBaseDecision{Base: r.Base, Entry: entry, WholeWanted: f.WholeWanted})
	switch base.Status {
	case "changed":
		answer := *current
		answer.Name = listName(*entry)
		answer.WriteID = listWriteName(*entry)
		return ListDecision{Status: "changed", List: &answer, ContextID: answer.ContextID, Lacks: Lacks(f.Rights, current, r.Base, f.FirstAfterMove), BaseLost: f.BaseLost, Gap: ListAnswerGap("changed", f.BaseLost, false, f.Gap)}
	case "no_list":
		cameBy := f.CameBy
		if current != nil && !current.BeforeMove && !f.FirstAfterMove {
			cameBy = current.CameBy
		}
		if !r.Whole || r.LastWrite != f.LastWrite || r.CameBy != cameBy {
			return ListDecision{Status: "no_list", LastWrite: f.LastWrite, Lacks: Lacks(f.Rights, current, r.Base, f.FirstAfterMove), CameBy: cameBy}
		}
		current = nil
	}
	if current != nil && current.Kind == "handover" && !r.Start {
		return ListDecision{Status: "unavailable"}
	}
	if r.Whole {
		current = nil
	}
	next := List{LogID: f.LogID, Kind: "list", CameBy: f.CameBy}
	var followed map[string]bool
	if r.Whole && !f.FirstAfterMove && countingList(f.Current) {
		followed = setOf(f.Current.Topics)
	}
	if prior := f.Current; prior != nil && !prior.BeforeMove {
		next.CameBy = prior.CameBy
		if prior.Kind != "session_end" && prior.Kind != "move_end" {
			next.From = prior.From
		}
	}
	if current != nil {
		next = *current
		next.TopicList = cloneTopics(current.TopicList)
		next.Kind = "list"
		next.OfList = 0
		next.Name = 0
		next.OwnEnd = false
		next.TopicsMissing = false
		next.BeforeMove = false
		next.OfWrite = ""
	}
	if f.FirstAfterMove {
		next.CameBy = f.CameBy
	}
	next.WriteID, next.FirstWrite = "", ""
	next.ContextID = f.ContextID
	next.Rights = f.Rights
	if prior := f.Current; prior != nil {
		next.CameBack = CameBack(prior.CameBack, prior.Rights, listName(prior.entry()), f.Rights, prior.LogID == f.LogID, f.FirstAfterMove)
	}
	if r.Start {
		next.ListID = f.NewListID
	}
	saved, removed := setOf(r.Saved), setOf(r.Remove)
	next.Topics = slices.DeleteFunc(next.Topics, func(topic string) bool { return removed[topic] })
	next.TakenOff = slices.DeleteFunc(next.TakenOff, func(v TopicRefusal) bool { return removed[v.Topic] || saved[v.Topic] })
	next.Waiting = slices.DeleteFunc(next.Waiting, func(w WaitingTopic) bool { return removed[w.Topic] })
	out := ListDecision{Status: "stored", Write: true, List: &next, NewSession: r.NewSession && f.NewSession, BaseLost: f.BaseLost, Gap: ListAnswerGap("stored", f.BaseLost, false, f.Gap)}
	requests := distinct(r.Add)
	var old []string
	if r.Start {
		old = distinct(f.OldTopics, setOf(r.Add), removed)
	}
	named := len(requests)
	if f.FirstAfterMove {
		requests = append(requests, old...)
	}
	verdictOn, follows, waitsSince := verdictsByTopic(verdicts), setOf(next.Topics), make(map[string]int64, len(next.Waiting))
	for _, w := range next.Waiting {
		waitsSince[w.Topic] = w.Since
	}
	room := topicListMaxBytes - len("[")
	full := func(topic string) bool {
		size := native.ListedTopicSize(topic)
		if size > room {
			out.Refused = append(out.Refused, TopicRefusal{topic, "list_full", ""})
			return true
		}
		room -= size
		return false
	}
	stopped, judged := make(map[string]bool), make(map[string]bool)
	for i, topic := range requests {
		verdict := verdictOn[topic]
		if verdict == nil {
			return ListDecision{Status: "unavailable"}
		}
		if verdict.Omit {
			stopped[topic], judged[topic] = true, true
			continue
		}
		if verdict.Later {
			switch {
			case followed[topic]:
				if full(topic) {
					continue
				}
				next.Topics = append(next.Topics, topic)
			case r.Whole && !out.NewSession:
				if full(topic) {
					continue
				}
				next.Waiting = append(next.Waiting, WaitingTopic{topic, f.At})
			}
			out.Later = append(out.Later, topic)
			continue
		}
		judged[topic] = true
		if verdict.Reason != "" {
			stopped[topic] = true
			out.Refused = append(out.Refused, TopicRefusal{topic, verdict.Reason, verdict.Instead})
			continue
		}
		if !follows[topic] {
			if r.Whole && full(topic) {
				continue
			}
			next.Topics = append(next.Topics, topic)
		}
		if since := waitsSince[topic]; since != 0 && !out.NewSession && (out.GapSince == 0 || since < out.GapSince) {
			out.GapSince = since
		}
		if i >= named {
			out.Added = append(out.Added, topic)
		}
	}
	requested := setOf(requests)
	next.Topics = slices.DeleteFunc(next.Topics, func(topic string) bool { return stopped[topic] })
	next.TakenOff = slices.DeleteFunc(next.TakenOff, func(v TopicRefusal) bool { return requested[v.Topic] })
	next.Waiting = slices.DeleteFunc(next.Waiting, func(w WaitingTopic) bool { return judged[w.Topic] })
	if topicBytes(next.TopicList) > topicListMaxBytes {
		return ListDecision{Status: "list_too_large"}
	}
	said := make(map[string]bool)
	if f.Current != nil {
		for _, v := range f.Current.TakenOff {
			said[v.Topic] = current != nil || saved[v.Topic]
		}
	}
	if !f.FirstAfterMove && !nameOldTopics(&out, old, verdictOn, said) {
		return ListDecision{Status: "unavailable"}
	}
	out.Write = !takesNothing(f, r, out, len(requests))
	return out
}

func takesNothing(f ListFacts, r ListChange, out ListDecision, asked int) bool {
	if r.Start || r.Whole || len(r.Remove)+len(r.Saved) != 0 || asked == 0 || len(out.Later) != asked || f.BaseLost || f.WholeWanted != nil {
		return false
	}
	stands := f.Current
	return stands.ContextID == f.ContextID && stands.Rights.Others == f.Rights.Others && len(stands.TakenOff) == len(out.List.TakenOff)
}

func nameOldTopics(out *ListDecision, old []string, verdictOn map[string]*TopicVerdict, said map[string]bool) bool {
	follows, waits := setOf(out.List.Topics), make(map[string]bool, len(out.List.Waiting))
	for _, w := range out.List.Waiting {
		waits[w.Topic] = true
	}
	for _, topic := range old {
		if follows[topic] {
			out.Added = append(out.Added, topic)
			continue
		}
		if waits[topic] {
			out.Later = append(out.Later, topic)
			continue
		}
		if said[topic] {
			continue
		}
		verdict := verdictOn[topic]
		if verdict == nil {
			return false
		}
		if !verdict.Omit {
			out.Refused = append(out.Refused, TopicRefusal{topic, cmp.Or(verdict.Reason, "not_taken_over"), verdict.Instead})
		}
	}
	return true
}

func setOf(topics []string) map[string]bool {
	set := make(map[string]bool, len(topics))
	for _, topic := range topics {
		set[topic] = true
	}
	return set
}

func distinct(topics []string, besides ...map[string]bool) []string {
	var out []string
	seen := make(map[string]bool, len(topics))
	for _, topic := range topics {
		if seen[topic] || slices.ContainsFunc(besides, func(set map[string]bool) bool { return set[topic] }) {
			continue
		}
		seen[topic] = true
		out = append(out, topic)
	}
	return out
}

func verdictsByTopic(verdicts []TopicVerdict) map[string]*TopicVerdict {
	first := make(map[string]*TopicVerdict, len(verdicts))
	for i := range verdicts {
		if topic := verdicts[i].Topic; first[topic] == nil {
			first[topic] = &verdicts[i]
		}
	}
	return first
}

// ListAnswerGap uses the gap held when the answer is made, after any finishing gap write.
func ListAnswerGap(status string, baseLost, endedWholeWanted bool, held *Gap) *Gap {
	if status != "changed" && status != "stored" || !baseLost && !endedWholeWanted || held == nil {
		return nil
	}
	gap := *held
	return &gap
}

// RenewalFacts takes all times in milliseconds and does not ask a clock.
type RenewalFacts struct {
	Now         int64
	LastWritten int64
	LastPresent int64
	Present     bool
	WholeWanted *WholeWanted
}

// RenewList makes the last post-absence write as well as each six-hour renewal.
func RenewList(f RenewalFacts) bool {
	if f.WholeWanted != nil {
		due := f.WholeWanted.Since + 60000
		if f.Now >= due && f.LastWritten < due {
			return true
		}
	}
	if f.Present {
		return f.Now-f.LastWritten >= 21600000
	}
	return f.LastWritten < f.LastPresent
}

// HeartbeatListSequence names the list whose topics remain in force, including during recovery.
func HeartbeatListSequence(list *List) *uint64 {
	if !countingList(list) {
		return nil
	}
	seq := listName(list.entry())
	return &seq
}

// HeartbeatListWrite names the first writing whose topics remain in force.
func HeartbeatListWrite(list *List) string {
	if !countingList(list) {
		return ""
	}
	return listWriteName(list.entry())
}

func countingList(list *List) bool {
	if list == nil {
		return false
	}
	entry := list.entry()
	return listCounts(&entry)
}
