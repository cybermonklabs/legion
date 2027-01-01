package leakguard

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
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

func (u Update) deletion() bool {
	return u.LocalSHA == "" || zeroSHA(u.LocalSHA)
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
	if check.path == "" {
		return nil
	}
	var lines strings.Builder
	for _, update := range req.Updates {
		lines.WriteString(update.Line())
		lines.WriteString("\n")
	}
	return g.sharedPush(ctx, req, what, func() child {
		return child{
			argv:  []string{"bash", check.path, req.Remote, req.URL},
			dir:   req.Dir,
			env:   check.env(),
			stdin: strings.NewReader(lines.String()),
		}
	})
}

// NativePush runs the shared public leak check over the text that read emits, for a publish to a
// public repository. The Lattice server sends the commits to GitHub, so no pre-push hook sees them.
func (g *Guard) NativePush(ctx context.Context, url, ref string, read func(emit func(text string)) error) error {
	const what = "the Lattice publish"
	check, err := g.sharedCheck(what)
	if err != nil {
		return err
	}
	defer check.remove()
	if check.path == "" {
		return nil
	}
	slug := RepoFromURL(url)
	visibility, err := g.FreshVisibility(ctx, slug)
	if err != nil {
		return &SetupFailure{What: what, Why: "the visibility of " + shownText(slug) + " could not be read", Err: err}
	}
	if visibility != Public {
		return nil
	}
	var input strings.Builder
	emit := func(text string) {
		input.WriteString(text)
		input.WriteByte('\n')
	}
	emit(ref)
	if err := read(emit); err != nil {
		return &SetupFailure{What: what, Why: "the commits to publish could not be read", Err: err}
	}
	return g.shared(ctx, what, child{
		argv:  modeArgv(check.path, "check-public-text", "-"),
		env:   check.env(),
		stdin: strings.NewReader(input.String()),
	})
}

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

func zeroSHA(sha string) bool {
	return sha != "" && strings.Trim(sha, "0") == ""
}

func (g *Guard) git(ctx context.Context, dir string, args ...string) (string, error) {
	return g.gitFed(ctx, child{dir: dir}, nil, args...)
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

func (g *Guard) gitFed(ctx context.Context, c child, stdout func(io.Reader) error, args ...string) (string, error) {
	c.argv = gitArgv(args...)
	return g.gitRun(ctx, c, stdout)
}

func (g *Guard) gitPushSource(ctx context.Context, dir string, args ...string) (string, error) {
	return g.gitRun(ctx, child{dir: dir, argv: slices.Concat([]string{"git"}, gitCommonPins, args)}, nil)
}
