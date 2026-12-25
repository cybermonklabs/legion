package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

type statementRunner interface {
	Query(ctx context.Context, statement string) (string, error)
}

func quoteLiteral(value string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value) + "'"
}

func timeLiteral(at time.Time) string {
	return fmt.Sprintf("fromUnixTimestamp64Milli(%d, 'UTC')", at.UnixMilli())
}

func workflowPaths(setting string) []string {
	if strings.Contains(setting, "/") {
		return []string{setting}
	}
	return []string{setting, ".github/workflows/" + setting}
}

func literalList(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = quoteLiteral(value)
	}
	return strings.Join(quoted, ", ")
}

func eachRow(answer string, row func(line []byte) error) error {
	scanner := bufio.NewScanner(strings.NewReader(answer))
	scanner.Buffer(make([]byte, 0, 64<<10), maxLogLine)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		if err := row(line); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func storedRunsStatement(repo, workflowPath string, from, to time.Time) string {
	return `SELECT repository, run_id, run_attempt, delivery_id,
    toUnixTimestamp64Milli(assumeNotNull(updated_at)) AS updated_ms, toUnixTimestamp64Milli(received_at) AS received_ms
FROM events.ci_runs FINAL
WHERE repository = ` + quoteLiteral(strings.ToLower(repo)) + `
    AND path IN (` + literalList(workflowPaths(workflowPath)) + `)
    AND action = 'completed'
    AND updated_at >= ` + timeLiteral(from) + ` AND updated_at < ` + timeLiteral(to) + `
ORDER BY run_id, run_attempt
FORMAT JSONEachRow`
}

func readStoredRuns(ctx context.Context, store statementRunner, repo, workflowPath string, from, to time.Time) ([]storedRun, time.Time, time.Time, error) {
	answer, err := store.Query(ctx, storedRunsStatement(repo, workflowPath, from, to))
	if err != nil {
		return nil, time.Time{}, time.Time{}, fmt.Errorf("read events.ci_runs: %w", err)
	}
	var runs []storedRun
	var earliest, latest time.Time
	err = eachRow(answer, func(line []byte) error {
		var row struct {
			Repository string `json:"repository"`
			RunID      int64  `json:"run_id"`
			RunAttempt int64  `json:"run_attempt"`
			DeliveryID string `json:"delivery_id"`
			UpdatedMS  int64  `json:"updated_ms"`
			ReceivedMS int64  `json:"received_ms"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			return fmt.Errorf("read a row of events.ci_runs: %w", err)
		}
		received := time.UnixMilli(row.ReceivedMS).UTC()
		if earliest.IsZero() || received.Before(earliest) {
			earliest = received
		}
		if received.After(latest) {
			latest = received
		}
		runs = append(runs, storedRun{key: keyOf(row.Repository, row.RunID, row.RunAttempt), deliveryID: row.DeliveryID, updatedAt: time.UnixMilli(row.UpdatedMS).UTC()})
		return nil
	})
	return runs, earliest, latest, err
}

func copiesStatement(repository githubRepository, deliveries []string, from, to time.Time) string {
	owner, name, _ := strings.Cut(repository.FullName, "/")
	subject := contracts.GithubCISubject(owner, name, contracts.GithubWorkflowRun)
	return `SELECT JSONExtractString(body, 'source_event_id') AS delivery_id, JSONExtractString(body, 'payload') AS payload
FROM events.bus
WHERE stream = 'ENVOY_CI_EVENTS'
    AND subject IN (` + literalList([]string{subject, strings.ToLower(subject)}) + `)
    AND written_at >= ` + timeLiteral(from) + ` AND written_at < ` + timeLiteral(to) + `
    AND delivery_id IN (` + literalList(deliveries) + `)
FORMAT JSONEachRow`
}

const copiesPage = time.Hour

func readCopies(ctx context.Context, store statementRunner, repository githubRepository, runs []storedRun, from, to time.Time) (map[string][]byte, error) {
	copies := map[string][]byte{}
	deliveries := make([]string, 0, len(runs))
	for _, run := range runs {
		deliveries = append(deliveries, run.deliveryID)
	}
	if len(deliveries) == 0 {
		return copies, nil
	}
	for start := from; start.Before(to); start = start.Add(copiesPage) {
		end := start.Add(copiesPage)
		if to.Before(end) {
			end = to
		}
		answer, err := store.Query(ctx, copiesStatement(repository, deliveries, start, end))
		if err != nil {
			return nil, fmt.Errorf("read the raw copies in events.bus written from %s to %s: %w", stamp(start), stamp(end), err)
		}
		err = eachRow(answer, func(line []byte) error {
			var row struct {
				DeliveryID string `json:"delivery_id"`
				Payload    string `json:"payload"`
			}
			if err := json.Unmarshal(line, &row); err != nil {
				return fmt.Errorf("read a row of events.bus: %w", err)
			}
			if row.Payload != "" {
				copies[row.DeliveryID] = []byte(row.Payload)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return copies, nil
}

func markersStatement(repo string, from, to time.Time) string {
	return `SELECT delivery_id, object_id, action
FROM events.ci_markers FINAL
WHERE repository = ` + quoteLiteral(strings.ToLower(repo)) + `
    AND event = 'workflow_run'
    AND received_at >= ` + timeLiteral(from) + ` AND received_at < ` + timeLiteral(to) + `
FORMAT JSONEachRow`
}

func readMarkers(ctx context.Context, store statementRunner, repo string, from, to time.Time) ([]marker, error) {
	answer, err := store.Query(ctx, markersStatement(repo, from, to))
	if err != nil {
		return nil, fmt.Errorf("read events.ci_markers: %w", err)
	}
	var markers []marker
	err = eachRow(answer, func(line []byte) error {
		var row struct {
			DeliveryID string `json:"delivery_id"`
			ObjectID   int64  `json:"object_id"`
			Action     string `json:"action"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			return fmt.Errorf("read a row of events.ci_markers: %w", err)
		}
		markers = append(markers, marker{deliveryID: row.DeliveryID, runID: row.ObjectID, action: row.Action})
		return nil
	})
	return markers, err
}
