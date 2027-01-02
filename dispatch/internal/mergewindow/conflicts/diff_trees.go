package conflicts

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
)

type renameKey struct {
	base, change string
}

type changeDiffKey struct {
	parent, change string
}

type diffSummary struct {
	eligible bool
	entries  []diffTreeEntry
	dirs     map[string]bool
}

type protSummary struct {
	eligible   bool
	side2Paths map[string]bool
	side2Dirs  map[string]bool
}

func (g *gitRunner) readRenames(ctx context.Context, base, change string) (map[string]string, error) {
	out, err := g.run(ctx, nil, "diff", "--find-renames", "--name-status", "-z", "--end-of-options", base, change, "--")
	if err != nil {
		return nil, err
	}
	fields := bytes.Split(out, []byte{0})
	renamed := make(map[string]string)
	for i := 0; i < len(fields) && len(fields[i]) > 0; {
		status := fields[i][0]
		i++
		if i >= len(fields) {
			return nil, fmt.Errorf("git diff returned an unread path")
		}
		old := string(fields[i])
		i++
		if status == 'R' || status == 'C' {
			if i >= len(fields) {
				return nil, fmt.Errorf("git diff returned an unread rename")
			}
			if status == 'R' {
				renamed[string(fields[i])] = old
			}
			i++
		}
	}
	return renamed, nil
}

func (r *repository) readRenames(ctx context.Context, g *gitRunner, base, change string) (map[string]string, error) {
	key := renameKey{base: base, change: change}
	return r.renames.get(ctx, key, func() (map[string]string, error) {
		return g.readRenames(ctx, base, change)
	})
}

type diffTreeEntry struct {
	path    string
	oldMode string
	newMode string
	oldOID  string
	newOID  string
	status  byte
}

func isBlobMode(mode string) bool {
	return isPlainFileMode(mode) || mode == "120000"
}

func isPlainFileMode(mode string) bool {
	return mode == "100644" || mode == "100755"
}

func addAncestorDirs(dst map[string]bool, path string) {
	for i := range len(path) {
		if path[i] == '/' {
			dst[path[:i]] = true
		}
	}
}

func parseDiffTreeRaw(out []byte) ([]diffTreeEntry, error) {
	if len(out) == 0 {
		return nil, nil
	}
	if out[len(out)-1] != 0 {
		return nil, fmt.Errorf("git diff-tree output missing NUL terminator")
	}
	fields := bytes.Split(out[:len(out)-1], []byte{0})
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("git diff-tree returned an odd number of fields")
	}
	entries := make([]diffTreeEntry, 0, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		meta := fields[i]
		if len(meta) == 0 || meta[0] != ':' {
			return nil, fmt.Errorf("git diff-tree returned an unread header")
		}
		parts := bytes.Fields(meta[1:])
		if len(parts) != 5 {
			return nil, fmt.Errorf("git diff-tree returned an unread header")
		}
		oldOID, newOID := string(parts[2]), string(parts[3])
		if !commitid.Valid(oldOID) || !commitid.Valid(newOID) || len(parts[4]) == 0 {
			return nil, fmt.Errorf("git diff-tree returned an unread header")
		}
		if parts[4][0] == 'R' || parts[4][0] == 'C' {
			return nil, fmt.Errorf("git diff-tree returned an unexpected rename/copy status")
		}
		if len(fields[i+1]) == 0 {
			return nil, fmt.Errorf("git diff-tree returned an empty path")
		}
		entries = append(entries, diffTreeEntry{
			oldMode: string(parts[0]),
			newMode: string(parts[1]),
			oldOID:  oldOID,
			newOID:  newOID,
			status:  parts[4][0],
			path:    string(fields[i+1]),
		})
	}
	return entries, nil
}

func (g *gitRunner) diffTreeRaw(ctx context.Context, oldTree, newTree string) ([]diffTreeEntry, error) {
	if oldTree == newTree {
		return nil, nil
	}
	out, err := g.run(ctx, nil, "diff-tree", "-r", "--no-renames", "--raw", "--no-abbrev", "-z", "--end-of-options", oldTree, newTree, "--")
	if err != nil {
		return nil, err
	}
	return parseDiffTreeRaw(out)
}

func (g *gitRunner) diffTreeRawBatch(ctx context.Context, pairs [][2]string) ([][]diffTreeEntry, error) {
	results := make([][]diffTreeEntry, len(pairs))
	var asked []int
	var stdin bytes.Buffer
	for k, p := range pairs {
		if p[0] == p[1] {
			continue
		}
		if !commitid.Valid(p[0]) || !commitid.Valid(p[1]) {
			return nil, fmt.Errorf("git diff-tree --stdin given a tree that is not an object name")
		}
		asked = append(asked, k)
		stdin.WriteString(p[0])
		stdin.WriteByte(' ')
		stdin.WriteString(p[1])
		stdin.WriteByte('\n')
	}
	if len(asked) == 0 {
		return results, nil
	}
	out, err := g.run(ctx, stdin.Bytes(), "diff-tree", "-r", "--no-renames", "--raw", "--no-abbrev", "-z", "--stdin")
	if err != nil {
		return nil, err
	}
	headers := make([]string, len(asked))
	for i, k := range asked {
		headers[i] = pairs[k][0] + " " + pairs[k][1]
	}
	parsed, err := parseDiffTreeRawStdin(out, headers)
	if err != nil {
		return nil, err
	}
	for i, k := range asked {
		results[k] = parsed[i]
	}
	return results, nil
}

func parseDiffTreeRawStdin(out []byte, headers []string) ([][]diffTreeEntry, error) {
	results := make([][]diffTreeEntry, len(headers))
	rest := out
	for i, header := range headers {
		line, after, ok := bytes.Cut(rest, []byte{'\n'})
		if !ok || string(line) != header {
			return nil, fmt.Errorf("git diff-tree --stdin returned an unexpected pair line")
		}
		rest = after
		end := 0
		for end < len(rest) && rest[end] == ':' {
			meta := bytes.IndexByte(rest[end:], 0)
			if meta < 0 {
				return nil, fmt.Errorf("git diff-tree output missing NUL terminator")
			}
			name := bytes.IndexByte(rest[end+meta+1:], 0)
			if name < 0 {
				return nil, fmt.Errorf("git diff-tree output missing NUL terminator")
			}
			end += meta + 1 + name + 1
		}
		entries, err := parseDiffTreeRaw(rest[:end])
		if err != nil {
			return nil, err
		}
		results[i] = entries
		rest = rest[end:]
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("git diff-tree --stdin returned unexpected trailing bytes")
	}
	return results, nil
}

func hasDisallowedStatus(entries []diffTreeEntry) bool {
	for _, e := range entries {
		if e.status != 'A' && e.status != 'M' && e.status != 'T' {
			return true
		}
	}
	return false
}

func (r *repository) changeDiff(ctx context.Context, g *gitRunner, parent, change string) (*diffSummary, error) {
	key := changeDiffKey{parent: parent, change: change}
	return r.changeDiffs.get(ctx, key, func() (*diffSummary, error) {
		entries, err := g.diffTreeRaw(ctx, parent, change)
		if err != nil {
			return nil, err
		}
		summary := &diffSummary{eligible: true, entries: entries, dirs: make(map[string]bool)}
		for _, e := range entries {
			addAncestorDirs(summary.dirs, e.path)
			if base := path.Base(e.path); base == ".gitattributes" || base == ".gitmodules" {
				summary.eligible = false
			}
			switch e.status {
			case 'M':
				if e.oldMode != e.newMode || !isPlainFileMode(e.oldMode) {
					summary.eligible = false
				}
			case 'A':
				if !isPlainFileMode(e.newMode) {
					summary.eligible = false
				}
			default:
				summary.eligible = false
			}
		}
		return summary, nil
	})
}

func (r *repository) protSummary(ctx context.Context, g *gitRunner, parent, protected string) (*protSummary, error) {
	key := beforeKey{parent: parent, protected: protected}
	return r.protMeta.get(ctx, key, func() (*protSummary, error) {
		out, err := g.run(ctx, nil, "merge-base", "--all", "--", parent, protected)
		if err != nil {
			if ExitedOne(err) {
				return &protSummary{eligible: false}, nil
			}
			return nil, err
		}
		mbs := strings.Fields(strings.TrimSpace(string(out)))
		if len(mbs) != 1 || !commitid.Valid(mbs[0]) {
			return &protSummary{eligible: false}, nil
		}
		mb := mbs[0]

		dr, err := g.diffTreeRaw(ctx, mb, protected)
		if err != nil {
			return nil, err
		}
		if hasDisallowedStatus(dr) {
			return &protSummary{eligible: false}, nil
		}

		dp, err := g.diffTreeRaw(ctx, mb, parent)
		if err != nil {
			return nil, err
		}
		if hasDisallowedStatus(dp) {
			return &protSummary{eligible: false}, nil
		}

		b, err := r.beforeStep(ctx, g, parent, protected)
		if err != nil {
			return nil, err
		}
		bdiff, err := g.diffTreeRaw(ctx, parent, b.before.tree)
		if err != nil {
			return nil, err
		}
		if hasDisallowedStatus(bdiff) {
			return &protSummary{eligible: false}, nil
		}

		side2Paths := make(map[string]bool, len(dr)+len(bdiff)+len(b.before.paths))
		for _, e := range dr {
			side2Paths[e.path] = true
		}
		for _, e := range bdiff {
			side2Paths[e.path] = true
		}
		for p := range b.before.paths {
			side2Paths[p] = true
		}
		for _, p := range normalNames(b.before.paths) {
			side2Paths[p] = true
		}
		side2Dirs := make(map[string]bool)
		for p := range side2Paths {
			addAncestorDirs(side2Dirs, p)
		}

		return &protSummary{
			eligible:   true,
			side2Paths: side2Paths,
			side2Dirs:  side2Dirs,
		}, nil
	})
}

func canShortCircuitClean(cd *diffSummary, ps *protSummary) bool {
	if !ps.eligible {
		return false
	}
	for _, e := range cd.entries {
		if ps.side2Paths[e.path] || ps.side2Dirs[e.path] {
			return false
		}
	}
	for d := range cd.dirs {
		if ps.side2Paths[d] {
			return false
		}
	}
	return true
}
