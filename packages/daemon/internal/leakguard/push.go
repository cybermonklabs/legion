package leakguard

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

var gitCommonPins = []string{
	"-c", "core.quotePath=false",
	"-c", "core.hooksPath=/dev/null",
	"-c", "core.fsmonitor=false",
	"-c", "i18n.logOutputEncoding=UTF-8",
}

var gitPins = append([]string{"--no-replace-objects"}, gitCommonPins...)

func gitArgv(args ...string) []string {
	return append(append([]string{"git"}, gitPins...), args...)
}

type Update struct {
	LocalRef  string
	LocalSHA  string
	RemoteRef string
	RemoteSHA string
}

func (u Update) Line() string {
	return strings.Join([]string{u.LocalRef, u.LocalSHA, u.RemoteRef, u.RemoteSHA}, " ")
}

func (u Update) ref() string {
	if u.RemoteRef != "" {
		return u.RemoteRef
	}
	return u.LocalRef
}

func (u Update) deletion() bool {
	return u.LocalSHA == "" || zeroSHA(u.LocalSHA)
}

func (r PushRequest) addsObjects() bool {
	return slices.ContainsFunc(r.Updates, func(update Update) bool { return !update.deletion() })
}

func ParseUpdates(r io.Reader) ([]Update, error) {
	var updates []Update
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 4 {
			return nil, fmt.Errorf("a pre-push line holds %d fields, not the four git writes", len(fields))
		}
		updates = append(updates, Update{LocalRef: fields[0], LocalSHA: fields[1], RemoteRef: fields[2], RemoteSHA: fields[3]})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return updates, nil
}

type PushRequest struct {
	Dir     string
	Remote  string
	URL     string
	Updates []Update
}

func PushName(remote string) string {
	if remote == "" {
		return "the push"
	}
	return "the push to " + shownText(remote)
}

func (g *Guard) Push(ctx context.Context, req PushRequest) error {
	what := PushName(req.Remote)
	check, err := g.sharedCheck(what)
	if err != nil {
		return err
	}
	defer check.remove()
	rules, rulesErr := g.rules(what)
	plan := sync.OnceValues(func() (*pushRead, error) { return g.planPush(ctx, req, what) })
	var remotes []string
	if rulesErr == nil && rules != nil {
		if remotes = g.pushPromisors(ctx, req); len(remotes) > 0 {
			read, err := plan()
			if err != nil {
				return err
			}
			if read != nil {
				if err := g.watched(ctx, req, func(reading context.Context) error {
					return g.prefetch(reading, req, remotes, read)
				}); err != nil {
					return &SetupFailure{What: what, Why: pushReadFailed, Err: err}
				}
			}
		}
	}
	if check.path != "" {
		var lines strings.Builder
		for _, update := range req.Updates {
			lines.WriteString(update.Line())
			lines.WriteString("\n")
		}
		if err := g.shared(ctx, what, child{
			argv:  []string{"bash", check.path, req.Remote, req.URL},
			dir:   req.Dir,
			stdin: strings.NewReader(lines.String()),
		}); err != nil {
			return err
		}
	}
	if rulesErr != nil {
		return rulesErr
	}
	if rules == nil {
		return nil
	}
	read, err := plan()
	if err != nil {
		return err
	}
	if read == nil {
		return nil
	}
	if len(remotes) > 0 {
		if err := g.relistPush(ctx, req, read); err != nil {
			return &SetupFailure{What: what, Why: pushReadFailed, Err: err}
		}
	}
	pass := rules.newPass(ctx)
	if err := g.readRecords(ctx, req, read, pass.add); err != nil && pass.err == nil {
		return &SetupFailure{What: what, Why: pushReadFailed, Err: err}
	}
	return pass.end(what)
}

func (g *Guard) planPush(ctx context.Context, req PushRequest, what string) (*pushRead, error) {
	slug := RepoFromURL(req.URL)
	public, err := g.scanThrough(ctx, what, slug)
	if err != nil || !public {
		return nil, err
	}
	return g.readPush(ctx, req, what, slug)
}

type pushRead struct {
	missing   []string
	not       string
	objects   []string
	updates   [][]pushCommit
	inventory bool
}

func (r *pushRead) held() map[string]bool {
	held := make(map[string]bool, len(r.objects))
	for _, object := range r.objects {
		held[object] = true
	}
	return held
}

func (g *Guard) readPush(ctx context.Context, req PushRequest, what, slug string) (*pushRead, error) {
	read := &pushRead{}
	var parent parentHistory
	var destination parentHistory
	if req.addsObjects() {
		tips, fetchable, err := g.advertised(ctx, req)
		if err != nil {
			return nil, &SetupFailure{What: what, Why: "the destination's refs could not be read", Err: err}
		}
		var refs parentRefs
		if slug != "" {
			refs = g.readParentRefs(ctx, req, slug)
		}
		if len(tips) > 0 || len(refs.ids) > 0 {
			read.inventory, err = g.preferTipInventory(ctx, req.Dir)
			if err != nil {
				return nil, &SetupFailure{What: what, Why: pushReadFailed, Err: err}
			}
		}
		var unseen map[string]struct{}
		if read.inventory {
			unseen, err = g.missingFromInventory(ctx, req.Dir, tips, refs.ids)
			if err != nil {
				return nil, &SetupFailure{What: what, Why: pushReadFailed, Err: err}
			}
		}
		read.not, read.objects, read.missing, err = g.verifyLocalTips(ctx, req.Dir, tips, unseen)
		if err != nil {
			return nil, &SetupFailure{What: what, Why: "the destination's refs could not be read", Err: err}
		}
		// A push to a large forge lacks most advertised tips. Fetch only the
		// default branch and the branches updated by this push; a failure to
		// verify any other missing tip must not hide a new commit.
		var missing []string
		for _, id := range read.missing {
			if fetchable[id] {
				missing = append(missing, id)
			}
		}
		if len(missing) > 0 {
			scratch, not, err := g.missingDestinationHistory(ctx, req, missing)
			if scratch != "" {
				defer g.removeParentScratch(ctx, req, scratch)
			}
			if err != nil {
				g.noteLine(ctx, req, "the destination's missing branch tips could not be fetched; only tips present locally count as held", err)
			} else {
				destination.scratch, destination.not = scratch, not
				destination.env = g.historyObjects(scratch)
			}
		}
		if slug != "" {
			parent = g.readParent(ctx, req, refs, unseen)
			if parent.scratch != "" {
				defer g.removeParentScratch(ctx, req, parent.scratch)
			}
		}
	}
	not := read.not + destination.not
	fallback := parentHistory{env: destination.env}
	if destination.scratch != "" {
		parent.env = g.historyObjects(parent.scratch, destination.scratch)
	}
	updates, err := g.pushCommits(ctx, req, not, parent)
	var walk *parentWalkError
	switch {
	case errors.As(err, &walk):
		g.parentWarning(ctx, req, "the push is read as at main", errors.Join(parent.readErr, err))
		updates, err = g.pushCommits(ctx, req, not, fallback)
	case parent.readErr != nil:
		g.parentWarning(ctx, req, parent.consequence, parent.readErr)
	}
	if err != nil {
		return nil, &SetupFailure{What: what, Why: pushReadFailed, Err: err}
	}
	read.updates = updates
	return read, nil
}

func (g *Guard) relistPush(ctx context.Context, req PushRequest, read *pushRead) error {
	if len(read.missing) == 0 {
		return nil
	}
	var unseen map[string]struct{}
	if read.inventory && len(read.missing) >= inventoryRelistThreshold {
		var err error
		unseen, err = g.missingFromInventory(ctx, req.Dir, read.missing)
		if err != nil {
			return err
		}
	}
	newNot, objects, _, err := g.verifyLocalTips(ctx, req.Dir, read.missing, unseen)
	if err != nil {
		return err
	}
	read.objects = append(read.objects, objects...)
	if newNot == "" {
		return nil
	}
	not := read.not + newNot
	for i, update := range req.Updates {
		if update.deletion() || len(read.updates[i]) == 0 {
			continue
		}
		first := make(map[string]bool, len(read.updates[i]))
		for _, commit := range read.updates[i] {
			first[commit.id] = true
		}
		var frontier strings.Builder
		for _, commit := range read.updates[i] {
			for _, parent := range commit.parents {
				if !first[parent] {
					frontier.WriteString("^" + parent + "\n")
				}
			}
		}
		listed, err := g.commits(ctx, req, not+frontier.String(), update, parentHistory{})
		if err != nil {
			return err
		}
		read.updates[i] = slices.DeleteFunc(listed, func(commit pushCommit) bool { return !first[commit.id] })
	}
	read.not = not
	return nil
}

const pushReadFailed = "what the push adds could not be read"

func (g *Guard) RecheckPushRefs(ctx context.Context, req PushRequest) error {
	what := PushName(req.Remote)
	for _, update := range req.Updates {
		if update.deletion() {
			continue
		}
		now, err := g.pushSourceObject(ctx, req.Dir, update.LocalRef)
		if err != nil {
			return &SetupFailure{What: what, Why: "the source ref " + shownText(update.LocalRef) + " could not be reread", Err: err}
		}
		if now != update.LocalSHA {
			return &Refusal{What: what, By: byMovedRef, Lines: []string{
				fmt.Sprintf("%s was %s and now names %s; nothing was sent; push again", shownText(update.LocalRef), update.LocalSHA, now),
			}}
		}
	}
	return nil
}

func (g *Guard) pushSourceObject(ctx context.Context, dir, source string) (string, error) {
	strong := []string{source, "refs/" + source, "refs/tags/" + source, "refs/heads/" + source}
	weak := []string{"refs/remotes/" + source, "refs/remotes/" + source + "/HEAD"}
	out, err := g.gitPushSource(ctx, dir, slices.Concat([]string{"for-each-ref", "--format=%(objectname) %(refname)", "--"}, strong, weak)...)
	if err != nil {
		return "", err
	}
	var strongObjects, weakObjects []string
	for line := range strings.Lines(out) {
		object, ref, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if below, ok := strings.CutPrefix(ref, "refs/"); !ok || !strings.Contains(below, "/") {
			continue
		}
		switch {
		case slices.Contains(strong, ref):
			strongObjects = append(strongObjects, object)
		case slices.Contains(weak, ref):
			weakObjects = append(weakObjects, object)
		}
	}
	matched := strongObjects
	if len(matched) == 0 {
		matched = weakObjects
	}
	switch len(matched) {
	case 0:
		object, err := g.gitPushSource(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", source)
		return strings.TrimSpace(object), err
	case 1:
		return matched[0], nil
	}
	return "", fmt.Errorf("the source matches more than one ref")
}

func (g *Guard) pushRecords(ctx context.Context, req PushRequest, read *pushRead, emit func(Record) error) (err error) {
	var batch *blobBatch
	defer func() {
		if batch != nil {
			err = batch.close(err)
		}
	}()
	start := func() error {
		if batch != nil {
			return nil
		}
		started, err := g.startGit(ctx, req.Dir, "cat-file", "--batch")
		if err != nil {
			return err
		}
		batch = &blobBatch{gitBatch: started}
		return nil
	}
	return g.walkPush(ctx, req, read.updates, read.held(), emit, pushReader{
		blob: func(blob string) error {
			if err := start(); err != nil {
				return err
			}
			return g.blobRecords(batch, blob, emit)
		},
		tree: func(tree string) error {
			return g.treeRecords(ctx, req.Dir, tree, emit)
		},
		commit: func(commit pushCommit) error {
			if err := start(); err != nil {
				return err
			}
			return g.commitRecords(ctx, req.Dir, commit.id, batch, emit)
		},
	})
}

type pushReader struct {
	blob, tree func(object string) error
	commit     func(commit pushCommit) error
}

func (g *Guard) walkPush(ctx context.Context, req PushRequest, updates [][]pushCommit, read map[string]bool, emit func(Record) error, reader pushReader) error {
	for i, update := range req.Updates {
		if ref := update.ref(); ref != "" {
			if err := emit(RefRecord(ref)); err != nil {
				return err
			}
		}
		if update.deletion() {
			continue
		}
		kind, object, err := g.tagRecords(ctx, req.Dir, update.LocalSHA, read, emit)
		if err != nil {
			return err
		}
		switch kind {
		case "blob":
			read[object] = true
			if err := reader.blob(object); err != nil {
				return err
			}
			continue
		case "tree":
			read[object] = true
			if err := reader.tree(object); err != nil {
				return err
			}
			continue
		}
		for _, commit := range updates[i] {
			if read[commit.id] {
				continue
			}
			read[commit.id] = true
			if err := reader.commit(commit); err != nil {
				return err
			}
		}
	}
	return nil
}

type pushCommit struct {
	id      string
	parents []string
}

func (g *Guard) pushCommits(ctx context.Context, req PushRequest, not string, parent parentHistory) ([][]pushCommit, error) {
	updates := make([][]pushCommit, len(req.Updates))
	for i, update := range req.Updates {
		if update.deletion() {
			continue
		}
		commits, err := g.commits(ctx, req, not, update, parent)
		if err != nil {
			return nil, err
		}
		updates[i] = commits
	}
	return updates, nil
}

type parentWalkError struct{ err error }

func (e *parentWalkError) Error() string {
	return "git rev-list with the parent's tips: " + e.err.Error()
}

func (e *parentWalkError) Unwrap() error { return e.err }

func (g *Guard) pushConfiguration(ctx context.Context, dir string) (string, error) {
	var stderr strings.Builder
	status, out, err := g.run(ctx, child{
		argv:    gitArgv("config", "-z", "--list"),
		dir:     dir,
		inherit: withoutConfigFile,
		stderr:  &stderr,
	})
	if err != nil {
		return "", procgroup.Said(err, gitSaid(stderr.String()))
	}
	if status != 0 {
		return "", gitExited("git config", status, stderr.String())
	}
	return out, nil
}

const configFileVar = "GIT_CONFIG"

func withoutConfigFile([]string) func(name, value string) bool {
	return func(name, _ string) bool { return name != configFileVar }
}

func (g *Guard) commits(ctx context.Context, req PushRequest, not string, update Update, parent parentHistory) ([]pushCommit, error) {
	fed := update.LocalSHA + "\n"
	has, err := g.holds(ctx, req.Dir, update.RemoteSHA)
	if err != nil {
		return nil, err
	}
	if has {
		fed += "^" + update.RemoteSHA + "\n"
	}
	out, err := g.gitFed(ctx, child{
		dir:   req.Dir,
		env:   parent.env,
		stdin: io.MultiReader(strings.NewReader(fed), strings.NewReader(not), strings.NewReader(parent.not)),
	}, nil, "rev-list", "--reverse", "--parents", "--stdin")
	if err != nil {
		if parent.not != "" {
			return nil, &parentWalkError{err}
		}
		return nil, err
	}
	var commits []pushCommit
	for line := range strings.Lines(out) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) == 1 {
			if err := g.shallowFloor(ctx, req, fields[0]); err != nil {
				return nil, err
			}
		}
		commits = append(commits, pushCommit{id: fields[0], parents: fields[1:]})
	}
	return commits, nil
}

func (g *Guard) shallowFloor(ctx context.Context, req PushRequest, commit string) error {
	object, err := g.git(ctx, req.Dir, "cat-file", "commit", commit)
	if err != nil {
		return err
	}
	header, _, _ := strings.Cut(object, "\n\n")
	if !strings.HasPrefix(header, "parent ") && !strings.Contains(header, "\nparent ") {
		return nil
	}
	remotes, err := g.git(ctx, req.Dir, "remote")
	if err != nil {
		return err
	}
	from := redact.URLCredentials(req.URL)
	if slices.Contains(strings.Fields(remotes), req.Remote) {
		from = req.Remote
	}
	fetch := strings.TrimSpace("git fetch --unshallow " + from)
	return fmt.Errorf("commit %s is a shallow commit of this repository, which holds none of its parents, so which of the commits beneath it the destination holds cannot be read; `%s` fetches them, and the push can then be made again", short(commit), fetch)
}

func (g *Guard) holds(ctx context.Context, dir, sha string) (bool, error) {
	if sha == "" || zeroSHA(sha) {
		return false, nil
	}
	status, _, err := g.run(ctx, child{argv: gitArgv("cat-file", "-e", sha+"^{commit}"), dir: dir, env: fetchesNothing})
	if err != nil {
		return false, err
	}
	return status == 0, nil
}

func zeroSHA(sha string) bool {
	return sha != "" && strings.Trim(sha, "0") == ""
}

func (g *Guard) commitRecords(ctx context.Context, dir, commit string, batch *blobBatch, emit func(Record) error) error {
	parts, err := g.commitFields(ctx, dir, commit)
	if err != nil {
		return err
	}
	object, err := batch.object(commit, "commit")
	if err != nil {
		return fmt.Errorf("commit %s could not be read: %w", short(commit), err)
	}
	headers, _, _ := bytes.Cut(object, []byte("\n\n"))
	parents := strings.Fields(parts[3])
	label := "commit " + short(commit)
	for _, record := range []Record{
		{Label: label + " author", Text: parts[1]},
		{Label: label + " committer", Text: parts[2]},
	} {
		if err := emit(record); err != nil {
			return err
		}
	}
	for name, value := range objectHeaders(string(headers)) {
		if (name == "tree" || name == "parent") && commitid.Valid(value) ||
			name == "author" && identityLine(value, parts[1]) ||
			name == "committer" && identityLine(value, parts[2]) {
			continue
		}
		if err := emit(headerRecord(label, name, value, commitHeaders)); err != nil {
			return err
		}
	}
	if err := emit(Record{Label: label + " message", Text: parts[4]}); err != nil {
		return err
	}
	if len(parents) > 1 {
		return g.mergeLines(ctx, dir, commit, parents, emit)
	}
	return g.fileLines(ctx, dir, "commit", commit, len(parents), emit)
}

func (g *Guard) commitFields(ctx context.Context, dir, commit string) ([]string, error) {
	const separator = "%x00"
	out, err := g.git(ctx, dir, "show", "--no-patch", "--no-renames", "--no-color",
		"--format="+separator+"%an <%ae>"+separator+"%cn <%ce>"+separator+"%P"+separator+"%B"+separator, commit)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(out, "\x00")
	if len(parts) < 5 {
		return nil, fmt.Errorf("git show %s answered no identity, parents and message", short(commit))
	}
	return parts, nil
}

func eachField(r io.Reader, delim byte, fn func(field []byte) error) error {
	in := bufio.NewReaderSize(r, 64<<10)
	var long []byte
	for {
		chunk, err := in.ReadSlice(delim)
		if errors.Is(err, bufio.ErrBufferFull) {
			long = append(long, chunk...)
			continue
		}
		field := chunk
		if len(long) > 0 {
			long = append(long, chunk...)
			field = long
		}
		if len(field) > 0 {
			if err := fn(field); err != nil {
				return err
			}
		}
		long = nil
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func short(commit string) string {
	return commit[:min(len(commit), 7)]
}

func (g *Guard) git(ctx context.Context, dir string, args ...string) (string, error) {
	return g.gitWith(ctx, dir, nil, args...)
}

var prepushRefReadBound = 5 * time.Second

func init() {
	programbound.Register(&prepushRefReadBound)
}

func (g *Guard) DefaultBranchRef(ctx context.Context, dir, remote string, sameRepository func(url string) bool) (string, error) {
	bound := programbound.Of(&prepushRefReadBound)
	bounded, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	notRead := func(err error) error {
		if ctx.Err() == nil && errors.Is(bounded.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("the default branch's remote-tracking ref was not read within %d s", wholeSeconds(bound))
		}
		return fmt.Errorf("the default branch's remote-tracking ref could not be read: %w", err)
	}
	out, err := g.git(bounded, dir, "remote")
	if err != nil {
		return "", notRead(err)
	}
	names := strings.Fields(out)
	if slices.Contains(names, remote) {
		return "refs/remotes/" + remote + "/HEAD", nil
	}
	for _, name := range names {
		url, err := g.git(bounded, dir, "remote", "get-url", "--", name)
		if err == nil && sameRepository(strings.TrimSuffix(url, "\n")) {
			return "refs/remotes/" + name + "/HEAD", nil
		}
		if err != nil && bounded.Err() != nil {
			return "", notRead(err)
		}
	}
	return "", nil
}

func (g *Guard) gitWith(ctx context.Context, dir string, stdout func(io.Reader) error, args ...string) (string, error) {
	return g.gitFed(ctx, child{dir: dir}, stdout, args...)
}

func (g *Guard) gitFed(ctx context.Context, c child, stdout func(io.Reader) error, args ...string) (string, error) {
	c.argv = gitArgv(args...)
	return g.gitRun(ctx, c, stdout)
}

func (g *Guard) gitPushSource(ctx context.Context, dir string, args ...string) (string, error) {
	return g.gitRun(ctx, child{dir: dir, argv: slices.Concat([]string{"git"}, gitCommonPins, args)}, nil)
}

func (g *Guard) gitRun(ctx context.Context, c child, stdout func(io.Reader) error) (string, error) {
	var stderr bytes.Buffer
	if c.stderr == nil {
		c.stderr = &stderr
	} else {
		c.stderr = io.MultiWriter(&stderr, c.stderr)
	}
	var status int
	var out string
	var err error
	if stdout == nil {
		status, out, err = g.run(ctx, c)
	} else {
		status, err = g.readOutput(ctx, c, stdout)
	}
	if err != nil {
		return "", procgroup.Said(err, gitSaid(stderr.String()))
	}
	if status != 0 {
		return "", gitExited("git "+gitCommand(c.argv[1:]), status, stderr.String())
	}
	return out, nil
}

func gitCommand(args []string) string {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-c":
			i++
		case !strings.HasPrefix(args[i], "-"):
			return args[i]
		}
	}
	return ""
}

func gitExited(what string, status int, stderr string) error {
	return fmt.Errorf("%s exited %d: %s", what, status, gitSaid(stderr))
}

const gitErrorBytes = 4096

func gitSaid(stderr string) string {
	said, cut := redact.Tail(strings.TrimSpace(stderr), gitErrorBytes)
	if cut == 0 {
		return said
	}
	return fmt.Sprintf("(%d bytes left out) …%s", cut, said)
}
