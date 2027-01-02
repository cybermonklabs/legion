package mailrules

// ReplayStretch gives one mailbox interval again without changing its handled place.
type ReplayStretch struct {
	Session   string
	MailboxID string
	Next      uint64
	To        uint64
	Since     int64
	GivenAt   int64
}

// ReplayReceipt names one showing of a copy, not just its message identity.
// Each receipt settles every lower copy of the same showing that the library got.
type ReplayReceipt struct {
	GivenAt int64
	Session string
	Seq     uint64
}

// GiveAgainFacts needs no copy read to mark a handled interval.
// LastGivenAt is the highest given_at that the session's record holds: of its late copies, of the open showing and of the last one that ended.
// It is zero when the record holds none.
type GiveAgainFacts struct {
	Now             int64
	Session         string
	MailboxID       string
	Place           uint64
	OwnPlace        uint64
	ReplacedMailbox bool
	Open            *ReplayStretch
	LastGivenAt     int64
	Known           bool
	NotKnownHere    bool
	ReplacedBy      string
	OldPath         bool
	NotReplaced     bool
}

// GiveAgainRequest chooses the earliest log time of replayed messages.
type GiveAgainRequest struct{ Since int64 }

// GiveAgainDecision replaces any earlier open stretch in one conditional write.
type GiveAgainDecision struct {
	Status   string
	By       string
	Stretch  *ReplayStretch
	EndsOpen bool
}

// NextGivenAt dates a showing or a late copy after the highest one that the record holds, so a receipt for one never moves another.
func NextGivenAt(now, last int64) int64 { return max(now, last+1) }

// RefuseGiveAgain is the answer where no mailbox can be given again from, whatever its record holds. Its Status is empty
// where one can.
func RefuseGiveAgain(f GiveAgainFacts) GiveAgainDecision {
	if !f.Known {
		return GiveAgainDecision{Status: "unavailable"}
	}
	if f.NotKnownHere {
		return GiveAgainDecision{Status: "not_known_here"}
	}
	if f.ReplacedBy != "" {
		return GiveAgainDecision{Status: "replaced", By: f.ReplacedBy}
	}
	if f.OldPath {
		return GiveAgainDecision{Status: "old_path"}
	}
	if f.NotReplaced {
		return GiveAgainDecision{Status: "not_replaced"}
	}
	return GiveAgainDecision{}
}

// SelectGiveAgain marks an interval without enumerating or counting its copies.
// A new showing is dated after every earlier showing, so an old receipt cannot end it.
func SelectGiveAgain(f GiveAgainFacts, r GiveAgainRequest) GiveAgainDecision {
	if refused := RefuseGiveAgain(f); refused.Status != "" {
		return refused
	}
	from := uint64(1)
	if f.ReplacedMailbox {
		from = f.OwnPlace + 1
	}
	if f.Place < from {
		return GiveAgainDecision{Status: "nothing"}
	}
	givenAt := NextGivenAt(f.Now, f.LastGivenAt)
	if f.Open != nil {
		givenAt = max(givenAt, f.Open.GivenAt+1)
	}
	stretch := ReplayStretch{Session: f.Session, MailboxID: f.MailboxID, Next: from, To: f.Place, Since: max(r.Since, f.Now-mailKeptMS), GivenAt: givenAt}
	return GiveAgainDecision{Status: "marked", Stretch: &stretch, EndsOpen: f.Open != nil}
}

// EndedBy says that the stretch was marked 72 hours ago. Each copy that it names stood by then, so none is left.
func (s ReplayStretch) EndedBy(now int64) bool { return now-s.GivenAt >= mailKeptMS }

// AdvanceReplay accepts cumulative receipts only for the current showing.
// A named copy confirms all lower copies the library got, not every integer in the interval.
func AdvanceReplay(open *ReplayStretch, receipts []ReplayReceipt) *ReplayStretch {
	if open == nil {
		return nil
	}
	out := *open
	for _, receipt := range receipts {
		if receipt.GivenAt == out.GivenAt && receipt.Session == out.Session && receipt.Seq >= out.Next && receipt.Seq <= out.To {
			out.Next = receipt.Seq + 1
		}
	}
	if out.Next > out.To {
		return nil
	}
	return &out
}

// ReplayCopyFacts supplies the current judgement, never a cached permission.
// State is absent only when every server that keeps the mailboxes explicitly reports that it lacks the copy.
type ReplayCopyFacts struct {
	Seq        uint64
	LogAt      int64
	State      string
	Kind       string
	Daemon     bool
	Visibility string
}

// JudgeReplayCopy never gives old daemon instructions or project-removal commands again.
// An absent copy is skipped; an unanswered copy waits regardless of its age, until the stretch ends.
func JudgeReplayCopy(stretch ReplayStretch, copy ReplayCopyFacts) string {
	if copy.Seq < stretch.Next || copy.Seq > stretch.To {
		return "outside"
	}
	if copy.State == "ended" || copy.State == "absent" || copy.Kind == "project_removed" || copy.Daemon || copy.Visibility == "deny" {
		return "skip"
	}
	if copy.State != "present" || copy.LogAt == 0 {
		return "later"
	}
	if copy.LogAt < stretch.Since {
		return "skip"
	}
	if copy.Visibility != "allow" {
		return "later"
	}
	return "copy"
}
