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
type ReplayReceipt struct {
	GivenAt int64
	Session string
	Seq     uint64
}

// GiveAgainFacts needs no copy read to mark a handled interval.
type GiveAgainFacts struct {
	Now             int64
	Session         string
	MailboxID       string
	Place           uint64
	OwnPlace        uint64
	ReplacedMailbox bool
	Open            *ReplayStretch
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

// SelectGiveAgain marks an interval without enumerating or counting its copies.
func SelectGiveAgain(f GiveAgainFacts, r GiveAgainRequest) GiveAgainDecision {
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
	from := uint64(1)
	if f.ReplacedMailbox {
		from = f.OwnPlace + 1
	}
	if f.Place < from {
		return GiveAgainDecision{Status: "nothing"}
	}
	stretch := ReplayStretch{Session: f.Session, MailboxID: f.MailboxID, Next: from, To: f.Place, Since: max(r.Since, f.Now-259200000), GivenAt: f.Now}
	return GiveAgainDecision{Status: "marked", Stretch: &stretch, EndsOpen: f.Open != nil}
}

// AdvanceReplay accepts only the current showing of the next outstanding copy.
func AdvanceReplay(open *ReplayStretch, receipts []ReplayReceipt) *ReplayStretch {
	if open == nil {
		return nil
	}
	out := *open
	for {
		found := false
		for _, receipt := range receipts {
			if receipt.GivenAt == out.GivenAt && receipt.Session == out.Session && receipt.Seq == out.Next {
				out.Next++
				found = true
				break
			}
		}
		if out.Next > out.To {
			return nil
		}
		if !found {
			return &out
		}
	}
}

// ReplayCopyFacts supplies the current judgement, never a cached permission.
type ReplayCopyFacts struct {
	Seq        uint64
	LogAt      int64
	State      string
	Kind       string
	Daemon     bool
	Visibility string
}

// JudgeReplayCopy never gives old daemon instructions or project-removal commands again.
func JudgeReplayCopy(stretch ReplayStretch, copy ReplayCopyFacts) string {
	if copy.Seq < stretch.Next || copy.Seq > stretch.To {
		return "outside"
	}
	if copy.State == "ended" || copy.LogAt < stretch.Since || copy.Kind == "project_removed" || copy.Daemon || copy.Visibility == "deny" {
		return "skip"
	}
	if copy.State != "present" || copy.Visibility != "allow" {
		return "later"
	}
	return "copy"
}
