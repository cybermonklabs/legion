package mailrules

const (
	dayMS            = 86400000
	handoverOldMS    = 172800000
	handoverTopicsMS = 259200000
)

// HandoverRenewalFacts takes all times in milliseconds. Since is when the handover was made, and LastWritten when it was last written.
// Leads says that the way from the replaced session has an end. Reader is the Whereabouts of the session there, and
// ReaderStands says that this session's last entry still stands, a list or an end.
type HandoverRenewalFacts struct {
	Now          int64
	LastWritten  int64
	Since        int64
	Leads        bool
	Reader       string
	ReaderStands bool
}

// HandoverRenewal says whether the handover is written again, and whether without its topics.
// Old raises the alarm for a handover that has to stand and was not renewed in time.
type HandoverRenewal struct {
	Write      bool
	DropTopics bool
	Old        bool
}

// RenewHandover writes a handover once a day while its reader is not known to be gone or has a last entry that stands. As
// long as that entry stands, a reader that comes back gets its mail and hears of no gap, so the handover has to stand
// too. After that it ends by its age.
func RenewHandover(f HandoverRenewalFacts) HandoverRenewal {
	if !f.Leads || f.Reader == "gone" && !f.ReaderStands {
		return HandoverRenewal{}
	}
	write := IsDayOld(f.Now, f.LastWritten)
	return HandoverRenewal{
		Write:      write,
		DropTopics: write && f.Now-f.Since >= handoverTopicsMS,
		Old:        f.Now-f.LastWritten > handoverOldMS,
	}
}

// IsDayOld says that a handover, or the names of the sessions that one replaced, are due again. Both times are in
// milliseconds.
func IsDayOld(now, written int64) bool { return now-written >= dayMS }
