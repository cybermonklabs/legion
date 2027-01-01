package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
)

const ciHistoryMaxBytes = 128 << 20
const ciHistoryRunsPerQuery = 128

var errCIHistoryTooLarge = errors.New("stored history exceeds the per-query output limit")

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
           head_sha, '' AS path, '' AS event, received_at, steps_read, %[2]s AS steps
    FROM events.ci_jobs_public
    WHERE repository = {repo:String} AND %[1]s
    ORDER BY action_rank DESC, received_at DESC
    LIMIT 1 BY run_id, run_attempt, job_id
)`

const ciHistoryRunSelection = `((run_id, run_attempt) IN {runs:Array(Tuple(UInt64,UInt32))}
          OR (run_id, toUInt32(0)) IN {runs:Array(Tuple(UInt64,UInt32))})`

const ciHistoryWindowSQL = `SELECT DISTINCT run_id FROM events.ci_runs_public
WHERE repository = {repo:String} AND path = {workflow:String}
  AND created_at >= parseDateTime64BestEffort({since:String}, 9, 'UTC')
  AND created_at < parseDateTime64BestEffort({until:String}, 9, 'UTC')
ORDER BY run_id`

type ciHistoryAttempt struct {
	RunID   uint64 `json:"run_id,omitempty"`
	Attempt uint32 `json:"run_attempt,omitempty"`
}

type ciHistoryRow struct {
	ciHistoryAttempt
	AttemptEnd    uint32          `json:"run_attempt_end,omitempty"`
	Repository    string          `json:"repository"`
	JobID         uint64          `json:"job_id,omitempty"`
	Coverage      string          `json:"coverage"`
	Reason        string          `json:"reason,omitempty"`
	Name          string          `json:"name,omitempty"`
	Status        string          `json:"status,omitempty"`
	Conclusion    string          `json:"conclusion,omitempty"`
	CreatedAt     string          `json:"created_at,omitempty"`
	StartedAt     string          `json:"started_at,omitempty"`
	UpdatedAt     string          `json:"updated_at,omitempty"`
	CompletedAt   string          `json:"completed_at,omitempty"`
	HeadSHA       string          `json:"head_sha,omitempty"`
	Path          string          `json:"path,omitempty"`
	Event         string          `json:"event,omitempty"`
	ReceivedAt    string          `json:"received_at,omitempty"`
	StepsRead     *uint8          `json:"steps_read,omitempty"`
	StepsCoverage string          `json:"steps_coverage,omitempty"`
	Steps         json.RawMessage `json:"steps,omitempty"`
}

type ciHistorySelection struct {
	repository   string
	requested    map[ciHistoryAttempt]struct{}
	workflow     string
	since        string
	until        string
	includeSteps bool
	maxBytes     int
}

func newCIHistoryCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ci-history OWNER/REPO [RUN_ID[/ATTEMPT]...]",
		Short: "read stored public Actions runs, jobs and steps in bulk",
		Long: "Read public Actions events through tq with the caller's store access. Pass run IDs (with optional attempts) or select a workflow and creation-time window.\n" +
			"The command prints one JSON object per line. STORED rows are observed facts. The store cannot establish the total number of jobs or the completeness of a window. " +
			"Missing observations and failed reads produce UNKNOWN rows and exit 1. A failed batch can follow earlier stored rows. An attempt gap can have an inclusive run_attempt_end. " +
			"Job rows report steps_coverage separately from job coverage. Use --steps to include the step records. If requested steps are unknown, the command exits 1. " +
			"No read reaches GitHub. Timestamps in the rows are UTC.",
		Example: "  legion ci-history example/project 123456 123457/2\n" +
			"  legion ci-history example/project --workflow .github/workflows/ci.yaml --since 2026-01-01T00:00:00Z --until 2026-01-02T00:00:00Z",
	}
	selection := ciHistorySelection{maxBytes: ciHistoryMaxBytes}
	flags := cmd.Flags()
	flags.StringVar(&selection.workflow, "workflow", "", "workflow path within the repository")
	flags.StringVar(&selection.since, "since", "", "include runs created on or after this RFC 3339 time")
	flags.StringVar(&selection.until, "until", "", "exclude runs created on or after this RFC 3339 time")
	flags.BoolVar(&selection.includeSteps, "steps", false, "include stored step records and exit 1 if any job's steps are unknown")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if err := selection.prepare(args); err != nil {
			return clicmd.UsageError{Err: err}
		}
		return runCIHistory(cmd.Context(), selection, stdout, stderr)
	}
	return cmd
}

func (s *ciHistorySelection) prepare(args []string) error {
	if len(args) == 0 {
		return errors.New("name the repository as OWNER/REPO")
	}
	repository, err := ghrepo.Parse("repository", args[0])
	if err != nil {
		return err
	}
	s.repository = strings.ToLower(repository.String())
	if len(args) == 1 {
		since, sinceErr := time.Parse(time.RFC3339, s.since)
		until, untilErr := time.Parse(time.RFC3339, s.until)
		if s.workflow == "" || sinceErr != nil || untilErr != nil || !since.Before(until) {
			return errors.New("give run IDs or give --workflow, --since and --until with increasing RFC 3339 times")
		}
		s.since = since.UTC().Format(time.RFC3339Nano)
		s.until = until.UTC().Format(time.RFC3339Nano)
		return nil
	}
	if s.workflow != "" || s.since != "" || s.until != "" {
		return errors.New("choose either run IDs or a workflow window")
	}
	s.requested = make(map[ciHistoryAttempt]struct{}, len(args)-1)
	for _, word := range args[1:] {
		run, attempt, exact := strings.Cut(word, "/")
		id, err := strconv.ParseUint(run, 10, 64)
		if !exact {
			attempt = "0"
		}
		number, attemptErr := strconv.ParseUint(attempt, 10, 32)
		if err != nil || attemptErr != nil || id == 0 || (exact && number == 0) {
			return fmt.Errorf("invalid run or attempt %q, use RUN_ID or RUN_ID/ATTEMPT with positive integers", word)
		}
		s.requested[ciHistoryAttempt{RunID: id, Attempt: uint32(number)}] = struct{}{}
	}
	return nil
}

func runCIHistory(ctx context.Context, selection ciHistorySelection, stdout, stderr io.Writer) error {
	out := json.NewEncoder(stdout)
	var status clicmd.ExitCode
	emit := func(rows ...ciHistoryRow) error {
		for _, row := range rows {
			row.Repository = selection.repository
			if err := out.Encode(row); err != nil {
				return fmt.Errorf("write stored history: %w", err)
			}
			if row.Coverage == clicmd.UnknownCount || selection.includeSteps && row.StepsCoverage == clicmd.UnknownCount {
				status = 1
			}
		}
		return nil
	}
	if len(selection.requested) == 0 {
		requested, err := selection.windowRuns(ctx)
		if err != nil {
			return reportCIHistoryError(stderr, emit, "read workflow run IDs", err)
		}
		if len(requested) == 0 {
			if err := emit(unknownCIHistory(ciHistoryAttempt{}, "no stored runs in the window")); err != nil {
				return err
			}
			return status
		}
		selection.requested = requested
	}
	attemptsByRun := make(map[uint64][]uint32)
	for request := range selection.requested {
		attemptsByRun[request.RunID] = append(attemptsByRun[request.RunID], request.Attempt)
	}
	runIDs := slices.Sorted(maps.Keys(attemptsByRun))
	for _, id := range runIDs {
		slices.Sort(attemptsByRun[id])
	}
	for batch := range slices.Chunk(runIDs, ciHistoryRunsPerQuery) {
		if err := selection.readBatch(ctx, batch, attemptsByRun, emit, stderr); err != nil {
			return err
		}
	}
	if status != 0 {
		return status
	}
	return nil
}

func (s ciHistorySelection) windowRuns(ctx context.Context) (map[ciHistoryAttempt]struct{}, error) {
	data, err := s.query(ctx, ciHistoryWindowSQL, "workflow="+s.workflow, "since="+s.since, "until="+s.until)
	if err != nil {
		return nil, err
	}
	runs := make(map[ciHistoryAttempt]struct{})
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var run ciHistoryAttempt
		if err := json.Unmarshal(line, &run); err != nil || run.RunID == 0 || run.Attempt != 0 {
			return nil, errors.New("tq returned an invalid workflow run ID")
		}
		runs[run] = struct{}{}
	}
	return runs, nil
}

func (s ciHistorySelection) readBatch(ctx context.Context, runIDs []uint64, attemptsByRun map[uint64][]uint32, emit func(...ciHistoryRow) error, stderr io.Writer) error {
	s.requested = make(map[ciHistoryAttempt]struct{}, len(runIDs))
	var pairs []string
	for _, id := range runIDs {
		for _, attempt := range attemptsByRun[id] {
			s.requested[ciHistoryAttempt{RunID: id, Attempt: attempt}] = struct{}{}
			pairs = append(pairs, fmt.Sprintf("(%d,%d)", id, attempt))
		}
	}
	steps := "[]"
	if s.includeSteps {
		steps = "steps"
	}
	data, err := s.query(ctx, fmt.Sprintf(ciHistorySQL, ciHistoryRunSelection, steps), "runs=["+strings.Join(pairs, ",")+"]")
	if errors.Is(err, errCIHistoryTooLarge) {
		if len(runIDs) > 1 {
			mid := len(runIDs) / 2
			if err := s.readBatch(ctx, runIDs[:mid], attemptsByRun, emit, stderr); err != nil {
				return err
			}
			return s.readBatch(ctx, runIDs[mid:], attemptsByRun, emit, stderr)
		}
		fmt.Fprintf(stderr, "legion ci-history: run %d: %v\n", runIDs[0], err)
		return emit(unknownCIHistory(ciHistoryAttempt{RunID: runIDs[0]}, "stored run exceeds the per-query output limit; use a narrower selection"))
	}
	if err != nil {
		return reportCIHistoryError(stderr, emit, "store query failed", err)
	}
	rows, err := s.rows(data)
	if err != nil {
		return reportCIHistoryError(stderr, emit, "invalid store response", err)
	}
	return emit(rows...)
}

func reportCIHistoryError(stderr io.Writer, emit func(...ciHistoryRow) error, reason string, cause error) error {
	fmt.Fprintf(stderr, "legion ci-history: %v\n", cause)
	if errors.Is(cause, errCIHistoryTooLarge) {
		reason += ": " + cause.Error()
	}
	if err := emit(unknownCIHistory(ciHistoryAttempt{}, reason)); err != nil {
		return err
	}
	return clicmd.ExitCode(1)
}

func (s ciHistorySelection) query(ctx context.Context, query string, params ...string) ([]byte, error) {
	args := []string{"sql", "--format", "JSONEachRow", "--param", "repo=" + s.repository}
	for _, param := range params {
		args = append(args, "--param", param)
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tq", append(args, "-")...)
	cmd.Stdin = strings.NewReader(query)
	procgroup.Configure(cmd)
	out := ciHistoryBuffer{maxBytes: s.maxBytes}
	var diagnostic ciHistoryDiagnostic
	cmd.Stdout = &out
	cmd.Stderr = &diagnostic
	err := procgroup.Run(cmd, procgroup.NoReaper)
	if out.tooLarge {
		return nil, fmt.Errorf("%w (%d MiB); use a smaller selection", errCIHistoryTooLarge, s.maxBytes>>20)
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		if message := strings.TrimSpace(diagnostic.data.String()); message != "" {
			return nil, fmt.Errorf("read tq: %w: %s", err, message)
		}
		return nil, fmt.Errorf("read tq: %w", err)
	}
	return out.data.Bytes(), nil
}

type ciHistoryDiagnostic struct{ data bytes.Buffer }

func (b *ciHistoryDiagnostic) Write(p []byte) (int, error) {
	const limit = 16 << 10
	b.data.Write(p[:min(len(p), limit-b.data.Len())])
	return len(p), nil
}

type ciHistoryBuffer struct {
	data     bytes.Buffer
	maxBytes int
	tooLarge bool
}

func (b *ciHistoryBuffer) Write(p []byte) (int, error) {
	if len(p) > b.maxBytes-b.data.Len() {
		b.tooLarge = true
		return 0, errCIHistoryTooLarge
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
		if !exact && !allAttempts {
			return nil, errors.New("tq returned a run or attempt outside the selection")
		}
		seen := found[key]
		found[key] = presence{run: seen.run || row.JobID == 0, job: seen.job || row.JobID != 0}
		row.Coverage = "STORED"
		if row.JobID != 0 {
			row.StepsCoverage = "STORED"
			if row.StepsRead == nil || *row.StepsRead != 1 ||
				s.includeSteps && (len(row.Steps) == 0 || bytes.Equal(row.Steps, []byte("null"))) {
				row.StepsCoverage = clicmd.UnknownCount
			}
			if !s.includeSteps || row.StepsCoverage == clicmd.UnknownCount {
				row.Steps = nil
			}
		} else {
			row.Steps = nil
		}
		rows = append(rows, row)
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
		if allAttempts {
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
		if allAttempts && len(observed) != 0 && attempt.Attempt <= slices.Max(observed) {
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
