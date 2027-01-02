package activity

// StuckRow is the part of an IssueRow that the stuck list adds with state=stuck. Its reader owns
// its members and their rules.
type StuckRow struct{}

// StuckPage is the part of a Page that the stuck list adds with state=stuck: the facts of the
// whole page, such as the moment it is read as of and the rule it states. Its reader owns its
// members and their rules. Every other reader leaves it nil, and the answer leaves it out.
type StuckPage struct{}
