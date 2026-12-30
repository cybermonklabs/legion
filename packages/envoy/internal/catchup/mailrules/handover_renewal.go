package mailrules

const (
	handoverAgainMS  = 86400000
	handoverOldMS    = 172800000
	handoverTopicsMS = 259200000
)

// HandoverRenewalFacts takes all times in milliseconds. Since is when the handover was made, and LastWritten when it was last written.
// Leads says that the way from the replaced session has an end. Reader is the Whereabouts of the session there.
type HandoverRenewalFacts struct {
	Now         int64
	LastWritten int64
	Since       int64
	Leads       bool
	Reader      string
}

// HandoverRenewal says whether the handover is written again, and whether without its topics.
// Old raises the alarm for a handover that has to stand and was not renewed in time.
type HandoverRenewal struct {
	Write      bool
	DropTopics bool
	Old        bool
}

// RenewHandover keeps a handover while its reader is not known to be gone. One that nobody reads by ends by its age.
func RenewHandover(f HandoverRenewalFacts) HandoverRenewal {
	if !f.Leads || f.Reader == "gone" {
		return HandoverRenewal{}
	}
	write := f.Now-f.LastWritten >= handoverAgainMS
	return HandoverRenewal{
		Write:      write,
		DropTopics: write && f.Now-f.Since >= handoverTopicsMS,
		Old:        f.Now-f.LastWritten > handoverOldMS,
	}
}
