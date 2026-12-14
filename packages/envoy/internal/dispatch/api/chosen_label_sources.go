package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type chosenLabelSource struct {
	Label     string                `json:"label"`
	Rendering docs.AskTextRendering `json:"rendering"`
}

type chosenLabelRead struct {
	askID  string
	answer model.AskAnswer
	trees  []displaymodel.DisplayTree
	into   func(index int, tree json.RawMessage)
}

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

func (s *server) queueChosenLabelSources(ctx context.Context, ledger *docs.Ledger, ask model.Ask) error {
	if ask.Answer == nil || len(ask.Answer.Selected) == 0 {
		return nil
	}
	var options []docs.AskOptionRendering
	var err error
	if ask.BlockArtifactID != nil && ask.BlockID != nil {
		options, err = s.deps.Docs.AskOptionRenderings(ctx, *ask.BlockArtifactID, *ask.BlockID)
		if err != nil {
			return err
		}
	}
	sources := make([]chosenLabelSource, len(ask.Answer.Selected))
	for index, label := range ask.Answer.Selected {
		source := chosenLabelSource{Label: label}
		if ask.BlockArtifactID != nil && ask.BlockID != nil {
			found := false
			for _, option := range options {
				if option.Option.Label == label {
					source.Rendering, found = option.Label, true
					break
				}
			}
			if !found {
				return errorf(apicode.InvalidAnswer, "the document's ask holds no option labelled %q", label)
			}
		} else {
			tree := pmdoc.ReadForDisplay(label, pmdoc.DisplayLatest)
			markdown, math, err := pmdoc.RenderWritingMath(tree)
			if err != nil {
				return err
			}
			source.Rendering = docs.AskTextRendering{Markdown: strings.TrimRight(markdown, "\n"), Read: pmdoc.RenderingRead{Rendered: true, Math: math}}
		}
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

func (r *displayTreeReader) chosenLabels(askID string, answer model.AskAnswer, trees []displaymodel.DisplayTree) {
	if r != nil {
		r.chosen = append(r.chosen, chosenLabelRead{askID: askID, answer: answer, trees: trees})
	}
}

func (r *displayTreeReader) resolveLabelSources() error {
	sources, err := r.readChosenSources()
	if err != nil {
		return err
	}
	for _, read := range r.chosen {
		labels, present := sources[chosenKey(read.askID, read.answer)]
		if present {
			if len(labels) != len(read.answer.Selected) {
				return fmt.Errorf("chosen label sources do not match the answer's selected slots")
			}
			for index, label := range read.answer.Selected {
				source := labels[index]
				if source.Label != label || !source.Rendering.Read.Rendered {
					return fmt.Errorf("chosen label source does not match its answer's selected slot %d", index)
				}
			}
		}
		r.registerChosenSources(read, labels)
	}
	if r.sources == nil {
		for _, read := range r.nativeOptions {
			r.retainedOptionTrees(read.options)
		}
		return nil
	}
	for _, read := range r.nativeOptions {
		var options []docs.AskOptionRendering
		var err error
		if _, atCut := asof.CutFrom(r.ctx); atCut {
			var markdown string
			var stamp *int
			markdown, _, stamp, _, err = r.sources.versionAtTheCut(r.ctx, read.artifactID, false)
			if err == nil {
				options, err = docs.AskBlockOptionRenderings(markdown, read.blockID, stamp)
			}
		} else {
			options, err = r.sources.deps.Docs.AskOptionRenderings(r.ctx, read.artifactID, read.blockID)
		}
		if errors.Is(err, pmdoc.ErrTargetNotFound) {
			// A retracted ask keeps its block pointer after its block leaves the document.
			r.retainedOptionTrees(read.options)
			continue
		}
		if err != nil {
			return fmt.Errorf("read native option labels: %w", err)
		}
		matching := len(options) == len(read.options)
		if matching {
			for index, native := range options {
				option := read.options[index]
				if native.Option.Label != option.Label || native.Option.Description != option.Description {
					matching = false
					break
				}
			}
		}
		if !matching {
			// The row follows the document only when settlement writes it.
			r.retainedOptionTrees(read.options)
			continue
		}
		for index := range read.options {
			option := &read.options[index]
			native := options[index]
			r.rendering(&option.LabelTree, native.Label.Markdown, native.Label.Read.ReadsMath())
			r.rendering(&option.DescriptionTree, native.Description.Markdown, native.Description.Read.ReadsMath())
		}
	}
	return nil
}

func (r *displayTreeReader) retainedOptionTrees(options []askOptionRead) {
	for index := range options {
		option := &options[index]
		r.text(&option.LabelTree, option.Label)
		r.text(&option.DescriptionTree, option.Description)
	}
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

func (r *displayTreeReader) registerChosenSources(read chosenLabelRead, sources []chosenLabelSource) {
	for index, label := range read.answer.Selected {
		var source *chosenLabelSource
		if index < len(sources) && sources[index].Label == label {
			source = &sources[index]
		}
		markdown, grammar := label, pmdoc.DisplayGrammarNow()
		if source != nil {
			markdown, grammar = source.Rendering.Markdown, pmdoc.DisplayRenderingGrammar(source.Rendering.Read.ReadsMath())
		}
		if read.into != nil {
			r.intoGrammar(pmdoc.DisplayLatest, func(tree json.RawMessage) { read.into(index, tree) }, markdown, grammar)
		} else {
			r.textInGrammar(r.mode, &read.trees[index], markdown, grammar)
		}
	}
}
