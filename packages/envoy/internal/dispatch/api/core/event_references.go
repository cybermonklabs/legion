package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var referencesChangedPrefix = []byte(`"` + model.ReferencesChangedKey)

type referencedItem struct{ Kind, ID string }

const (
	referencedAsk         = "ask"
	referencedArtifact    = "artifact"
	referencedArtifactRef = "artifact_ref"
)

func referencedItemOf(reference contracts.DispatchReference) referencedItem {
	if reference.Kind != "block" {
		return referencedItem{reference.Kind, reference.ID}
	}
	if reference.ArtifactID != nil {
		return referencedItem{referencedArtifact, *reference.ArtifactID}
	}
	document, _, _ := strings.Cut(reference.ID, "#")
	return referencedItem{referencedArtifactRef, document}
}

func needsItemRead(reference contracts.DispatchReference) bool {
	return slices.Contains(reference.NamedProjects(), "")
}

func unplacedItems(payload json.RawMessage) ([]referencedItem, error) {
	if !bytes.Contains(payload, referencesChangedPrefix) || !isJSONObject(payload) {
		return nil, nil
	}
	var changed struct {
		References []contracts.DispatchReference `json:"references_changed"`
	}
	if err := json.Unmarshal(payload, &changed); err != nil {
		return nil, err
	}
	var items []referencedItem
	for _, reference := range changed.References {
		if needsItemRead(reference) {
			items = append(items, referencedItemOf(reference))
		}
	}
	return items, nil
}

const readableItemsStatement = `
	select '` + referencedAsk + `', id::text from asks where id = any($1::uuid[])
	union all
	select '` + referencedArtifact + `', id::text from artifacts where id = any($2::uuid[])
	union all
	select '` + referencedArtifactRef + `', ref_key from artifacts where ref_key = any($3::text[])`

func readableItems(ctx context.Context, q store.Queryer, viewer model.Viewer, items []referencedItem) (map[referencedItem]bool, error) {
	named := map[string][]string{}
	for _, item := range items {
		if item.Kind != referencedArtifactRef && !isCanonicalUUID(item.ID) || slices.Contains(named[item.Kind], item.ID) {
			continue
		}
		named[item.Kind] = append(named[item.Kind], item.ID)
	}
	asks, artifacts, refs := named[referencedAsk], named[referencedArtifact], named[referencedArtifactRef]
	if len(asks)+len(artifacts)+len(refs) == 0 {
		return nil, nil
	}
	rows, err := q.Query(store.WithViewer(asof.WithoutCut(ctx), storeViewerOf(viewer)), readableItemsStatement, asks, artifacts, refs)
	if err != nil {
		return nil, fmt.Errorf("read the items that events name: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[referencedItem])
	if err != nil {
		return nil, fmt.Errorf("read the items that events name: %w", err)
	}
	readable := make(map[referencedItem]bool, len(found))
	for _, item := range found {
		readable[item] = true
	}
	return readable, nil
}

func keepReadableReferences(fields map[string]json.RawMessage, readable map[referencedItem]bool) (bool, error) {
	raw := fields[model.ReferencesChangedKey]
	if len(raw) == 0 {
		return false, nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return false, err
	}
	kept := make([]json.RawMessage, 0, len(entries))
	for _, entry := range entries {
		var reference contracts.DispatchReference
		if err := json.Unmarshal(entry, &reference); err != nil {
			return false, err
		}
		if !needsItemRead(reference) || readable[referencedItemOf(reference)] {
			kept = append(kept, entry)
		}
	}
	switch len(kept) {
	case len(entries):
		return false, nil
	case 0:
		delete(fields, model.ReferencesChangedKey)
		return true, nil
	}
	var err error
	fields[model.ReferencesChangedKey], err = json.Marshal(kept)
	return err == nil, err
}

func isJSONObject(encoded []byte) bool {
	return bytes.HasPrefix(bytes.TrimSpace(encoded), []byte("{"))
}

func isCanonicalUUID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}
