package leakguard

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

type parentHistory struct {
	not         string
	env         []string
	scratch     string
	readErr     error
	consequence string
}

type parentRefs struct {
	url      string
	ids      []string
	byBranch map[string]bool
	err      error
}

func (g *Guard) readParentRefs(ctx context.Context, req PushRequest, slug string) parentRefs {
	format, err := g.git(ctx, req.Dir, "rev-parse", "--show-object-format")
	if err != nil {
		return parentRefs{err: fmt.Errorf("git rev-parse of the clone's object format: %w", err)}
	}
	if format = strings.TrimSpace(format); format != "sha1" {
		return parentRefs{err: fmt.Errorf("git rev-parse reports the clone's object format as %q, not sha1", format)}
	}
	url, err := g.publicParentURL(ctx, slug)
	if err != nil || url == "" {
		return parentRefs{err: err}
	}
	out, err := g.parentAdvertisement(ctx, url)
	if err != nil {
		return parentRefs{err: err}
	}
	ids, byBranch := advertisedIDs(out)
	return parentRefs{url: url, ids: ids, byBranch: byBranch}
}

func (g *Guard) readParent(ctx context.Context, req PushRequest, refs parentRefs, verified tipVerification) (p parentHistory) {
	p.consequence = "only the destination's tips count as held"
	p.readErr = refs.err
	if refs.url == "" {
		return p
	}
	p.not = verified.not
	if verified.err != nil {
		p.readErr = fmt.Errorf("git cat-file of the parent's advertised tips: %w", verified.err)
		return p
	}
	if p.not != "" {
		p.env = fetchesNothing
	}
	missing := slices.DeleteFunc(verified.missing, func(id string) bool { return !refs.byBranch[id] })
	if len(missing) == 0 {
		return p
	}

	p.consequence = "only the parent tips the clone has count as held"
	var err error
	p.scratch, err = g.historyScratch(ctx, "sha1", "legion-leak-parent-")
	if err != nil {
		p.readErr = err
		return p
	}
	if err := g.fetchParent(ctx, refs.url, p.scratch, missing); err != nil {
		p.readErr = err
		return p
	}
	env := g.historyObjects(p.scratch)
	not, _, _, err := g.commitTips(ctx, req.Dir, missing, env)
	if err != nil {
		p.readErr = fmt.Errorf("git cat-file of the parent's fetched tips: %w", err)
		return p
	}
	p.not += not
	if p.not != "" {
		p.env = env
	}
	return p
}

func (g *Guard) publicParentURL(ctx context.Context, slug string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, ownBound(g.heldReadBound, &heldReadBound))
	defer cancel()
	response, err := g.readParentRepository(ctx, slug)
	if err != nil {
		return "", err
	}
	answer, err := ReadRepositoryAnswer(response, slug)
	if err != nil {
		return "", fmt.Errorf("the fork lookup: %w", err)
	}
	if answer.Fork == nil {
		return "", errors.New(`the fork lookup returned no "fork" field`)
	}
	if !*answer.Fork || answer.Parent.Visibility == Private || answer.Parent.Visibility == Internal {
		return "", nil
	}
	parent, err := ghrepo.Parse(`the fork lookup's "parent" full_name`, answer.Parent.FullName)
	if err != nil {
		return "", err
	}
	if answer.Parent.Visibility != Public {
		return "", fmt.Errorf(`the fork lookup returned "parent" visibility %q, not public, private or internal`, answer.Parent.Visibility)
	}
	return g.lsRemoteOrigin() + "/" + parent.String() + ".git", nil
}

func (g *Guard) readParentRepository(ctx context.Context, slug string) (CurlResponse, error) {
	if g.opts.NoDirectGitHub {
		return g.GhRepositoryGet(ctx, slug)
	}
	source := TokenOf(g.base())
	token, err := g.ghToken(ctx, slug, source)
	if err != nil {
		return CurlResponse{}, fmt.Errorf("the token for the fork lookup could not be read: %w", err)
	}
	response, err := g.CurlGet(ctx, "repos/"+slug, token, source)
	if err != nil {
		return CurlResponse{}, fmt.Errorf("the fork lookup through curl: %w", err)
	}
	return response, nil
}

// GhRepositoryGet reads repository metadata with gh, without a curl fallback.
func (g *Guard) GhRepositoryGet(ctx context.Context, slug string) (CurlResponse, error) {
	read, err := g.ghReadChild(slug, []string{"api", "--hostname", "github.com", "repos/" + slug, "--include"})
	if err != nil {
		return CurlResponse{}, err
	}
	var stderr bytes.Buffer
	read.stderr = &stderr
	status, printed, err := g.run(ctx, read)
	if err != nil {
		return CurlResponse{}, procgroup.Said(err, stderr.String())
	}
	return CurlResponse{Exit: status, Stdout: printed, Stderr: stderr.String()}, nil
}

func (g *Guard) parentAdvertisement(ctx context.Context, url string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, ownBound(g.heldReadBound, &heldReadBound))
	defer cancel()
	return g.runParentGit(ctx, url, "git ls-remote "+url, nil, "ls-remote", "--heads", "--tags", "--", url)
}

func (g *Guard) historyScratch(ctx context.Context, format, prefix string) (string, error) {
	base := value(g.base(), "TMPDIR")
	if base == "" {
		base = cmp.Or(g.processTempDir, os.TempDir())
	}
	base, err := filepath.Abs(base)
	if err != nil {
		return "", fmt.Errorf("resolve the scratch repository's temporary directory: %w", err)
	}
	scratch, err := os.MkdirTemp(base, prefix)
	if err != nil {
		return "", fmt.Errorf("make the scratch repository: %w", err)
	}
	gitDir := "--git-dir=" + scratch
	if _, err := g.gitFed(ctx, child{dir: "/", env: readsNoConfigFile, inherit: heldReadInherits}, nil, gitDir,
		"init", "--bare", "--quiet", "--template=", "--object-format="+format); err != nil {
		return scratch, err
	}
	config, err := os.OpenFile(filepath.Join(scratch, "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return scratch, fmt.Errorf("write the scratch repository's configuration: %w", err)
	}
	_, writeErr := config.WriteString(`
[core]
	repositoryformatversion = 1
[extensions]
	partialClone = parent
[gc]
	auto = 0
[maintenance]
	auto = false
`)
	if err := errors.Join(writeErr, config.Close()); err != nil {
		return scratch, fmt.Errorf("write the scratch repository's configuration: %w", err)
	}
	return scratch, nil
}

func (g *Guard) fetchParent(ctx context.Context, url, scratch string, missing []string) error {
	ctx, cancel := context.WithTimeout(ctx, ownBound(g.heldReadBound, &heldReadBound))
	defer cancel()
	args := []string{"--git-dir=" + scratch, "-c", "remote.parent.url=" + url,
		"-c", "remote.parent.promisor=true", "-c", "remote.parent.partialclonefilter=tree:0",
		"fetch", "--stdin", "--no-tags", "--filter=tree:0", "--no-write-fetch-head", "--quiet", "parent"}
	var specs strings.Builder
	for i, id := range missing {
		fmt.Fprintf(&specs, "%s:refs/parent/%d\n", id, i+1)
	}
	_, err := g.runParentGit(ctx, url, "git fetch of the fork parent", strings.NewReader(specs.String()), args...)
	return err
}

func (g *Guard) runParentGit(ctx context.Context, url, step string, stdin io.Reader, args ...string) (string, error) {
	c, removeHome, err := anonymousGit(url, args...)
	if err != nil {
		return "", fmt.Errorf("%s: the empty home could not be made: %w", step, err)
	}
	defer removeHome()
	var stderr strings.Builder
	c.stdin, c.stderr = stdin, &stderr
	status, out, err := g.run(ctx, c)
	if err != nil {
		return "", fmt.Errorf("%s: %w", step, procgroup.Said(err, gitSaid(stderr.String())))
	}
	if status != 0 {
		return "", fmt.Errorf("%s exited %d: %s", step, status, gitSaid(stderr.String()))
	}
	return out, nil
}

func (g *Guard) historyObjects(scratch ...string) []string {
	objects := value(g.base(), "GIT_ALTERNATE_OBJECT_DIRECTORIES")
	for _, dir := range scratch {
		if dir == "" {
			continue
		}
		path := filepath.Join(dir, "objects")
		if strings.ContainsRune(path, os.PathListSeparator) {
			path = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(path) + `"`
		}
		if objects == "" {
			objects = path
		} else {
			objects += string(os.PathListSeparator) + path
		}
	}
	return slices.Concat(fetchesNothing, []string{"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + objects})
}

func (g *Guard) parentWarning(ctx context.Context, req PushRequest, consequence string, err error) {
	g.noteLine(ctx, req, "the fork parent of "+RepoFromURL(req.URL)+" was not read, so "+consequence, err)
}

func (g *Guard) removeParentScratch(ctx context.Context, req PushRequest, scratch string) {
	if err := rolefile.RemoveTree(scratch); err != nil {
		g.noteLine(ctx, req, "the scratch repository "+shownText(scratch)+" could not be removed", err)
	}
}

func (g *Guard) noteLine(ctx context.Context, req PushRequest, message string, why error) {
	if ctx.Err() != nil {
		return
	}
	stderr := g.opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	line := "legion leak-check: " + PushName(redact.URLCredentials(req.Remote)) + ": " + message + ": " + gitSaid(why.Error())
	line = strings.ReplaceAll(oneLine.Replace(line), "LEAK CHECK", "leak check")
	fmt.Fprintln(stderr, line)
}
