package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
)

const mergeProofBatchLimit = 200

const mergeProofFilesType = "Array(Tuple(old_path String, new_path String, status LowCardinality(String), before_count Nullable(UInt32), after_count Nullable(UInt32), complete UInt8, declarations Array(Tuple(side LowCardinality(String), kind LowCardinality(String), name Nullable(String), count UInt32)), reason LowCardinality(String)))"

var mergeProofColumnTypes = map[string]string{
	"repo": "String", "sha": "String", "first_parent": "String", "repository_id": "Nullable(UInt64)",
	"pr_state": "LowCardinality(String)", "pr": "Nullable(UInt64)", "merged_at": "Nullable(DateTime64(3, 'UTC'))",
	"evidence": "LowCardinality(String)", "files": mergeProofFilesType, "run_at": "DateTime64(3, 'UTC')",
}

type mergeProofStoreRow struct {
	mergeProofRow
	Repo         string  `json:"repo"`
	RepositoryID *uint64 `json:"repository_id"`
	PRState      string  `json:"pr_state"`
	PR           *uint64 `json:"pr"`
	MergedAt     *string `json:"merged_at"`
	RunAt        string  `json:"run_at"`
}

func (row mergeProofStoreRow) version() (int64, error) {
	at, err := time.Parse(millisLayout, row.RunAt)
	if err != nil {
		return 0, fmt.Errorf("proof row %s has invalid run_at: %w", row.SHA, err)
	}
	if at.Format(millisLayout) != row.RunAt {
		return 0, fmt.Errorf("proof row %s has a noncanonical run_at", row.SHA)
	}
	return at.UnixMilli(), nil
}

func (row mergeProofStoreRow) validate(source mergeProofSource) error {
	if row.Repo != source.Repository || row.RepositoryID == nil || *row.RepositoryID != source.RepositoryID {
		return fmt.Errorf("proof row %s does not belong to the verified repository", row.SHA)
	}
	if !commitid.Valid(row.SHA) || !commitid.Valid(row.FirstParent) || row.Files == nil {
		return fmt.Errorf("proof row %s lacks its exact Git comparison or files array", row.SHA)
	}
	switch row.Evidence {
	case declarationsComplete, declarationsIncomplete, noProofSources:
	default:
		return fmt.Errorf("proof row %s has unsupported evidence %q", row.SHA, row.Evidence)
	}
	switch row.PRState {
	case matchedPull:
		if row.PR == nil || *row.PR == 0 {
			return fmt.Errorf("matched proof row %s has no pull request number", row.SHA)
		}
	case noPull, conflictingPull:
		if row.PR != nil || row.MergedAt != nil {
			return fmt.Errorf("unmatched proof row %s holds a pull request or merge time", row.SHA)
		}
	default:
		return fmt.Errorf("proof row %s has unsupported attribution %q", row.SHA, row.PRState)
	}
	if row.MergedAt != nil {
		if _, err := time.Parse(millisLayout, *row.MergedAt); err != nil {
			return fmt.Errorf("proof row %s has invalid merged_at: %w", row.SHA, err)
		}
	}
	_, err := row.version()
	return err
}

func sameMergeProofContent(a, b mergeProofStoreRow) bool {
	a.RunAt, b.RunAt = "", ""
	return bytes.Equal(rowsBody([]mergeProofStoreRow{a}), rowsBody([]mergeProofStoreRow{b}))
}

type clickhouseMergeProofStore struct {
	*clickhouseGitStore
	quorum int
}

func (s *clickhouseMergeProofStore) checkProofTable(ctx context.Context) error {
	columns, err := rowsOf[struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}](ctx, s.client, `SELECT name, type FROM system.columns
WHERE database = 'events' AND table = 'git_merge_proofs'`+jsonRows)
	if err != nil {
		return fmt.Errorf("read the v5 proof table schema: %w", err)
	}
	if len(columns) != len(mergeProofColumnTypes) {
		return fmt.Errorf("events.git_merge_proofs has %d columns, expected %d for v5", len(columns), len(mergeProofColumnTypes))
	}
	seen := make(map[string]bool, len(columns))
	for _, column := range columns {
		want, known := mergeProofColumnTypes[column.Name]
		if seen[column.Name] || !known || want != column.Type {
			return fmt.Errorf("events.git_merge_proofs column %q has type %q, expected v5 type %q", column.Name, column.Type, want)
		}
		seen[column.Name] = true
	}
	return nil
}

func (s *clickhouseMergeProofStore) proofRows(ctx context.Context, source mergeProofSource) (map[string]mergeProofStoreRow, error) {
	filter := fmt.Sprintf("repo = %s OR repository_id = %d", quote(source.Repository), source.RepositoryID)
	rows, err := rowsOf[mergeProofStoreRow](ctx, s.client, `SELECT repo, sha, first_parent, repository_id, pr_state, pr, merged_at, evidence, files, run_at
FROM events.git_merge_proofs FINAL WHERE `+filter+committedRows)
	if err != nil {
		return nil, fmt.Errorf("read proofs through sequential FINAL: %w", err)
	}
	proofs := make(map[string]mergeProofStoreRow, len(rows))
	for _, row := range rows {
		if row.Repo != source.Repository {
			return nil, fmt.Errorf("proof rows for repository ID %d still use %q; reconcile them before writing under %q",
				source.RepositoryID, row.Repo, source.Repository)
		}
		if err := row.validate(source); err != nil {
			return nil, err
		}
		if _, exists := proofs[row.SHA]; exists {
			return nil, fmt.Errorf("sequential FINAL returned two proof rows for %s", row.SHA)
		}
		proofs[row.SHA] = row
	}
	return proofs, nil
}

func (s *clickhouseMergeProofStore) insertProofs(ctx context.Context, payload []byte) error {
	token := sha256.Sum256(payload)
	statement := fmt.Sprintf("INSERT INTO events.git_merge_proofs SETTINGS deduplicate_insert = 'enable', "+
		"insert_deduplication_token = '%x', insert_quorum = %d, insert_quorum_parallel = 0 FORMAT JSONEachRow\n", token, s.quorum)
	if err := s.client.Exec(ctx, statement+string(payload)); err != nil {
		return fmt.Errorf("insert proofs at quorum %d: %w", s.quorum, err)
	}
	return nil
}

func decodeMergeProofBatch(payload []byte) ([]mergeProofStoreRow, error) {
	var rows []mergeProofStoreRow
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	for {
		var row mergeProofStoreRow
		err := decoder.Decode(&row)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 || len(rows) > mergeProofBatchLimit {
		return nil, fmt.Errorf("proof journal has %d pending rows, expected 1–%d", len(rows), mergeProofBatchLimit)
	}
	return rows, nil
}
