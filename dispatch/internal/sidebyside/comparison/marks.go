package comparison

const settlementMarks = "doc_settlements_pending"

const documentUpdates = "doc_updates"

type clearing int

const (
	clearedElsewhere clearing = iota
	clearedWithItsMark
	clearedBeforeItsSave
)

func (k clearing) String() string {
	return [...]string{"cleared by a later transaction", "cleared by the transaction that set it", "cleared before its save"}[k]
}

type markRow struct{ row, at int }

type markedBy struct{ document, xact string }

func placeMarks(ended []Change, marks []markRow, changes []Change) {
	saved, marked := map[markedBy]int{}, map[markedBy]bool{}
	for at, written := range changes {
		if written.New == nil {
			continue
		}
		by := markedBy{Plain(written.New["artifact_id"]), written.Xact}
		switch written.Table {
		case documentUpdates:
			saved[by] = at
		case settlementMarks:
			marked[by] = true
		}
	}
	for k, row := range ended {
		if row.Table == documentUpdates && row.Op == "INSERT" {
			ended[k].marked = marked[markedBy{Plain(row.New["artifact_id"]), row.Xact}]
		}
	}
	placeClears(ended, marks, changes, saved, marked)
}

func placeClears(ended []Change, marks []markRow, changes []Change, saved map[markedBy]int, marked map[markedBy]bool) {
	setBy := map[string]string{}
	for _, mark := range marks {
		written := changes[mark.at]
		document := Plain(image(written)["artifact_id"])
		if written.Op != "DELETE" {
			setBy[document] = written.Xact
			continue
		}
		setter, here := setBy[document]
		delete(setBy, document)
		if here && setter == written.Xact {
			ended[mark.row].cleared = clearedWithItsMark
		}
		if _, together := saved[markedBy{document, setter}]; together || !here {
			continue
		}
		for save, at := range saved {
			if save.document == document && save.xact != written.Xact && at > mark.at && !marked[save] {
				ended[mark.row].cleared = clearedBeforeItsSave
			}
		}
	}
}

func (c *Context) markDifferences(p *Pairing, l, r Change) []Difference {
	key := rowKey(p.shape, image(l))
	switch {
	case l.marked != r.marked:
		return []Difference{{Request: c.request, Where: "table " + p.table + " (whether its transaction marks the document)", Row: key, Base: markSaid(l), Head: markSaid(r)}}
	case l.cleared == clearedBeforeItsSave || r.cleared == clearedBeforeItsSave:
		return []Difference{{Request: c.request, Where: "table " + p.table + " (when it is cleared)", Row: key, Base: l.cleared.String(), Head: r.cleared.String()}}
	case l.cleared != r.cleared:
		c.note(aSettleMark, p.table, "table "+p.table+" "+key)
	}
	return nil
}

func markSaid(save Change) string {
	if save.marked {
		return "marked by its own transaction"
	}
	return "not marked by its own transaction"
}
