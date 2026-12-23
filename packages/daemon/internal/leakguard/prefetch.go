package leakguard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func (g *Guard) pushPromisors(ctx context.Context, req PushRequest) []string {
	if !req.addsObjects() {
		return nil
	}
	if configTrue(value(g.base(), "GIT_NO_LAZY_FETCH"), true) {
		return nil
	}
	remotes, err := g.promisorRemotes(ctx, req.Dir)
	if err != nil {
		return nil
	}
	return remotes
}

func (g *Guard) prefetch(ctx context.Context, req PushRequest, remotes []string, read *pushRead) error {
	stalled := func(err error) error {
		if stalledBy(ctx) > 0 {
			return err
		}
		return nil
	}
	wanted := map[string]bool{}
	var trees []string
	var commits []pushCommit
	err := g.walkPush(ctx, req, read.updates, read.held(), func(Record) error { return nil }, pushReader{
		blob: func(blob string) error {
			wanted[blob] = true
			return nil
		},
		tree: func(tree string) error {
			trees = append(trees, tree)
			return nil
		},
		commit: func(commit pushCommit) error {
			commits = append(commits, commit)
			return nil
		},
	})
	if err != nil {
		return stalled(err)
	}
	if err := g.fileBlobs(ctx, req.Dir, commits, trees, wanted); err != nil {
		return stalled(err)
	}
	ids := slices.Sorted(maps.Keys(wanted))
	ids = slices.DeleteFunc(ids, func(id string) bool { return !commitid.Valid(id) })
	if len(ids) == 0 {
		return nil
	}
	lacked, err := g.lackedObjects(ctx, req.Dir, ids)
	if err != nil || len(lacked) == 0 {
		return stalled(err)
	}
	if err := g.fetchObjects(ctx, req.Dir, remotes, lacked); err != nil {
		if stalledBy(ctx) > 0 {
			return err
		}
		g.noteLine(ctx, req, fmt.Sprintf("the %d blobs the push is read from that this partial clone lacks were not fetched together, so the guard's reads fetch each as they read it, and the shared check fetches what its reads lack itself", len(lacked)), err)
	}
	return nil
}

func (g *Guard) promisorRemotes(ctx context.Context, dir string) ([]string, error) {
	var stderr strings.Builder
	status, out, err := g.run(ctx, child{
		argv:    gitArgv("config", "-z", "--show-scope", "--get-regexp", `^(extensions\.partialclone|remote\..+\.(promisor|partialclonefilter))$`),
		dir:     dir,
		inherit: withoutConfigFile,
		stderr:  &stderr,
	})
	switch {
	case err != nil:
		return nil, procgroup.Said(err, gitSaid(stderr.String()))
	case status == 1:
		return nil, nil
	case status != 0:
		return nil, gitExited("git config", status, stderr.String())
	}
	var remotes []string
	partialClone := ""
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	if len(fields)%2 != 0 {
		return nil, errors.New("git config wrote an entry without its scope")
	}
	for i := 0; i < len(fields); i += 2 {
		scope, entry := fields[i], fields[i+1]
		name, value, valued := strings.Cut(entry, "\n")
		if name == "extensions.partialclone" {
			if scope == "local" {
				partialClone = value
			}
			continue
		}
		key, _, _ := keyParts(name)
		if key.subsection == "" || strings.HasPrefix(key.subsection, "/") || slices.Contains(remotes, key.subsection) {
			continue
		}
		if key.variable == "partialclonefilter" || configTrue(value, valued) {
			remotes = append(remotes, key.subsection)
		}
	}
	if partialClone != "" && !strings.HasPrefix(partialClone, "/") {
		remotes = append(slices.DeleteFunc(remotes, func(remote string) bool { return remote == partialClone }), partialClone)
	}
	return remotes, nil
}

func configTrue(value string, valued bool) bool {
	if !valued {
		return true
	}
	switch strings.ToLower(value) {
	case "true", "yes", "on":
		return true
	}
	number, err := strconv.ParseInt(value, 0, 64)
	return err == nil && number != 0
}

func (g *Guard) fileBlobs(ctx context.Context, dir string, commits []pushCommit, trees []string, wanted map[string]bool) error {
	var others strings.Builder
	for _, commit := range commits {
		if len(commit.parents) < 2 {
			others.WriteString(commit.id)
			others.WriteByte('\n')
			continue
		}
		files, err := g.mergeFiles(ctx, dir, commit.id, commit.parents)
		if err != nil {
			return err
		}
		for _, file := range files {
			wantEntry(wanted, file.entry)
		}
	}
	if others.Len() > 0 {
		if err := g.diffBlobs(ctx, child{dir: dir, stdin: strings.NewReader(others.String())}, wanted, "--stdin", "--root"); err != nil {
			return err
		}
	}
	for _, tree := range trees {
		if err := g.diffBlobs(ctx, child{dir: dir}, wanted, emptyTree(tree), tree); err != nil {
			return err
		}
	}
	return nil
}

func wantEntry(wanted map[string]bool, entry rawEntry) {
	if entry.ours == "" {
		return
	}
	wanted[entry.ours] = true
	for _, their := range entry.theirs {
		wanted[their.blob] = true
	}
}

func (g *Guard) diffBlobs(ctx context.Context, c child, wanted map[string]bool, args ...string) error {
	shape := errors.New("git diff-tree wrote an entry of a shape it does not write")
	type file struct {
		blob string
		link bool
	}
	added, removed := map[file]int{}, map[file]int{}
	end := func() {
		unpaired := false
		for f, n := range added {
			if n > removed[f] {
				wanted[f.blob] = true
				unpaired = true
			}
		}
		if unpaired {
			for f, n := range removed {
				if n > added[f] {
					wanted[f.blob] = true
				}
			}
		}
		clear(added)
		clear(removed)
	}
	var meta, theirs, ours string
	var theirLink, ourLink bool
	var status byte
	head := false
	_, err := g.gitFed(ctx, c, func(out io.Reader) error {
		return eachField(out, 0, func(field []byte) error {
			field, ended := bytes.CutSuffix(field, []byte{0})
			switch {
			case !ended || len(field) == 0:
				return shape
			case !head && field[0] != ':':
				end()
				return nil
			case !head:
				var ok bool
				meta = string(field)
				if theirs, ours, status, ok = rawMeta(meta); !ok {
					return shape
				}
				modes := strings.Fields(meta[1:])
				theirLink, ourLink = linkMode(modes[0]), linkMode(modes[1])
				head = true
				return nil
			}
			head = false
			switch status {
			case 'A':
				if ours != "" {
					added[file{ours, ourLink}]++
				}
			case 'D':
				if theirs != "" {
					removed[file{theirs, theirLink}]++
				}
			default:
				entry, _, _ := rawHead(meta, "")
				wantEntry(wanted, entry)
			}
			return nil
		})
	}, append([]string{"diff-tree", "-r", "--raw", "-z", "--no-renames"}, args...)...)
	if err == nil && head {
		err = shape
	}
	end()
	return err
}

func (g *Guard) lackedObjects(ctx context.Context, dir string, ids []string) ([]string, error) {
	out, err := g.gitFed(ctx, child{dir: dir, env: fetchesNothing, stdin: strings.NewReader(strings.Join(ids, "\n") + "\n")}, nil,
		"cat-file", "--batch-check=%(objectname)")
	if err != nil {
		return nil, err
	}
	var lacked []string
	for line := range strings.Lines(out) {
		if id, ok := strings.CutSuffix(strings.TrimSuffix(line, "\n"), " missing"); ok {
			lacked = append(lacked, id)
		}
	}
	return lacked, nil
}

func (g *Guard) fetchObjects(ctx context.Context, dir string, remotes, ids []string) error {
	asked := strings.Join(ids, "\n") + "\n"
	var failed []error
	for _, remote := range remotes {
		_, err := g.gitFed(ctx, child{dir: dir, stdin: strings.NewReader(asked)}, nil,
			"-c", "fetch.negotiationAlgorithm=noop", "fetch", "--no-tags", "--no-write-fetch-head",
			"--recurse-submodules=no", "--filter=blob:none", "--stdin", "--", remote)
		if err == nil {
			return nil
		}
		failed = append(failed, fmt.Errorf("from %s: %w", shownText(remote), err))
		if ctx.Err() != nil {
			break
		}
	}
	return errors.Join(failed...)
}
