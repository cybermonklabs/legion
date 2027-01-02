package activity

import "time"

// TimelineMark is one event of an issue in the window: its identity, when it happened, the bucket
// it falls in, its kind, the words beside it and the address a reader opens. Href is null for an
// event that Dispatch draws without a link. Label holds at most TimelineMarkLabelRunes characters,
// and Truncated says that the words were longer and were cut. Author is who did it, read from
// Dispatch's own record under the issue page's access rule: a person's name, or an agent's role;
// never an address. It is null when the record names nobody the viewer may see. AuthorKind says whether
// Author is a person\'s name or an agent\'s role, and is null exactly when Author is null.
type TimelineMark struct {
	ID         string    `json:"id"`
	At         time.Time `json:"at"`
	Bucket     int       `json:"bucket"`
	Kind       string    `json:"kind"`
	Label      string    `json:"label"`
	Href       *string   `json:"href"`
	Truncated  bool      `json:"truncated"`
	Author     *string   `json:"author"`
	AuthorKind *string   `json:"author_kind" enum:"person,agent"`
}

// TimelineMarkLabelRunes is the most characters the label of a mark holds, as the prototype's
// markerLabelCharacters gives it.
const TimelineMarkLabelRunes = 600
