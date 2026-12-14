package api

import (
	"context"
	"encoding/json"
	"log/slog"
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
	askID    string
	answer   model.AskAnswer
	trees    []displaymodel.DisplayTree
	decision bool
}

type nativeOptionRead struct {
	askID, artifactID, blockID string
	options                    []askOptionRead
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

func (r *displayTreeReader) chosenLabels(askID string, answer model.AskAnswer, trees []displaymodel.DisplayTree, decision bool) {
	if r != nil {
		r.chosen = append(r.chosen, chosenLabelRead{askID: askID, answer: answer, trees: trees, decision: decision})
	}
}

func (r *displayTreeReader) resolveLabelSources() {
	if r.server == nil {
		for _, read := range r.chosen {
			r.registerChosenSources(read, nil)
		}
		return
	}
	sources := r.readChosenSources()
	for _, read := range r.chosen {
		r.registerChosenSources(read, sources[chosenKey(read.askID, read.answer)])
	}
	for _, read := range r.nativeOptions {
		var options []docs.AskOptionRendering
		var err error
		if _, atCut := asof.CutFrom(r.ctx); atCut {
			var markdown string
			var stamp *int
			markdown, _, stamp, _, err = r.server.versionAtTheCut(r.ctx, read.artifactID, false)
			if err == nil {
				options, err = docs.AskBlockOptionRenderings(markdown, read.blockID, stamp)
			}
		} else {
			options, err = r.server.deps.Docs.AskOptionRenderings(r.ctx, read.artifactID, read.blockID)
		}
		if err != nil {
			slog.Warn("dispatch: read native option labels", "ask", read.askID, "err", err)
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
		for index := range read.options {
			option := &read.options[index]
			if !matching {
				r.text(&option.LabelTree, option.Label)
				r.text(&option.DescriptionTree, option.Description)
				continue
			}
			native := options[index]
			r.rendering(&option.LabelTree, native.Label.Markdown, native.Label.Read.ReadsMath())
			r.rendering(&option.DescriptionTree, native.Description.Markdown, native.Description.Read.ReadsMath())
		}
	}
}

func (r *displayTreeReader) readChosenSources() map[chosenAnswerKey][]chosenLabelSource {
	sources := make(map[chosenAnswerKey][]chosenLabelSource, len(r.chosen))
	if len(r.chosen) == 0 {
		return sources
	}
	ids, times := make([]string, len(r.chosen)), make([]time.Time, len(r.chosen))
	users := make([]string, len(r.chosen))
	for index, read := range r.chosen {
		ids[index], times[index] = read.askID, read.answer.At
		users[index] = model.CanonicalLogin(read.answer.User)
	}
	rows, err := r.server.deps.Store.Pool.Query(r.ctx, `
		select s.ask_id::text, s.answered_at, s.answered_by, s.sources
		from ask_chosen_label_sources s
		join unnest($1::uuid[], $2::timestamptz[], $3::text[]) wanted(ask_id, answered_at, answered_by)
		  using (ask_id, answered_at, answered_by)`, ids, times, users)
	if err != nil {
		slog.Warn("dispatch: read chosen label sources", "err", err)
		return sources
	}
	defer rows.Close()
	for rows.Next() {
		var askID, user string
		var at time.Time
		var encoded []byte
		var labels []chosenLabelSource
		if err := rows.Scan(&askID, &at, &user, &encoded); err != nil {
			slog.Warn("dispatch: read chosen label source", "err", err)
			continue
		}
		if err := json.Unmarshal(encoded, &labels); err != nil {
			slog.Warn("dispatch: decode chosen label sources", "ask", askID, "err", err)
			continue
		}
		sources[chosenKey(askID, model.AskAnswer{At: at, User: user})] = labels
	}
	if err := rows.Err(); err != nil {
		slog.Warn("dispatch: read chosen label sources", "err", err)
	}
	return sources
}

func (r *displayTreeReader) registerChosenSources(read chosenLabelRead, sources []chosenLabelSource) {
	for index, label := range read.answer.Selected {
		var source *chosenLabelSource
		if index < len(sources) && sources[index].Label == label {
			source = &sources[index]
		}
		field := &read.trees[index]
		if read.decision && (source == nil && !pmdoc.WritesMath(nil) || source != nil && !source.Rendering.Read.ReadsMath()) {
			*field = literalLabelTree(label)
		} else if source != nil {
			r.rendering(field, source.Rendering.Markdown, source.Rendering.Read.ReadsMath())
		} else {
			r.text(field, label)
		}
	}
}

func literalLabelTree(label string) displaymodel.DisplayTree {
	quoted, _ := json.Marshal(label)
	const before = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":`
	const after = `}]}]}`
	tree := make(displaymodel.DisplayTree, 0, len(before)+len(quoted)+len(after))
	tree = append(tree, before...)
	tree = append(tree, quoted...)
	return append(tree, after...)
}
