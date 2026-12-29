package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

const ciHistoryMaxBytes = 128 << 20

const ciHistorySQL = `
SELECT * FROM (
    SELECT run_id, run_attempt, toUInt64(0) AS job_id, name, status, conclusion,
           created_at, run_started_at AS started_at, updated_at, NULL AS completed_at,
           head_sha, path, event, received_at, CAST(NULL, 'Nullable(UInt8)') AS steps_read, [] AS steps
    FROM events.ci_runs_public
    WHERE repository = {repo:String} AND %[1]s
    ORDER BY action_rank DESC, received_at DESC
    LIMIT 1 BY run_id, run_attempt
)
UNION ALL
SELECT * FROM (
    SELECT run_id, run_attempt, job_id, name, status, conclusion,
           created_at, started_at, NULL AS updated_at, completed_at,
           head_sha, '' AS path, '' AS event, received_at, steps_read, steps
    FROM events.ci_jobs_public
    WHERE repository = {repo:String} AND %[1]s
    ORDER BY action_rank DESC, received_at DESC
    LIMIT 1 BY run_id, run_attempt, job_id
)`

const ciHistoryRunSelection = `((run_id, run_attempt) IN {runs:Array(Tuple(UInt64,UInt32))}
          OR (run_id, toUInt32(0)) IN {runs:Array(Tuple(UInt64,UInt32))})`

const ciHistoryWindowSelection = `run_id IN (
        SELECT DISTINCT run_id FROM events.ci_runs_public
        WHERE repository = {repo:String} AND path = {workflow:String}
          AND created_at >= parseDateTime64BestEffort({since:String}, 9, 'UTC')
          AND created_at < parseDateTime64BestEffort({until:String}, 9, 'UTC')
    )`

type ciHistoryAttempt struct {
	RunID   uint64 `json:"run_id,omitempty"`
	Attempt uint32 `json:"run_attempt,omitempty"`
}

type ciHistoryRow struct {
	ciHistoryAttempt
	AttemptEnd  uint32          `json:"run_attempt_end,omitempty"`
	Repository  string          `json:"repository"`
	JobID       uint64          `json:"job_id,omitempty"`
	Coverage    string          `json:"coverage"`
	Reason      string          `json:"reason,omitempty"`
	Name        string          `json:"name,omitempty"`
	Status      string          `json:"status,omitempty"`
	Conclusion  string          `json:"conclusion,omitempty"`
	CreatedAt   string          `json:"created_at,omitempty"`
	StartedAt   string          `json:"started_at,omitempty"`
	UpdatedAt   string          `json:"updated_at,omitempty"`
	CompletedAt string          `json:"completed_at,omitempty"`
	HeadSHA     string          `json:"head_sha,omitempty"`
	Path        string          `json:"path,omitempty"`
	Event       string          `json:"event,omitempty"`
	ReceivedAt  string          `json:"received_at,omitempty"`
	StepsRead   *uint8          `json:"steps_read,omitempty"`
	Steps       json.RawMessage `json:"steps,omitempty"`
}

type ciHistorySelection struct {
	repository string
	requested  map[ciHistoryAttempt]struct{}
	workflow   string
	since      string
	until      string
}

func newCIHistoryCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ci-history OWNER/REPO [RUN_ID[/ATTEMPT]...]",
		Short: "read stored public Actions runs, jobs and steps in bulk",
		Long: "Read public Actions events through tq with the caller's store access. Pass run IDs (with optional attempts) or select a workflow and creation-time window.\n" +
			"The command prints one JSON object per line. STORED rows are observed facts. The store cannot establish the total number of jobs or the completeness of a window. " +
			"Missing observations and failed reads produce UNKNOWN rows and exit 1. An attempt gap can have an inclusive run_attempt_end. " +
			"No read reaches GitHub. Timestamps in the rows are UTC.",
		Example: "  legion ci-history example/project 123456 123457/2\n" +
			"  legion ci-history example/project --workflow .github/workflows/ci.yaml --since 2026-01-01T00:00:00Z --until 2026-01-02T00:00:00Z",
	}
	var selection ciHistorySelection
	flags := cmd.Flags()
	flags.StringVar(&selection.workflow, "workflow", "", "workflow path within the repository")
	flags.StringVar(&selection.since, "since", "", "include runs created on or after this RFC 3339 time")
	flags.StringVar(&selection.until, "until", "", "exclude runs created on or after this RFC 3339 time")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		tqArgs, err := selection.prepare(args)
		if err != nil {
			return clicmd.UsageError{Err: err}
		}
		return runCIHistory(cmd.Context(), selection, tqArgs, stdout, stderr)
	}
	return cmd
}

func (s *ciHistorySelection) prepare(args []string) ([]string, error) {
	if len(args) == 0 {
		return nil, errors.New("name the repository as OWNER/REPO")
	}
	repository, err := ghrepo.Parse("repository", args[0])
	if err != nil {
		return nil, err
	}
	s.repository = strings.ToLower(repository.String())
	tqArgs := []string{"sql", "--format", "JSONEachRow", "--param", "repo=" + s.repository}
	if len(args) == 1 {
		since, sinceErr := time.Parse(time.RFC3339, s.since)
		until, untilErr := time.Parse(time.RFC3339, s.until)
		if s.workflow == "" || sinceErr != nil || untilErr != nil || !since.Before(until) {
			return nil, errors.New("give run IDs or give --workflow, --since and --until with increasing RFC 3339 times")
		}
		return append(tqArgs, "--param", "workflow="+s.workflow,
			"--param", "since="+since.UTC().Format(time.RFC3339Nano),
			"--param", "until="+until.UTC().Format(time.RFC3339Nano), "-"), nil
	}
	if s.workflow != "" || s.since != "" || s.until != "" {
		return nil, errors.New("choose either run IDs or a workflow window")
	}
	s.requested = make(map[ciHistoryAttempt]struct{}, len(args)-1)
	var pairs []string
	for _, word := range args[1:] {
		run, attempt, exact := strings.Cut(word, "/")
		id, err := strconv.ParseUint(run, 10, 64)
		if !exact {
			attempt = "0"
		}
		number, attemptErr := strconv.ParseUint(attempt, 10, 32)
		if err != nil || attemptErr != nil || id == 0 || (exact && number == 0) {
			return nil, fmt.Errorf("invalid run or attempt %q, use RUN_ID or RUN_ID/ATTEMPT with positive integers", word)
		}
		key := ciHistoryAttempt{RunID: id, Attempt: uint32(number)}
		if _, duplicate := s.requested[key]; !duplicate {
			s.requested[key] = struct{}{}
			pairs = append(pairs, fmt.Sprintf("(%d,%d)", id, number))
		}
	}
	return append(tqArgs, "--param", "runs=["+strings.Join(pairs, ",")+"]", "-"), nil
}

func runCIHistory(ctx context.Context, selection ciHistorySelection, tqArgs []string, stdout, stderr io.Writer) error {
	filter := ciHistoryWindowSelection
	if len(selection.requested) != 0 {
		filter = ciHistoryRunSelection
	}
	data, err := ciHistoryQuery(ctx, fmt.Sprintf(ciHistorySQL, filter), tqArgs)
	var rows []ciHistoryRow
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "legion ci-history: %v\n", err)
		rows = []ciHistoryRow{unknownCIHistory(ciHistoryAttempt{}, "store query failed")}
	default:
		rows, err = selection.rows(data)
		if err != nil {
			fmt.Fprintf(stderr, "legion ci-history: %v\n", err)
			rows = []ciHistoryRow{unknownCIHistory(ciHistoryAttempt{}, "invalid store response")}
		}
	}
	out := json.NewEncoder(stdout)
	var status clicmd.ExitCode
	for _, row := range rows {
		row.Repository = selection.repository
		if err := out.Encode(row); err != nil {
			return fmt.Errorf("write stored history: %w", err)
		}
		if row.Coverage == clicmd.UnknownCount {
			status = 1
		}
	}
	if status != 0 {
		return status
	}
	return nil
}

func ciHistoryQuery(ctx context.Context, query string, args []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tq", args...)
	cmd.Stdin = strings.NewReader(query)
	cmd.WaitDelay = 10 * time.Second
	var out ciHistoryBuffer
	cmd.Stdout = &out
	err := cmd.Run()
	switch {
	case out.tooLarge:
		return nil, fmt.Errorf("tq returned more than %d MiB, use a smaller selection", ciHistoryMaxBytes>>20)
	case ctx.Err() != nil:
		return nil, fmt.Errorf("read tq: %w", ctx.Err())
	case err != nil:
		return nil, fmt.Errorf("tq failed: %w", err)
	}
	return out.data.Bytes(), nil
}

type ciHistoryBuffer struct {
	data     bytes.Buffer
	tooLarge bool
}

func (b *ciHistoryBuffer) Write(p []byte) (int, error) {
	if len(p) > ciHistoryMaxBytes-b.data.Len() {
		b.tooLarge = true
		return 0, errors.New("stored history exceeds the output limit")
	}
	return b.data.Write(p)
}

func unknownCIHistory(attempt ciHistoryAttempt, reason string) ciHistoryRow {
	return ciHistoryRow{ciHistoryAttempt: attempt, Coverage: clicmd.UnknownCount, Reason: reason}
}

func (s ciHistorySelection) rows(data []byte) ([]ciHistoryRow, error) {
	type presence struct{ run, job bool }
	var rows []ciHistoryRow
	found := make(map[ciHistoryAttempt]presence)
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var row ciHistoryRow
		if err := json.Unmarshal(line, &row); err != nil {
			return nil, errors.New("tq returned an invalid JSON row")
		}
		if row.RunID == 0 || row.Attempt == 0 || row.Status == "" {
			return nil, errors.New("tq returned a row without a run, attempt or status")
		}
		key := row.ciHistoryAttempt
		_, exact := s.requested[key]
		_, allAttempts := s.requested[ciHistoryAttempt{RunID: row.RunID}]
		if len(s.requested) != 0 && !exact && !allAttempts {
			return nil, errors.New("tq returned a run or attempt outside the selection")
		}
		seen := found[key]
		found[key] = presence{run: seen.run || row.JobID == 0, job: seen.job || row.JobID != 0}
		row.Coverage = "STORED"
		rows = append(rows, row)
	}
	if len(found) == 0 && len(s.requested) == 0 {
		return []ciHistoryRow{unknownCIHistory(ciHistoryAttempt{}, "no stored runs in the window")}, nil
	}
	foundRuns := make(map[uint64][]uint32)
	for attempt, seen := range found {
		foundRuns[attempt.RunID] = append(foundRuns[attempt.RunID], attempt.Attempt)
		switch {
		case !seen.run:
			rows = append(rows, unknownCIHistory(attempt, "no stored run"))
		case !seen.job:
			rows = append(rows, unknownCIHistory(attempt, "no stored jobs"))
		}
	}
	for runID, attempts := range foundRuns {
		_, allAttempts := s.requested[ciHistoryAttempt{RunID: runID}]
		if len(s.requested) == 0 || allAttempts {
			slices.Sort(attempts)
			rows = appendCIHistoryGaps(rows, runID, attempts)
		}
	}
	for attempt := range s.requested {
		if _, knownAttempt := found[attempt]; knownAttempt {
			continue
		}
		observed := foundRuns[attempt.RunID]
		_, allAttempts := s.requested[ciHistoryAttempt{RunID: attempt.RunID}]
		if allAttempts && len(observed) != 0 && attempt.Attempt <= observed[len(observed)-1] {
			continue
		}
		rows = append(rows, unknownCIHistory(attempt, "no stored run"))
	}
	slices.SortStableFunc(rows, func(a, b ciHistoryRow) int {
		return cmp.Or(cmp.Compare(a.RunID, b.RunID), cmp.Compare(a.Attempt, b.Attempt), cmp.Compare(a.JobID, b.JobID))
	})
	return rows, nil
}

func appendCIHistoryGaps(rows []ciHistoryRow, runID uint64, orderedAttempts []uint32) []ciHistoryRow {
	var previous uint32
	for _, observed := range orderedAttempts {
		if observed-previous > 1 {
			row := unknownCIHistory(ciHistoryAttempt{RunID: runID, Attempt: previous + 1}, "no stored run")
			if observed-previous > 2 {
				row.AttemptEnd = observed - 1
			}
			rows = append(rows, row)
		}
		previous = observed
	}
	return rows
}
