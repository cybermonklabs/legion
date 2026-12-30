package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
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
		if item.Kind != referencedArtifactRef && !apiform.CanonicalUUID(item.ID) || slices.Contains(named[item.Kind], item.ID) {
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

func isJSONObject(encoded []byte) bool {
	return bytes.HasPrefix(bytes.TrimSpace(encoded), []byte("{"))
}
