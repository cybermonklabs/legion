package record

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

type DeliveryNews struct {
	Task     string             `json:"task"`
	Items    []DeliveryNewsItem `json:"items,omitempty"`
	Openings []DeliveryOpening  `json:"openings,omitempty"`
	Tree     *DeliveryTree      `json:"tree,omitempty"`
}

type DeliveryTree struct {
	Members []DeliveryTreeMember `json:"members,omitempty"`
}

type DeliveryTreeMember struct {
	Issue     string               `json:"issue"`
	Phase     phase.Phase          `json:"phase"`
	Role      claim.Role           `json:"role,omitempty"`
	State     string               `json:"state"`
	Architect string               `json:"architect,omitempty"`
	Back      []phase.Phase        `json:"back,omitempty"`
	Items     []DeliveryTreeChange `json:"items,omitempty"`
}

type DeliveryTreeChange struct {
	Step          DesignStep           `json:"step"`
	Changes       DesignChanges        `json:"changes"`
	HistoryUnread *DesignHistoryUnread `json:"history_unread,omitempty"`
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
