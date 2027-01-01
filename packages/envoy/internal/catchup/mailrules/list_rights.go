package mailrules

import "slices"

// ListRights contains caller-judged mail rights, including read-only and approval restrictions.
// Others is 0 for no mail, 1 for addressed or limited mail, and 2 for public or full mail.
// The producer judges scope and membership; Projects is empty at level 0.
type ListRights struct {
	Projects []string
	Others   uint8
}

// RightsReturn keeps bounded project names and the last number that lacked a returned right.
type RightsReturn struct {
	After    uint64
	Projects []string
	Others   bool
}

// MissingRights names only the caller's projects and whether non-project or unnamed mail is missing.
type MissingRights struct {
	Projects []string
	Others   bool
}

// CameBack updates a program list's returned rights; other writes pass unchanged rights.
// BeforeNumber is the first writing's number, or of_list over a handover.
// FirstAfterMove drops all history, since the old side delivered mail before the move.
func CameBack(before *RightsReturn, beforeRights ListRights, beforeNumber uint64, rights ListRights, sameLog, firstAfterMove bool) *RightsReturn {
	if firstAfterMove {
		return nil
	}
	out := RightsReturn{}
	if before != nil {
		out.After, out.Others = before.After, before.Others
		for _, project := range before.Projects {
			if slices.Contains(rights.Projects, project) && !slices.Contains(out.Projects, project) {
				out.Projects = append(out.Projects, project)
			}
		}
	}
	returned := rights.Others > beforeRights.Others
	for _, project := range rights.Projects {
		if !slices.Contains(beforeRights.Projects, project) {
			returned = true
			if !slices.Contains(out.Projects, project) {
				out.Projects = append(out.Projects, project)
			}
		}
	}
	if returned {
		out.After = beforeNumber
	}
	out.Others = out.Others || rights.Others > beforeRights.Others
	slices.Sort(out.Projects)
	if len(out.Projects) > 16 {
		out.Projects = out.Projects[:16]
		out.Others = true
	}
	if !sameLog {
		out.After = 0
	}
	if len(out.Projects) == 0 && !out.Others {
		return nil
	}
	return &out
}

// Lacks returns missing rights for changed or no_list, using an already-judged base.
// Before the first list of a stay nothing is missing, since the old side delivered mail until the move.
func Lacks(caller ListRights, entry *List, base *LogPosition, firstAfterMove bool) *MissingRights {
	if entry == nil || firstAfterMove {
		return nil
	}
	out := MissingRights{Others: caller.Others > entry.Rights.Others}
	returned := entry.CameBack
	since := returned != nil && (base == nil || base.LogID != entry.LogID || base.LogSeq == 0 || base.LogSeq < returned.After)
	for _, project := range caller.Projects {
		if !slices.Contains(entry.Rights.Projects, project) || (since && slices.Contains(returned.Projects, project)) {
			if !slices.Contains(out.Projects, project) {
				out.Projects = append(out.Projects, project)
			}
		}
	}
	out.Others = out.Others || (since && returned.Others)
	if len(out.Projects) == 0 && !out.Others {
		return nil
	}
	slices.Sort(out.Projects)
	return &out
}
