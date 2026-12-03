package record

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// DeliveryNews is what one delivery carries of news of the approved design: the items it tells,
// the gate's opening it carries to each audience it speaks to, and the start's own text the news
// follows. It travels with the task as encoded JSON (supervise.Delivery.News, opaque to supervise
// as Kept is) and is persisted with the delivery (pending_task_deliveries.design_news).
//
// Three readers take it, each for one thing. The daemon's send (supervise.Deps.DesignNews) reads
// it at every send: it drops each item and opening that no longer stands, re-keys each item it
// carries to the version its told row holds now, and renders the text again from the record, so
// the text sent is always Task, a blank line, then the news as the record stands at that send, and
// the news the delivery carries is exactly what that text names, each item and opening marked with
// the run it was rendered in (DeliveryNewsItem.Generation, Root and TreeGeneration). The claim
// store reads it in SQL, by these JSON names, from the copy the prompt a confirmed turn answers
// carried (supervise.Delivery.Carried, persisted as pending_task_deliveries.carried_news): while the
// delivery holds that confirmation, the copy is the delivery's credit, which every read of what an
// audience took counts (the SQL function design_news_told_of, Postgres.TreeTold), and once the
// turn's result says the turn ran, the write that records it folds the copy into the told rows
// (store's settleDesignNews). A take-back or a retirement of the delivery ends its credit with its
// row and writes nothing else. So the prompt that carried an item is the one thing that says the
// audience took it, and a delivery retired unconfirmed tells nothing.
type DeliveryNews struct {
	// Task is the start's own text, before any news: the task the start would carry had nothing
	// been owed. The send renders the news after it, so a phase start whose every item stopped
	// standing is sent as this text alone. A news-only start may carry none, and is then its news
	// alone. Whether the start was queued for the news alone is the delivery's own mark
	// (supervise.Delivery.NewsOnly, pending_task_deliveries.news_only), never this news's.
	Task string `json:"task"`
	// Items is each step's approved version the delivery tells, each to one audience of one issue.
	Items []DeliveryNewsItem `json:"items,omitempty"`
	// Openings is each audience the delivery says the gate's state to in place of the opening's
	// role message: one whose told row owed the opening when the delivery took it on
	// (DesignTold.OpeningOwed), so its news leads with the gate sentence.
	Openings []DeliveryOpening `json:"openings,omitempty"`
}

// Empty says whether the news tells nothing: no item and no opening. A delivery carries no such news.
func (n DeliveryNews) Empty() bool {
	return len(n.Items) == 0 && len(n.Openings) == 0
}

// DeliveryNewsItem is one step whose approved version a delivery tells one audience of one issue:
// its document (Artifact), the agent whose record it raises (Agent), the version that agent's
// record held when the item was last rendered (From, nil where the record did not know it), the
// approved version it tells (To), the run of its issue at that render (Generation and
// TreeGeneration), and, for an item whose record knew no version, the review history that could
// not say which, as the start attached it (HistoryUnread). Its credit is the pair: it reaches a
// record that took From or more (any record, for a From of nil), and takes the step to To (the SQL
// function design_news_known), so a credit counted from a version another credit gave reaches
// nothing once that credit is given back.
type DeliveryNewsItem struct {
	Issue    string         `json:"issue"`
	Audience DesignAudience `json:"audience"`
	// Agent selects the holder record; the architect audience and the issue's own record
	// use the empty agent.
	Agent    claim.Agent `json:"agent,omitempty"`
	Step     DesignStep  `json:"step"`
	Artifact string      `json:"artifact"`
	From     *int        `json:"from"`
	To       int         `json:"to"`
	// A credit belongs to the issue and gate-root generations it was rendered under.
	// A read or fold under a different gate must not count it.
	Generation     uint64 `json:"generation"`
	Root           string `json:"root,omitempty"`
	TreeGeneration uint64 `json:"tree_generation"`
	// HistoryUnread is the unread review history the item was attached with (DesignHistoryUnread):
	// a start attaches an item whose told row knows no version only while the record holds that
	// history unread and no reconcile of its tree is pending, and attaches it with this. Every later
	// send of the delivery tells the item by it, whatever the record has done since, until the told
	// row knows a version whose change set is recorded, which the send tells instead; so a re-send
	// never loses what the start attached. Nil for an item that names its pair, and for an item of a
	// delivery written before the field was, which the send reads as a start reads the record (the
	// daemon's readNewsAtSend).
	HistoryUnread *DeliveryHistoryUnread `json:"history_unread,omitempty"`
}

// DeliveryHistoryUnread is what a delivery carries of an unread review history
// (DeliveryNewsItem.HistoryUnread): why the read failed, and when the reconcile gave up on it.
type DeliveryHistoryUnread struct {
	Reason string    `json:"reason"`
	ReadAt time.Time `json:"read_at"`
}

// NewsItem is the item as the record owes it (NewsItem): its step, its document and its two
// versions, without the audience it is told to.
func (i DeliveryNewsItem) NewsItem() NewsItem {
	return NewsItem{Step: i.Step, ArtifactID: i.Artifact, From: i.From, To: i.To}
}

// Unread is the unread review history the item carries, as the record names it
// (DesignHistoryUnread), nil for an item that carries none.
func (i DeliveryNewsItem) Unread() *DesignHistoryUnread {
	if i.HistoryUnread == nil {
		return nil
	}
	return &DesignHistoryUnread{DesignHistoryQuestion: DesignHistoryQuestion{ArtifactID: i.Artifact, To: i.To},
		Reason: i.HistoryUnread.Reason, ReadAt: i.HistoryUnread.ReadAt}
}

// DeliveryOpening carries the opening sequence of one agent's record, or says the gate
// closed. Only a credit for the same gate, generations and opening can clear what is owed.
type DeliveryOpening struct {
	Issue          string         `json:"issue"`
	Audience       DesignAudience `json:"audience"`
	Agent          claim.Agent    `json:"agent,omitempty"`
	Seq            int            `json:"seq"`
	Closed         bool           `json:"closed,omitempty"`
	Generation     uint64         `json:"generation"`
	Root           string         `json:"root,omitempty"`
	TreeGeneration uint64         `json:"tree_generation"`
}
