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

// emptyNegotiation is what git 2.47.3 printed on standard error, exit 128, for `git fetch
// --negotiate-only --negotiation-tip=<sha> <bare>` where the bare repository holds no ref: a
// fetch negotiation fails against a destination with no commit at all.
const emptyNegotiation = "fatal: expected 'acknowledgments', received 'packfile'"

// A push that R1 of dispatch://INFRA-3524's spec clears, made to a local bare origin, files
// refs/remotes/origin/main at the commit it sent, X, and `git remote set-url` then points origin
// at another destination that the reads of what a destination holds reach: the nineteenth case
// of R10's check c10. X adds a line the rules refuse, and so does its parent C, in a path of its
// own; each case pushes X, through Guard.Push under the fixture rule file, as the first push of
// main to the new destination, and the push is bounded by what that destination lists
// (destinationHolds). The rows first show what each destination answers, or they would prove
// nothing: what `git ls-remote --heads --tags` and a plain `git ls-remote` of it list in the
// clone, and what the clone's fetch negotiation with it answers. A stand-in git first on the
// guard's PATH logs each read the guard makes (readsLogged).
//
// An empty repository fails the negotiation (emptyNegotiation) and lists no ref at all: it holds
// no commit, so the tracking ref at X bounds nothing, and the push reads every commit it sends,
// refused over C and over X, after the guard's three reads, the third the plain ls-remote. The
// destination still holds no ref after it. At 6d825f72, which let the tracking ref bound a push
// whose negotiation failed, it passed, and the empty destination would have taken X.
//
// A repository whose only ref is refs/meta/x, at C, lists nothing to `git ls-remote --heads
// --tags`, and its negotiation answers C: the negotiation's answer bounds the push alone, so it is
// refused over X and not over C, which the destination holds, after the two reads alone, since
// the third can change nothing where the negotiation answers.
//
// A repository like that one, with protocol.version=0 in the clone's configuration, which the
// reads carry as the push's own gits do (as c10's seventh case sets it), fails the negotiation
// (v0Negotiation), and a plain `git ls-remote` of it lists refs/meta/x. A destination that lists a
// ref keeps the base's bound, the tracking refs with the advertised commits beside them, so the
// push of X, which the tracking ref names, passes, as on the base, although that destination holds
// X no more than the empty one does. That is the limit R10 and the spec's "What R1 does not cover"
// name: where the negotiation fails against a destination that lists a ref, a tracking ref that a
// cleared push to a local path filed still bounds the private-name rules, and the shared check,
// which bounds its range by the destination's own refs, still reads those commits.
func TestAPushAfterASetURLIsBoundedByWhatTheNewDestinationLists(t *testing.T) {
	const class = leakguardtest.RulesHostClass
	refused := "the runner answers at " + leakguardtest.RulesHost + "\n"
	for _, tc := range []struct {
		name string
		// held is whether the destination holds C at refs/meta/x, its only ref.
		held bool
		// v0 is whether the clone's configuration sets protocol.version=0.
		v0 bool
		// plain is whether the guard makes the third read, the plain ls-remote of the destination.
		plain bool
		// want is the report of the push of X, nil where it passes.
		want []string
	}{
		{
			name:  "an empty repository",
			plain: true,
			want:  []string{"c.md: " + class, "x.md: " + class},
		},
		{
			name: "a repository whose only ref is outside heads and tags, the negotiation answering",
			held: true,
			want: []string{"x.md: " + class},
		},
		{
			// The limit of R10: the tracking ref bounds the push, as on the base.
			name:  "a repository whose only ref is outside heads and tags, served on protocol v0",
			held:  true,
			v0:    true,
			plain: true,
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
				if !errors.As(err, &exit) || exit.ExitCode() != 128 || !strings.Contains(out, emptyNegotiation) {
					t.Fatalf("the negotiation in the clone answered %q (%v), want %q and exit 128: the case would prove nothing", out, err, emptyNegotiation)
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
			wantReads, wantPlain := 2, 0
			if tc.plain {
				wantReads, wantPlain = 3, 1
			}
			logged, err := os.ReadFile(reads)
			if err != nil {
				t.Fatalf("the reads' log: %v; want the guard to have made its reads through the stand-in git", err)
			}
			if n, plain := strings.Count(string(logged), "\n"), strings.Count(string(logged), " ls-remote -- "); n != wantReads || plain != wantPlain {
				t.Errorf("the guard made %d reads of what the destination holds, %d of them the plain ls-remote, want %d and %d:\n%s", n, plain, wantReads, wantPlain, logged)
			}
			if listed := fixture.Out(repo, "git", "ls-remote", destination); listed != listing {
				t.Errorf("git ls-remote of the destination lists %q after the push's check, want %q as before it", listed, listing)
			}
		})
	}
}
