package main

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"path"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/gitblob"
)

const (
	completeProofs   = "declarations_complete"
	incompleteProofs = "declarations_incomplete"
	noProofSources   = "no_lean_or_rocq_file"
)

const (
	proofRocqNotRead        = "rocq_not_read"
	proofLeanHeader         = "unsupported_lean_header"
	proofLeanCommand        = "unsupported_lean_command"
	proofLeanBlobUnreadable = "lean_blob_unreadable"
	proofNotRegular         = "non_regular_file"
	proofToolchainUnaudited = "toolchain_not_audited"
	proofSourceRewrite      = "source_can_rewrite_placeholder"
	proofImportRewrite      = "import_can_rewrite_placeholder"
	proofImportRaw          = "import_reads_raw_text"
	proofImportUnresolved   = "lean_import_unresolved"
)

const (
	matchedPull     = "matched"
	noPull          = "none"
	conflictingPull = "conflict"
)

type gitMergeProofRow struct {
	Repo         string      `json:"repo"`
	SHA          string      `json:"sha"`
	FirstParent  string      `json:"first_parent"`
	RepositoryID *uint64     `json:"repository_id"`
	PRState      string      `json:"pr_state"`
	PR           *uint64     `json:"pr"`
	MergedAt     *string     `json:"merged_at"`
	Evidence     string      `json:"evidence"`
	Files        []proofFile `json:"files"`
	RunAt        string      `json:"run_at"`
}

type proofFile struct {
	OldPath      string            `json:"old_path"`
	NewPath      string            `json:"new_path"`
	Status       string            `json:"status"`
	Before       *uint32           `json:"before_count"`
	After        *uint32           `json:"after_count"`
	Complete     uint8             `json:"complete"`
	Declarations []sideDeclaration `json:"declarations"`
	Reason       string            `json:"reason"`
}

type sideDeclaration struct {
	Side string `json:"side"`
	sourceDeclaration
}

type mergedClose struct {
	Number       uint64 `json:"number"`
	RepositoryID uint64 `json:"repository_id"`
	SHA          string `json:"merge_commit_sha"`
	MergedMillis int64  `json:"merged_ms"`
}

type storedJoin struct {
	mergedClose
	State string `json:"pr_state"`
}

type mergedPull struct {
	state        string
	number       uint64
	mergedMillis int64
}

func (j *gitFactsJob) mergeProofs(ctx context.Context, r *gitRun, read *repoRead, commits []gitBaseCommitRow) ([]gitMergeProofRow, error) {
	repositoryID, err := j.store.repositoryID(ctx, read.repo.name)
	if err != nil {
		return nil, fmt.Errorf("read the repository's ID: %w", err)
	}
	closes, err := j.store.mergedCloses(ctx, read.repo.name)
	if err != nil {
		return nil, fmt.Errorf("read the merged pull requests: %w", err)
	}
	stored, err := j.store.storedJoins(ctx, read.repo.name)
	if err != nil {
		return nil, fmt.Errorf("read the stored merge proofs: %w", err)
	}
	for _, was := range stored {
		closes = append(closes, was.mergedClose)
	}
	pulls := mergedPulls(repositoryID, closes)
	pullOf := func(sha string) mergedPull {
		if pull, claimed := pulls[sha]; claimed {
			return pull
		}
		return mergedPull{state: noPull}
	}
	shas := make(map[string]bool, len(commits))
	for _, commit := range commits {
		shas[commit.SHA] = true
	}
	for _, was := range stored {
		if was.State == conflictingPull {
			pulls[was.SHA] = mergedPull{state: conflictingPull}
			continue
		}
		otherRepository := was.Number != 0 && was.RepositoryID != repositoryID
		if repositoryID != 0 && (otherRepository || pullOf(was.SHA) != mergedPull{was.State, was.Number, was.MergedMillis}) {
			shas[was.SHA] = true
		}
	}
	rows := make([]gitMergeProofRow, 0, len(shas))
	for i, commit := range read.chain {
		if !shas[commit.SHA] {
			continue
		}
		row := gitMergeProofRow{Repo: read.repo.name, SHA: commit.SHA, RunAt: r.stamp}
		if i > 0 {
			row.FirstParent = read.chain[i-1].SHA
		}
		if repositoryID != 0 {
			row.RepositoryID = &repositoryID
		}
		pull := pullOf(commit.SHA)
		row.PRState = pull.state
		if pull.state == matchedPull {
			row.PR = &pull.number
			if pull.mergedMillis != 0 {
				mergedAt := time.UnixMilli(pull.mergedMillis).UTC().Format(millisLayout)
				row.MergedAt = &mergedAt
			}
		}
		if row.Evidence, row.Files, err = j.proofFiles(ctx, read, row.FirstParent, commit.SHA); err != nil {
			return nil, fmt.Errorf("read the proof files of %s: %w", commit.SHA, err)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func mergedPulls(repositoryID uint64, closes []mergedClose) map[string]mergedPull {
	type claim struct {
		shas  map[string]bool
		times map[int64]bool
	}
	claims := map[uint64]claim{}
	for _, c := range closes {
		if c.RepositoryID == 0 || c.RepositoryID != repositoryID || c.Number == 0 || c.SHA == "" {
			continue
		}
		if _, ok := claims[c.Number]; !ok {
			claims[c.Number] = claim{shas: map[string]bool{}, times: map[int64]bool{}}
		}
		claims[c.Number].shas[c.SHA] = true
		if c.MergedMillis != 0 {
			claims[c.Number].times[c.MergedMillis] = true
		}
	}
	pulls := map[string]mergedPull{}
	for number, claimed := range claims {
		pull := mergedPull{state: conflictingPull}
		if len(claimed.shas) == 1 && len(claimed.times) <= 1 {
			pull = mergedPull{state: matchedPull, number: number}
			for at := range claimed.times {
				pull.mergedMillis = at
			}
		}
		for sha := range claimed.shas {
			if _, shared := pulls[sha]; shared {
				pull = mergedPull{state: conflictingPull}
			}
			pulls[sha] = pull
		}
	}
	return pulls
}

func runMergeProofs(ctx context.Context, dir string, in io.Reader, out io.Writer) error {
	job := gitFactsJob{git: "git", leanAudit: linuxExperimentAudit()}
	repo := repoRead{dir: dir, repo: codeRepository{name: dir}}
	encoder := json.NewEncoder(out)
	scanner := bufio.NewScanner(in)
	for line := 1; scanner.Scan(); line++ {
		pair := strings.Fields(scanner.Text())
		if len(pair) != 2 || !proofObjectID(pair[0]) || !proofObjectID(pair[1]) {
			return fmt.Errorf("line %d: expected a first-parent and commit object ID", line)
		}
		firstParent, sha := pair[0], pair[1]
		evidence, files, err := job.proofFiles(ctx, &repo, firstParent, sha)
		if err != nil {
			return fmt.Errorf("line %d, commit %s: %w", line, sha, err)
		}
		row := struct {
			SHA         string      `json:"sha"`
			FirstParent string      `json:"first_parent"`
			Evidence    string      `json:"evidence"`
			Files       []proofFile `json:"files"`
		}{sha, firstParent, evidence, files}
		if err := encoder.Encode(row); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func proofObjectID(id string) bool {
	if len(id) != 40 && len(id) != 64 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (j *gitFactsJob) proofFiles(ctx context.Context, read *repoRead, firstParent, sha string) (string, []proofFile, error) {
	files := []proofFile{}
	if firstParent == "" {
		slog.Warn("git facts: a commit has no first parent; its proof evidence is incomplete",
			"repository", read.repo.name, "commit", sha)
		return incompleteProofs, files, nil
	}
	out, err := j.gitOutput(ctx, read.dir, "diff-tree", "-r", "-z", "--raw", "--no-abbrev", "-M", "-l0", firstParent, sha)
	if gitCannotRead(err) {
		slog.Warn("git facts: a commit's diff cannot be read; its proof evidence is incomplete",
			"repository", read.repo.name, "commit", sha, "error", err)
		return incompleteProofs, files, nil
	}
	if err != nil {
		return "", nil, err
	}
	changes, err := rawChanges(out)
	if err != nil {
		return "", nil, err
	}
	blobs, err := j.proofBlobs(ctx, read, sha, changes)
	if err != nil {
		return "", nil, err
	}
	evidence := noProofSources
	for _, change := range changes {
		if !isProofSource(change.old.path) && !isProofSource(change.current.path) {
			continue
		}
		file := proofFile{OldPath: change.old.path, NewPath: change.current.path, Status: change.status, Complete: 1}
		file.Declarations = []sideDeclaration{}
		for _, side := range []struct {
			fileSide
			commit string
			count  **uint32
			name   string
		}{{change.old, firstParent, &file.Before, "before"}, {change.current, sha, &file.After, "after"}} {
			if !isProofSource(side.path) {
				continue
			}
			result, err := j.proofSource(ctx, read, side.commit, side.fileSide, blobs[side.blob])
			if err != nil {
				return "", nil, err
			}
			*side.count = result.count
			if file.Reason == "" && result.reason != "" {
				file.Reason, file.Complete = result.reason, 0
			}
			for _, declaration := range result.declarations {
				file.Declarations = append(file.Declarations, sideDeclaration{Side: side.name, sourceDeclaration: declaration})
			}
		}
		files = append(files, file)
		if file.Complete == 0 {
			evidence = incompleteProofs
		} else if evidence == noProofSources {
			evidence = completeProofs
		}
	}
	return evidence, files, nil
}

func isProofSource(name string) bool {
	ext := path.Ext(name)
	return ext == ".lean" || ext == ".v"
}

type fileSide struct{ path, mode, blob string }

type rawChange struct {
	status       string
	old, current fileSide
}

func rawChanges(out []byte) ([]rawChange, error) {
	if len(out) == 0 {
		return nil, nil
	}
	var changes []rawChange
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	for i := 0; i < len(fields); i += 2 {
		header := strings.Fields(fields[i])
		if len(header) != 5 || !strings.HasPrefix(header[0], ":") || i+1 >= len(fields) {
			return nil, fmt.Errorf("git diff-tree wrote %q, not a raw diff record", fields[i])
		}
		change := rawChange{
			old:     fileSide{path: fields[i+1], mode: header[0][1:], blob: header[2]},
			current: fileSide{path: fields[i+1], mode: header[1], blob: header[3]},
		}
		switch header[4][0] {
		case 'A':
			change.status, change.old = "added", fileSide{}
		case 'D':
			change.status, change.current = "deleted", fileSide{}
		case 'M', 'T':
			change.status = "modified"
		case 'R':
			if i+2 >= len(fields) {
				return nil, fmt.Errorf("git diff-tree wrote %q with one path", fields[i])
			}
			i++
			change.status, change.current.path = "renamed", fields[i+1]
		default:
			return nil, fmt.Errorf("git diff-tree wrote %q, a status it is not asked for", fields[i])
		}
		changes = append(changes, change)
	}
	return changes, nil
}

func (j *gitFactsJob) proofBlobs(ctx context.Context, read *repoRead, sha string, changes []rawChange) (map[string][]byte, error) {
	blobs := make(map[string][]byte)
	var names, ids []string
	for _, change := range changes {
		for _, side := range [...]fileSide{change.old, change.current} {
			if path.Ext(side.path) != ".lean" || !strings.HasPrefix(side.mode, "100") {
				continue
			}
			if _, known := blobs[side.blob]; !known {
				names, ids = append(names, side.path), append(ids, side.blob)
				blobs[side.blob] = nil
			}
		}
	}
	texts, err := gitblob.Read(func(stdin io.Reader, args ...string) ([]byte, error) {
		cmd := j.gitCommand(ctx, read.dir, args...)
		cmd.Stdin = stdin
		return commandOutput(cmd, args[0])
	}, names, ids, gitblob.AllowMissing)
	if gitCannotRead(err) {
		slog.Warn("git facts: changed blobs cannot be read; their proof evidence is incomplete",
			"repository", read.repo.name, "commit", sha, "error", err)
		return blobs, nil
	}
	if err != nil {
		return nil, err
	}
	for i, text := range texts {
		blobs[ids[i]] = text
	}
	return blobs, nil
}

type proofSideEvidence struct {
	count        *uint32
	declarations []sourceDeclaration
	reason       string
}

func (j *gitFactsJob) proofSource(ctx context.Context, read *repoRead, commit string, side fileSide, text []byte) (proofSideEvidence, error) {
	uncertain := func(code, detail string) (proofSideEvidence, error) {
		logUncountedProofSide(read, commit, side, detail)
		return proofSideEvidence{reason: code}, nil
	}
	if path.Ext(side.path) == ".v" {
		return uncertain(proofRocqNotRead, "not read")
	}
	if !strings.HasPrefix(side.mode, "100") {
		return uncertain(proofNotRegular, "not a regular file")
	}
	if text == nil {
		return uncertain(proofLeanBlobUnreadable, "git cannot read the blob")
	}
	source := readLean(text, nil)
	if source.certain {
		modules, err := j.leanModulesAt(ctx, read, commit)
		if err != nil {
			return proofSideEvidence{}, err
		}
		scope := modules.scopeOf(source.imports)
		if scope.unknown != "" {
			code := scope.reasonCode
			if code == "" {
				code = proofImportUnresolved
			}
			return uncertain(code, scope.unknown)
		}
		if reason := leanCommandReason(text, scope.commands); reason != "" {
			return uncertain(proofLeanCommand, reason)
		}
		if source.derives && scope.derivingHandler {
			return uncertain(proofLeanCommand, "its import closure registers a deriving handler")
		}
		if len(scope.interpolators) > 0 {
			source = readLean(text, scope.interpolators)
		}
	}
	switch {
	case source.certain:
		return proofSideEvidence{count: &source.count, declarations: source.declarations}, nil
	case source.rewrites:
		return uncertain(proofSourceRewrite, source.uncertainty())
	case source.headerUncertain:
		return uncertain(proofLeanHeader, source.uncertainty())
	default:
		return uncertain(proofLeanCommand, source.uncertainty())
	}
}

func logUncountedProofSide(read *repoRead, commit string, side fileSide, reason string) {
	slog.Warn("git facts: a proof file's placeholders cannot be counted with certainty; its evidence is incomplete",
		"repository", read.repo.name, "commit", commit, "path", side.path, "blob", side.blob, "because", reason)
}

const (
	gitLostSubtree = 1
	gitFatal       = 128
)

func gitCannotRead(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && (exit.ExitCode() == gitFatal || exit.ExitCode() == gitLostSubtree)
}
