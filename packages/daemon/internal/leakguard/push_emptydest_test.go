package leakguard

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// noCommonNegotiation is what git 2.47.3 printed on standard error, exit 128, for `git fetch
// --negotiate-only --negotiation-tip=<sha> <bare>` where the bare repository shares no commit with
// <sha>: one that holds no ref, one whose only branch holds an unrelated commit, and one that
// holds none of an orphan commit's history. A fetch negotiation fails against such a destination.
const noCommonNegotiation = "fatal: expected 'acknowledgments', received 'packfile'"

// A push that R1 of dispatch://INFRA-3524's spec clears, made to a local bare origin, files
// refs/remotes/origin/main at the commit it sent, X, and `git remote set-url` then points origin
// at another destination that the reads of what a destination holds reach: the nineteenth case
// of R10's check c10. X adds a line the rules refuse, and so does its parent C, in a path of its
// own; each case pushes X, through Guard.Push under the fixture rule file, as the first push of
// main to the new destination, and the push is bounded by what that destination says it holds
// (destinationHolds): wherever one of its two reads answers, the tracking ref at X bounds
// nothing. The rows first show what each destination answers, or they would prove nothing: what
// `git ls-remote --heads --tags` and a plain `git ls-remote` of it list in the clone, and what
// the clone's fetch negotiation with it answers. A stand-in git first on the guard's PATH logs
// each read the guard makes (readsLogged): the advertised read and the negotiation, two in each
// case.
//
// An empty repository fails the negotiation (noCommonNegotiation), and its advertised read lists
// no ref: nothing bounds the push, which reads every commit it sends, refused over C and over X.
// The destination still holds no ref after it. At 6d825f72, which let the tracking ref bound a
// push whose negotiation failed, it passed, and the empty destination would have taken X.
//
// A repository whose only ref is refs/meta/x, at C, lists nothing to `git ls-remote --heads
// --tags`, and its negotiation answers C: the negotiation's answer bounds the push alone, so it is
// refused over X and not over C, which the destination holds. A copy that read every commit where
// the heads-and-tags read lists nothing (spec v32's text) refused it over C too.
//
// A repository like that one, with protocol.version=0 in the clone's configuration, which the
// reads carry as the push's own gits do (as c10's seventh case sets it), fails the negotiation
// (v0Negotiation), while its advertised read answers and lists no ref: nothing bounds the push,
// which reads every commit it sends, refused over C and over X, although the destination holds C.
// That is what R10 accepts to fail closed where the negotiation fails against a destination that
// holds refs outside refs/heads and refs/tags. At 7ad16fb5, which let the tracking ref bound a
// push whose negotiation failed against a destination that lists a ref, it passed.
func TestAPushAfterASetURLIsBoundedByWhatTheNewDestinationLists(t *testing.T) {
	const class = leakguardtest.RulesHostClass
	refused := "the runner answers at " + leakguardtest.RulesHost + "\n"
	for _, tc := range []struct {
		name string
		// held is whether the destination holds C at refs/meta/x, its only ref.
		held bool
		// v0 is whether the clone's configuration sets protocol.version=0.
		v0 bool
		// want is the report of the push of X, nil where it passes.
		want []string
	}{
		{
			name: "an empty repository",
			want: []string{"c.md: " + class, "x.md: " + class},
		},
		{
			name: "a repository whose only ref is outside heads and tags, the negotiation answering",
			held: true,
			want: []string{"x.md: " + class},
		},
		{
			name: "a repository whose only ref is outside heads and tags, served on protocol v0",
			held: true,
			v0:   true,
			want: []string{"c.md: " + class, "x.md: " + class},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			fixture := fixturegit.Isolated(t, t.TempDir())
			repo, origin, destination := filepath.Join(root, "repo"), filepath.Join(root, "origin.git"), filepath.Join(root, "destination.git")
			fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
			fixture.Run(root, fixturegit.InitBare(origin, "main")...)
			fixture.Run(root, fixturegit.InitBare(destination, "main")...)
			commitFiles(t, fixture, repo, map[string]string{"README.md": "one\n"}, "the clone's first commit")
			c := commitFiles(t, fixture, repo, map[string]string{"c.md": refused}, "C, a commit that adds the refused line")
			x := commitFiles(t, fixture, repo, map[string]string{"x.md": refused}, "X, a commit on C that adds the refused line")
			// The push R1 clears, made with the fixture's git, which runs no hook, as git makes it
			// once the hook exits 0: it files origin's tracking ref at X.
			fixture.Run(repo, "git", "remote", "add", "origin", origin)
			fixture.Run(repo, "git", "push", "--quiet", "origin", "HEAD:refs/heads/main")
			if filed := fixture.Run(repo, "git", "rev-parse", "refs/remotes/origin/main"); filed != x {
				t.Fatalf("refs/remotes/origin/main is at %s, want X, %s: the case would prove nothing", filed, x)
			}
			listing := ""
			if tc.held {
				fixture.Run(repo, "git", "push", "--quiet", destination, c+":refs/meta/x")
				listing = c + "\trefs/meta/x\n"
			}
			fixture.Run(repo, "git", "remote", "set-url", "origin", destination)
			if tc.v0 {
				fixture.Run(repo, "git", "config", "protocol.version", "0")
			}
			if listed := fixture.Out(repo, "git", "ls-remote", "--heads", "--tags", destination); listed != "" {
				t.Fatalf("git ls-remote --heads --tags of the destination in the clone lists %q, want nothing: the case would prove nothing", listed)
			}
			if listed := fixture.Out(repo, "git", "ls-remote", destination); listed != listing {
				t.Fatalf("git ls-remote of the destination in the clone lists %q, want %q: the case would prove nothing", listed, listing)
			}
			negotiation := []string{"git", "fetch", "--negotiate-only", "--negotiation-tip=" + x, destination}
			var exit *exec.ExitError
			switch out, err := fixture.Try(repo, negotiation...); {
			case tc.v0:
				if !errors.As(err, &exit) || exit.ExitCode() != 255 || out != strings.Join(v0Negotiation, "\n")+"\n" {
					t.Fatalf("the negotiation in the clone under its protocol.version=0 answered %q (%v), want %q and exit 255: the case would prove nothing", out, err, v0Negotiation)
				}
			case tc.held:
				if err != nil || out != c+"\n" {
					t.Fatalf("the negotiation in the clone answered %q (%v), want C, %s: the case would prove nothing", out, err, c)
				}
			default:
				if !errors.As(err, &exit) || exit.ExitCode() != 128 || !strings.Contains(out, noCommonNegotiation) {
					t.Fatalf("the negotiation in the clone answered %q (%v), want %q and exit 128: the case would prove nothing", out, err, noCommonNegotiation)
				}
			}
			path, reads := readsLogged(t)
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public, path)
			err := guard.Push(bound(t), PushRequest{
				Dir:     repo,
				Remote:  "origin",
				URL:     destination,
				Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: x, RemoteRef: "refs/heads/main", RemoteSHA: noSHA}},
			})
			wantRefused(t, err, tc.want)
			if n := countLines(t, reads); n != 2 {
				logged, _ := os.ReadFile(reads)
				t.Errorf("the guard made %d reads of what the destination holds, want 2, the advertised read and the negotiation:\n%s", n, logged)
			}
			if listed := fixture.Out(repo, "git", "ls-remote", destination); listed != listing {
				t.Errorf("git ls-remote of the destination lists %q after the push's check, want %q as before it", listed, listing)
			}
		})
	}
}

// After the same push to a local bare origin that R1 clears, which files a tracking ref at the
// commit it sent, and the same `git remote set-url`, the destination speaks protocol v2 and shares
// no commit with the pushed tip, so the negotiation fails (noCommonNegotiation) while the
// advertised read answers and lists the destination's branch: the twentieth case of R10's check
// c10. The advertised commits the clone holds bound the push alone (destinationHolds), and the
// tracking ref bounds nothing, so each push is refused and the destination's refs are what they
// were. The rows first show that the tracking ref is at the pushed commit, that the advertised read
// lists a ref, and that the clone's own negotiation with the destination exits 128 with
// noCommonNegotiation, or they would prove nothing; a stand-in git first on the guard's PATH logs
// the guard's reads (readsLogged), the advertised read and the negotiation.
//
// In the first case the destination's only branch holds a commit of its own, as a new repository
// made with a README does, and the clone pushes main, whose commits C and X each add a line the
// rules refuse, as a new branch feature (`git push origin main:refs/heads/feature`): the
// advertised read lists main at a commit the clone does not hold, so nothing bounds the push,
// refused over C and over X. In the second the destination's main is the clone's first commit,
// and the clone pushes an orphan branch, whose one commit O adds a line the rules refuse, as a new
// branch: the advertised read lists main at a commit the clone holds, which bounds the push alone,
// and O, which it does not reach, is refused. At 7ad16fb5, which let the tracking ref bound a push
// whose negotiation failed against a destination that lists a ref, both pushes passed, and the
// destination would have taken the refused commits.
func TestAPushAfterASetURLToADestinationSharingNoCommitIsBoundedByItsAdvertisedRefs(t *testing.T) {
	const class = leakguardtest.RulesHostClass
	refused := "the runner answers at " + leakguardtest.RulesHost + "\n"
	for _, tc := range []struct {
		name string
		// build makes the case's clone in root, and the destination's own commits, and answers the
		// clone and the update the push is made of, whose remote ref is new to the destination.
		build func(t *testing.T, fixture fixturegit.Runner, root, destination string) (repo string, update Update)
		// want is the report of the push.
		want []string
	}{
		{
			name: "a destination whose only branch holds an unrelated commit",
			build: func(t *testing.T, fixture fixturegit.Runner, root, destination string) (string, Update) {
				seed := filepath.Join(root, "seed")
				fixture.Run(root, fixturegit.InitWorkTree(seed, "main")...)
				commitFiles(t, fixture, seed, map[string]string{"README.md": "# destination\n"}, "the destination's README")
				fixture.Run(seed, "git", "push", "--quiet", destination, "main")
				repo := filepath.Join(root, "repo")
				fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
				commitFiles(t, fixture, repo, map[string]string{"README.md": "one\n"}, "the clone's first commit")
				commitFiles(t, fixture, repo, map[string]string{"c.md": refused}, "C, a commit that adds the refused line")
				x := commitFiles(t, fixture, repo, map[string]string{"x.md": refused}, "X, a commit on C that adds the refused line")
				return repo, Update{LocalRef: "refs/heads/main", LocalSHA: x, RemoteRef: "refs/heads/feature", RemoteSHA: noSHA}
			},
			want: []string{"c.md: " + class, "x.md: " + class},
		},
		{
			name: "an orphan branch to a destination whose branch shares history with the clone's main",
			build: func(t *testing.T, fixture fixturegit.Runner, root, destination string) (string, Update) {
				repo := filepath.Join(root, "repo")
				fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
				first := commitFiles(t, fixture, repo, map[string]string{"README.md": "one\n"}, "the clone's first commit")
				fixture.Run(repo, "git", "push", "--quiet", destination, first+":refs/heads/main")
				fixture.Run(repo, "git", "checkout", "--quiet", "--orphan", "orphan")
				fixture.Run(repo, "git", "rm", "--quiet", "-r", "--cached", ".")
				if err := os.Remove(filepath.Join(repo, "README.md")); err != nil {
					t.Fatal(err)
				}
				o := commitFiles(t, fixture, repo, map[string]string{"o.md": refused}, "O, an orphan commit that adds the refused line")
				return repo, Update{LocalRef: "refs/heads/orphan", LocalSHA: o, RemoteRef: "refs/heads/orphan", RemoteSHA: noSHA}
			},
			want: []string{"o.md: " + class},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			fixture := fixturegit.Isolated(t, t.TempDir())
			origin, destination := filepath.Join(root, "origin.git"), filepath.Join(root, "destination.git")
			fixture.Run(root, fixturegit.InitBare(origin, "main")...)
			fixture.Run(root, fixturegit.InitBare(destination, "main")...)
			repo, update := tc.build(t, fixture, root, destination)
			// The push R1 clears, made with the fixture's git, which runs no hook, as git makes it
			// once the hook exits 0: it files origin's tracking ref at the pushed commit.
			fixture.Run(repo, "git", "remote", "add", "origin", origin)
			fixture.Run(repo, "git", "push", "--quiet", "origin", update.LocalRef+":"+update.RemoteRef)
			tracking := "refs/remotes/origin/" + strings.TrimPrefix(update.RemoteRef, "refs/heads/")
			if filed := fixture.Run(repo, "git", "rev-parse", tracking); filed != update.LocalSHA {
				t.Fatalf("%s is at %s, want the pushed commit %s: the case would prove nothing", tracking, filed, update.LocalSHA)
			}
			fixture.Run(repo, "git", "remote", "set-url", "origin", destination)
			if listed := fixture.Out(repo, "git", "ls-remote", "--heads", "--tags", destination); !strings.HasSuffix(listed, "\trefs/heads/main\n") {
				t.Fatalf("git ls-remote --heads --tags of the destination in the clone lists %q, want its main: the case would prove nothing", listed)
			}
			listing := fixture.Out(repo, "git", "ls-remote", destination)
			var exit *exec.ExitError
			if out, err := fixture.Try(repo, "git", "fetch", "--negotiate-only", "--negotiation-tip="+update.LocalSHA, destination); !errors.As(err, &exit) || exit.ExitCode() != 128 || !strings.Contains(out, noCommonNegotiation) {
				t.Fatalf("the negotiation in the clone answered %q (%v), want %q and exit 128: the case would prove nothing", out, err, noCommonNegotiation)
			}
			path, reads := readsLogged(t)
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public, path)
			err := guard.Push(bound(t), PushRequest{Dir: repo, Remote: "origin", URL: destination, Updates: []Update{update}})
			wantRefused(t, err, tc.want)
			if n := countLines(t, reads); n != 2 {
				logged, _ := os.ReadFile(reads)
				t.Errorf("the guard made %d reads of what the destination holds, want 2, the advertised read and the negotiation:\n%s", n, logged)
			}
			if listed := fixture.Out(repo, "git", "ls-remote", destination); listed != listing {
				t.Errorf("git ls-remote of the destination lists %q after the push's check, want %q as before it", listed, listing)
			}
		})
	}
}

// After the same push to a local bare origin that R1 clears, which files refs/remotes/origin/main
// at the commit it sent, X, and the same `git remote set-url`, the destination holds X's parent C
// at its main, so the fetch negotiation with it answers C, while its advertised read, `git
// ls-remote --heads --tags`, fails. Where the negotiation answers, the remote-tracking refs bound
// nothing, whatever the advertised read did (destinationHolds): the negotiation's C bounds the
// push alone, and the first push of X as a new branch is refused over X, which adds a line the
// rules refuse and which the destination does not hold, and not over C, which adds one too and
// which the destination holds. A stand-in git first on the guard's PATH fails every `ls-remote
// --heads --tags` and runs the real git for every other call. The row first shows that the
// tracking ref is at X, that the real git's advertised read of the destination lists its main at
// C, that the stand-in fails that read, and that the stand-in's negotiation answers C, each in the
// clone, or it would prove nothing. The guard's reads then answer alone, with ^C, the
// negotiation's answer, and no line of the advertised read's. A copy of destinationHolds that
// answered alone only where the advertised read answered (`advertisedErr == nil`, as the review of
// cybermonklabs/legion#5914 changed it) let the tracking ref at X bound the push, which passed,
// and the destination would have taken X.
func TestAPushAfterASetURLWhoseAdvertisedReadFailsIsBoundedByTheNegotiationAlone(t *testing.T) {
	const class = leakguardtest.RulesHostClass
	refused := "the runner answers at " + leakguardtest.RulesHost + "\n"
	root := t.TempDir()
	fixture := fixturegit.Isolated(t, t.TempDir())
	repo, origin, destination := filepath.Join(root, "repo"), filepath.Join(root, "origin.git"), filepath.Join(root, "destination.git")
	fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
	fixture.Run(root, fixturegit.InitBare(origin, "main")...)
	fixture.Run(root, fixturegit.InitBare(destination, "main")...)
	commitFiles(t, fixture, repo, map[string]string{"README.md": "one\n"}, "the clone's first commit")
	c := commitFiles(t, fixture, repo, map[string]string{"c.md": refused}, "C, a commit that adds the refused line")
	x := commitFiles(t, fixture, repo, map[string]string{"x.md": refused}, "X, a commit on C that adds the refused line")
	// The push R1 clears, made with the fixture's git, which runs no hook, as git makes it once the
	// hook exits 0: it files origin's tracking ref at X.
	fixture.Run(repo, "git", "remote", "add", "origin", origin)
	fixture.Run(repo, "git", "push", "--quiet", "origin", "HEAD:refs/heads/main")
	if filed := fixture.Run(repo, "git", "rev-parse", "refs/remotes/origin/main"); filed != x {
		t.Fatalf("refs/remotes/origin/main is at %s, want X, %s: the case would prove nothing", filed, x)
	}
	fixture.Run(repo, "git", "push", "--quiet", destination, c+":refs/heads/main")
	fixture.Run(repo, "git", "remote", "set-url", "origin", destination)
	if listed, want := fixture.Out(repo, "git", "ls-remote", "--heads", "--tags", destination), c+"\trefs/heads/main\n"; listed != want {
		t.Fatalf("git ls-remote --heads --tags of the destination in the clone lists %q, want its main at C, %q: the case would prove nothing", listed, want)
	}
	bin := t.TempDir()
	writeProgram(t, bin, "git", `case " $* " in
*" ls-remote --heads --tags "*) echo 'fatal: the stand-in fails the advertised read' >&2; exit 128 ;;
esac
exec `+shQuote(fixturegit.CompiledGit(t))+` "$@"
`)
	standIn := filepath.Join(bin, "git")
	var exit *exec.ExitError
	if out, err := fixture.Try(repo, standIn, "ls-remote", "--heads", "--tags", "--", destination); !errors.As(err, &exit) || exit.ExitCode() != 128 {
		t.Fatalf("the stand-in's git ls-remote --heads --tags of the destination in the clone answered %q (%v), want exit 128: the case would prove nothing", out, err)
	}
	if out, err := fixture.Try(repo, standIn, "fetch", "--negotiate-only", "--negotiation-tip="+x, destination); err != nil || out != c+"\n" {
		t.Fatalf("the stand-in's negotiation in the clone answered %q (%v), want C, %s: the case would prove nothing", out, err, c)
	}
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public, pathWith(bin))
	not, alone, err := guard.destinationHolds(bound(t), repo, destination, []string{x})
	if err != nil || !alone {
		t.Errorf("the reads answered %v, alone %t; want the negotiation's answer to bound the push alone, the advertised read failing", err, alone)
	}
	if want := "^" + c + "\n"; not != want {
		t.Errorf("the destination is taken to hold %q, want the negotiation's C alone, %q, the advertised read failing", not, want)
	}
	err = guard.Push(bound(t), PushRequest{
		Dir:     repo,
		Remote:  "origin",
		URL:     destination,
		Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: x, RemoteRef: "refs/heads/feature", RemoteSHA: noSHA}},
	})
	wantRefused(t, err, []string{"x.md: " + class})
}
