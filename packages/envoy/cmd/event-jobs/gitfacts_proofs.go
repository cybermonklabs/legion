package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const leanExperimentPrefix = "linux-exp-"

const (
	completeProofs   = "complete"
	incompleteProofs = "incomplete"
	noProofPath      = "no_proof_path"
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
	OldPath  string  `json:"old_path"`
	NewPath  string  `json:"new_path"`
	Status   string  `json:"status"`
	Before   *uint32 `json:"before_count"`
	After    *uint32 `json:"after_count"`
	Complete uint8   `json:"complete"`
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
	if !strings.HasPrefix(path.Base(read.repo.name), leanExperimentPrefix) {
		return nil, nil
	}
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

func isProofPath(name string) bool {
	return path.Base(name) == "Proof.lean" && !strings.HasPrefix(name, "LinuxProof/")
}

func (j *gitFactsJob) proofFiles(ctx context.Context, read *repoRead, firstParent, sha string) (string, []proofFile, error) {
	files := []proofFile{}
	if firstParent == "" {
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
	evidence := noProofPath
	for _, change := range changes {
		if !isProofPath(change.old.path) && !isProofPath(change.current.path) {
			continue
		}
		file := proofFile{OldPath: change.old.path, NewPath: change.current.path, Status: change.status, Complete: 1}
		for _, side := range []struct {
			fileSide
			count **uint32
		}{{change.old, &file.Before}, {change.current, &file.After}} {
			if side.path == "" {
				continue
			}
			if *side.count, err = j.placeholders(ctx, read, side.fileSide); err != nil {
				return "", nil, err
			}
			if *side.count == nil {
				file.Complete = 0
			}
		}
		files = append(files, file)
		if file.Complete == 0 {
			evidence = incompleteProofs
		} else if evidence == noProofPath {
			evidence = completeProofs
		}
	}
	return evidence, files, nil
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

func (j *gitFactsJob) placeholders(ctx context.Context, read *repoRead, side fileSide) (*uint32, error) {
	if !strings.HasPrefix(side.mode, "100") {
		return nil, nil
	}
	text, err := j.gitOutput(ctx, read.dir, "cat-file", "blob", side.blob)
	if gitCannotRead(err) {
		slog.Warn("git facts: a proof file cannot be read; its evidence is incomplete",
			"repository", read.repo.name, "path", side.path, "blob", side.blob, "error", err)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	count := leanPlaceholders(text)
	return &count, nil
}

const gitFatal = 128

func gitCannotRead(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == gitFatal
}

var leanInterpolators = []string{
	"s!", "m!", "f!", "v!", "println!", "throwError", "dbg_trace", "reportIssue!", "reportDbgIssue!", "reportEMatchIssue!",
}

var leanInterpolatorsWithArguments = []string{
	"throwErrorAt", "throwNamedError", "throwNamedErrorAt", "logNamedError", "logNamedErrorAt", "logNamedWarning", "logNamedWarningAt",
}

var leanTraces = []string{"trace", "trace_goal", "Macro.trace"}

func leanPlaceholders(text []byte) uint32 {
	count, _ := leanCode(text, false)
	return count
}

func leanCode(text []byte, interpolated bool) (count uint32, size int) {
	braces, interpolates, awaitsString := 0, false, false
	for size < len(text) {
		rest := text[size:]
		switch {
		case bytes.HasPrefix(rest, []byte("--")):
			size += until(rest, "\n")
			awaitsString = false
			continue
		case bytes.HasPrefix(rest, []byte("/-")):
			size += leanBlockComment(rest)
			continue
		case strings.IndexByte(" \t\r\n", rest[0]) >= 0:
			size++
			awaitsString = awaitsString && rest[0] != '\n'
			continue
		}
		token, opensInterpolation := 0, false
		switch rest[0] {
		case '"':
			if interpolates || awaitsString {
				var inside uint32
				inside, token = leanInterpolated(rest)
				count += inside
				awaitsString = false
			} else {
				token = leanString(rest)
			}
		case '\'':
			token = leanCharacter(rest)
		case '`':
			token = len(rest) - len(bytes.TrimLeft(rest, "`"))
			token += leanName(rest[token:])
		case '{':
			braces++
			token = 1
		case '}':
			if interpolated && braces == 0 {
				return count, size + 1
			}
			braces--
			token = 1
		default:
			if token = leanRawString(rest); token > 0 {
				break
			}
			if token = leanName(rest); token == 0 {
				_, token = utf8.DecodeRune(rest)
				break
			}
			switch name := string(rest[:token]); {
			case name == "sorry" || name == "admit":
				if !leanFieldFollows(text[:size]) {
					count++
				}
			case slices.Contains(leanInterpolators, name):
				opensInterpolation = true
			case slices.Contains(leanInterpolatorsWithArguments, name):
				awaitsString = true
			case slices.Contains(leanTraces, name) && token < len(rest) && rest[token] == '[':
				token += until(rest[token:], "]")
				opensInterpolation = true
			}
		}
		interpolates = opensInterpolation
		size += token
	}
	return count, size
}

func leanFieldFollows(before []byte) bool {
	line := before[bytes.LastIndexByte(before, '\n')+1:]
	return bytes.HasSuffix(line, []byte(".")) && !bytes.HasSuffix(line, []byte("..")) && len(bytes.TrimLeft(line, " .")) > 0
}

func leanInterpolated(text []byte) (count uint32, size int) {
	for size = 1; size < len(text); {
		switch text[size] {
		case '\\':
			size += 2
		case '"':
			return count, size + 1
		case '{':
			inside, end := leanCode(text[size+1:], true)
			count += inside
			size += 1 + end
		default:
			size++
		}
	}
	return count, len(text)
}

func until(text []byte, end string) int {
	if i := bytes.Index(text, []byte(end)); i >= 0 {
		return i + len(end)
	}
	return len(text)
}

func leanBlockComment(text []byte) int {
	depth := 0
	for i := 0; i+1 < len(text); {
		switch string(text[i : i+2]) {
		case "/-":
			depth++
			i += 2
		case "-/":
			depth--
			i += 2
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return len(text)
}

func leanString(text []byte) int {
	for i := 1; i < len(text); i++ {
		switch text[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return len(text)
}

func leanRawString(text []byte) int {
	if text[0] != 'r' {
		return 0
	}
	quote := len(text) - len(bytes.TrimLeft(text[1:], "#"))
	if quote == len(text) || text[quote] != '"' {
		return 0
	}
	return quote + 1 + until(text[quote+1:], `"`+strings.Repeat("#", quote-1))
}

const leanLongestEscape = len(`u03b1`)

func leanCharacter(text []byte) int {
	if bytes.HasPrefix(text, []byte("''")) {
		return 2
	}
	if bytes.HasPrefix(text, []byte(`'\`)) && len(text) > 3 {
		escape := text[3:min(len(text), len(`'\`)+leanLongestEscape+1)]
		if end := bytes.IndexByte(escape, '\''); end >= 0 {
			return 3 + end + 1
		}
		return 1
	}
	_, size := utf8.DecodeRune(text[1:])
	if 1+size < len(text) && text[1+size] == '\'' {
		return size + 2
	}
	return 1
}

func leanName(text []byte) int {
	size := leanNamePart(text)
	for size > 0 && size < len(text) && text[size] == '.' {
		part := leanNamePart(text[size+1:])
		if part == 0 {
			break
		}
		size += 1 + part
	}
	return size
}

func leanNamePart(text []byte) int {
	if bytes.HasPrefix(text, []byte("«")) {
		return until(text, "»")
	}
	size := 0
	for size < len(text) {
		r, width := utf8.DecodeRune(text[size:])
		if !leanNameStart(r) && (size == 0 || !leanNameRest(r)) {
			break
		}
		size += width
	}
	return size
}

func leanNameStart(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || r == '_' || unicode.Is(leanLetterLike, r)
}

func leanNameRest(r rune) bool {
	return '0' <= r && r <= '9' || r == '\'' || r == '!' || r == '?' || unicode.Is(leanSubscript, r)
}

var leanLetterLike = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x00c0, Hi: 0x00d6, Stride: 1},
		{Lo: 0x00d8, Hi: 0x00f6, Stride: 1},
		{Lo: 0x00f8, Hi: 0x017f, Stride: 1},
		{Lo: 0x0391, Hi: 0x039f, Stride: 1},
		{Lo: 0x03a1, Hi: 0x03a2, Stride: 1},
		{Lo: 0x03a4, Hi: 0x03a9, Stride: 1},
		{Lo: 0x03b1, Hi: 0x03ba, Stride: 1},
		{Lo: 0x03bc, Hi: 0x03fb, Stride: 1},
		{Lo: 0x1f00, Hi: 0x1ffe, Stride: 1},
		{Lo: 0x2100, Hi: 0x214f, Stride: 1},
	},
	R32: []unicode.Range32{{Lo: 0x1d49c, Hi: 0x1d59f, Stride: 1}},
}

var leanSubscript = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x1d62, Hi: 0x1d6a, Stride: 1},
		{Lo: 0x2080, Hi: 0x2089, Stride: 1},
		{Lo: 0x2090, Hi: 0x209c, Stride: 1},
		{Lo: 0x2c7c, Hi: 0x2c7c, Stride: 1},
	},
}
