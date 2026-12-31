package record

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type DeliveryNews struct {
	Task     string             `json:"task"`
	Items    []DeliveryNewsItem `json:"items,omitempty"`
	Openings []DeliveryOpening  `json:"openings,omitempty"`
	Words    string             `json:"words,omitempty"`
}

func (n DeliveryNews) Empty() bool {
	return len(n.Items) == 0 && len(n.Openings) == 0
}

type DeliveryNewsItem struct {
	Issue          string                 `json:"issue"`
	Audience       DesignAudience         `json:"audience"`
	Agent          claim.Agent            `json:"agent,omitempty"`
	Step           DesignStep             `json:"step"`
	Artifact       string                 `json:"artifact"`
	From           *int                   `json:"from"`
	To             int                    `json:"to"`
	Generation     uint64                 `json:"generation"`
	TreeGeneration uint64                 `json:"tree_generation"`
	HistoryUnread  *DeliveryHistoryUnread `json:"history_unread,omitempty"`
}

type DeliveryHistoryUnread struct {
	Reason string    `json:"reason"`
	ReadAt time.Time `json:"read_at"`
}

func (i DeliveryNewsItem) NewsItem() NewsItem {
	return NewsItem{Step: i.Step, ArtifactID: i.Artifact, From: i.From, To: i.To}
}

func (i DeliveryNewsItem) Unread() *DesignHistoryUnread {
	if i.HistoryUnread == nil {
		return nil
	}
	return &DesignHistoryUnread{DesignHistoryQuestion: DesignHistoryQuestion{ArtifactID: i.Artifact, To: i.To},
		Reason: i.HistoryUnread.Reason, ReadAt: i.HistoryUnread.ReadAt}
}

type DeliveryOpening struct {
	Issue          string         `json:"issue"`
	Audience       DesignAudience `json:"audience"`
	Agent          claim.Agent    `json:"agent,omitempty"`
	Seq            int            `json:"seq"`
	Closed         bool           `json:"closed,omitempty"`
	Generation     uint64         `json:"generation"`
	TreeGeneration uint64         `json:"tree_generation"`
}
