package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) eventReferenceReader(ctx context.Context, viewer model.Viewer, count int, eventAt func(int) model.Event) (func(string, string) bool, error) {
	if access.SeesEveryRow(viewer) {
		return func(string, string) bool { return true }, nil
	}
	asks, artifacts, refKeys := []uuid.UUID{}, []uuid.UUID{}, []string{}
	seen := map[[2]string]struct{}{}
	for index := range count {
		event := eventAt(index)
		raw, ok := event.Payload.(json.RawMessage)
		if !ok {
			return nil, fmt.Errorf("event %d has no JSON payload to project", event.ID)
		}
		if !bytes.Contains(raw, referencesChangedPrefix) || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, err
		}
		if len(fields["references_changed"]) == 0 {
			continue
		}
		var references []contracts.DispatchReference
		if err := json.Unmarshal(fields["references_changed"], &references); err != nil {
			return nil, err
		}
		for _, reference := range references {
			if reference.NamedProject() != "" {
				continue
			}
			kind, id := reference.Item()
			key := [2]string{kind, id}
			if _, duplicate := seen[key]; duplicate {
				continue
			}
			seen[key] = struct{}{}
			if kind == "artifact_ref" {
				refKeys = append(refKeys, id)
				continue
			}
			parsed, err := uuid.Parse(id)
			if err != nil {
				continue
			}
			switch kind {
			case "ask":
				asks = append(asks, parsed)
			case "artifact":
				artifacts = append(artifacts, parsed)
			}
		}
	}
	readable := map[[2]string]bool{}
	reads := func(kind, id string) bool { return readable[[2]string{kind, id}] }
	if len(asks)+len(artifacts)+len(refKeys) == 0 {
		return reads, nil
	}
	ctx = store.WithViewer(asof.WithoutCut(ctx), store.Viewer{
		Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
	})
	rows, err := s.deps.Store.Pool.Query(ctx, eventReferenceReadStatement, asks, artifacts, refKeys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, id string
		if err := rows.Scan(&kind, &id); err != nil {
			return nil, err
		}
		readable[[2]string{kind, id}] = true
	}
	return reads, rows.Err()
}

const eventReferenceReadStatement = `
	select 'ask'::text, id::text from asks where id = any($1::uuid[])
	union all
	select 'artifact', id::text from artifacts where id = any($2::uuid[])
	union all
	select 'artifact_ref', ref_key from artifacts where ref_key = any($3::text[])
`
