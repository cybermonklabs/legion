package agent

import "regexp"

// No action is mounted in this worker. Refuse explicit first-person claims of
// a change, even if the prose service disregards the read-only instructions.
var claimedChange = regexp.MustCompile(`(?i)\b(?:i|we)\s+(?:(?:have|already|just|will)\s+)*(?:clos(?:e|ed)|reopen(?:ed)?|creat(?:e|ed)|delet(?:e|ed)|approv(?:e|ed)|updat(?:e|ed)|mov(?:e|ed)|assign(?:ed)?|chang(?:e|ed)|fil(?:e|ed))\b`)

func guardNoPlan(reply string) string {
	if claimedChange.MatchString(reply) {
		return "Nothing changed. This run can only read Dispatch."
	}
	return reply
}
