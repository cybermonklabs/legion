package mailrules

// ListBaseRead is one number of the log, read at its leader under the current identity.
// NothingForTenMinutes says that the leader has found nothing there for ten minutes, which the caller counts; until then the number is read again.
type ListBaseRead struct {
	LogID                string
	Number               uint64
	First                uint64
	Leader               bool
	NothingForTenMinutes bool
	Unavailable          bool
	OtherSubject         bool
	SessionMatches       bool
	Entry                *ListEntry
}

func readListBase(logID string, base LogPosition, write string, read *ListBaseRead) string {
	found := read.finds(logID, base.LogSeq)
	switch found {
	case "entry":
		if listWriteName(*read.Entry) == write {
			return "present"
		}
		return "lost"
	case "other", "nothing":
		return "lost"
	}
	return found
}

func (read *ListBaseRead) finds(logID string, number uint64) string {
	switch {
	case read == nil || read.LogID != logID || read.Number != number || !read.Leader:
		return "read_base"
	case read.Unavailable:
		return "unavailable"
	case number < read.First:
		return "expired"
	case read.Entry != nil && read.SessionMatches && read.Entry.LogID == logID && read.Entry.Number == number:
		return "entry"
	case read.Entry != nil || read.OtherSubject:
		return "other"
	case !read.NothingForTenMinutes:
		return "read_base"
	}
	return "nothing"
}

func recoveredListBase(f ListBaseFacts) (*LogPosition, string, bool) {
	base := f.Base
	if base == nil || base.LogSeq == 0 {
		return nil, "", false
	}
	if base.LogID == f.LogID {
		return base, "", false
	}
	previous := f.PreviousLogID != "" && base.LogID == f.PreviousLogID
	if previous && base.LogSeq <= f.Through {
		return &LogPosition{f.LogID, base.LogSeq}, "", false
	}
	switch status := readListBase(f.LogID, *base, f.BaseWrite, f.AtBase); status {
	case "present":
		return &LogPosition{f.LogID, base.LogSeq}, "", false
	case "read_base", "unavailable":
		return nil, status, false
	case "lost":
		return nil, "", true
	default:
		return nil, "", false
	}
}

func listWriteName(entry ListEntry) string {
	if entry.Kind == "handover" && entry.OfWrite != "" {
		return entry.OfWrite
	}
	return firstWrite(entry)
}

func firstWrite(entry ListEntry) string {
	if entry.FirstWrite != "" {
		return entry.FirstWrite
	}
	return entry.WriteID
}
