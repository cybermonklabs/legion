package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const jjUsage = `usage: legion jj --real <jj> -- <jj argument>…
       legion jj --after <directory> -- <jj argument>…

A jj wrapper runs this command, never a person. It runs a jj with the arguments after --.
Before a jj git push, it first sets the author of a commit the push sends from that
commit's first Legion-Role trailer: the identity LEGION_ROLE_IDENTITIES gives that role, by
jj metaedit --update-author run under that role's identity, where its rules let it
(docs/deployment.md). It prints one line for each commit it rewrote.
With --after, it first expands the arguments as jj does, through jj's aliases and
ui.default-command, so a command that jj runs as a jj git push is one too.

  --real <jj>          run <jj>, the real jj (the pod's form: /usr/local/bin/jj)
  --after <directory>  run the next jj on PATH after <directory>, the wrapper's own directory
                       (the form of the jj first on a tmux pane's PATH)
`

const wrappedJJAt = "WRAPPED_JJ_AT"

const wrappedJJStepped = "WRAPPED_JJ_STEPPED"

func jjStepped(words []string) string {
	sum := sha256.Sum256([]byte(strings.Join(words, "\x00")))
	return hex.EncodeToString(sum[:])
}

func runJJ(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if status, runs := startWrapper(ctx, "jj", jjUsage, args, stderr); !runs {
		return status
	}
	jjArgs := args[3:]
	next, chain := args[1], wrapperChain{ran: []string{args[1]}}
	if args[0] == "--after" {
		pick, err := pickAfter("jj", args[1], os.Getenv("PATH"), os.Getenv(wrappedJJAt))
		if err != nil {
			fmt.Fprintf(stderr, "legion jj: %v\n", err)
			return 127
		}
		next, chain = pick.run, pick.chain
	}
	env := withVariable(os.Environ(), wrappedJJAt, chain.String())
	if push := readJJPush(jjArgs); push.lattice && !push.help {
		return runLatticePublish(ctx, stdout, stderr, next, env, push)
	}
	value, set := os.LookupEnv(runtime.RoleIdentitiesVariable)
	if jjCompleting() || os.Getenv(wrappedJJStepped) == jjStepped(jjArgs) || !set && os.Getenv(workspace.LatticeServerEnv) == "" {
		return execWrapped("legion jj", next, jjArgs, env, nil, stderr)
	}
	line, read := jjArgs, false
	if args[0] == "--after" {
		var err error
		if line, read, err = expandJJ(jjArgs, next, env, stderr); err != nil {
			fmt.Fprintf(stderr, "legion jj: %v; the command runs as written\n", err)
		}
	}
	push := readJJPush(line)
	if push.lattice && !push.help {
		return runLatticePublish(ctx, stdout, stderr, next, env, push)
	}
	if !push.steps() || !set {
		return execWrapped("legion jj", next, jjArgs, withVariable(env, wrappedJJStepped, jjStepped(jjArgs)), nil, stderr)
	}
	table, why := runtime.ReadRoleIdentities(value)
	if why != "" {
		fmt.Fprintf(stderr, "legion jj: %s is %s; the push runs with no author step\n", runtime.RoleIdentitiesVariable, why)
		return execWrapped("legion jj", next, jjArgs, withVariable(env, wrappedJJStepped, jjStepped(jjArgs)), nil, stderr)
	}
	step := &jjStep{push: push, next: next, env: env, table: table, stderr: stderr}
	var err error
	if args[0] == "--after" && (!read || push.repository) {
		err = step.readConfiguration()
	}
	if err == nil {
		err = step.rewrite()
	}
	step.report()
	var failed jjStepFailure
	switch {
	case errors.As(err, &failed):
		fmt.Fprint(stderr, failed.output)
		return failed.code
	case err != nil && !errors.Is(err, errJJAsWritten):
		fmt.Fprintf(stderr, "legion jj: %v\n", err)
		return 1
	}
	given := step.given(errors.Is(err, errJJAsWritten))
	for _, g := range given {
		if g.line != "" {
			fmt.Fprintln(stderr, g.line)
		}
	}
	words := step.words(given, false)
	if step.snapshotted {
		words = slices.Concat([]string{"--ignore-working-copy"}, words)
	}
	return execWrapped("legion jj", next, words, withVariable(env, wrappedJJStepped, jjStepped(words)), nil, stderr)
}

var jjDryRunFlags = []string{"--dry-run", "--ignore-working-copy", "--color=never"}

var jjDryRunQuiet = []string{"--config", "ui.quiet=false"}

type jjStep struct {
	push   jjPush
	next   string
	env    []string
	table  map[legionclaim.Role]runtime.GitIdentity
	stderr io.Writer
	jjRun
	snapshotted bool
}

type jjRun struct {
	revisions []jjArgument
	edited    bool
	followed  []*jjFollowed
	rewrites  []jjRewrite
}

type jjFollowed struct {
	origin, commit, change      string
	hidden, arg, working, moved bool
}

type jjRewrite struct {
	role   legionclaim.Role
	commit *jjFollowed
}

type jjStepFailure struct {
	code   int
	output string
}

func (f jjStepFailure) Error() string { return fmt.Sprintf("a command of the step exited %d", f.code) }

var errJJAsWritten = errors.New("the step changes nothing more; the push runs as written")

var errJJSnapshot = errors.New("the step has a commit or a word to change and takes the push's snapshot first")

var jjConfigurationRead = []string{"--ignore-working-copy", "--color=never", "config", "list", "-T", `""`}

func (s *jjStep) readConfiguration() error {
	return s.passOn(slices.Concat(s.push.options, jjConfigurationRead))
}

func (s *jjStep) passOn(args []string) error {
	_, stderr, err := s.output(s.env, args)
	if err == nil {
		fmt.Fprint(s.stderr, jjOnceOnly(stderr))
	}
	return err
}

func (s *jjStep) rewrite() error {
	if s.snapshotDue() {
		moved, err := s.gitMoved()
		if err == nil && moved {
			err = s.snapshot()
		}
		if err != nil {
			return err
		}
	}
	err := s.once()
	if !errors.Is(err, errJJSnapshot) {
		return err
	}
	if err := s.snapshot(); err != nil {
		return err
	}
	s.jjRun = jjRun{}
	return s.once()
}

func (s *jjStep) once() error {
	if err := s.readRevisions(); err != nil {
		return err
	}
	heads, err := s.dryRunFilled()
	if err != nil {
		return err
	}
	if err := s.setAuthors(heads); err != nil {
		return err
	}
	if s.snapshotDue() && s.standsIn() {
		return errJJSnapshot
	}
	return nil
}

func (s *jjStep) snapshot() error {
	flags := []string{"--color=never"}
	if s.push.quiet {
		flags = append(flags, "--quiet")
	}
	if err := s.passOn(slices.Concat(s.push.options, flags, []string{"log", "--no-graph", "-r", "root()", "-T", "commit_id"})); err != nil {
		return err
	}
	s.snapshotted = true
	return nil
}

func (s *jjStep) snapshotDue() bool {
	return !s.snapshotted && !s.push.noSnapshot
}

func (s *jjStep) dryRunFilled() ([]string, error) {
	var seen []string
	bound, passes := -1, 0
	for {
		given := s.given(false)
		_, stderr, code, err := s.command(s.env, s.dryRun(given))
		if err != nil {
			return nil, err
		}
		if code == 0 {
			heads, err := parseJJDryRun(stderr)
			if err != nil {
				return nil, s.unreadable(err.Error())
			}
			return s.fullHeads(given, heads)
		}
		id, refusal, ok := jjNoAuthorCommit(stderr)
		if !ok {
			return nil, s.unreadable(jjErrorLine(stderr, "the dry run", code))
		}
		fillable, err := s.readFillable(given)
		if err != nil {
			return nil, err
		}
		if bound < 0 {
			bound = len(fillable)
		}
		matches := jjStartingWith(fillable, func(c jjCommitRead) string { return c.commit }, id)
		if len(matches) != 1 || passes >= bound {
			return nil, s.unreadable(refusal)
		}
		c := matches[0]
		if slices.Contains(seen, c.commit) {
			return nil, s.unreadable(refusal)
		}
		if _, ok := s.table[c.role]; !ok {
			return nil, s.unreadable(refusal)
		}
		passes++
		seen = append(seen, c.commit)
		f := s.follow(c, false)
		if err := s.metaedit(c.role, []*jjFollowed{f}); err != nil {
			return nil, err
		}
		if f.commit != f.origin {
			seen = append(seen, f.commit)
		}
	}
}

func (s *jjStep) dryRun(given []jjGiven) []string {
	p := &s.push
	words := s.appendWords(make([]string, 0, len(p.args)+len(jjDryRunFlags)+len(jjDryRunQuiet)), given, true, 0, p.configEnd)
	words = s.appendWords(append(words, jjDryRunQuiet...), given, true, p.configEnd, p.end)
	words = append(words, jjDryRunFlags...)
	return s.appendWords(words, given, true, p.end, len(p.args))
}

func (s *jjStep) readFillable(given []jjGiven) ([]jjCommitRead, error) {
	terms := s.revisionTerms(given)
	if len(terms) == 0 {
		return s.read("mutable() ~ ::remote_bookmarks()")
	}
	return s.readEach(jjWords("(mutable() | (::(", terms, ") & mutable())) ~ ::remote_bookmarks()"))
}

func (s *jjStep) fullHeads(given []jjGiven, heads []string) ([]string, error) {
	if len(heads) == 0 {
		return nil, nil
	}
	ids, err := s.eachID(jjWords("", append([]string{"bookmarks()", "tags()"}, s.revisionTerms(given)...), ""))
	if err != nil {
		return nil, err
	}
	full := make([]string, len(heads))
	for i, head := range heads {
		matches := jjStartingWith(ids, func(id string) string { return id }, head)
		if len(matches) != 1 {
			return nil, s.unreadable(fmt.Sprintf("the dry run's commit id %s starts the id of %d commits that a bookmark, a tag or a revision of the push names, not of one", head, len(matches)))
		}
		full[i] = matches[0]
	}
	return full, nil
}

func jjStartingWith[T any](items []T, id func(T) string, short string) []T {
	var matches []T
	for _, item := range items {
		if strings.HasPrefix(id(item), short) {
			matches = append(matches, item)
		}
	}
	return matches
}

func (s *jjStep) setAuthors(heads []string) error {
	return s.setAuthorsOutside(heads, "::remote_bookmarks()")
}

func (s *jjStep) setAuthorsOutside(heads []string, held string) error {
	if len(heads) == 0 {
		return nil
	}
	set, err := s.readSet(heads, held)
	if err != nil {
		return err
	}
	var tips []*jjFollowed
	for _, head := range heads {
		if i := slices.IndexFunc(set, func(c jjSetCommit) bool { return c.commit.commit == head }); i >= 0 {
			tips = append(tips, set[i].commit)
		}
	}
	roles := map[legionclaim.Role]bool{}
	for _, c := range set {
		if s.misauthored(c) {
			roles[c.role] = true
		}
	}
	if len(roles) == 0 {
		return nil
	}
	if err := s.checkArgMax(); err != nil {
		return err
	}
	first := true
	for _, role := range legionclaim.InRoleOrder(slices.Collect(maps.Keys(roles))) {
		if !first {
			var now []string
			for _, tip := range tips {
				now = append(now, tip.commit)
			}
			if set, err = s.readSet(now, held); err != nil {
				return err
			}
		}
		var commits []*jjFollowed
		for _, c := range set {
			if c.role == role && s.misauthored(c) {
				commits = append(commits, c.commit)
			}
		}
		if len(commits) == 0 {
			continue
		}
		if err := s.metaedit(role, commits); err != nil {
			return err
		}
		first = false
	}
	return nil
}

type jjSetCommit struct {
	commit *jjFollowed
	email  string
	role   legionclaim.Role
}

func (s *jjStep) misauthored(c jjSetCommit) bool {
	identity, ok := s.table[c.role]
	return ok && c.email != identity.Email
}

func (s *jjStep) readSet(heads []string, held string) ([]jjSetCommit, error) {
	commits, err := s.readEach(jjWords("(::(", jjCommitIDs(heads), ") ~ "+held+") & mutable()"))
	if err != nil {
		return nil, err
	}
	set := make([]jjSetCommit, len(commits))
	for i, c := range commits {
		set[i] = jjSetCommit{commit: s.follow(c, false), email: c.email, role: c.role}
	}
	return set, nil
}

func (s *jjStep) metaedit(role legionclaim.Role, commits []*jjFollowed) error {
	if s.snapshotDue() {
		return errJJSnapshot
	}
	s.revisionSets()
	identity := s.table[role]
	env := withVariable(withVariable(slices.Clone(s.env), "JJ_USER", identity.Name), "JJ_EMAIL", identity.Email)
	config := []string{"--config", "user.name=" + workspace.TOMLString(identity.Name), "--config", "user.email=" + workspace.TOMLString(identity.Email)}
	fixed := jjSize(s.next, "--ignore-working-copy", "metaedit", "--update-author") + jjSize(s.push.options...) + jjSize(config...) + jjSize(env...)
	for len(commits) > 0 {
		in := map[string]bool{}
		var hidden []string
		args := append(slices.Clone(config), "metaedit", "--update-author")
		n, size := 0, fixed
		for _, c := range commits {
			if size += jjSize("-r", c.commit); n > 0 && size >= jjArgMax {
				break
			}
			n++
			in[c.commit] = true
			args = append(args, "-r", c.commit)
			if c.hidden && !slices.Contains(hidden, c.change) {
				hidden = append(hidden, c.change)
			}
		}
		var before map[string][]jjCommitRead
		if len(hidden) > 0 {
			var err error
			if before, err = s.visible(hidden); err != nil {
				return err
			}
		}
		_, err := s.jj(env, args...)
		made, exists := jjExistingCommit(err)
		if !exists {
			if err != nil {
				return err
			}
			s.edited = true
			for _, c := range commits[:n] {
				s.rewrites = append(s.rewrites, jjRewrite{role: role, commit: c})
			}
			if err := s.advance(in, before); err != nil {
				return err
			}
			commits = commits[n:]
			continue
		}
		taken, readErr := s.existing(made, commits)
		if readErr != nil {
			return readErr
		}
		if taken == nil {
			return err
		}
		s.rewrites = append(s.rewrites, jjRewrite{role: role, commit: taken})
		commits = slices.DeleteFunc(commits, func(c *jjFollowed) bool { return c == taken })
	}
	return nil
}

var jjCommitExists = regexp.MustCompile(`Newly-created commit ([0-9a-f]+) already exists`)

func jjExistingCommit(err error) (id string, ok bool) {
	var failed jjStepFailure
	if !errors.As(err, &failed) {
		return "", false
	}
	match := jjCommitExists.FindStringSubmatch(failed.output)
	if match == nil {
		return "", false
	}
	return match[1], true
}

func (s *jjStep) existing(made string, commits []*jjFollowed) (*jjFollowed, error) {
	read, err := s.read("commit_id(" + made + ")")
	var failed jjStepFailure
	if errors.As(err, &failed) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(read) != 1 || read[0].commit != made {
		return nil, nil
	}
	var taken *jjFollowed
	for _, c := range commits {
		if c.change != read[0].change {
			continue
		}
		if taken != nil {
			return nil, nil
		}
		taken = c
	}
	if taken == nil || !taken.hidden || slices.ContainsFunc(commits, func(c *jjFollowed) bool { return c != taken && c.hidden }) {
		return nil, nil
	}
	old := taken.commit
	for _, f := range s.followed {
		if f.commit == old {
			f.commit, f.hidden, f.moved = made, read[0].hidden, true
		}
	}
	return taken, nil
}

func (s *jjStep) advance(in map[string]bool, before map[string][]jjCommitRead) error {
	var moving []*jjFollowed
	var changes []string
	for _, f := range s.followed {
		if f.hidden && !in[f.commit] {
			continue
		}
		moving = append(moving, f)
		if !slices.Contains(changes, f.change) {
			changes = append(changes, f.change)
		}
	}
	if len(moving) == 0 {
		return nil
	}
	visible, err := s.visible(changes)
	if err != nil {
		return err
	}
	successors := map[string]string{}
	for _, f := range moving {
		now := visible[f.change]
		if slices.ContainsFunc(now, func(c jjCommitRead) bool { return c.commit == f.commit }) {
			f.hidden = false
			continue
		}
		next, known := successors[f.commit]
		if !known {
			if next, err = s.successor(f.commit, now, before[f.change]); err != nil {
				return err
			}
			successors[f.commit] = next
		}
		if next == "" {
			f.hidden = true
			continue
		}
		f.commit, f.hidden, f.moved = next, false, true
	}
	return nil
}

func (s *jjStep) successor(old string, visible, before []jjCommitRead) (string, error) {
	switch len(visible) {
	case 0:
		return "", nil
	case 1:
		return visible[0].commit, nil
	}
	var named []string
	for _, c := range visible {
		out, err := s.jj(s.env, "--color=never", "evolog", "-r", c.commit, "--no-graph", "-n", "2", "-T", `commit.commit_id() ++ "\0"`)
		if err != nil {
			return "", err
		}
		if entries := strings.Split(out, "\x00"); len(entries) > 1 && entries[1] == old {
			named = append(named, c.commit)
		}
	}
	if len(named) > 1 {
		named = slices.DeleteFunc(named, func(commit string) bool {
			return slices.ContainsFunc(before, func(c jjCommitRead) bool { return c.commit == commit })
		})
	}
	if len(named) == 1 {
		return named[0], nil
	}
	return "", nil
}

func (s *jjStep) follow(c jjCommitRead, arg bool) *jjFollowed {
	if !arg {
		if i := slices.IndexFunc(s.followed, func(f *jjFollowed) bool { return !f.arg && f.commit == c.commit }); i >= 0 {
			return s.followed[i]
		}
	}
	f := &jjFollowed{origin: c.commit, commit: c.commit, change: c.change, hidden: c.hidden, arg: arg, working: c.working}
	s.followed = append(s.followed, f)
	return f
}

func (s *jjStep) visible(changes []string) (map[string][]jjCommitRead, error) {
	commits, err := s.readEach(jjChanges(changes))
	if err != nil {
		return nil, err
	}
	visible := map[string][]jjCommitRead{}
	for _, c := range commits {
		if !c.hidden {
			visible[c.change] = append(visible[c.change], c)
		}
	}
	return visible, nil
}

func (s *jjStep) report() {
	for _, r := range s.rewrites {
		if f := r.commit; !f.hidden && f.commit != f.origin {
			fmt.Fprintf(s.stderr, "legion jj: %s: %s -> %s\n", r.role, f.origin, f.commit)
		}
	}
}

func (s *jjStep) unreadable(line string) error {
	return s.asWritten("read what the push sends", line)
}

func (s *jjStep) asWritten(what, line string) error {
	ignoring := ""
	if s.snapshotted {
		ignoring = ", with --ignore-working-copy"
	}
	fmt.Fprintf(s.stderr, "legion jj: could not %s: %s; the push runs as written%s\n", what, line, ignoring)
	return errJJAsWritten
}
