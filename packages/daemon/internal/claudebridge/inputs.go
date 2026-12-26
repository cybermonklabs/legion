package claudebridge

type InboxInputReport struct {
	ID     string `json:"id"`
	UUID   string `json:"uuid"`
	Source string `json:"source"`
	Line   string `json:"line,omitempty"`
}

const (
	inputFromInbox  = "inbox"
	inputFromBridge = "bridge"
)

const (
	inputBacklog    = 64
	inputWatchQueue = 1 + inputBacklog + inboxPending
)

type inputWatches struct {
	open    watchSet
	backlog []InboxInputReport
}

func (b *bridge) openInputWatch(w *inboxWatch) {
	w.updates <- InboxAnswer{ID: w.id, OK: true}
	for _, report := range b.inputs.backlog {
		report.ID = w.id
		w.updates <- report
	}
	b.inputs.open.add(w)
	b.log.Print("input watch subscribed")
}

func (b *bridge) reportInput(report InboxInputReport) {
	if len(b.inputs.backlog) == inputBacklog {
		b.inputs.backlog = b.inputs.backlog[1:]
	}
	b.inputs.backlog = append(b.inputs.backlog, report)
	for w := range b.inputs.open {
		report.ID = w.id
		if !b.inputs.open.offer(w, report) {
			b.log.Print("closing an input watch that stopped reading")
		}
	}
}
