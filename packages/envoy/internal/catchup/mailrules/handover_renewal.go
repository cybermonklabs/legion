package mailrules

const (
	handoverAgainMS  = 86400000
	handoverOldMS    = 172800000
	handoverTopicsMS = 259200000
	namesAgainMS     = 21600000
	outlivesByMS     = 3600000
)

// HandoverRenewalFacts takes all times in milliseconds. Since is when the handover was made, and LastWritten when it was last written.
// Leads says that the way from the replaced session has an end. Reader is the Whereabouts of the session there, and
// ReaderEntry when that session's last entry was last written, a list or an end. Without an entry it is 0.
type HandoverRenewalFacts struct {
	Now         int64
	LastWritten int64
	Since       int64
	Leads       bool
	Reader      string
	ReaderEntry int64
}

// HandoverRenewal says whether the handover is written again, and whether without its topics.
// Late says that this comes too late for a reader that is not known to be gone. A write that fails is an alarm then.
type HandoverRenewal struct {
	Write      bool
	DropTopics bool
	Late       bool
}

// RenewHandover writes a handover once a day while its reader is not known to be gone. For one that is gone it writes the
// handover once more if it would not outlive the reader's last entry by an hour. While that entry stands, a reader that
// comes back gets its mail and hears of no gap, so the handover has to stand too.
func RenewHandover(f HandoverRenewalFacts) HandoverRenewal {
	age, gone := f.Now-f.LastWritten, f.Reader == "gone"
	write := age >= handoverAgainMS
	if gone {
		write = endsTooSoon(f.Now, f.LastWritten, f.ReaderEntry)
	}
	if !f.Leads || !write {
		return HandoverRenewal{}
	}
	return HandoverRenewal{
		Write:      true,
		DropTopics: f.Now-f.Since >= handoverTopicsMS,
		Late:       !gone && age > handoverOldMS,
	}
}

// RenewNames says whether the names of the sessions that a session replaced are written again. It takes all times in
// milliseconds: names is when the names were last written, and entry when the session's last entry was. Both end by their
// age, and the names have to end last: without them the session no longer sees the mail to those that it replaced. Names
// that are not 6 hours old wait. Names that are older than the entry do not wait for its hour, since an entry that changes
// often is never an hour old.
func RenewNames(now, names, entry int64) bool {
	return now-names >= namesAgainMS && (names < entry || endsTooSoon(now, names, entry))
}

func endsTooSoon(now, written, entry int64) bool {
	return now-entry >= outlivesByMS && written < entry+outlivesByMS
}
