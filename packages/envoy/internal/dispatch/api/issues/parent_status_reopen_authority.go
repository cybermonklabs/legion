package issues

const childReopenRuleText = "Only a person or the child's project controller can reopen a cancelled child, " +
	"or a closed child in or beneath a listed project. Other requests receive 403 STATUS_WRITE_NOT_PERMITTED. "

const acceptanceUndoRuleText = "The issue's proven Legion daemon can use a status-only PATCH with expected_sequence " +
	"to restore the status that preceded its own current acceptance close. It cannot reopen other closes. " +
	"When a person has since closed an ancestor, the undo writes nothing and answers 200 with the issue as it stands, " +
	"so the person's close stays. "
