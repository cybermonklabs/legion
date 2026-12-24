package claudebridge

// InboxInputReport is one line of an inputs watch: one user message the bridge wrote to Claude
// Code's stdin, named by the uuid the bridge wrote it under, which is the uuid of the row Claude
// Code writes for it in its transcript, and who put it in. Source is "inbox" for a message made
// from an inbox line (InboxDelivery), with Line that line's id as its client wrote it, and
// "bridge" for the daemon's prompt, which the bridge puts in itself, with no Line. The seed's
// `/rename` is written with no uuid, so no report names it.
//
// A client asks with the line {"id":<watch id>,"kind":"inputs"} on a connection of its own. As
// with a turns line, the bridge reads no more lines there, and the client's next byte or its EOF
// closes it. The bridge answers {"id":<watch id>,"ok":true} (InboxAnswer), then a report of each
// of the inputs it wrote last, at most inputBacklog, then one of each input as it writes it, in
// the order it writes them, each with the watch's id as ID.
//
// The bridge queues a report in the step of its loop that writes the input, ahead of the input,
// and nothing holds it back but the client's own reading. The report and the input go out on
// writers of their own, though, so a report can reach its client after Claude Code has written
// the row. A watch whose queue (inputWatchQueue: its acceptance, the backlog and inboxPending
// reports) is full when a report comes is closed, and one opened again is sent the backlog first.
//
// Only this build and later ones report inputs. An older bridge answers the inputs line with ok
// false and an error, as it answers any line it does not read. A client that never sends it, as
// a plugin of an older build, gets no report and every other line byte for byte as before, since
// a report rides on no line such a client reads.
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
