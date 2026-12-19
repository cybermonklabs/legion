// Command dispatch-route-adopt carries a branch made before Dispatch's routes moved into a file
// each across main's change. A merge of main into such a branch leaves routes_table.go in
// conflict, routes_shapes.go only where the branch changed it too, and read_classes.go where the
// branch changed readClasses.
//
// Before the change (main at 80bccafa8c18) every route of internal/dispatch/api was one row of
// routes() in routes_table.go, and what else was known of it stood beside the table, keyed
// "<method> <pattern>": the maps writeClasses, idRoutes and routeScopes and the list
// approveScopeRoutes in routes_table.go, the map readClasses in read_classes.go, and the map
// routeShapes in routes_shapes.go. In the new layout each route is one file of its own,
// route_<path>+<method>.go (routeFileName says how a pattern is written), whose one declaration
// states every one of those facts, so two branches that add different routes touch no file in
// common.
//
// The declaration states who may call the route in one field, Caller, the route's caller rule
// (callerRule, route_callers.go), where the old row states an auth column and a routeScopes entry.
// The tool writes Caller from the two: authPublic is callerNone, authBearer callerBearer, and
// authAny callerSignedIn with no scopes, callerPerson with person and callerPersonApprove with
// person and approve; the scopes' comments stand above it. It refuses a row it cannot map so. A
// callerBearer rule is written with no Refusal, the code the route gives a caller it refuses,
// which the old row does not state. The two old fields cannot say that a route is the caller's
// own session's, a browser's, the Legion daemon's, a results token's, an author's, a follower's, a
// subscription remover's, a listed reader's, a service caller's, one no project-scoped credential
// calls or a project controller's writer's, which the old layout's handler checked itself, so the
// tool writes such a route as the two map it, and the person who adopts the branch states its
// rule by hand (callerOwnSession, callerBrowser, callerLegionDaemon, callerRoleHolderDaemon,
// callerResultsToken, callerAuthor, callerFollower, callerSubscriptionRemover,
// callerProjectRepositoryReader, callerServiceAlone, callerUnscoped, callerProjectController) and
// deletes the handler's own copy of that check: the tool deletes no check of a handler. register
// refuses to start, naming the route, for a callerBearer rule with no Refusal and for a write into
// the session its path names whose rule holds no session (callerRuleRefusals), and
// TestEveryRouteDeclaresWhoMayCallIt in package api names each such route. Neither refuses a route
// written as callerSignedIn that needs one of those rules: only the person who adopts the branch
// states that rule.
//
// Usage, from packages/envoy of a checkout that holds this command, with the branch to adopt on a
// clean tree:
//
//	go run ./cmd/dispatch-route-adopt [-C <worktree>] [<revision>]
//
// It makes the merge itself: do not merge first. <revision> is what to merge: main as the remote
// has it by default, which jj names main@origin and git origin/main. -C names the worktree to
// adopt, which a branch made before the move needs, since that branch does not hold this command
// until the merge brings it in: run it from a checkout of main (or of the branch that adds it)
// with -C naming the branch's worktree.
//
// It works in three steps, in this order:
//
//  1. It refuses a tree that is mid-merge, naming the commands that return it and what they cost
//     (any resolution already made in that merge is lost): `git -C <tree> merge --abort`; under
//     jj, where the merge is the working-copy commit, `jj -R <tree> abandon @`, then
//     `jj -R <tree> edit` of the merge's first parent where that parent is empty, or
//     `jj -R <tree> new` on it where it holds work, since `jj abandon @` alone leaves a new
//     working copy on the same two parents. It refuses a tree that holds changes, saying to
//     commit them or stash them with `git -C <tree> stash -u` (-u, because
//     `git status --porcelain` counts an untracked file, which a plain `git stash` leaves), or
//     under jj to describe them and run `jj -R <tree> new`. <tree> is the tree it adopts, written
//     into every command it names, since the person runs it with -C from another checkout.
//  2. It reads both sides, the merge base and both splits, and settles every file it will write
//     and every three-way merge, so a branch it cannot adopt is refused with the tree as it was.
//  3. It makes the merge (`git merge --no-commit --no-ff`; `jj new <branch side> <revision>`),
//     checks that git left MERGE_HEAD at the revision it read, and writes. A failure after the
//     merge is made names the commands that return the tree to the branch.
//
// A checkout jj answers for (`jj root`) is resolved with jj: it makes the merge commit from a fresh
// empty `@` (`jj new <branch>` first), commits are read from jj's git store (`jj git root`),
// nothing is staged, and the conflicts left are the ones `jj file list` reports.
//
// One side of the merge holds the old layout and the other side the new one, in either order: a
// branch made before the move merging main, or the move's own branch merging a main that still
// had the old table (how the move itself was carried across main). The tool splits the old layout
// at the merge base and at the old-layout side into one file per route, with the splitter that
// wrote main's route files, and compares the two splits route by route:
//
//   - a route the old-layout side added is written;
//   - a route the old-layout side changed is merged into the file the other side holds (git
//     merge-file, HEAD's side first and MERGE_HEAD's last), and a file the merge leaves in
//     conflict carries git's markers and is named among what is left. Under git it is also
//     written into the index in conflict (stage 1 the merge base, 2 HEAD's side, 3 MERGE_HEAD's,
//     each that side's own bytes); under jj it is plain content, not a jj conflict, and only the
//     report names it;
//   - a route the old-layout side removed is deleted, where the other side's file is still the
//     one the merge base held, and is named among what is left where the other side has changed
//     it since.
//
// routes_table.go, routes_shapes.go and read_classes.go are then taken whole from the new side, and
// read_classes.go is removed where the new side removed it. An edit the old-layout side made to any
// of them outside the moved entries - a type, a helper, a comment, routes() itself - is printed as
// a diff for the person to carry by hand, since nothing can place it mechanically.
// testdata/routes.txt, which the new layout does not commit, is removed. Every file it writes or
// removes is staged; it changes no other file. It ends by listing what is left: route files merged
// with conflicts, edits to carry by hand, the other paths git still holds in conflict, and every
// line of package api's other files that still names a declaration the old layout had.
//
// The built binary exits 0 when nothing is left, 2 when it resolved what it could and something
// is left for the person, and 1 when it could not run. Through `go run`, as the usage above runs
// it, the shell gets 1 in the second case too: go prints `exit status 2` and exits 1.
//
//	go run ./cmd/dispatch-route-adopt split -rev <commit> -out <dir>
//
// writes the route files the old layout at <commit> splits into, and nothing else, into <dir>. A
// route file main holds differs from its split where main's file states what the old row does
// not, among them a field the old layout has no column for (Successor), the Refusal of a
// callerBearer rule, a rule stated by hand (above) where the split writes callerSignedIn, and a
// comment written by hand where the split writes a comment of the old maps above a group of
// entries on the group's first route alone, where it says nothing.
// The adopt step writes a route the branch changed whole only where main's file is the merge
// base's split byte for byte, and merges it three ways everywhere else, so a line of main's that
// the branch's change does not reach stands, and a change of the branch's on that line or the line
// beside it is left in conflict for the person.
//
// The tool is for the branches open when the routes moved into files. Once each of them has
// merged or closed, delete it: the file-name rule it writes names with is
// internal/dispatch/routefile's, which package api's own test holds every route file to
// (TestEachRouteIsDeclaredInTheFileItsNameNames), so nothing of the rule is lost with it.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the command, with its exit status.
func run(args []string, stdout, stderr io.Writer) int {
	working, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, "dispatch-route-adopt:", err)
		return 1
	}
	repo, err := findRepo(working)
	if err != nil {
		fmt.Fprintln(stderr, "dispatch-route-adopt:", err)
		return 1
	}
	if len(args) > 0 && args[0] == "split" {
		return runSplit(repo, args[1:], stdout, stderr)
	}
	// The step runs before the merge, so the branch's own tree does not hold this command yet:
	// it is run from a checkout that has it (main, once this has landed) with -C naming the
	// branch's worktree.
	into := ""
	for len(args) > 0 {
		switch {
		case args[0] == "-C" && len(args) > 1:
			repo, err = findRepo(args[1])
			if err != nil {
				fmt.Fprintln(stderr, "dispatch-route-adopt:", err)
				return 1
			}
			args = args[2:]
		case !strings.HasPrefix(args[0], "-"):
			into, args = args[0], args[1:]
		default:
			fmt.Fprintf(stderr, "dispatch-route-adopt: unknown argument %q: run it with none to merge main (origin/main; main@origin under jj), with `-C <worktree>` for another checkout, with one revision to merge that, or as `split -rev <commit> -out <dir>`\n", args[0])
			return 1
		}
	}
	if into == "" {
		into = repo.defaultRevision()
	}
	report, err := adopt(repo, into)
	if err != nil {
		fmt.Fprintln(stderr, "dispatch-route-adopt:", err)
		return 1
	}
	report.print(stdout)
	if report.left() {
		return 2
	}
	return 0
}

// runSplit writes the route files of the old layout at one commit into a directory.
func runSplit(repo gitRepo, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("split", flag.ContinueOnError)
	flags.SetOutput(stderr)
	rev := flags.String("rev", "", "the commit whose old layout to split")
	out := flags.String("out", "", "the directory to write the route files into")
	if err := flags.Parse(args); err != nil {
		return 1
	}
	if *rev == "" || *out == "" || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "dispatch-route-adopt split: -rev and -out are both required, and nothing else")
		return 1
	}
	// git show answers a full-length id this checkout does not hold as it answers a file the
	// commit lacks, so the split would name whichever file it read first as missing. The commit
	// is checked before anything is read.
	held, err := repo.holdsCommit(*rev)
	if err != nil {
		fmt.Fprintln(stderr, "dispatch-route-adopt split:", err)
		return 1
	}
	if !held {
		fmt.Fprintf(stderr, "dispatch-route-adopt split: %s names no commit this checkout holds, so nothing is split and nothing is written\n", *rev)
		return 1
	}
	files, err := splitOldLayout(gitTree{repo: repo, rev: *rev})
	if err == nil {
		err = writeFiles(*out, files)
	}
	if err != nil {
		fmt.Fprintln(stderr, "dispatch-route-adopt split:", err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %d route files into %s\n", len(files), *out)
	return 0
}

// writeFiles writes files into dir, in name order.
func writeFiles(dir string, files map[string][]byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var problems []error
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := os.WriteFile(filepath.Join(dir, name), files[name], 0o644); err != nil {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}
