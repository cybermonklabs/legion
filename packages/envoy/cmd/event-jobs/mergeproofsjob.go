package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
)

const (
	mergeProofSourceModeSetting = "EVENT_JOBS_MERGE_PROOFS_SOURCE_TOKEN"
	mergeProofSourcesSetting    = "EVENT_JOBS_MERGE_PROOFS_SOURCES"
	mergeProofQuorumSetting     = "EVENT_JOBS_MERGE_PROOFS_QUORUM"
	mergeProofNewLimit          = 8
	mergeProofRepairLimit       = 8
	mergeProofRepairReserve     = 2 * time.Hour
	mergeProofJobTimeout        = 23 * time.Hour
)

type mergeProofUsageError struct{ message string }

func (e mergeProofUsageError) Error() string { return e.message }

func (mergeProofUsageError) ExitCode() int { return 2 }

type mergeProofsJob struct {
	store    *clickhouseMergeProofStore
	github   githubClient
	git      gitFactsJob
	gitBase  string
	workDir  string
	sources  []mergeProofSource
	now      func() time.Time
	readRows func(context.Context, *repoRead, []mergePair) ([]mergeProofRow, error)
	inputKey func(string) string
	newLimit int
}

func runMergeProofsJob(ctx context.Context) error {
	mode := os.Getenv(mergeProofSourceModeSetting)
	if mode != "staged" && mode != "bound" {
		return mergeProofUsageError{message: mergeProofSourceModeSetting + " must be staged or bound"}
	}
	keys := [...]string{"EVENT_JOBS_CLICKHOUSE_URL", "EVENT_JOBS_CLICKHOUSE_USER", "EVENT_JOBS_CLICKHOUSE_PASSWORD", "EVENT_JOBS_WORK_DIR", mergeProofSourcesSetting}
	var values [len(keys)]string
	for i, key := range keys {
		values[i] = os.Getenv(key)
		if values[i] == "" {
			return mergeProofUsageError{message: key + " is required"}
		}
	}
	quorum, err := strconv.Atoi(os.Getenv(mergeProofQuorumSetting))
	if err != nil || quorum < 1 {
		return mergeProofUsageError{message: mergeProofQuorumSetting + " must be a positive integer"}
	}
	endpoint, user, password, sourcesPath := values[0], values[1], values[2], values[4]
	workDir, err := filepath.Abs(values[3])
	if err != nil {
		return fmt.Errorf("resolve the merge-proofs work directory: %w", err)
	}
	var sources []mergeProofSource
	var selected []proofSourceSelection
	var token githubToken
	if mode == "staged" {
		sources, err = readMergeProofSources(sourcesPath)
		if err != nil {
			return fmt.Errorf("read the staged merge-proofs bindings: %w", err)
		}
		token, _, err = githubTokenSetting()
	} else {
		selected, err = readBoundProofSources(sourcesPath)
	}
	if err != nil {
		return err
	}
	reserve, err := githubReserveSetting()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, mergeProofJobTimeout)
	defer cancel()
	home, err := os.MkdirTemp(workDir, "merge-proofs-home-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	reader, err := newWriterLeanEnvFromSettings(workDir)
	if err != nil {
		return err
	}
	store, err := newClickhouseGitStore(ctx, endpoint, telemetry.Login{User: user, Password: password})
	if err != nil {
		return errors.Join(err, reader.close())
	}
	job := mergeProofsJob{
		store:    &clickhouseMergeProofStore{clickhouseGitStore: store, quorum: quorum},
		github:   newTokenGitHubClient("https://api.github.com", token, reserve, nil),
		git:      gitFactsJob{git: "git", gitEnv: append(gitEnvironment(home, ""), "GIT_NO_REPLACE_OBJECTS=1"), home: home},
		gitBase:  "https://github.com",
		workDir:  workDir,
		sources:  sources,
		now:      time.Now,
		readRows: reader.readMergeProofRows,
		inputKey: reader.proofInputKey,
		newLimit: mergeProofNewLimit,
	}
	if mode == "bound" {
		return errors.Join(job.runBound(ctx, selected, os.Getenv("GITHUB_TOKEN_FILE"), reserve), reader.close())
	}
	return errors.Join(job.run(ctx), reader.close())
}

func (j *mergeProofsJob) runBound(ctx context.Context, selected []proofSourceSelection, tokenFile string, reserve int) error {
	var failures []error
	for _, selection := range selected {
		bindings, err := readProofSourceBindings(ctx, j.store.client, selection.proofSourcePair)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		for _, binding := range bindings {
			anchor := selection.anchorFor(binding.RepositoryID, len(bindings))
			if anchor == "" {
				failures = append(failures, binding.deferSource("source_binding_unknown"))
				continue
			}
			source := mergeProofSource{
				Repository: binding.Repository, RepositoryID: uint64(binding.RepositoryID),
				DefaultRef: binding.DefaultRef, WalkFromExclusive: anchor,
			}
			slice := *j
			slice.sources = []mergeProofSource{source}
			token := boundProofToken{store: j.store.client, binding: binding, selected: selected, file: tokenFile, now: j.now}
			slice.github = newTokenGitHubClient("https://api.github.com", githubToken{scoped: &token}, reserve, nil)
			if err := slice.run(ctx); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

func (e *leanEnv) proofInputKey(repository string) string {
	var entries []leanRegistryEntry
	for _, entry := range e.entries {
		if entry.Repository == repository {
			entries = append(entries, entry)
		}
	}
	encoded, _ := json.Marshal(entries)
	return fmt.Sprintf("%x:%x", sha256.Sum256(leanReaderSource), sha256.Sum256(encoded))
}

func (j *mergeProofsJob) run(ctx context.Context) error {
	for _, source := range j.sources {
		if _, err := j.git.gitOutput(ctx, j.workDir, "check-ref-format", source.DefaultRef); err != nil {
			return fmt.Errorf("invalid default ref for %s: %w", source.Repository, err)
		}
	}
	lock, err := lockMergeProofJob(j.workDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := j.store.checkProofTable(ctx); err != nil {
		return err
	}
	listed, err := j.store.listedRepositories(ctx)
	if err != nil {
		return fmt.Errorf("read the active repository list: %w", err)
	}
	active := make(map[string]time.Time, len(listed))
	for _, repo := range codeRepositories(listed) {
		active[repo.name] = repo.start
	}
	var failures []error
	for _, source := range j.sources {
		if ctx.Err() != nil {
			return errors.Join(errors.Join(failures...), ctx.Err())
		}
		start, registered := active[source.Repository]
		if !registered {
			failures = append(failures, fmt.Errorf("%s has a source binding but is absent from the active repository list", source.Repository))
			continue
		}
		if err := j.writeRepository(ctx, source, start); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", source.Repository, err))
		}
	}
	return errors.Join(failures...)
}

func (j *mergeProofsJob) writeRepository(ctx context.Context, source mergeProofSource, start time.Time) error {
	history, err := j.readProofRange(ctx, source)
	if err != nil {
		return err
	}
	closes, err := j.store.mergedCloses(ctx, source.Repository)
	if err != nil {
		return fmt.Errorf("read the exact merged closes: %w", err)
	}
	if err := history.checkRegistryStart(source.RepositoryID, start, closes); err != nil {
		return err
	}
	read, pairs := history.read, history.pairs
	journal, err := openMergeProofJournal(j.workDir, source.RepositoryID)
	if err != nil {
		return fmt.Errorf("open the proof journal: %w", err)
	}
	latest, err := j.store.proofRows(ctx, source)
	if err != nil {
		return err
	}
	inputKey := ""
	if j.inputKey != nil {
		inputKey = j.inputKey(source.Repository)
	}
	var replayedNew int
	var recovered map[string]bool
	if journal.Pending != nil {
		replayedNew, recovered, err = j.reconcilePending(ctx, source, pairs, latest, journal, inputKey)
		if err != nil {
			return err
		}
	}
	pulls := mergeProofAttributions(source.RepositoryID, latest, closes)
	repairs, err := dueMergeProofRepairs(pairs, latest, pulls, journal, recovered, inputKey)
	if err != nil {
		return err
	}
	readCtx := ctx
	if deadline, ok := ctx.Deadline(); ok && len(repairs) > 0 {
		var cancel context.CancelFunc
		readCtx, cancel = context.WithDeadline(ctx, deadline.Add(-mergeProofRepairReserve))
		defer cancel()
	}
	written := replayedNew
	for written < j.newLimit && readCtx.Err() == nil {
		batch := missingMergeProofBatch(pairs, latest, min(mergeProofBatchLimit, j.newLimit-written))
		if len(batch) == 0 {
			break
		}
		rows, err := j.readBatch(readCtx, source, read, batch)
		if readCtx.Err() != nil && ctx.Err() == nil {
			break
		}
		if err != nil {
			return err
		}
		attempts := make(map[string]mergeProofAttempt, len(rows))
		for i := range rows {
			row := &rows[i]
			if journal.Attempts[row.SHA].Count != 0 {
				return fmt.Errorf("a proof row for %s disappeared after the journal committed an attempt", row.SHA)
			}
			attempts[row.SHA] = nextMergeProofAttempt(0, inputKey, row.mergeProofRow)
			row.setAttribution(pulls[row.SHA])
			row.RunAt = j.now().UTC().Truncate(time.Millisecond).Format(millisLayout)
		}
		if err := j.publishProofBatch(ctx, source, latest, rows, attempts, journal); err != nil {
			return err
		}
		written += len(rows)
	}
	for _, repair := range repairs[:min(len(repairs), mergeProofRepairLimit)] {
		if err := j.repairProof(ctx, source, read, latest, journal, repair); err != nil {
			return err
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	slog.InfoContext(ctx, "merge proofs: repository read", "repository", source.Repository, "new_rows", written, "due_repairs", len(repairs))
	return nil
}

func missingMergeProofBatch(pairs []mergePair, latest map[string]mergeProofStoreRow, maxRows int) []mergePair {
	start := 0
	for start < len(pairs) {
		if _, settled := latest[pairs[start].SHA]; !settled {
			break
		}
		start++
	}
	end := start
	for end < len(pairs) && end-start < maxRows {
		if _, settled := latest[pairs[end].SHA]; settled {
			break
		}
		end++
	}
	return pairs[start:end]
}

func (j *mergeProofsJob) readBatch(ctx context.Context, source mergeProofSource, read *repoRead, pairs []mergePair) ([]mergeProofStoreRow, error) {
	rows, err := j.readRows(ctx, read, pairs)
	if err != nil {
		return nil, fmt.Errorf("read merge proof comparisons: %w", err)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if len(rows) != len(pairs) {
		return nil, fmt.Errorf("proof reader returned %d comparisons for %d Git pairs", len(rows), len(pairs))
	}
	out := make([]mergeProofStoreRow, len(rows))
	for i, row := range rows {
		if row.SHA != pairs[i].SHA || row.FirstParent != pairs[i].FirstParent {
			return nil, fmt.Errorf("proof reader returned a different comparison for %s", pairs[i].SHA)
		}
		out[i] = mergeProofStoreRow{mergeProofRow: row, Repo: source.Repository, RepositoryID: &source.RepositoryID}
	}
	return out, nil
}

func mergeProofAttributions(repositoryID uint64, latest map[string]mergeProofStoreRow, closes []mergedClose) map[string]mergedPull {
	for _, row := range latest {
		if row.PR != nil {
			closes = append(closes, mergedClose{SHA: row.SHA, RepositoryID: repositoryID, Number: *row.PR, MergedMillis: row.attribution().mergedMillis})
		}
	}
	pulls := mergedPulls(repositoryID, closes)
	for sha, row := range latest {
		if row.PRState == conflictingPull {
			pulls[sha] = mergedPull{state: conflictingPull}
		}
	}
	return pulls
}

func (row mergeProofStoreRow) attribution() mergedPull {
	pull := mergedPull{state: row.PRState}
	if row.PR != nil {
		pull.number = *row.PR
	}
	if row.MergedAt != nil {
		at, _ := time.Parse(millisLayout, *row.MergedAt)
		pull.mergedMillis = at.UnixMilli()
	}
	return pull
}

func (row *mergeProofStoreRow) setAttribution(pull mergedPull) {
	row.PRState, row.PR, row.MergedAt = pull.state, nil, nil
	if row.PRState == "" {
		row.PRState = noPull
	}
	if pull.state == matchedPull {
		row.PR = &pull.number
		if pull.mergedMillis != 0 {
			at := time.UnixMilli(pull.mergedMillis).UTC().Format(millisLayout)
			row.MergedAt = &at
		}
	}
}

type mergeProofRepair struct {
	pair  mergePair
	pull  mergedPull
	retry bool
	input string
}

func dueMergeProofRepairs(pairs []mergePair, latest map[string]mergeProofStoreRow, pulls map[string]mergedPull, journal *mergeProofJournal, recovered map[string]bool, inputKey string) ([]mergeProofRepair, error) {
	var repairs []mergeProofRepair
	for _, pair := range pairs {
		row, ok := latest[pair.SHA]
		if !ok {
			continue
		}
		if pair.FirstParent != row.FirstParent {
			return nil, fmt.Errorf("the confirmed first parent of %s differs from Git", pair.SHA)
		}
		pull, ok := pulls[pair.SHA]
		if !ok {
			pull.state = noPull
		}
		attempt := journal.Attempts[pair.SHA]
		inputChanged := row.Evidence != noProofSources && attempt.Count != 0 && attempt.Input != inputKey
		retry := inputChanged || (attempt.Count < mergeProofAttemptLimit &&
			row.Evidence == declarationsIncomplete && !recovered[pair.SHA] && attempt.Retryable)
		if retry || pull != row.attribution() {
			repairs = append(repairs, mergeProofRepair{pair: pair, pull: pull, retry: retry, input: inputKey})
		}
	}
	return repairs, nil
}

func (j *mergeProofsJob) repairProof(ctx context.Context, source mergeProofSource, read *repoRead, latest map[string]mergeProofStoreRow, journal *mergeProofJournal, repair mergeProofRepair) error {
	sha := repair.pair.SHA
	previous := latest[sha]
	next := previous
	var attempts map[string]mergeProofAttempt
	if repair.retry {
		rows, err := j.readBatch(ctx, source, read, []mergePair{repair.pair})
		if err != nil {
			return err
		}
		next = rows[0]
		count := journal.Attempts[sha].countForInput(repair.input)
		attempts = map[string]mergeProofAttempt{sha: nextMergeProofAttempt(count, repair.input, next.mergeProofRow)}
	}
	next.setAttribution(repair.pull)
	if sameMergeProofContent(next, previous) {
		if repair.retry {
			journal.Attempts[sha] = attempts[sha]
			return journal.save()
		}
		return nil
	}
	version, err := previous.version()
	if err != nil {
		return err
	}
	next.RunAt = runStamp(j.now().UTC(), version).Format(millisLayout)
	return j.publishProofBatch(ctx, source, latest, []mergeProofStoreRow{next}, attempts, journal)
}
