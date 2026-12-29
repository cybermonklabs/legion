package schemanodes

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type baselineNode struct {
	ID         string          `json:"id"`
	State      string          `json:"state"`
	Attributes json.RawMessage `json:"attributes"`
}

type baselineSnapshot struct {
	Version    int            `json:"version"`
	Supertags  []baselineNode `json:"supertags"`
	Attributes []baselineNode `json:"attributes"`
	Ties       []struct {
		Type      string `json:"type"`
		Attribute string `json:"attribute"`
	} `json:"ties"`
}

func readForInstall(ctx context.Context, db Beginner) (pmdoc.BlockSchema, pmdoc.BlockSchema, error) {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return pmdoc.BlockSchema{}, pmdoc.BlockSchema{}, fmt.Errorf("begin the block schema read: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var version int
	var snapshot []byte
	batch := &pgx.Batch{}
	queueSchemaVersion(batch, &version)
	batch.Queue(`select snapshot from public.block_schema_baseline where singleton`).QueryRow(func(row pgx.Row) error {
		return row.Scan(&snapshot)
	})
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return pmdoc.BlockSchema{}, pmdoc.BlockSchema{}, fmt.Errorf("read the deployment block schema: %w", err)
	}
	current, err := read(ctx, tx, version, schemaReadOptions(version))
	if err != nil {
		return pmdoc.BlockSchema{}, pmdoc.BlockSchema{}, err
	}
	baseline, err := schemaFromBaseline(snapshot)
	return current, baseline, err
}

func schemaFromBaseline(raw []byte) (pmdoc.BlockSchema, error) {
	var snapshot baselineSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return pmdoc.BlockSchema{}, fmt.Errorf("decode the deployment block schema: %w", err)
	}
	attributes := make(map[string]AttributeAttributes, len(snapshot.Attributes))
	for _, node := range snapshot.Attributes {
		if node.State == graphstore.StateGone {
			continue
		}
		var value AttributeAttributes
		if err := graphstore.DecodeAttributes(node.Attributes, &value, schemaReadOptions(snapshot.Version)...); err != nil {
			return pmdoc.BlockSchema{}, fmt.Errorf("decode deployment attribute %s: %w", node.ID, err)
		}
		attributes[node.ID] = value
	}
	supertags := make([]graphstore.Node, 0, len(snapshot.Supertags))
	for _, node := range snapshot.Supertags {
		if node.State == graphstore.StateGone {
			continue
		}
		var value SupertagAttributes
		if err := graphstore.DecodeAttributes(node.Attributes, &value, schemaReadOptions(snapshot.Version)...); err != nil {
			return pmdoc.BlockSchema{}, fmt.Errorf("decode deployment supertag %s: %w", node.ID, err)
		}
		supertags = append(supertags, graphstore.Node{ID: node.ID, State: node.State, Attributes: value})
	}
	ties := make(map[string][]string)
	for _, tie := range snapshot.Ties {
		ties[tie.Type] = append(ties[tie.Type], tie.Attribute)
	}
	return buildSchema(snapshot.Version, supertags, func(name string) (pmdoc.BlockAttributes, error) {
		ordered := orderedAttributes(ties[name], attributes)
		declared := make(pmdoc.BlockAttributes, len(ordered))
		for index, attribute := range ordered {
			declared[index] = pmdoc.BlockAttribute{Name: attribute.Name, BlockAttributeSchema: attribute.BlockAttributeSchema}
		}
		return declared, nil
	})
}
