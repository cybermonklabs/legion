package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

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
	askID  string
	block  bool
	answer model.AskAnswer
	mode   pmdoc.DisplayMode
	assign func(index int, tree json.RawMessage)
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
// answer chose. A block ask's label takes the first option of its document that carries it, and
// keeps that option's native Markdown only where the label holds a formula; every other block ask
// label - one that holds no formula, or that the document no longer carries, or whose block is
// missing or cannot be read - stores the plain label with no math grammar. The answer is
// validated against the ask row before this runs, so no state of the document refuses it. Any
// other ask's label stores its own text.
func (s *server) queueChosenLabelSources(ctx context.Context, ledger *docs.Ledger, ask model.Ask) error {
	if ask.Answer == nil || len(ask.Answer.Selected) == 0 {
		return nil
	}
	native := ask.BlockArtifactID != nil && ask.BlockID != nil
	var options []docs.AskOptionRendering
	if native {
		renderings, err := s.deps.Docs.AskRenderings(ctx, *ask.BlockArtifactID, []string{*ask.BlockID})
		if err != nil {
			return err
		}
		options = renderings[*ask.BlockID].Options
	}
	sources := make([]chosenLabelSource, len(ask.Answer.Selected))
	for index, label := range ask.Answer.Selected {
		source := chosenLabelSource{Label: label, Markdown: label}
		var math bool
		if native {
			at := slices.IndexFunc(options, func(option docs.AskOptionRendering) bool { return option.Option.Label == label })
			if at >= 0 && options[at].Label.Formula {
				source.Markdown, math = options[at].Label.Markdown, true
			}
		} else {
			markdown, writes, err := pmdoc.RenderWritingMath(pmdoc.ReadForDisplay(label, pmdoc.DisplayLatest))
			if err != nil {
				return err
			}
			source.Markdown, math = strings.TrimRight(markdown, "\n"), writes
		}
		source.Math = &math
		sources[index] = source
	}
	encoded, err := json.Marshal(sources)
	if err != nil {
		return err
	}
	id, at, user := ask.ID, ask.Answer.At, model.CanonicalLogin(ask.Answer.User)
	return ledger.Queue(func(batch *store.WriteBatch) error {
		batch.Queue("store the answer's chosen label sources", `insert into ask_chosen_label_sources (ask_id, answered_at, answered_by, sources) values ($1::uuid, $2, $3, $4::jsonb)`,
			id, at, user, encoded)
		return nil
	})
}

// chosenLabels registers assign to be given the tree of each label answer chose, read in mode:
// from the rendering the answer stored where it stored one, else from the label's own text
// (resolveLabelSources). block is whether the ask is a block ask.
func (r *displayTreeReader) chosenLabels(mode pmdoc.DisplayMode, askID string, block bool, answer model.AskAnswer, assign func(int, json.RawMessage)) {
	if r != nil && len(answer.Selected) > 0 {
		r.chosen = append(r.chosen, chosenLabelRead{askID: askID, block: block, answer: answer, mode: mode, assign: assign})
	}
}

// resolveLabelSources registers the tree of every chosen label this read shows. A stored rendering
// that does not match its answer's slots fails the read rather than changing what the answer
// showed. An answer with no stored rendering - one recorded before the renderings were stored, by
// a build that stores none, or read with no sources - reads each label's own text: a block ask's
// label is its option line's flat text, read in the flat-text grammar
// (pmdoc.DisplayFlatTextGrammar), and any other ask's label is the text its answer sent, read in
// this build's grammar as the request that sent it was.
func (r *displayTreeReader) resolveLabelSources() error {
	sources, err := r.readChosenSources()
	if err != nil {
		return err
	}
	for _, read := range r.chosen {
		labels, present := sources[chosenKey(read.askID, read.answer)]
		if present && !slices.EqualFunc(labels, read.answer.Selected, func(source chosenLabelSource, label string) bool {
			return source.Label == label && source.Math != nil
		}) {
			return fmt.Errorf("the chosen label sources of ask %s do not match its answer's selected slots", read.askID)
		}
		for index, label := range read.answer.Selected {
			markdown, grammar := label, pmdoc.DisplayGrammarNow()
			if read.block {
				grammar = pmdoc.DisplayFlatTextGrammar()
			}
			if present {
				markdown, grammar = labels[index].Markdown, pmdoc.DisplayRenderingGrammar(*labels[index].Math)
			}
			r.intoGrammar(read.mode, func(tree json.RawMessage) { read.assign(index, tree) }, markdown, grammar)
		}
	}
	return nil
}

func (r *displayTreeReader) readChosenSources() (map[chosenAnswerKey][]chosenLabelSource, error) {
	if r.sources == nil || len(r.chosen) == 0 {
		return nil, nil
	}
	ids, times := make([]string, len(r.chosen)), make([]time.Time, len(r.chosen))
	users := make([]string, len(r.chosen))
	for index, read := range r.chosen {
		ids[index], times[index] = read.askID, read.answer.At
		users[index] = model.CanonicalLogin(read.answer.User)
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
	sources := make(map[chosenAnswerKey][]chosenLabelSource, len(r.chosen))
	for rows.Next() {
		var askID, user string
		var at time.Time
		var encoded []byte
		var labels []chosenLabelSource
		if err := rows.Scan(&askID, &at, &user, &encoded); err != nil {
			return nil, fmt.Errorf("read chosen label source: %w", err)
		}
		if err := json.Unmarshal(encoded, &labels); err != nil {
			return nil, fmt.Errorf("decode chosen label sources: %w", err)
		}
		sources[chosenKey(askID, model.AskAnswer{At: at, User: user})] = labels
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read chosen label sources: %w", err)
	}
	return sources, nil
}
