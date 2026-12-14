package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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
// selected slot, read in mode.
type chosenLabelRead struct {
	askID  string
	answer model.AskAnswer
	mode   pmdoc.DisplayMode
	assign func(index int, tree json.RawMessage)
}

// nativeOptionRead is a block ask's options, whose trees come from its document's own option
// lines (resolveNativeOptions).
type nativeOptionRead struct {
	artifactID, blockID string
	options             []askOptionRead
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
// answer chose: a block ask's from the first option of its document that carries the label, any
// other ask's from the label's own text.
func (s *server) queueChosenLabelSources(ctx context.Context, ledger *docs.Ledger, ask model.Ask) error {
	if ask.Answer == nil || len(ask.Answer.Selected) == 0 {
		return nil
	}
	native := ask.BlockArtifactID != nil && ask.BlockID != nil
	var options []docs.AskOptionRendering
	if native {
		renderings, err := s.deps.Docs.AskOptionRenderings(ctx, *ask.BlockArtifactID, []string{*ask.BlockID})
		if err != nil {
			return err
		}
		var held bool
		if options, held = renderings[*ask.BlockID]; !held {
			return fmt.Errorf("%w: ask block %q", pmdoc.ErrTargetNotFound, *ask.BlockID)
		}
	}
	sources := make([]chosenLabelSource, len(ask.Answer.Selected))
	for index, label := range ask.Answer.Selected {
		source := chosenLabelSource{Label: label}
		var math bool
		if native {
			at := slices.IndexFunc(options, func(option docs.AskOptionRendering) bool { return option.Option.Label == label })
			if at < 0 {
				return errorf(apicode.InvalidAnswer, "the document's ask holds no option labelled %q", label)
			}
			source.Markdown, math = options[at].Label.Markdown, options[at].Label.Read.ReadsMath()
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
// (resolveLabelSources).
func (r *displayTreeReader) chosenLabels(mode pmdoc.DisplayMode, askID string, answer model.AskAnswer, assign func(int, json.RawMessage)) {
	if r != nil && len(answer.Selected) > 0 {
		r.chosen = append(r.chosen, chosenLabelRead{askID: askID, answer: answer, mode: mode, assign: assign})
	}
}

// resolveLabelSources registers the tree of every chosen label and every native option this read
// shows. A stored rendering that does not match its answer's slots fails the read rather than
// changing what the answer showed.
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
			if present {
				markdown, grammar = labels[index].Markdown, pmdoc.DisplayRenderingGrammar(*labels[index].Math)
			}
			r.intoGrammar(read.mode, func(tree json.RawMessage) { read.assign(index, tree) }, markdown, grammar)
		}
	}
	return r.resolveNativeOptions()
}

// resolveNativeOptions registers the trees of each block ask's options from its document's option
// lines, reading each document once for all of its asks: at a cut, the version the cut shows. An
// ask keeps the trees of its row's own labels where its document no longer holds its block - a
// retracted ask keeps its block pointer - and where the document's options are not the row's,
// since the row follows the document only when settlement writes it. A reader with no sources
// reads every option from its row.
func (r *displayTreeReader) resolveNativeOptions() error {
	if len(r.nativeOptions) == 0 {
		return nil
	}
	renderings := map[string]map[string][]docs.AskOptionRendering{}
	if r.sources != nil {
		blocks := map[string][]string{}
		for _, read := range r.nativeOptions {
			blocks[read.artifactID] = append(blocks[read.artifactID], read.blockID)
		}
		_, atCut := asof.CutFrom(r.ctx)
		for artifactID, blockIDs := range blocks {
			var byBlock map[string][]docs.AskOptionRendering
			var err error
			if atCut {
				var markdown string
				var stamp *int
				if markdown, _, stamp, _, err = r.sources.versionAtTheCut(r.ctx, artifactID, false); err == nil {
					byBlock, err = docs.AskBlockOptionRenderings(markdown, blockIDs, stamp)
				}
			} else {
				byBlock, err = r.sources.deps.Docs.AskOptionRenderings(r.ctx, artifactID, blockIDs)
			}
			if err != nil {
				return fmt.Errorf("read native option labels: %w", err)
			}
			renderings[artifactID] = byBlock
		}
	}
	for _, read := range r.nativeOptions {
		options, held := renderings[read.artifactID][read.blockID]
		if !held || !slices.EqualFunc(options, read.options, func(native docs.AskOptionRendering, option askOptionRead) bool {
			return native.Option.Label == option.Label && native.Option.Description == option.Description
		}) {
			for index := range read.options {
				option := &read.options[index]
				r.text(&option.LabelTree, option.Label)
				r.text(&option.DescriptionTree, option.Description)
			}
			continue
		}
		for index := range read.options {
			option := &read.options[index]
			r.rendering(&option.LabelTree, options[index].Label.Markdown, options[index].Label.Read.ReadsMath())
			r.rendering(&option.DescriptionTree, options[index].Description.Markdown, options[index].Description.Read.ReadsMath())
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
