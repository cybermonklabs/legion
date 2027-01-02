package activity

// TimelineRow is the part of an IssueRow that the Timeline adds with view=timeline. Its reader owns
// its members and their rules.
type TimelineRow struct{}

// TimelinePage is what the Timeline states about its whole page, such as the bucket of the window
// and how many buckets the window holds: a fact every row would else repeat. Its reader owns its
// members. Every other reader leaves it nil, and the answer leaves it out.
type TimelinePage struct{}
