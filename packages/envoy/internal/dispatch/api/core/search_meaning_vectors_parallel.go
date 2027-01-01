package core

import (
	"time"
)

type MeaningRole int

func (role MeaningRole) String() string {
	return [...]string{"conn0", "first_helper", "helper"}[role]
}

type MeaningItemSeen struct {
	Conn     int                 `json:"-" dispatch:"private"`
	Role     MeaningRole         `json:"-" dispatch:"private"`
	Kind     MeaningItemKind     `json:"-" dispatch:"private"`
	Graph    string              `json:"-" dispatch:"private"`
	Projects []string            `json:"-" dispatch:"private"`
	Cold     bool                `json:"-" dispatch:"private"`
	Filtered MeaningFilteredPath `json:"-" dispatch:"private"`
	Share    time.Duration       `json:"-" dispatch:"private"`
}

const MeaningVectorsMovedFailedLine = "dispatch search: reading whether meaning vectors moved while the search ran failed, so its page is marked degraded"
