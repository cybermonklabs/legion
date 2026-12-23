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

// pushPromisors are the promisor remotes of the clone a push is made from
// (Guard.promisorRemotes): none for a push of deletions alone, which reads nothing of the
// repository and runs no git for this; none where the push runs under GIT_NO_LAZY_FETCH, under
// which git fetches no object a read lacks (promisor-remote.c's fetch_objects), so the guard
// fetches none either; and none where the configuration cannot be read, which leaves every read
// to fetch what it lacks.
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

// prefetch fetches into a partial clone, with one git fetch from its promisor remotes, each blob
// the read of a push's records asks git for (Guard.pushRecords) that the clone lacks. Without it,
// git fetches each such blob alone as a read reaches it, one fetch from the promisor remote a
// blob, and 25 such fetches from GitHub took 121.1 s in one measured push. Guard.Push runs it
// before the shared check, whose reads of the push's files then find them too. read is what
// Guard.readPush read of the push; Guard.relistPush corrects its commits after the shared check.
//
// The blobs are listed with the read's own walk of the push (Guard.walkPush): each blob an
// update's tag chain ends at, the files of each tree one ends at, and the files of each commit the
// read reads (Guard.fileBlobs). The ones the clone lacks are found with one cat-file
// --batch-check that fetches nothing (Guard.lackedObjects), and fetched as git fetches an object a
// read lacks, all of them on one fetch's standard input (Guard.fetchObjects).
//
// It decides nothing but where the promisor stalls. The read that follows reads every object: it
// fetches a blob the prefetch did not, as it reads it, and a blob fetched that it does not read
// costs that blob's bytes alone. A partial clone that lacks none of the blobs fetches nothing. A
// listing that fails fetches nothing and says nothing, and the read then fetches each blob it
// lacks; where the walk or a merge's listing failed, the read fails the same way, as it runs them
// again. A fetch that fails writes one line (Guard.noteLine), and the read then fetches each blob
// it lacks. Only full object ids are fetched: a name a pre-push line hands the hook for a blob is
// the pushing session's own text, which git fetch would read as a refspec.
//
// Guard.Push runs it under a watch (Guard.watched), and where the watch ends ctx, as when the
// promisor takes the fetch and never answers, it answers the failure of the step the watch stopped,
// which refuses the push before the shared check runs: the shared check and the read would wait on
// the same promisor. It answers nil in every other case.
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

// promisorRemotes are the remotes git fetches an object a partial clone lacks from, in the order
// it tries them (promisor-remote.c's promisor_remote_init, git 2.47.3): each remote whose
// remote.<name>.promisor is true or that has a remote.<name>.partialclonefilter, in the order the
// configuration first names it, and last the one extensions.partialClone names. A name that
// begins with a slash is none, as git refuses it for a promisor (promisor_remote_new). None is a
// clone that is not partial. The configuration is read as Guard.pushConfiguration reads it, every
// scope down to the push's command line and without GIT_CONFIG (withoutConfigFile), since the git
// that fetches reads every scope; but git reads extensions.partialClone from the repository's own
// file alone (setup.c's read_repository_format), so it is read only where --show-scope calls it
// local. A remote git does not take for a promisor must not be named here: a fetch with a filter
// from it (Guard.fetchObjects) makes the clone partial, writing remote.<name>.promisor and
// remote.<name>.partialclonefilter to the repository's file.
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
		// git config --get-regexp exits 1 where no key matches.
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

// configTrue is whether value is true as git reads a boolean setting (config.c's
// git_parse_maybe_bool, then git_config_int): a key with no value at all, true, yes, on, or a
// number other than 0. A number git reads with a k, m or g suffix is not read so here; such a
// remote is then taken for no promisor, and a read fetches from it.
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

// fileBlobs adds to wanted each blob Guard.fileLines and Guard.mergeLines ask cat-file for of
// commits and trees, with no blob read: a merge's from the listing mergeLines reads
// (Guard.mergeFiles), the merge's file at each path it lists and each parent's file it is
// compared with; every other commit's from one diff-tree of them all against their parents, a
// root commit's against the tree that holds nothing; and each tree's from one diff-tree against
// the tree that holds nothing (Guard.diffBlobs).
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

// wantEntry adds to wanted the blobs a read of entry asks cat-file for (fileReader.read): its own
// and each one it is compared with, none where nothing of it is read.
func wantEntry(wanted map[string]bool, entry rawEntry) {
	if entry.ours == "" {
		return
	}
	wanted[entry.ours] = true
	for _, their := range entry.theirs {
		wanted[their.blob] = true
	}
}

// diffBlobs runs one git diff-tree with renames off and args after it,
//
//	git diff-tree -r --raw -z --no-renames <args>
//
// and adds to wanted, of each diff it writes, each blob Guard.fileLines asks cat-file for of the
// same diff with renames on (-M). An entry that neither adds nor removes a file is read as
// fileLines reads it (rawHead): a changed file's blob and the one it changes, and the blob of a
// file changed to a blob. A diff that adds a file can pair it with a file it removes as a rename,
// which fileLines reads both of, so where one adds a file that no file it removes pairs with by
// its blob, each blob of a file it removes that no file it adds pairs with is wanted too, and so
// is each unpaired added file's. A file added with the blob of one removed is a rename -M finds by
// the blob's id, and neither is read, where both are symbolic links or neither is: -M pairs no
// symbolic link with a regular file so (diffcore-rename.c's find_identical_files, git 2.47.3), and
// lists each as added or removed. Each diff of commits git reads on its standard input starts with
// the commit's id, which closes the diff before it.
func (g *Guard) diffBlobs(ctx context.Context, c child, wanted map[string]bool, args ...string) error {
	shape := errors.New("git diff-tree wrote an entry of a shape it does not write")
	// file is a file a diff adds or removes: its blob, and whether it is a symbolic link.
	type file struct {
		blob string
		link bool
	}
	// added and removed count, for the diff being read, the files it adds and removes.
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
				// The field's first two words are the modes rawMeta has read.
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

// lackedObjects are those of ids the clone does not hold, read with one cat-file --batch-check
// that fetches nothing (fetchesNothing), which answers "<id> missing" for each.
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

// fetchObjects fetches ids into the clone from the first of remotes that serves them, with the
// fetch git itself runs for the objects a read lacks (promisor-remote.c's fetch_objects, git
// 2.47.3), the ids on its standard input; a `--` puts the remote's name past the options. It
// answers each fetch's failure where every one failed.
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
