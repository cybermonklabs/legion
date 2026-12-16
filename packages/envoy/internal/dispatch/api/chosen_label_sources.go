package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// chosenLabelSource is one selected slot of a row of ask_chosen_label_sources: the label it chose,
// the renderer-written Markdown its answer showed, and whether that Markdown reads math. The
// column's JSON names are this type's own, so no type of another package sets the stored bytes. A
// slot with no math member is no snapshot a reader can use.
type chosenLabelSource struct {
	Label    string `json:"label"`
	Markdown string `json:"markdown"`
	Math     *bool  `json:"math"`
}

// chosenLabelRead is one answer whose chosen labels a read shows: assign takes the tree of each
// selected slot, read in mode. block is whether the ask is a block ask, whose labels are flat text.
type chosenLabelRead struct {
	askID string
	block bool
	// readsMath is, for a block ask, whether its document's newest version reads math by the stamp
	// read beside the ask (model.Ask.BlockReadsMath), nil where no read took it.
	readsMath *bool
	answer    model.AskAnswer
	mode      pmdoc.DisplayMode
	assign    func(index int, tree json.RawMessage)
}

type chosenAnswerKey struct {
	askID string
	at    time.Time
	user  string
}

func chosenKey(askID string, answer model.AskAnswer) chosenAnswerKey {
	return chosenAnswerKey{askID: askID, at: answer.At.UTC(), user: model.CanonicalLogin(answer.User)}
}

// queueChosenLabelSources stores, in the answer's own transaction, the rendering of each label the
// answer chose, where any of them may read otherwise than its own text; an answer whose labels all
// draw as their own text stores none. A block ask's label takes the first option of its document
// that carries it, and keeps that option's native Markdown only where the label holds a formula;
// beside such a label every other block ask label - one that holds no formula, or that the
// document no longer carries, or whose block is missing - stores the plain label with no math
// grammar, and a document that may read no math or was not read (answeredBlockOptions) gives no
// label a formula. The answer is validated against the ask row before this runs, so no state of
// the document refuses it; only a store or room failure of a document stamped to read math fails
// it, under its own name. Any other ask's labels are stored where one holds a `$` or the word math
// (labelMayReadMath): that label rendered as its writer writes it, and its plain text with no math
// grammar where that render fails, a render main does not make, and every other label its own
// text.
func (s *server) queueChosenLabelSources(ctx context.Context, ledger *docs.Ledger, ask model.Ask) error {
	if ask.Answer == nil || len(ask.Answer.Selected) == 0 {
		return nil
	}
	native := ask.BlockArtifactID != nil && ask.BlockID != nil
	var options []docs.AskOptionRendering
	if native {
		var err error
		if options, err = s.answeredBlockOptions(ctx, ask); err != nil {
			return err
		}
	}
	sources := make([]chosenLabelSource, len(ask.Answer.Selected))
	snapshot := false
	for index, label := range ask.Answer.Selected {
		source := chosenLabelSource{Label: label, Markdown: label}
		var math bool
		switch {
		case native:
			at := slices.IndexFunc(options, func(option docs.AskOptionRendering) bool { return option.Option.Label == label })
			if at >= 0 && options[at].Label.Formula {
				source.Markdown, math, snapshot = options[at].Label.Markdown, true, true
			}
		case labelMayReadMath(label):
			snapshot = true
			markdown, writes, err := pmdoc.RenderWritingMath(pmdoc.ReadForDisplay(label, pmdoc.DisplayLatest))
			if err != nil {
				slog.Warn("dispatch: render an answer's chosen label failed; it stores its plain text", "ask", ask.ID, "error", err)
			} else {
				source.Markdown, math = strings.TrimRight(markdown, "\n"), writes
			}
		}
		source.Math = &math
		sources[index] = source
	}
	// An answer whose every label is plain - a block ask's whose option holds no formula, any
	// other ask's that holds no `$` and not the word math (labelMayReadMath) - stores nothing:
	// each label then reads as its own text, which draws what such a snapshot would (labelRead),
	// so the answer makes main's statements.
	if !snapshot {
		return nil
	}
	encoded, err := json.Marshal(sources)
	if err != nil {
		return err
	}
	id, at, user := ask.ID, ask.Answer.At, model.CanonicalLogin(ask.Answer.User)
	return ledger.Queue(func(batch *store.WriteBatch) error {
		batch.Queue("store the answer's chosen label sources", chosenLabelSourcesInsertSQL, id, at, user, encoded)
		return nil
	})
}

// chosenLabelSourcesInsertSQL stores one answer's chosen label renderings. A row the table already
// holds for the same ask, time and answerer is that answer's own, so it is kept and the answer is
// not failed for it: only a store error fails it.
const chosenLabelSourcesInsertSQL = `insert into ask_chosen_label_sources (ask_id, answered_at, answered_by, sources)
	values ($1::uuid, $2, $3, $4::jsonb)
	on conflict (ask_id, answered_at, answered_by) do nothing`

// answeredBlockOptions is the options of the block of ask, an answered block ask, that its labels
// take their renderings from: none where the stamp its transition read beside it says that its
// document's newest version reads no math (blockMayReadMath), which holds no formula a label can
// take, and none where the document service did not read the document (docs.ErrAskBlocksNotRead),
// so data main wrote reads no document and the answer is refused for no read main does not make.
// The document is read on the answer's transaction, so a store or room failure of that read is
// returned: the answer fails under that name rather than later, as a transaction a failed
// statement aborted.
func (s *server) answeredBlockOptions(ctx context.Context, ask model.Ask) ([]docs.AskOptionRendering, error) {
	artifactID, blockID := *ask.BlockArtifactID, *ask.BlockID
	if !blockMayReadMath(ask) {
		return nil, nil
	}
	renderings, err := s.deps.Docs.AskRenderings(ctx, artifactID, []string{blockID})
	if err != nil && !errors.Is(err, docs.ErrAskBlocksNotRead) {
		return nil, fmt.Errorf("read the document of an answered block ask: %w", err)
	}
	return renderings[blockID].Options, nil
}

// chosenLabels registers assign to be given the tree of each label answer chose, read in mode:
// from the rendering the answer stored where it stored one, else from the label's own text
// (resolveLabelSources). block is whether the ask is a block ask, and readsMath, for a block ask,
// whether its document reads math by the stamp read beside it, nil where no read took it.
func (r *displayTreeReader) chosenLabels(mode pmdoc.DisplayMode, askID string, block bool, readsMath *bool, answer model.AskAnswer, assign func(int, json.RawMessage)) {
	if r != nil && len(answer.Selected) > 0 {
		r.chosen = append(r.chosen, chosenLabelRead{askID: askID, block: block, readsMath: readsMath, answer: answer, mode: mode, assign: assign})
	}
}

// resolveLabelSources registers the tree of every chosen label this read shows, from the
// renderings its answer stored where it stored them (readChosenSources; storedLabels gives one
// that does not match the answer's slots each label's flat text). An answer with no stored
// rendering - one recorded before the renderings were stored, by a build that stores none, or read
// with no sources - reads each label's own text: a block ask's label is its option line's flat
// text, read in the flat-text grammar (pmdoc.DisplayFlatTextGrammar), and any other ask's label
// is the text its answer sent, read in this build's grammar as the request that sent it was. So
// does every label where the read of the stored renderings fails (readChosenSources).
func (r *displayTreeReader) resolveLabelSources() error {
	sources, err := r.readChosenSources()
	if err != nil {
		return err
	}
	for _, read := range r.chosen {
		labels := sources[chosenKey(read.askID, read.answer)]
		for index, label := range read.answer.Selected {
			markdown, rendering := labelRead(label, read.block, labels, index)
			r.intoGrammar(read.mode, func(tree json.RawMessage) { read.assign(index, tree) }, markdown, rendering.Grammar())
		}
	}
	return nil
}

// storedLabels is the renderings an answer that chose selected stored for the ask askID, decoded
// from encoded where they match its slots, one for each in order, each with its grammar. Bytes
// that decode to no rendering, or to renderings of other slots, are no source a read may draw
// from, and no reason to refuse one: each label then reads as its own text, flat, in no math
// grammar, and one warning names the ask.
func storedLabels(askID string, encoded []byte, selected []string) []chosenLabelSource {
	var labels []chosenLabelSource
	err := json.Unmarshal(encoded, &labels)
	if err == nil && slotsMatch(labels, selected) {
		return labels
	}
	slog.Warn("dispatch: an answer's stored chosen label renderings do not match its labels; drawing each label as its flat text",
		"ask", askID, "error", err)
	flat := false
	labels = make([]chosenLabelSource, len(selected))
	for index, label := range selected {
		labels[index] = chosenLabelSource{Label: label, Markdown: label, Math: &flat}
	}
	return labels
}

// slotsMatch reports whether labels, an answer's stored renderings, are one for each of the
// selected slots, in order, each with its grammar.
func slotsMatch(labels []chosenLabelSource, selected []string) bool {
	return slices.EqualFunc(labels, selected, func(source chosenLabelSource, label string) bool {
		return source.Label == label && source.Math != nil
	})
}

// labelRead is the markdown of label, the slot at index of an answer's selected labels, and how
// it reads back: from labels, the renderings its answer stored, where it stored them, else as the
// label's own text, a block ask's the flat text it is a copy of and any other ask's a request's
// text (pmdoc.UnstampedRead).
func labelRead(label string, block bool, labels []chosenLabelSource, index int) (string, pmdoc.RenderingRead) {
	if labels == nil {
		return label, pmdoc.UnstampedRead(block)
	}
	return labels[index].Markdown, pmdoc.RenderingRead{Rendered: true, Math: *labels[index].Math}
}

// chosenLabelSourcesOf is the rendering of each label answer of the ask askID chose, as its
// answer's transaction stored it (queueChosenLabelSources, storedLabels), read on q, and nil where
// it stored none.
func chosenLabelSourcesOf(ctx context.Context, q queryer, askID string, answer model.AskAnswer) ([]chosenLabelSource, error) {
	var encoded []byte
	err := q.QueryRow(ctx, `select sources from ask_chosen_label_sources where ask_id = $1::uuid and answered_at = $2 and answered_by = $3`,
		askID, answer.At, model.CanonicalLogin(answer.User)).Scan(&encoded)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the chosen label sources of ask %s: %w", askID, err)
	}
	return storedLabels(askID, encoded, answer.Selected), nil
}

// readChosenSources is the stored renderings of the chosen labels of the answers chosenLabels took
// (readChosenSourcesOf), and none where that read fails for any reason but an ended request: main
// makes no such read, so its failure draws each label as its own text, as main draws it, is
// logged, and marks the answer degraded (drawsFromRows).
func (r *displayTreeReader) readChosenSources() (map[chosenAnswerKey][]chosenLabelSource, error) {
	sources, err := r.readChosenSourcesOf(r.chosen)
	if err != nil {
		if !r.drawsFromRows() {
			return nil, err
		}
		slog.Warn("dispatch: read the stored renderings of a read's chosen labels failed; drawing each label as its own text",
			"answers", len(r.chosen), "error", err)
		return nil, nil
	}
	return sources, nil
}

// labelsMayReadMath reports whether the stored rendering of read's chosen labels may read math, so
// that a read draws them from it otherwise than from their own text: for a block ask, whose
// labels' snapshot takes its options' formulas from its document, unless the stamp read beside the
// ask says that document reads no math, where its answer stored no snapshot
// (queueChosenLabelSources); and for any other ask only where a label holds a `$` or the word
// math. A build writes math into such a label's snapshot only where its parse of the label reads a
// formula, and a formula opens on a `$` or is a fence whose info string names math; the snapshot
// of any other label reads no math and draws as the label's own text does, so it is not read.
func labelsMayReadMath(read chosenLabelRead) bool {
	if read.block {
		return read.readsMath == nil || *read.readsMath
	}
	return slices.ContainsFunc(read.answer.Selected, labelMayReadMath)
}

// labelMayReadMath reports whether label, a chosen label of an ask that is not a block ask, may
// read otherwise in another grammar: where it holds a `$` or the word math (labelsMayReadMath).
func labelMayReadMath(label string) bool {
	return !pmdoc.ReadsAlikeInEitherGrammar(label) || strings.Contains(label, "math")
}

// readChosenSourcesOf is the stored renderings of the chosen labels of each of reads' answers, by
// answer (chosenKey), read in one query (storedLabels); an answer that stored none has no entry,
// and neither has one whose snapshot cannot read math (labelsMayReadMath) nor any for a reader with
// no sources. A read none of whose answers' snapshots can read math makes no query. Only the
// store's failure fails it.
func (r *displayTreeReader) readChosenSourcesOf(reads []chosenLabelRead) (map[chosenAnswerKey][]chosenLabelSource, error) {
	if r.sources == nil {
		return nil, nil
	}
	var wanted []chosenLabelRead
	for _, read := range reads {
		if labelsMayReadMath(read) {
			wanted = append(wanted, read)
		}
	}
	if len(wanted) == 0 {
		return nil, nil
	}
	ids, times := make([]string, len(wanted)), make([]time.Time, len(wanted))
	users := make([]string, len(wanted))
	selected := make(map[chosenAnswerKey][]string, len(wanted))
	for index, read := range wanted {
		ids[index], times[index] = read.askID, read.answer.At
		users[index] = model.CanonicalLogin(read.answer.User)
		selected[chosenKey(read.askID, read.answer)] = read.answer.Selected
	}
	rows, err := r.sources.deps.Store.Pool.Query(r.ctx, `
		select s.ask_id::text, s.answered_at, s.answered_by, s.sources
		from ask_chosen_label_sources s
		join unnest($1::uuid[], $2::timestamptz[], $3::text[]) wanted(ask_id, answered_at, answered_by)
		  using (ask_id, answered_at, answered_by)`, ids, times, users)
	if err != nil {
		return nil, fmt.Errorf("read chosen label sources: %w", err)
	}
	defer rows.Close()
	sources := make(map[chosenAnswerKey][]chosenLabelSource, len(reads))
	for rows.Next() {
		var askID, user string
		var at time.Time
		var encoded []byte
		if err := rows.Scan(&askID, &at, &user, &encoded); err != nil {
			return nil, fmt.Errorf("read chosen label source: %w", err)
		}
		key := chosenKey(askID, model.AskAnswer{At: at, User: user})
		if _, held := sources[key]; !held {
			sources[key] = storedLabels(askID, encoded, selected[key])
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read chosen label sources: %w", err)
	}
	return sources, nil
}
