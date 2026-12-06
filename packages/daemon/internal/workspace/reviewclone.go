package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

// ReviewHeadEnv names the variable a pod's reviewer is told the head the daemon gives it in
// (runtime/sandbox's agentEnv), which its role-init reads (internal/launcher) and hands
// ReviewRequestFor. A role-init of an image from before it reads no such variable, and a daemon
// from before it sets none, which ReviewRequestFor reads as no head given.
const ReviewHeadEnv = "LEGION_REVIEW_HEAD"

// ReviewRequestFor is the request a pod reviewer's role-init makes or refreshes its own clone with
// (internal/launcher): dir, its LEGION_WORKSPACE, must be the ReviewLocation of issue's workspace in
// a state directory's layout, and that workspace's shared clone is what it is cloned from; head is
// the head the daemon gives the reviewer (ReviewHeadEnv), "" from a daemon that gives none. A head
// the shared clone lacks is fetched into the review clone from GitHub, at the repository the
// layout names (the issue's recorded repository, which the runtime built the layout from), with
// the reviewer's own GitHub credential helper (OriginWithHelper), the one its gh bundle answers.
// Any other dir is refused, naming it.
func ReviewRequestFor(dir, issue, defaultBranch, head string) (ReviewRequest, error) {
	shared := IssueWorkspace(dir)
	located, err := locationOf(shared)
	if err != nil || shared == dir {
		return ReviewRequest{}, fmt.Errorf("%s is no reviewer's clone of an issue's workspace in a state directory's layout", dir)
	}
	if want, err := ReviewLocation(stateDirOf(shared), located.Repo, issue); err != nil || want != dir {
		return ReviewRequest{}, fmt.Errorf("%s is not the reviewer's clone of %s", dir, issue)
	}
	return ReviewRequest{Clone: located.Clone, Dir: dir, Repo: located.Repo, Issue: issue, DefaultBranch: defaultBranch, Head: head,
		Origin: OriginWithHelper(GitHubURL(located.Repo))}, nil
}

// ReviewOrigin is where and how a review provision fetches the head under review straight into a
// review clone it has just made, where the shared clone does not hold that head (reviewHead): URL,
// the issue's recorded repository on GitHub (GitHubURL) and never a URL the shared clone's
// configuration names, and the credential that fetch reads it with, made when the fetch runs and
// removed after it. The zero ReviewOrigin names none, and its provision fetches nothing from
// origin.
type ReviewOrigin struct {
	URL        string
	credential func() (remote, error)
}

// IsZero is whether o names no way to origin.
func (o ReviewOrigin) IsZero() bool { return o.credential == nil }

// OriginWithToken is the tmux daemon's way to url: token, the repository owner's read lease,
// asked when the fetch runs, under the shared clone's store lock as FromGitHub asks it, and handed
// to git as the one-shot credential under credentialDir (newProvisioningCredential), removed once
// the fetch is done.
func OriginWithToken(url string, token func() (string, error), credentialDir string) ReviewOrigin {
	return ReviewOrigin{URL: url, credential: func() (remote, error) {
		value, err := token()
		if err != nil {
			return remote{}, err
		}
		return newProvisioningCredential(credentialDir, value)
	}}
}

// OriginWithHelper is a pod reviewer's way to url: its own GitHub credential helper
// (GitHubCredentialHelper), which answers from the reviewer's gh bundle (LEGION_GH_OWNERS_DIR,
// GH_CONFIG_DIR) the role-init's environment names, for https://github.com alone and after a reset
// of every helper configured before it.
func OriginWithHelper(url string) ReviewOrigin {
	return ReviewOrigin{URL: url, credential: func() (remote, error) {
		return remote{env: []string{
			"GIT_ASKPASS=",
			"GIT_TERMINAL_PROMPT=0",
			"GIT_CONFIG_COUNT=4",
			"GIT_CONFIG_KEY_0=credential.helper",
			"GIT_CONFIG_VALUE_0=",
			"GIT_CONFIG_KEY_1=credential.https://github.com.helper",
			"GIT_CONFIG_VALUE_1=" + GitHubCredentialHelper,
			"GIT_CONFIG_KEY_2=credential.useHttpPath",
			"GIT_CONFIG_VALUE_2=true",
			"GIT_CONFIG_KEY_3=credential.interactive",
			"GIT_CONFIG_VALUE_3=false",
		}}, nil
	}}
}

// ReviewRootOf is the directory every reviewer's clone of the state directory sits under
// (ReviewRoot), for the issue's workspace dir in that directory's layout: what a pod's role-init
// covers in every role's namespace but the reviewer's.
func ReviewRootOf(dir string) (string, error) {
	if _, err := locationOf(dir); err != nil {
		return "", err
	}
	return ReviewRoot(stateDirOf(dir)), nil
}

// ReviewRequest is where ProvisionReviewClone makes a reviewer's clone and what from. Clone is the
// shared clone the review clone takes its objects from, and its record of origin's branches; Dir
// is the review clone (ReviewLocation). Head is the commit the daemon gives the reviewer, the head
// of the issue's pull request it records: the review clone stands there or the provision is
// refused. Origin is how a head the shared clone lacks is fetched into it from its origin first;
// with the zero Origin such a head is refused. A daemon that records no head for the issue gives
// none, and the head is then Issue's branch (Bookmark) as the shared clone last saw it at origin,
// else DefaultBranch's, for an issue whose branch origin no longer holds.
// StoreLock and CheckoutSlot are Request's, for the same steps: the lock is held while the shared
// clone's refs are read, and the checkout takes a place. A pod's reviewer passes neither: its
// role-init is the one provision of its pod's review clone, and a git clone or fetch reads a shared
// clone that another role's git writes at that moment as git reads any repository it shares. Log,
// when set, is told each stale lock a refresh removes, each review clone made again because it
// named another object store or because its head is only at origin, and each bound past which a
// provision fetches no tree that jj's reads of the review would read (reviewTreeCommits).
type ReviewRequest struct {
	Clone, Dir           string
	Repo                 ghrepo.Repository
	Issue, DefaultBranch string
	Head                 string
	Origin               ReviewOrigin
	StoreLock            sync.Locker
	CheckoutSlot         func(ctx context.Context) (release func(), err error)
	Log                  func(string)
	// jjEnv is the environment every jj of the provision runs with (reviewJJEnv), which
	// ProvisionReviewClone sets.
	jjEnv []string
}

// reviewJJEnv is what every jj of ProvisionReviewClone reads in place of the process's own home: a
// home of the provision's own, home, for every place jj reads a configuration or a state from, as
// the launcher's workspace read has (internal/launcher's launcherReadEnv), and a JJ_CONFIG naming
// the empty file reviewJJConfig there. The reviewer writes its own home, and jj keeps the clone's
// repository configuration there by the clone's id, so a signing program, a file monitor or an
// alias either names would run in the provision's jj; in this home jj finds neither.
func reviewJJEnv(home string) []string {
	return []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"JJ_CONFIG=" + filepath.Join(home, reviewJJConfig),
	}
}

// reviewJJConfig is the empty file in the provision's jj home that JJ_CONFIG names.
const reviewJJConfig = "jj-config.toml"

// reviewProvisionEnv is what the git of ProvisionReviewClone's clone, fetch, head and checkout
// reads besides the runner's pins: no global or system configuration, the four pack settings
// (packWindowConfig), which that git reads from nowhere else, since it skips the image's
// /etc/gitconfig and its runner removes the role environment's pairs, the fsmonitor off and no
// hook, and the file transport alone, the shared clone being a local path.
var reviewProvisionEnv = append(ReviewGitEnv(slices.Concat(packWindowConfig, ReviewGitConfig())), "GIT_ALLOW_PROTOCOL=file")

// reviewInspectEnv is reviewProvisionEnv for a git that only reads what the review clone holds: it
// fetches no object it lacks from the shared clone (GIT_NO_LAZY_FETCH), so a read of a commit the
// clone does not hold answers that it does not, rather than fetching that commit's whole history
// of commits and trees from the shared clone to answer.
var reviewInspectEnv = append(slices.Clone(reviewProvisionEnv), "GIT_NO_LAZY_FETCH=1")

// reviewUploadPack is the upload-pack every transfer from the shared clone into a review clone
// runs, on the clone's command line and in the review clone's own remote.origin.uploadpack: the
// shared clone's upload-pack with object filters allowed, which git's own upload-pack refuses by
// default. A review clone is a partial clone (--filter=tree:0), so each tree and blob the
// reviewer's git first reads is fetched from the shared clone through this, and without it that
// read's fetch warns "filtering not recognized by server" and fetches unfiltered.
const reviewUploadPack = "git -c uploadpack.allowFilter=true upload-pack"

// ReviewGitHubRemote names the review clone's remote of the issue's repository on GitHub, beside
// origin: origin is the shared clone, the clone's promisor, from which git fetches each tree and
// blob the reviewer reads that the clone lacks, so gh, which takes a command's own repository from
// a remote on github.com (internal/ghroute's ReadGitRemotes), finds that repository here, marked
// as gh's default (`remote.github.gh-resolved base`, the line `gh repo set-default` writes).
const ReviewGitHubRemote = "github"

// reviewStagingSuffix, then os.MkdirTemp's digits, ends the name of the temporary sibling a review
// clone is made in. The review clones of an issue's tasks stand side by side, `<key>` and
// `<key>.<part>`, and each clone makeReviewClone makes first removes every sibling named its
// clone's name, this suffix and digits; a slug holds no underscore (claim.IsTaskSlug), so no
// task's clone is such a sibling.
const reviewStagingSuffix = ".review_"

// oldReviewStagingPrefix, then os.MkdirTemp's digits, ends the name os.MkdirTemp gave a review
// clone's temporary sibling while the staging suffix was `.review-`. Each clone makeReviewClone
// makes also removes every sibling named its clone's name, this prefix and digits alone, so
// `<key>.review-x`, the review clone of the task whose slug is review-x, stays. A slug can be
// review- and digits alone (claim.IsTaskSlug takes review-17), and that task's review clone,
// `<key>.review-17`, would be removed: this sweep is safe only while nothing makes a task's review
// clone, and code that makes one must keep it off every name a task of the issue holds. This
// constant is no suffix, so TestNoTaskBranchIsAnotherWithASuffixOfAWorkingCopy does not read it.
const oldReviewStagingPrefix = ".review-"

// ProvisionReviewClone makes the reviewer's own clone at request.Dir, or brings the one there to
// the head. A new one is a partial clone of the shared clone over its file:// URL, `git clone
// --no-checkout --filter=tree:0`, with --upload-pack and the clone's own
// remote.origin.uploadpack set to reviewUploadPack. Over file:// git takes each object it reads
// through upload-pack and checks it against its name, rather than copying or linking the shared
// clone's files (a clone from a plain path hard-links them, and ignores --filter), so the review
// clone shares no object file with a clone another role writes to, and no objects/info/alternates
// the shared clone holds names a store it reads; a new clone that holds one all the same is refused
// (refuseAlternates). The review clone holds every commit of the shared clone, the trees of the
// commits jj's reads of the review read (reviewTreeCommits), and only the blobs the review reads;
// git fetches any other tree or blob from the shared clone, its promisor remote, when it is first
// read, and jj fetches none. A clone of every commit and tree (--filter=blob:none) of a repository
// of 15 million objects peaked above 3.9 GB and the pod's memory guard ended it, while its commits
// alone are a fraction of that. Then origin's branches as the shared clone records them (its
// refs/remotes/origin, which the clone alone does not copy), and the head (reviewHead): a head the
// shared clone does not hold is fetched from request.Origin straight into the new clone, whose
// configuration only this provision has written so far, reading nothing of the shared clone
// (fetchFromOrigin). Then GitHub's remote beside origin (ReviewGitHubRemote), the trees jj's reads
// of the review need, in one transfer (fetchReviewTrees), a checkout of the head, detached, which
// fetches the head's blobs in one transfer, and jj colocated with it, since the shim's adoption of
// the working copy and every role's prompt run jj in the workspace. It is made under a temporary
// sibling and renamed into place only once whole, so a clone that stands at Dir is a finished one,
// and one that stands there without its .jj is no clone of this function's, and is removed and made
// again; a temporary sibling an earlier attempt left when it was killed is removed before the next
// is made.
//
// A clone already there is brought to the head as a fresh one would stand, at every provision, so
// a reviewer never starts on the head its clone was first made at: the git lock files a reviewer's
// git killed mid-write left in it are removed, since its only writer is the reviewer, which is not
// running while its next launch provisions; origin is set again to the shared clone and its
// upload-pack; origin's branches are fetched again from the shared clone, with no network; the
// trees jj's reads of the review need (fetchReviewTrees) and the blobs of the head's tree that the
// clone lacks are fetched, each in one transfer, since jj reads no object a partial clone lacks
// and fetches none; and `jj new <head>` puts the working copy on the head, leaving what the
// reviewer wrote there before in a change of its own. Two such clones are made again instead, each
// with a line to request.Log. One whose object store names another
// (objects/info/alternates, which on the tmux runtime any pane can write, every pane running as
// one user; remakeNamingAnotherStore) is removed first, so it neither reaches the reviewer nor
// stops every start of it after. One whose head the shared clone does not hold, where
// request.Origin is to fetch it (errHeadOnlyAtOrigin), is made again beside it and replaces it once
// whole (makeReviewClone), so that fetch, which carries a credential, reads only a configuration
// this provision has just made, and a head that still cannot be had leaves the clone there as it
// was. Either way the clone's HEAD is then read, and a clone that stands anywhere but the head is
// refused, naming both commits (requireReviewHead).
//
// No other role's run writes it: a clone copies neither the shared clone's configuration nor its
// hooks, and no normal git operation rewrites an object file of another clone's. Its clone, fetch,
// head and checkout read no global or system configuration and run no fsmonitor or hook
// (reviewProvisionEnv), so nothing planted in the shared clone or the machine's configuration
// runs here; the reviewer's own git is held the same way (ReviewGitEnv, InstallReviewGit). The
// clone's own configuration is the reviewer's to write, an [include] of any file among it, so no
// command it names runs: every fetch from the shared clone names its upload-pack on the command
// line (reviewUploadPack), which outranks every configured one, and recurses into no submodule
// (--recurse-submodules=no), whose own configuration would name another; and every jj runs with a
// home and a JJ_CONFIG of the provision's own (reviewJJEnv), so neither the reviewer's user
// configuration nor the one jj keeps for the clone by its id reaches it, after the runner has
// removed each legacy configuration file of the clone's that jj would migrate (execRunner.Run).
// The shared clone's upload-pack reads the
// shared clone's configuration, and the one setting of it that would run a command there,
// uploadpack.packObjectsHook, counts only from protected configuration (system, global and command
// line), which no transfer here sets. It goes with the issue's workspace (RemoveReviewClone).
func ProvisionReviewClone(ctx context.Context, run Runner, request ReviewRequest) error {
	switch {
	case !filepath.IsAbs(request.Clone) || !filepath.IsAbs(request.Dir):
		return fmt.Errorf("review clone %q of %q: each must be an absolute path", request.Dir, request.Clone)
	case underDirectory(request.Clone, request.Dir) || underDirectory(request.Dir, request.Clone):
		return fmt.Errorf("review clone %s and the shared clone %s: neither may lie in the other", request.Dir, request.Clone)
	case request.Repo.IsZero():
		return errors.New("review clone repository is required")
	case request.Issue == "":
		return errors.New("review clone issue is required")
	case request.Head != "" && !fullCommitID(request.Head):
		return fmt.Errorf("review clone of %s: the head under review %q is no full commit id", request.Issue, request.Head)
	}
	if err := refuseSymlinkedLayout(request.Dir, request.Dir); err != nil {
		return err
	}
	home, err := os.MkdirTemp("", "legion-review-jj-")
	if err != nil {
		return fmt.Errorf("make the review clone's jj home: %w", err)
	}
	defer func() { _ = os.RemoveAll(home) }()
	if err := os.WriteFile(filepath.Join(home, reviewJJConfig), nil, 0o600); err != nil {
		return fmt.Errorf("write the review clone's empty jj configuration: %w", err)
	}
	request.jjEnv = reviewJJEnv(home)
	complete := false
	if exists, err := pathExists(request.Dir); err != nil {
		return err
	} else if exists {
		if complete, err = pathExists(filepath.Join(request.Dir, ".jj")); err != nil {
			return err
		}
		if !complete {
			if err := rolefile.RemoveTree(request.Dir); err != nil {
				return fmt.Errorf("remove incomplete review clone %s: %w", request.Dir, err)
			}
		}
	}
	if complete {
		remade, err := remakeNamingAnotherStore(request)
		if err != nil {
			return err
		}
		complete = !remade
	}
	if complete {
		err := refreshReviewClone(ctx, run, request)
		if !errors.Is(err, errHeadOnlyAtOrigin) {
			return err
		}
		if request.Log != nil {
			request.Log(fmt.Sprintf("review clone %s: %v; a clone is made again beside it, whose fetch from %s reads only a configuration made now, and replaces it once whole", request.Dir, err, request.Origin.URL))
		}
		return makeReviewClone(ctx, run, request, true)
	}
	return makeReviewClone(ctx, run, request, false)
}

// sharedCloneURL is the shared clone's file:// URL, over which a review clone takes its objects
// through git's transport (ProvisionReviewClone).
func sharedCloneURL(clone string) string { return "file://" + clone }

// makeReviewClone makes a new review clone (ProvisionReviewClone) under a temporary sibling of
// request.Dir and renames it into place once whole: under the shared clone's store lock, a clone
// of its commits alone (--filter=tree:0), origin's branches and the head; GitHub's remote,
// origin's HEAD and the commits whose trees jj's reads of the review need (reviewTreeCommits);
// then, in a checkout place, those trees (fetchReviewTrees), the head's checkout, which fetches
// the head's blobs, and jj colocated with
// it. With replace, the clone already at Dir is removed (RemoveReviewClone) only then, once the
// new one stands on the head, so a new clone that cannot be made leaves the one there as it was.
func makeReviewClone(ctx context.Context, run Runner, request ReviewRequest, replace bool) error {
	parent := filepath.Dir(request.Dir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("make the review clone's parent: %w", err)
	}
	base := filepath.Base(request.Dir)
	abandoned, err := filepath.Glob(filepath.Join(parent, base+reviewStagingSuffix+"*"))
	if err != nil {
		return err
	}
	old, err := filepath.Glob(filepath.Join(parent, base+oldReviewStagingPrefix+"*"))
	if err != nil {
		return err
	}
	for _, dir := range old {
		digits := strings.TrimPrefix(filepath.Base(dir), base+oldReviewStagingPrefix)
		if digits != "" && strings.Trim(digits, "0123456789") == "" {
			abandoned = append(abandoned, dir)
		}
	}
	for _, dir := range abandoned {
		if err := rolefile.RemoveTree(dir); err != nil {
			return fmt.Errorf("remove an abandoned review clone %s: %w", dir, err)
		}
	}
	temporary, err := os.MkdirTemp(parent, base+reviewStagingSuffix)
	if err != nil {
		return fmt.Errorf("make the review clone's temporary directory: %w", err)
	}
	defer func() { _ = rolefile.RemoveTree(temporary) }()
	head, err := func() (string, error) {
		store := &storeLock{locker: request.StoreLock}
		store.lock()
		defer store.unlock()
		clone := []string{"git", "clone", "--quiet", "--no-checkout", "--filter=tree:0",
			"--upload-pack=" + reviewUploadPack, "--config", "remote.origin.uploadpack=" + reviewUploadPack,
			sharedCloneURL(request.Clone), temporary}
		result, err := runCommandTimeout(ctx, run, clone, reviewProvisionEnv, parent, CloneTimeout)
		if _, err := checkedResult(clone, result, err); err != nil {
			return "", err
		}
		if err := refuseAlternates(temporary); err != nil {
			return "", err
		}
		if err := fetchForReview(ctx, run, temporary); err != nil {
			return "", err
		}
		return reviewHead(ctx, run, request, temporary, true)
	}()
	if err != nil {
		return err
	}
	if err := addGitHubRemote(ctx, run, temporary, request.Repo); err != nil {
		return err
	}
	if err := pointOriginHeadAtDefault(ctx, run, temporary, request.DefaultBranch); err != nil {
		return err
	}
	trees, err := reviewTreeCommits(ctx, run, temporary, head, request.DefaultBranch, reviewTreeCommitLimit, request.Log)
	if err != nil {
		return err
	}
	err = inCheckoutPlace(ctx, request, func(bound time.Duration) error {
		// jj reads no object a partial clone lacks and fetches none, so the trees its reads of the
		// review need are fetched before its colocation below; the head's are the checkout's too.
		if err := fetchReviewTrees(ctx, run, temporary, trees, bound); err != nil {
			return err
		}
		for _, step := range []struct {
			dir  string
			argv []string
			env  []string
		}{
			// git fetches the blobs of the head's tree it lacks from the shared clone in one
			// transfer before it writes the tree, which jj's colocation below then reads.
			{temporary, []string{"git", "checkout", "--quiet", "--detach", head}, reviewProvisionEnv},
			// jj opens no repository here, so it runs in the parent (cloneSteps.dir says why).
			{parent, []string{"jj", "git", "init", "--colocate", temporary}, request.jjEnv},
		} {
			result, err := runCommandTimeout(ctx, run, step.argv, step.env, step.dir, bound)
			if _, err := checkedResult(step.argv, result, err); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := requireReviewHead(ctx, run, temporary, head); err != nil {
		return err
	}
	if replace {
		if err := RemoveReviewClone(request.Dir); err != nil {
			return fmt.Errorf("remove review clone %s for the one made again: %w", request.Dir, err)
		}
	}
	if err := os.Rename(temporary, request.Dir); err != nil {
		if complete, statErr := pathExists(filepath.Join(request.Dir, ".jj")); cloneCollision(err) && statErr == nil && complete {
			return nil
		}
		return fmt.Errorf("rename the review clone into place: %w", err)
	}
	return nil
}

// refreshReviewClone brings the review clone at request.Dir to the head (ProvisionReviewClone):
// the stale locks under its git directory removed, origin set again to the shared clone and its
// upload-pack (restoreSharedOrigin), origin's branches and the head fetched again from the shared
// clone, under its store lock, then the commits whose trees jj's reads of the review need
// (reviewTreeCommits), and, in a checkout place, those trees (fetchReviewTrees) and the head's
// blobs the clone lacks, each fetched in one transfer, and
// `jj new <head>` in the clone.
func refreshReviewClone(ctx context.Context, run Runner, request ReviewRequest) error {
	log := request.Log
	if log == nil {
		log = func(string) {}
	}
	why := "a review clone's only writer is its reviewer, which is not running while its launch provisions"
	if err := removeLocksUnder(filepath.Join(request.Dir, ".git"), time.Now(), log, why); err != nil {
		return err
	}
	head, err := func() (string, error) {
		store := &storeLock{locker: request.StoreLock}
		store.lock()
		defer store.unlock()
		if err := restoreSharedOrigin(ctx, run, request.Dir, request.Clone); err != nil {
			return "", err
		}
		if err := fetchForReview(ctx, run, request.Dir); err != nil {
			return "", err
		}
		return reviewHead(ctx, run, request, request.Dir, false)
	}()
	if err != nil {
		return err
	}
	trees, err := reviewTreeCommits(ctx, run, request.Dir, head, request.DefaultBranch, reviewTreeCommitLimit, request.Log)
	if err != nil {
		return err
	}
	err = inCheckoutPlace(ctx, request, func(bound time.Duration) error {
		if err := fetchReviewTrees(ctx, run, request.Dir, trees, bound); err != nil {
			return err
		}
		if err := fetchHeadBlobs(ctx, run, request.Dir, head, bound); err != nil {
			return err
		}
		// The runner guards this jj as every jj it starts with -R (execRunner.Run): the clone's
		// .jj held to a real directory, and each legacy configuration file jj would migrate, the
		// repository's and the workspace's, removed first.
		argv := []string{"jj", "new", head, "--color=never", "-R", request.Dir}
		result, err := runCommandTimeout(ctx, run, argv, request.jjEnv, request.Dir, bound)
		_, err = checkedResult(argv, result, err)
		return err
	})
	if err != nil {
		return err
	}
	return requireReviewHead(ctx, run, request.Dir, head)
}

// restoreSharedOrigin sets the review clone's origin at dir to the shared clone's file:// URL and
// its upload-pack to reviewUploadPack, each as the one value of its key, as the clone made them:
// a refresh fetches from origin by its name, since only the partial clone's own promisor remote
// takes the clone's filter, and the reviewer's own git, which on the tmux runtime runs as every
// pane's user, may have written either since.
func restoreSharedOrigin(ctx context.Context, run Runner, dir, clone string) error {
	gitDir := "--git-dir=" + filepath.Join(dir, ".git")
	for _, pair := range [][2]string{{"remote.origin.url", sharedCloneURL(clone)}, {"remote.origin.uploadpack", reviewUploadPack}} {
		if _, err := RunChecked(ctx, run, []string{"git", gitDir, "config", "--replace-all", pair[0], pair[1]}, reviewProvisionEnv, dir); err != nil {
			return err
		}
	}
	return nil
}

// addGitHubRemote adds the review clone's remote of repository on GitHub (ReviewGitHubRemote) to
// the new clone at dir, marked as gh's default repository, and nothing else of GitHub's: no
// credential helper, since the reviewer's environment names its own (sandbox.GitConfigPairs), and
// origin stays the shared clone.
func addGitHubRemote(ctx context.Context, run Runner, dir string, repository ghrepo.Repository) error {
	gitDir := "--git-dir=" + filepath.Join(dir, ".git")
	for _, argv := range [][]string{
		{"git", gitDir, "remote", "add", ReviewGitHubRemote, GitHubURL(repository)},
		{"git", gitDir, "config", "--local", "remote." + ReviewGitHubRemote + ".gh-resolved", "base"},
	} {
		if _, err := RunChecked(ctx, run, argv, reviewProvisionEnv, dir); err != nil {
			return err
		}
	}
	return nil
}

// reviewTreeCommitLimit is how many of the commits from the merge base to the head, nearest the
// head, a provision fetches the trees of (reviewTreeCommits): a head far from the default branch,
// or one that shares no history with it, would otherwise have the trees of its whole history
// fetched, which is the clone that taking the commits alone keeps the provision from.
const reviewTreeCommitLimit = 1000

// reviewMergeDepth is how deep reviewTreeCommits follows jj's merge of the common ancestors of a
// merge's parents where they are more than one commit, as criss-cross merges leave them, and jj
// merges their trees over their own common ancestors in turn (mergeAncestors).
const reviewMergeDepth = 8

// reviewTreeCommits is each commit of the review clone at dir whose tree jj's reads of the review
// read. The clone holds the shared clone's commits alone (--filter=tree:0), and jj reads no object
// a partial clone lacks and fetches none: without those trees `jj diff -r` and `jj show` of a
// commit fail with `Object … of type tree not found`, and `jj log` prints that error in place of a
// merge's `(empty)`. The commits are the trunk, the commit the clone records for defaultBranch at
// origin (originBranch), if any; head's merge bases with it, from which the review reads the
// change; the commits head reaches and the trunk does not, only the limit nearest head where there
// are more, with a line to log naming the head and the limit (not the clone, whose directory a new
// clone's provision has not yet named); head, the trunk and each local branch, which jj log's
// default revset, `present(@) | ancestors(immutable_heads().., 2) | present(trunk())`, shows with
// each one's parent; the parents of every commit before, which a diff of it reads; and, for each
// merge among the commits before the parents, the common ancestors jj merges its parents' trees
// over (mergeAncestors). It reads commits alone and fetches nothing (inspectLines), and takes no
// checkout place: fetchReviewTrees fetches those commits' trees in one. log may be nil.
func reviewTreeCommits(ctx context.Context, run Runner, dir, head, defaultBranch string, limit int, log func(string)) ([]string, error) {
	if log == nil {
		log = func(string) {}
	}
	gitDir := "--git-dir=" + filepath.Join(dir, ".git")
	var commits []string
	seen := map[string]bool{}
	add := func(ids ...string) {
		for _, id := range ids {
			if !seen[id] {
				seen[id] = true
				commits = append(commits, id)
			}
		}
	}
	add(head)
	trunk, err := originBranch(ctx, run, dir, defaultBranch)
	if err != nil {
		return nil, err
	}
	between := []string{"git", gitDir, "rev-list", "--max-count=" + strconv.Itoa(limit+1), head}
	if trunk != "" {
		bases, err := mergeBases(ctx, run, dir, head, trunk)
		if err != nil {
			return nil, err
		}
		add(trunk)
		add(bases...)
		between = append(between, "--not", trunk)
	}
	listed, err := inspectLines(ctx, run, dir, "", run.Timeout(), between...)
	if err != nil {
		return nil, err
	}
	if len(listed) > limit {
		listed = listed[:limit]
		log(fmt.Sprintf("the head under review %s reaches more than the limit of %d commits that the default branch does not, so the trees of only the %d nearest it are fetched, and jj, which fetches none, cannot read the commits past them", head, limit, limit))
	}
	add(listed...)
	branches, err := inspectLines(ctx, run, dir, "", run.Timeout(), "git", gitDir, "for-each-ref", "--format=%(objectname)", "refs/heads")
	if err != nil {
		return nil, err
	}
	add(branches...)
	lines, err := inspectLines(ctx, run, dir, strings.Join(commits, "\n")+"\n", run.Timeout(), "git", gitDir, "rev-list", "--no-walk", "--parents", "--stdin")
	if err != nil {
		return nil, err
	}
	var merges [][]string
	for _, line := range lines {
		parents := strings.Fields(line)[1:]
		add(parents...)
		if len(parents) > 1 {
			merges = append(merges, parents)
		}
	}
	for _, parents := range merges {
		ancestors, err := mergeAncestors(ctx, run, dir, parents, 1, log)
		if err != nil {
			return nil, err
		}
		add(ancestors...)
	}
	return commits, nil
}

// fetchReviewTrees fetches from origin, the shared clone, in one transfer within bound, each tree
// that the review clone at dir lacks of commits (reviewTreeCommits): git lists them (`rev-list
// --objects --no-walk --missing=print --filter=blob:none`, which walks no parent and lists no
// blob), and fetches them by id with the blob filter, so each comes with its whole subtree and no
// blob (fetchLacking).
func fetchReviewTrees(ctx context.Context, run Runner, dir string, commits []string, bound time.Duration) error {
	return fetchLacking(ctx, run, dir, strings.Join(commits, "\n")+"\n", bound, "--filter=blob:none", "--stdin")
}

// mergeAncestors is each commit beyond parents whose tree jj reads to merge the trees of parents,
// a merge's parents in their order, or common ancestors jj merges in turn, at depth: as jj-lib's
// merge_commit_trees takes them, for each parent after the first, the common ancestors of it and
// the parents before it (`git merge-base --all`, which answers what jj's common_ancestors does),
// and where those are more than one commit, the same of them as a list, one level deeper, to
// reviewMergeDepth, past which it tells log that it follows them no deeper. git lists common
// ancestors in an order of its own, so where three or more are merged the deeper ones it takes can
// differ from those jj reads.
func mergeAncestors(ctx context.Context, run Runner, dir string, parents []string, depth int, log func(string)) ([]string, error) {
	var ancestors []string
	for i := 1; i < len(parents); i++ {
		bases, err := mergeBases(ctx, run, dir, slices.Concat(parents[i:i+1], parents[:i])...)
		if err != nil {
			return nil, err
		}
		ancestors = append(ancestors, bases...)
		if len(bases) < 2 {
			continue
		}
		if depth >= reviewMergeDepth {
			log(fmt.Sprintf("the common ancestors %s of %s are merged by jj past the depth of %d criss-cross merges that a provision follows, so the trees of their own common ancestors are not fetched", strings.Join(bases, ", "), strings.Join(parents, ", "), reviewMergeDepth))
			continue
		}
		deeper, err := mergeAncestors(ctx, run, dir, bases, depth+1, log)
		if err != nil {
			return nil, err
		}
		ancestors = append(ancestors, deeper...)
	}
	return ancestors, nil
}

// mergeBases is `git merge-base --all` of commits in the review clone at dir: the best common
// ancestors of the first commit and the others, none where they share no history (git's exit 1
// with nothing printed). It reads commits alone and fetches nothing (reviewInspectEnv).
func mergeBases(ctx context.Context, run Runner, dir string, commits ...string) ([]string, error) {
	argv := append([]string{"git", "--git-dir=" + filepath.Join(dir, ".git"), "merge-base", "--all"}, commits...)
	result, err := runCommand(ctx, run, argv, reviewInspectEnv, dir)
	if err := answered(argv, result, err); err != nil {
		return nil, err
	}
	bases := OutputLines(result.Stdout)
	switch {
	case result.ExitCode == 0:
		return bases, nil
	case result.ExitCode == 1 && len(bases) == 0:
		return nil, nil
	}
	return nil, commandFailure(argv, result)
}

// inspectLines runs argv, a git that only reads the review clone at dir and fetches nothing
// (reviewInspectEnv), with stdin ("" for none) and within bound, and answers its output's lines,
// refusing an exit that is not 0.
func inspectLines(ctx context.Context, run Runner, dir, stdin string, bound time.Duration, argv ...string) ([]string, error) {
	result, err := run.Run(ctx, Command{Argv: argv, Env: reviewInspectEnv, Dir: dir, Stdin: stdin, Timeout: bound})
	if result, err = checkedResult(argv, result, err); err != nil {
		return nil, err
	}
	return OutputLines(result.Stdout), nil
}

// fetchHeadBlobs fetches from origin, the shared clone, in one transfer, each blob of head's tree
// that the review clone at dir lacks, within bound. jj reads no object a partial clone lacks and
// fetches none, so `jj new <head>` would fail on the first file the head changed; git lists the
// lacking blobs of the head's tree alone (`rev-list --objects --no-walk --missing=print`, which
// walks no parent), whose trees fetchReviewTrees has fetched, and fetches them by id
// (fetchLacking).
func fetchHeadBlobs(ctx context.Context, run Runner, dir, head string, bound time.Duration) error {
	return fetchLacking(ctx, run, dir, "", bound, head)
}

// fetchLacking lists each object the review clone at dir lacks of what `git rev-list --objects
// --no-walk --missing=print` with args lists, reading stdin ("" for none) and fetching nothing
// (inspectLines), and fetches those, its `?` lines, from origin, the shared clone, in one
// transfer, all within bound. It fetches them by id as git's own lazy fetch does: with no
// negotiation, and with the blob filter, so a tree comes with its whole subtree and no blob.
func fetchLacking(ctx context.Context, run Runner, dir, stdin string, bound time.Duration, args ...string) error {
	gitDir := "--git-dir=" + filepath.Join(dir, ".git")
	listed, err := inspectLines(ctx, run, dir, stdin, bound, slices.Concat([]string{"git", gitDir, "rev-list", "--objects", "--no-walk", "--missing=print"}, args)...)
	if err != nil {
		return err
	}
	var lacking strings.Builder
	for _, line := range listed {
		if id, missing := strings.CutPrefix(line, "?"); missing {
			lacking.WriteString(id + "\n")
		}
	}
	if lacking.Len() == 0 {
		return nil
	}
	fetch := []string{"git", gitDir, "-c", "fetch.negotiationAlgorithm=noop", "fetch", "--quiet", "--no-tags",
		"--no-write-fetch-head", "--recurse-submodules=no", "--filter=blob:none", "--upload-pack=" + reviewUploadPack, "--stdin", "origin"}
	result, err := run.Run(ctx, Command{Argv: fetch, Env: reviewProvisionEnv, Dir: dir, Stdin: lacking.String(), Timeout: bound})
	_, err = checkedResult(fetch, result, err)
	return err
}

// requireReviewHead refuses the review clone at dir unless the commit its git HEAD names is head,
// the one the daemon gives the reviewer (or, where it gives none, the one the provision brought it
// to): a reviewer reads the change through that HEAD, so a clone left at any other commit is
// refused, naming both, rather than handed to the reviewer.
func requireReviewHead(ctx context.Context, run Runner, dir, head string) error {
	result, err := RunChecked(ctx, run, []string{"git", "--git-dir=" + filepath.Join(dir, ".git"), "rev-parse", "HEAD"}, reviewInspectEnv, dir)
	if err != nil {
		return err
	}
	if at := strings.TrimSpace(result.Stdout); at != head {
		return fmt.Errorf("review clone %s stands on %s, not on %s, the head under review", dir, at, head)
	}
	return nil
}

// alternatesOf is the objects/info/alternates file of the review clone at dir, and whether one is
// there: a file that names another object store, which the clone's git would read objects from.
func alternatesOf(dir string) (string, bool, error) {
	alternates := filepath.Join(dir, ".git", "objects", "info", "alternates")
	if _, err := os.Lstat(alternates); err == nil {
		return alternates, true, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return alternates, false, fmt.Errorf("read the review clone's %s: %w", alternates, err)
	}
	return alternates, false, nil
}

// refuseAlternates refuses the new review clone at dir where its object store names another
// (alternatesOf): its git would read objects from a store that another role may write. A clone
// over file:// holds none, so this is a guard on git's own behaviour, and such a clone is refused
// rather than read.
func refuseAlternates(dir string) error {
	alternates, found, err := alternatesOf(dir)
	if err != nil || !found {
		return err
	}
	return fmt.Errorf("review clone %s: %s names another object store, which its git would read", dir, alternates)
}

// alternatesShown bounds what a log line quotes of a planted alternates file.
const alternatesShown = 1024

// remakeNamingAnotherStore removes the review clone at request.Dir where its object store names
// another (alternatesOf), and reports that it did, so the provision makes the clone again from the
// shared clone: a clone over file:// holds no such file, so one there was written into the clone
// since, and on the tmux runtime any pane can write it. It tells request.Log the file and what it
// names (its first alternatesShown bytes, read only from a regular file), so the planted path is
// on record, and removes the clone as the issue's workspace removal does (RemoveReviewClone). What
// the reviewer wrote in the clone goes with it.
func remakeNamingAnotherStore(request ReviewRequest) (bool, error) {
	alternates, found, err := alternatesOf(request.Dir)
	if err != nil || !found {
		return false, err
	}
	named := "a file that is no regular file"
	if file, err := os.OpenFile(alternates, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0); err == nil {
		if info, err := file.Stat(); err == nil && info.Mode().IsRegular() {
			body, _ := io.ReadAll(io.LimitReader(file, alternatesShown))
			named = strconv.Quote(strings.TrimSpace(string(body)))
		}
		_ = file.Close()
	}
	if request.Log != nil {
		request.Log(fmt.Sprintf("review clone %s: %s names another object store, %s, which its git would read; the clone is removed and made again from the shared clone", request.Dir, alternates, named))
	}
	if err := RemoveReviewClone(request.Dir); err != nil {
		return false, fmt.Errorf("remove review clone %s, whose %s names another object store: %w", request.Dir, alternates, err)
	}
	return true, nil
}

// fullCommitID is whether id is a commit id as git writes one in full, lower-case hex of SHA-1's
// 40 digits or SHA-256's 64: a head the daemon gives is read by git as an object id and never as
// an option, a ref or a revision expression.
func fullCommitID(id string) bool {
	if len(id) != 40 && len(id) != 64 {
		return false
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// inCheckoutPlace runs checkout, a step that writes the review clone's whole working copy, holding
// one of request's checkout places and given the checkout's bound, as Provision's own checkout is.
func inCheckoutPlace(ctx context.Context, request ReviewRequest, checkout func(bound time.Duration) error) error {
	slot := Request{CheckoutSlot: request.CheckoutSlot}
	release, err := slot.checkoutPlace(ctx)
	if err != nil {
		return fmt.Errorf("check out review clone %s: wait for a checkout's place: %w", request.Dir, err)
	}
	defer release()
	if err := checkout(slot.checkoutBound()); err != nil {
		return fmt.Errorf("check out review clone %s: %w", request.Dir, err)
	}
	return nil
}

// fetchForReview fetches origin's branches as the shared clone records them (its
// refs/remotes/origin) from origin, the shared clone, into the review clone at dir, pruning the
// ones the shared clone no longer has. Origin is the partial clone's promisor remote, so the fetch
// takes the clone's filter: commits alone (--filter=tree:0), with no tree or blob, the trees jj's
// reads of the review need being fetched after (fetchReviewTrees); a clone an earlier release
// made, with --filter=blob:none, takes the trees too.
func fetchForReview(ctx context.Context, run Runner, dir string) error {
	_, err := RunChecked(ctx, run, []string{"git", "--git-dir=" + filepath.Join(dir, ".git"), "fetch", "--quiet", "--no-tags",
		"--prune", "--recurse-submodules=no", "--upload-pack=" + reviewUploadPack, "origin", "+refs/remotes/origin/*:refs/remotes/origin/*"}, reviewProvisionEnv, dir)
	return err
}

// reviewHeadRef is the ref a review clone holds at the head the daemon gave its reviewer, which jj
// shows the reviewer as the remote bookmark head-under-review@legion: jj reads a commit only
// through a ref it imports, and a head fetched by its id has no other.
const reviewHeadRef = "refs/remotes/legion/head-under-review"

// errHeadOnlyAtOrigin is a refresh's answer where the shared clone does not hold the head under
// review and request.Origin is to fetch it: the clone already there is made again
// (ProvisionReviewClone), and the new one fetches it from origin.
var errHeadOnlyAtOrigin = errors.New("the head under review is no commit of the shared clone")

// reviewHead is the head the review clone at dir is to stand on, read under the shared clone's
// store lock once origin's branches are fetched (fetchForReview). Where the daemon gives a head
// (request.Head), it is that commit: fetched by its id from origin, the shared clone, where the
// branches did not bring it. Where the shared clone does not hold it either and request.Origin
// names a way to it, a fresh clone (fresh: dir was made by this provision, so its configuration is
// this provision's alone) fetches it straight from origin (fetchFromOrigin), and a clone already
// there answers errHeadOnlyAtOrigin, so it is made again first. It is refused only where it still
// cannot be had, naming it and the commit the shared clone records for Issue's branch, with what
// each fetch answered, since what the shared clone's refs say is no part of what the reviewer
// reads. The clone's reviewHeadRef is then set to it. Where the daemon gives no head, it is
// Issue's branch at origin, else DefaultBranch's, as the fetch recorded them.
func reviewHead(ctx context.Context, run Runner, request ReviewRequest, dir string, fresh bool) (string, error) {
	if request.Head == "" {
		for _, branch := range []string{Bookmark(request.Issue), request.DefaultBranch} {
			if branch == "" {
				continue
			}
			if at, err := originBranch(ctx, run, dir, branch); err != nil || at != "" {
				return at, err
			}
		}
		return "", fmt.Errorf("review clone of %s: the shared clone %s records neither %s nor %q at origin", request.Repo, request.Clone, Bookmark(request.Issue), request.DefaultBranch)
	}
	gitDir := "--git-dir=" + filepath.Join(dir, ".git")
	held, err := holdsCommit(ctx, run, dir, request.Head)
	if err != nil {
		return "", err
	}
	if !held {
		argv := []string{"git", gitDir, "fetch", "--quiet", "--no-tags", "--recurse-submodules=no", "--upload-pack=" + reviewUploadPack, "origin", request.Head}
		fetched, err := runCommand(ctx, run, argv, reviewProvisionEnv, dir)
		if err := answered(argv, fetched, err); err != nil {
			return "", err
		}
		if held, err = holdsCommit(ctx, run, dir, request.Head); err != nil {
			return "", err
		}
		answers := []string{"the shared clone answered: " + strings.TrimSpace(fetched.Stderr)}
		switch {
		case held:
		case request.Origin.IsZero():
			answers = append(answers, "no origin is given to fetch it from")
		case !fresh:
			return "", fmt.Errorf("%w: %s holds no %s", errHeadOnlyAtOrigin, request.Clone, request.Head)
		default:
			if failed := fetchFromOrigin(ctx, run, request, dir); failed != "" {
				answers = append(answers, failed)
			} else if held, err = holdsCommit(ctx, run, dir, request.Head); err != nil {
				return "", err
			} else if !held {
				answers = append(answers, fmt.Sprintf("origin %s answered its fetch and gave no such commit", request.Origin.URL))
			}
		}
		if !held {
			recorded, err := originBranch(ctx, run, dir, Bookmark(request.Issue))
			if err != nil {
				return "", err
			}
			if recorded == "" {
				recorded = "nothing"
			}
			return "", fmt.Errorf("review clone of %s: the head under review %s is no commit of the shared clone %s, whose %s at origin is %s, and it could not be had (%s)",
				request.Repo, request.Head, request.Clone, Bookmark(request.Issue), recorded, strings.Join(answers, "; "))
		}
	}
	if _, err := RunChecked(ctx, run, []string{"git", gitDir, "update-ref", reviewHeadRef, request.Head}, reviewProvisionEnv, dir); err != nil {
		return "", err
	}
	return request.Head, nil
}

// fetchFromOrigin fetches request.Head straight into the review clone at dir, one this provision
// has just made, from request.Origin.URL, the issue's recorded repository, with request.Origin's
// credential, made for this fetch and removed after it, and answers why it could not, "" where git
// fetched it. Nothing of the shared clone is read: neither the URL its configuration names nor any
// other key of it, so no url.<base>.insteadOf, http.proxy or credential helper another role
// planted there sees the fetch or its credential. The fetch reads the new clone's configuration
// alone, which this provision made and nothing else has written, and no global or system
// configuration, with the fsmonitor off and no hook (the runner's pins), every credential helper
// configured before request.Origin's reset, and that URL's one transport alone: https for GitHub,
// the file transport for a local repository, and nothing else, so a URL that names a command
// (ext::) or any other transport is never fetched from. It writes no FETCH_HEAD and starts no gc.
// The four pack settings are on its command line (isolatedGit), since its credential carries
// GIT_CONFIG pairs of its own. origin sends every object of the head that no commit the clone
// holds reaches, and the clone holds the commits alone (--filter=tree:0), with no tree. So the
// fetch recurses into no submodule (--recurse-submodules=no), whose configuration git would first
// read from the tree of the clone's HEAD, which the clone lacks and which this fetch's one
// transport cannot fetch from the shared clone. And it names a filter, blob:limit=1g, which makes
// git index origin's pack as a promisor pack, so that its connectivity check takes each tree
// origin left out, as reachable from the clone's commits, for a promisor's: fetchReviewTrees then
// fetches those from origin, the shared clone, and the head's checkout its blobs. GitHub refuses a
// file over 100 MiB, so the limit leaves out no blob; a local repository's upload-pack takes no
// filter, warns, and sends every one. git records the URL as a promisor remote in the new clone's
// configuration (remote.<url>.promisor and partialclonefilter; for a local repository's path it
// warns that a remote's name cannot begin with '/', and fetches all the same): no fetch of a
// provision reads it, each naming origin, and git's lazy fetch asks origin, the promisor its
// configuration names first.
func fetchFromOrigin(ctx context.Context, run Runner, request ReviewRequest, dir string) string {
	url := request.Origin.URL
	protocol := ""
	switch {
	case strings.HasPrefix(url, "https://"):
		protocol = "https"
	case filepath.IsAbs(url):
		protocol = "file"
	default:
		return fmt.Sprintf("origin %q is neither GitHub over https nor a local repository, so nothing was fetched from it", url)
	}
	credential, err := request.Origin.credential()
	if err != nil {
		return fmt.Sprintf("no credential to fetch it from origin %s: %v", url, err)
	}
	defer func() { _ = credential.remove() }()
	argv := slices.Concat(isolatedGit, []string{"-c", "core.fsmonitor=false", "--git-dir=" + filepath.Join(dir, ".git"), "fetch", "--quiet", "--no-tags",
		"--no-write-fetch-head", "--no-auto-gc", "--recurse-submodules=no", "--filter=blob:limit=1g", url, request.Head})
	env := slices.Concat(isolatedGitConfig, []string{"GIT_ALLOW_PROTOCOL=" + protocol}, credential.env)
	result, err := runCommandTimeout(ctx, run, argv, env, dir, CloneTimeout)
	result.Stderr = credential.scrub(result.Stderr)
	if err := answered(argv, result, err); err != nil {
		return credential.scrub(fmt.Sprintf("its fetch from origin %s did not answer: %v", url, err))
	}
	if result.ExitCode != 0 {
		return fmt.Sprintf("origin %s answered: %s", url, strings.TrimSpace(result.Stderr))
	}
	return ""
}

// originBranch is the commit the review clone at dir records for branch at origin, as its last
// fetch of the shared clone's record brought it, "" where it records none.
func originBranch(ctx context.Context, run Runner, dir, branch string) (string, error) {
	argv := []string{"git", "--git-dir=" + filepath.Join(dir, ".git"), "rev-parse", "--verify", "--quiet",
		"refs/remotes/origin/" + branch + "^{commit}"}
	found, err := runCommand(ctx, run, argv, reviewInspectEnv, dir)
	if err := answered(argv, found, err); err != nil {
		return "", err
	}
	if found.ExitCode != 0 {
		return "", nil
	}
	return strings.TrimSpace(found.Stdout), nil
}

// pointOriginHeadAtDefault makes the review clone's refs/remotes/origin/HEAD name the issue's
// default branch at origin, or removes it where the clone records no such branch, before
// `jj git init --colocate` reads it. jj writes the branch origin's HEAD names into the repository's
// configuration as its trunk() alias, `<branch>@origin`, with no present() around it. The clone is
// a clone of the shared clone, whose HEAD can name the issue's own branch, and once that branch
// leaves origin every jj command of the clone fails resolving trunk(): jj 0.46 resolves it for the
// short prefixes of each commit it prints, so the next provision's `jj new` fails too. The default
// branch is what trunk() means, and with no origin HEAD jj keeps its built-in trunk(), which
// names its branches through present().
func pointOriginHeadAtDefault(ctx context.Context, run Runner, dir, defaultBranch string) error {
	gitDir := "--git-dir=" + filepath.Join(dir, ".git")
	at, err := originBranch(ctx, run, dir, defaultBranch)
	if err != nil {
		return err
	}
	argv := []string{"git", gitDir, "update-ref", "--no-deref", "-d", "refs/remotes/origin/HEAD"}
	if at != "" {
		argv = []string{"git", gitDir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/" + defaultBranch}
	}
	_, err = RunChecked(ctx, run, argv, reviewProvisionEnv, dir)
	return err
}

// holdsCommit is whether the review clone at dir holds commit, a full commit id, as a commit. It
// fetches nothing (reviewInspectEnv): a commit the clone lacks is fetched by reviewHead's own
// fetch, which names what it fetches.
func holdsCommit(ctx context.Context, run Runner, dir, commit string) (bool, error) {
	argv := []string{"git", "--git-dir=" + filepath.Join(dir, ".git"), "cat-file", "-e", commit + "^{commit}"}
	found, err := runCommand(ctx, run, argv, reviewInspectEnv, dir)
	if err := answered(argv, found, err); err != nil {
		return false, err
	}
	return found.ExitCode == 0, nil
}

// RemoveReviewClone removes the reviewer's clone at dir, which its issue's workspace removal does
// with the workspace. It refuses a dir reached through a link in the layout below the state
// directory first (refuseSymlinkedLayout), as Remove and ProvisionReviewClone do, so no step of it
// follows a link. It renames the clone aside (removingSuffix, as Remove does), so a kill in the
// slower delete after leaves no half a clone at dir, which ProvisionReviewClone would otherwise
// take for a whole one; an aside an earlier removal left is cleared first.
func RemoveReviewClone(dir string) error {
	if err := refuseSymlinkedLayout(dir, dir); err != nil {
		return err
	}
	aside := removingPath(dir)
	if err := rolefile.RemoveTree(aside); err != nil {
		return fmt.Errorf("clear a stale removal of review clone %s: %w", dir, err)
	}
	if exists, err := pathExists(dir); err != nil {
		return err
	} else if exists {
		if err := os.Rename(dir, aside); err != nil {
			return fmt.Errorf("rename review clone %s aside before removing it: %w", dir, err)
		}
	}
	return rolefile.RemoveTree(aside)
}
