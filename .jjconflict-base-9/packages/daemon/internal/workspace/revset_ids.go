package workspace

import "strings"

func byCommitID(ids ...string) string {
	var revset strings.Builder
	for i, id := range ids {
		if i > 0 {
			revset.WriteString(" | ")
		}
		revset.WriteString("commit_id(")
		revset.WriteString(id)
		revset.WriteString(")")
	}
	return revset.String()
}
