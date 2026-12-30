package main

import (
	"bufio"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/procgroup"
)

const (
	declarationsComplete   = "declarations_complete"
	declarationsIncomplete = "declarations_incomplete"
	noProofSources         = "no_lean_or_rocq_file"

	proofRocqNotRead        = "rocq_not_read"
	proofLeanBlobUnreadable = "lean_blob_unreadable"
	proofNotRegular         = "non_regular_file"
)

type mergeProofRow struct {
	SHA         string           `json:"sha"`
	FirstParent string           `json:"first_parent"`
	Evidence    string           `json:"evidence"`
	Files       []mergeProofFile `json:"files"`
}

type mergeProofFile struct {
	OldPath      string            `json:"old_path"`
	NewPath      string            `json:"new_path"`
	Status       string            `json:"status"`
	Before       *uint32           `json:"before_count"`
	After        *uint32           `json:"after_count"`
	Complete     uint8             `json:"complete"`
	Declarations []sideDeclaration `json:"declarations"`
	Reason       string            `json:"reason"`

	beforeReason, afterReason string
}

type sideDeclaration struct {
	Side  string  `json:"side"`
	Kind  string  `json:"kind"`
	Name  *string `json:"name"`
	Count uint32  `json:"count"`
}

func runMergeProofs(ctx context.Context, dir string, in io.Reader, out io.Writer) error {
	env, err := newLeanEnvFromSettings()
	if err != nil {
		return err
	}
	if work := os.Getenv(leanWorkSetting); work != "" {
		diagnostics, err := os.CreateTemp(work, "merge-proofs-diagnostics-*.jsonl")
		if err != nil {
			return errors.Join(err, env.close())
		}
		env.diagnostics = json.NewEncoder(diagnostics)
		slog.InfoContext(ctx, "merge proofs: recording private reader diagnostics", "path", diagnostics.Name())
		return errors.Join(runMergeProofsWithEnv(ctx, dir, in, out, env), diagnostics.Close(), env.close())
	}
	return errors.Join(runMergeProofsWithEnv(ctx, dir, in, out, env), env.close())
}

func runMergeProofsWithEnv(ctx context.Context, dir string, in io.Reader, out io.Writer, env *leanEnv) error {
	var pairs []mergePair
	scanner := bufio.NewScanner(in)
	for line := 1; scanner.Scan(); line++ {
		pair := strings.Fields(scanner.Text())
		if len(pair) != 2 || !proofObjectID(pair[0]) || !proofObjectID(pair[1]) {
			return fmt.Errorf("line %d: expected a first-parent and commit object ID", line)
		}
		pairs = append(pairs, mergePair{FirstParent: pair[0], SHA: pair[1]})
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	repo := repoRead{dir: abs, repo: codeRepository{name: env.mergeProofCLIRepository(ctx, dir, abs)}}
	rows, err := env.readMergeProofRows(ctx, &repo, pairs)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	for _, row := range rows {
		if err := encoder.Encode(row); err != nil {
			return err
		}
	}
	return nil
}

func (e *leanEnv) mergeProofCLIRepository(ctx context.Context, dir, abs string) string {
	out, err := e.git.gitOutput(ctx, abs, "config", "--local", "--get", "remote.origin.url")
	if err != nil {
		return dir
	}
	remote := strings.TrimSpace(string(out))
	slug, ok := strings.CutPrefix(remote, "git@github.com:")
	if !ok {
		u, err := url.Parse(remote)
		if err != nil || u.Host != "github.com" || (u.Scheme != "https" && u.Scheme != "ssh") || u.RawQuery != "" || u.Fragment != "" {
			return dir
		}
		slug = strings.TrimPrefix(u.Path, "/")
	}
	return strings.TrimSuffix(slug, ".git")
}

func proofObjectID(id string) bool {
	if len(id) != 40 && len(id) != 64 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func isProofSource(name string) bool {
	ext := path.Ext(name)
	return ext == ".lean" || ext == ".v"
}

func (e *leanEnv) readMergeProofRows(ctx context.Context, read *repoRead, input []mergePair) ([]mergeProofRow, error) {
	rows := make([]mergeProofRow, len(input))
	pairs := make([]mergePair, 0, len(input))
	changes := make([][]rawChange, len(input))
	objects := map[string]bool{}
	for i, merge := range input {
		row := &rows[i]
		*row = mergeProofRow{SHA: merge.SHA, FirstParent: merge.FirstParent, Evidence: declarationsIncomplete, Files: []mergeProofFile{}}
		diff, err := e.proofChanges(ctx, read, merge)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			slog.WarnContext(ctx, "merge proofs: comparison unavailable", "repository", read.repo.name, "commit", merge.SHA, "error", err)
			continue
		}
		row.Evidence = noProofSources
		changes[i] = diff
		for _, change := range diff {
			for _, side := range [...]fileSide{change.old, change.current} {
				if readableLeanSide(side) {
					objects[side.blob] = false
				}
			}
		}
	}
	if err := e.checkProofBlobs(ctx, read, objects); err != nil {
		return nil, err
	}
	for i, pair := range input {
		pair.OldFiles, pair.NewFiles = nil, nil
		for _, change := range changes[i] {
			if objects[change.old.blob] && readableLeanSide(change.old) {
				pair.OldFiles = append(pair.OldFiles, change.old.path)
			}
			if objects[change.current.blob] && readableLeanSide(change.current) {
				pair.NewFiles = append(pair.NewFiles, change.current.path)
			}
		}
		pairs = append(pairs, pair)
	}
	var keys map[string]leanEnvKey
	var environments map[string]resolvedLeanEnv
	if len(objects) > 0 {
		keys, environments = e.resolvePairs(ctx, read, pairs)
	}
	results := map[string]map[string]leanSide{}
	for _, commit := range planCommits(pairs, keys, e.trees) {
		sides, err := e.readCommitWithEnvironment(ctx, read, commit, environments[commit.Commit])
		if err != nil {
			return nil, err
		}
		results[commit.Commit] = sides
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	for i := range rows {
		row := &rows[i]
		for _, change := range changes[i] {
			before := proofSource(change.old, objects, results[row.FirstParent])
			after := proofSource(change.current, objects, results[row.SHA])
			file := mergeProofFile{
				OldPath: change.old.path, NewPath: change.current.path, Status: change.status,
				Before: before.Count, After: after.Count, Complete: 1,
				Declarations: append([]sideDeclaration{}, before.Declarations...),
				beforeReason: before.Reason, afterReason: after.Reason,
			}
			for j := range file.Declarations {
				file.Declarations[j].Side = "before"
			}
			for _, decl := range after.Declarations {
				decl.Side = "after"
				file.Declarations = append(file.Declarations, decl)
			}
			file.Reason = before.Reason
			if file.Reason == "" {
				file.Reason = after.Reason
			}
			if file.Reason != "" {
				file.Complete = 0
				row.Evidence = declarationsIncomplete
			} else if row.Evidence == noProofSources {
				row.Evidence = declarationsComplete
			}
			row.Files = append(row.Files, file)
		}
	}
	return rows, nil
}

func (e *leanEnv) resolvePairs(ctx context.Context, read *repoRead, pairs []mergePair) (map[string]leanEnvKey, map[string]resolvedLeanEnv) {
	keys, environments := map[string]leanEnvKey{}, map[string]resolvedLeanEnv{}
	var known map[string]leanEnvKey
	if shallow, err := e.git.gitOutput(ctx, read.dir, "rev-parse", "--is-shallow-repository"); err == nil && strings.TrimSpace(string(shallow)) == "false" {
		known = map[string]leanEnvKey{}
	}
	for _, pair := range pairs {
		for _, commit := range [...]string{pair.FirstParent, pair.SHA} {
			if commit == "" {
				continue
			}
			if _, ok := environments[commit]; ok {
				continue
			}
			resolved := e.resolve(ctx, read, commit, known)
			if resolved.reason == "" {
				keys[commit] = resolved.key
			}
			environments[commit] = resolved
		}
	}
	return keys, environments
}

func (e *leanEnv) proofChanges(ctx context.Context, read *repoRead, pair mergePair) ([]rawChange, error) {
	if pair.FirstParent == "" {
		return nil, errors.New("commit has no first parent")
	}
	if !proofObjectID(pair.FirstParent) || !proofObjectID(pair.SHA) {
		return nil, errors.New("invalid comparison object ID")
	}
	out, err := e.git.gitOutput(ctx, read.dir, "diff-tree", "-r", "-z", "--raw", "--no-abbrev", "-M", "-l0", pair.FirstParent, pair.SHA, "--")
	if err != nil {
		return nil, err
	}
	changes, err := rawChanges(out)
	return slices.DeleteFunc(changes, func(c rawChange) bool {
		return !isProofSource(c.old.path) && !isProofSource(c.current.path)
	}), err
}

func readableLeanSide(side fileSide) bool {
	return path.Ext(side.path) == ".lean" && strings.HasPrefix(side.mode, "100")
}

func (e *leanEnv) checkProofBlobs(ctx context.Context, read *repoRead, objects map[string]bool) error {
	if len(objects) == 0 {
		return nil
	}
	ids := make([]string, 0, len(objects))
	for id := range objects {
		if proofObjectID(id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for len(ids) > 0 {
		n, err := e.readProofBlobBatch(ctx, read.dir, ids, objects)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !gitCannotRead(err) || n == len(ids) {
			return err
		}
		slog.WarnContext(ctx, "merge proofs: cannot read changed blob", "repository", read.repo.name, "object", ids[n])
		ids = ids[n+1:]
	}
	return nil
}

func (e *leanEnv) readProofBlobBatch(ctx context.Context, dir string, ids []string, objects map[string]bool) (int, error) {
	cmd := e.git.gitCommand(ctx, dir, "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(strings.Join(ids, "\n") + "\n")
	procgroup.Prepare(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	defer func() { _ = stdout.Close() }()
	stream := bufio.NewReader(stdout)
	for i, id := range ids {
		valid, err := readProofBlob(stream, id)
		if err != nil {
			_ = stdout.Close()
			return i, errors.Join(fmt.Errorf("git cat-file: read object %s: %w", id, err), cmd.Wait())
		}
		objects[id] = valid
	}
	if _, err := stream.ReadByte(); !errors.Is(err, io.EOF) {
		_ = stdout.Close()
		return len(ids), errors.Join(errors.New("git cat-file: unexpected output after final object"), err, cmd.Wait())
	}
	return len(ids), cmd.Wait()
}

func readProofBlob(stream *bufio.Reader, id string) (bool, error) {
	header, err := stream.ReadSlice('\n')
	if err != nil {
		return false, err
	}
	fields := strings.Fields(string(header))
	if len(fields) == 2 && fields[0] == id && fields[1] == "missing" {
		return false, nil
	}
	if len(fields) != 3 || fields[0] != id {
		return false, errors.New("unexpected object header")
	}
	size, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || size < 0 {
		return false, errors.New("invalid object size")
	}
	var digest hash.Hash
	var dst io.Writer = io.Discard
	if fields[1] == "blob" {
		if len(id) == 40 {
			digest = sha1.New()
		} else {
			digest = sha256.New()
		}
		_, _ = fmt.Fprintf(digest, "blob %d\x00", size)
		dst = digest
	}
	if _, err := io.CopyN(dst, stream, size); err != nil {
		return false, err
	}
	if end, err := stream.ReadByte(); err != nil || end != '\n' {
		return false, errors.New("missing newline after object")
	}
	return digest != nil && hex.EncodeToString(digest.Sum(nil)) == id, nil
}

func proofSource(side fileSide, objects map[string]bool, results map[string]leanSide) leanSide {
	switch {
	case !isProofSource(side.path):
		return leanSide{}
	case path.Ext(side.path) == ".v":
		return leanSide{Reason: proofRocqNotRead}
	case !readableLeanSide(side):
		return leanSide{Reason: proofNotRegular}
	case !objects[side.blob]:
		return leanSide{Reason: proofLeanBlobUnreadable}
	}
	if result, ok := results[side.path]; ok {
		return result
	}
	return leanSide{Reason: leanEnvironmentUnavailable}
}
