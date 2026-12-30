package mailrules

// ListBaseRead is one number of the log read under the current identity; missing entries require all three servers.
type ListBaseRead struct {
	LogID          string
	Number         uint64
	First          uint64
	Leader         bool
	AllServers     bool
	Unavailable    bool
	OtherSubject   bool
	SessionMatches bool
	Entry          *ListEntry
}

func readListBase(logID string, base LogPosition, write string, read *ListBaseRead) string {
	if read == nil || read.LogID != logID || read.Number != base.LogSeq || !read.Leader {
		return "read_base"
	}
	if read.Unavailable {
		return "unavailable"
	}
	if base.LogSeq < read.First {
		return "expired"
	}
	if read.Entry != nil {
		entry := read.Entry
		if read.SessionMatches && entry.LogID == logID && entry.Number == base.LogSeq && listWriteName(*entry) == write {
			return "present"
		}
		return "lost"
	}
	if read.OtherSubject {
		return "lost"
	}
	if !read.AllServers {
		return "read_base"
	}
	return "lost"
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
