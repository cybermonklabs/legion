//go:build !race

// The guard is static: it reads the module's source, so the race detector adds nothing to it,
// and leaving it out of the -race run spares that job compiling the guard and running its scan
// over every .go file of packages/envoy a second time.
//
// The shared reader lives in sourcetest without a build tag: the item-writer census and
// AskAskedOf use it in the race build too. This static guard itself runs in text-check only.

package api

//ci:reads packages/envoy/**/*.go !**/*_test.go `packages/envoy/internal/dispatch/sourcetest/source.go#ScanModuleSources` reads the module's non-test Go sources for the static guards

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
)

// ownerLockTables are the tables the room lock's rule covers: the two owner rows of a document,
// the project they belong to, and asks, a foreign-key parent a settlement holds across the room
// lock. See lockDocumentRoom in internal/dispatch/docs/persistence.go.
var ownerLockTables = []string{"issues", "artifacts", "projects", "asks"}

// ownerRowTables are the tables whose rows are owners (store.LockOwner): an issue, a document no
// issue owns, a project. A writer serialises on the owner's advisory lock, and the only row locks
// on these tables are the write phase's own and the one the owner lock takes beside its advisory
// lock while a process of an earlier build, which serialises on the row, is live.
var ownerRowTables = []string{"issues", "artifacts", "projects"}

// ownerRowLockSites are the places allowed to lock an owner row, keyed by the file that declares
// them, each named as a statement's locatedStatement names where it is: a function, or a
// package-level value. They are the events' lockEventOwner, which takes the row `for no key
// update` when the transaction appends, under the owner's advisory lock it takes first; the
// store's three owner lock levels, the package-level variables ownerLockExclusive,
// ownerLockShared and ownerLockTry, whose row locks are the statements the owner lock runs right
// after its advisory lock, before the read it guards, while its fleet read answers that a process
// of an earlier build is live (store.lockOwnerRows); and an issue create's `for share` of its
// parent's row (createIssueFrom, the create both versions run). That one runs only with the
// parent-status rule on, in the create's write phase, after the update of the project's
// next_number gave the transaction its id, as the statement just before `insert into issues`. It
// orders the create against a close of that parent: a close whose update ran first makes it wait
// and read `done`, and a create whose share lock ran first makes the close's update wait, and the
// close's second read then sees the new child. It takes no lock in the read phase and replaces no
// advisory lock. Every other declaration and function of ownerlock.go is under the rule.
//
// The fill of INFRA-7591's copied projects is the last site: its batch statements
// (store.ruleProjectFillBatch, the statements of store.FillRuleProjects' batches), which take an
// artifacts row `for update nowait` where another lookup reads its copy and an issue row `for key
// share nowait` as a source of the batch's rows (plan section 6, "Order"; section 12's owner-row
// lock guard). Both rules admit them only while every lock clause they hold carries nowait or
// skip locked (ownerRowLockSitesThatNeverWait): a lock that never waits cannot stand in the room
// lock's deadlock, a `for update` waiting beside the room lock, and the batch is one bounded
// background transaction, not a writer's read phase, so it holds no transaction id across one.
// The entry is no general exemption for nowait: the same statement anywhere else is refused.
var ownerRowLockSites = map[string][]string{
	"internal/dispatch/api/issue_create.go":        {"createIssueFrom"},
	"internal/dispatch/events/broker.go":           {"lockEventOwner"},
	"internal/dispatch/store/ownerlock.go":         {"ownerLockExclusive", "ownerLockShared", "ownerLockTry"},
	"internal/dispatch/store/rule_project_fill.go": {"ruleProjectFillBatch"},
}

// ownerRowLockSitesThatNeverWait are the sites of ownerRowLockSites, by file and function, whose
// statements both rules admit only while every lock clause they hold carries nowait or skip
// locked (lockClausesNeverWait), and refuse as anywhere else otherwise.
var ownerRowLockSitesThatNeverWait = map[string]bool{
	"internal/dispatch/store/rule_project_fill.go ruleProjectFillBatch": true,
}

var (
	forUpdateClause = regexp.MustCompile(`\bfor update\b`)
	rowLockClause   = regexp.MustCompile(`\bfor (?:update|no key update|share|key share)\b`)
	ownerLockTable  = regexp.MustCompile(`\b(?:` + strings.Join(ownerLockTables, "|") + `)\b`)
	ownerRowTable   = regexp.MustCompile(`\b(?:` + strings.Join(ownerRowTables, "|") + `)\b`)
	// lockClauseModifier is what a lock clause that never waits carries after its strength: its
	// `of` list where it names one, then nowait or skip locked.
	lockClauseModifier = regexp.MustCompile(`^(?:\s+of\s+[a-z_][a-z0-9_]*(?:\s*,\s*[a-z_][a-z0-9_]*)*)?\s+(?:nowait|skip\s+locked)\b`)
)

// TestNoForUpdateOnOwnerTables enforces two prohibitions over every statement of this module.
//
// The first is the one the room lock's rule states: no statement locks issues, artifacts,
// projects or asks `for update`. Under it a foreign key's `for key share` waits, and a durable
// writer holding the room lock then deadlocks against whoever holds the owner row.
//
// The second is the owner lock's: no statement takes any row lock - `for update`, `for no key
// update`, `for share` or `for key share` - on issues, artifacts or projects, outside the owner-row
// locks the owner lock's own code takes (ownerRowLockSites): the write phase's, and the one the
// read phase takes beside the advisory lock while a process of an earlier build is live. A writer
// serialises on its owner's advisory lock (store.LockOwner), which assigns no transaction id; a
// row lock does, so one taken in a transaction's read phase would hold that id across everything
// the read phase does, and an owner row locked by a writer that skips the advisory lock no longer
// excludes the read phase of one that takes it. A missed owner-row lock, or a new one, reds here.
// Asks are outside the second rule, which names issues, artifacts and projects alone, so a weaker
// level on an ask row would pass this check; none is taken now, since the ask rows a settlement
// reconciles are read plainly under the document owner's lock (docs/ask_blocks.go's loadAskBlocks).
//
// Its reach is the statement as this scan can assemble it: a lock clause spelled in a string
// literal, or in a chain of literals and package-level constants, `var`s included, resolved to
// a fixpoint so a constant written from another constant carries the inner text too. That is
// how the owner-table locks left in this module are written - lockEventOwner's three plain
// `select ... for no key update` - and the chain is what would reach a lock welded into a
// statement from a row shape of its own, as docs/ask_blocks.go's `select `+AskColumns+` ...`
// is assembled.
//
// An operand the scan cannot resolve - a call, a runtime value - contributes its own string
// literals instead, joined by a space and padded at both ends. A clause those literals spell is
// refused even when no one of them spells it whole: strings.Join([]string{"for", "update"}, " ")
// reds. The padding is a space rather than a boundary, so a clause that forms across the splice
// reds too: "select key from issues for" + strings.Join([]string{"update"}, "") does. A keyword
// split mid-word never forms, so strings.Repeat("for up", 1) + "date" is outside that reach, and
// keeping such a site off a row lock is a review matter rather than a guarantee this check
// makes.
//
// Row locks elsewhere are untouched: doc_checkpoints is read plainly under the document lock, and
// message_deliveries, comment_mentions, comment_deliveries and architecture_sources still use
// `for update`. A targeted message's own row is taken `for no key update` (message_delivery.go),
// so the session's reply, whose foreign key takes it `for key share`, never waits on it. The
// viewer's own state row takes none: its route serialises on the project's advisory owner lock
// (state.go, store.LockOwner).
//
// The match is statement-scoped and conservative, and it prints the statement rather than naming
// a table, because which row a statement locks is a property of the whole statement. A lock
// clause with no `of` locks rows in every table of the FROM, so an owner table reached through a
// join is really locked and that red is a true positive; Postgres refuses a lock on the nullable
// side of an outer join, so `left join artifacts ... for update` cannot exist in working code.
// Two shapes can red without a real offence, and each has its own tell in the printed statement.
// A lock `of <alias>` where the alias names a table outside this rule and an owner table is
// merely joined beside it: the tell is the `of <alias>` the statement carries, which names the
// row the lock really takes. A statement concatenated with an expression this scan cannot
// resolve, whose own string literals are folded in - a literal that never reaches the query can
// put an owner table's name into the scanned text, as `... doc_checkpoints ... for update` +
// strings.Repeat("issues", 0) prints `... for update issues`: the tell is a word the statement
// did not spell, an owner table outside its `from` or a lock clause the query never assembles.
func TestNoForUpdateOnOwnerTables(t *testing.T) {
	t.Parallel()
	sources := sourcetest.ModuleSources(t)
	constants, err := sourcetest.StringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	var forUpdates, rowLocks []string
	seen := map[string]struct{}{}
	for _, source := range sources {
		path := filepath.ToSlash(source.Path)
		for _, located := range sourcetest.SQLStatementsByFunction(source.File, constants) {
			offence := statementAt(path, located)
			if _, repeat := seen[offence]; repeat {
				continue
			}
			forUpdate, rowLock := ownerLockOffence(path, located)
			if forUpdate {
				seen[offence] = struct{}{}
				forUpdates = append(forUpdates, offence)
				continue
			}
			if rowLock {
				seen[offence] = struct{}{}
				rowLocks = append(rowLocks, offence)
			}
		}
	}
	t.Run("the_fill_batch_entry_admits_only_locks_that_never_wait", func(t *testing.T) {
		// The negative controls of the fill's entry (plan section 12's owner-row lock guard): a
		// fixture whose ruleProjectFillBatch takes an issues row for key share with nowait, which
		// the entry admits, and without it, which both rules refuse as anywhere else, and whose
		// lockIssuesOutsideTheBatch takes the same nowait lock at a site the list does not name,
		// which is refused. The fixture is read as the fill's own file, so its function names
		// meet the entry.
		fixture := sourcetest.ParseFixture(t, filepath.Join("testdata", "rule_project", "owner_row_lock_controls.go.txt"))
		var refused []string
		for _, located := range sourcetest.SQLStatementsByFunction(fixture.File, constants) {
			forUpdate, rowLock := ownerLockOffence("packages/envoy/internal/dispatch/store/rule_project_fill.go", located)
			if forUpdate || rowLock {
				refused = append(refused, located.Function+": "+located.Statement)
			}
		}
		want := []string{
			"ruleProjectFillBatch: select from public.issues s where s.key = any($1) order by s.key for key share of s",
			"lockIssuesOutsideTheBatch: select from public.issues s where s.key = any($1) order by s.key for key share of s nowait",
		}
		if !slices.Equal(refused, want) {
			t.Fatalf("the guard refused %q in the fixture, want %q: the fill's entry admits a lock clause on an owner table only with nowait or skip locked, and only in ruleProjectFillBatch", refused, want)
		}
	})
	if len(forUpdates) > 0 {
		t.Errorf("`for update` is refused on %s:\n\t%s\n"+
			"Take a weaker level - unless this transaction deletes the row or changes a key "+
			"column, which the weaker levels do not cover: then revisit the rule at lockDocumentRoom.",
			strings.Join(ownerLockTables, ", "), strings.Join(forUpdates, "\n\t"))
	}
	if len(rowLocks) > 0 {
		t.Errorf("a row lock on %s is refused outside the owner lock's own owner-row locks (events.lockEventOwner; store.ownerLockExclusive, ownerLockShared and ownerLockTry, the owner lock levels):\n\t%s\n"+
			"Take the owner's advisory lock (store.LockOwner, LockOwners, LockOwnersShared or TryLockOwners) "+
			"and read the row plainly in the statement after it.",
			strings.Join(ownerRowTables, ", "), strings.Join(rowLocks, "\n\t"))
	}
}

// ownerLockOffence is the guard's judgment of one statement located in the file at path: whether
// it locks issues, artifacts, projects or asks `for update` (the first rule), or takes any row lock
// on issues, artifacts or projects outside ownerRowLockSites (the second). A statement of a site
// of ownerRowLockSitesThatNeverWait is admitted by both while every lock clause it holds carries
// nowait or skip locked, and judged as anywhere else otherwise.
func ownerLockOffence(path string, located sourcetest.LocatedStatement) (forUpdate, rowLock bool) {
	neverWaits := lockClausesNeverWait(located.Statement)
	if site, listed := ownerRowLockSiteOf(path, located); listed && ownerRowLockSitesThatNeverWait[site] {
		if neverWaits {
			return false, false
		}
		return locksOwnerTableForUpdate(located.Statement), !locksOwnerTableForUpdate(located.Statement) && locksOwnerRow(located.Statement)
	}
	if locksOwnerTableForUpdate(located.Statement) {
		return true, false
	}
	return false, locksOwnerRow(located.Statement) && !ownerRowLockSite(path, located)
}

// lockClausesNeverWait reports whether every row-lock clause of one normalised statement carries
// nowait or skip locked after its strength and its `of` list.
func lockClausesNeverWait(statement string) bool {
	for _, clause := range rowLockClause.FindAllStringIndex(statement, -1) {
		if !lockClauseModifier.MatchString(statement[clause[1]:]) {
			return false
		}
	}
	return true
}

// locksOwnerTableForUpdate reports whether one normalised statement locks `for update` with an
// in-scope table in it. It matches within the whole statement rather than one line or one
// literal: the SQL is written across several lines of a raw string, and a row shape is often
// concatenated from constants, so the clause and its table routinely sit apart.
func locksOwnerTableForUpdate(statement string) bool {
	return forUpdateClause.MatchString(statement) && ownerLockTable.MatchString(statement)
}

// locksOwnerRow reports whether one normalised statement takes a row lock of any level with an
// owner table in it, matched as locksOwnerTableForUpdate matches.
func locksOwnerRow(statement string) bool {
	return rowLockClause.MatchString(statement) && ownerRowTable.MatchString(statement)
}

// ownerRowLockSite reports whether the statement located, declared in the file at path, is in a
// function or a package-level value the owner-row rule allows (ownerRowLockSites), and, at a site
// of ownerRowLockSitesThatNeverWait, whether every lock clause it holds never waits.
func ownerRowLockSite(path string, located sourcetest.LocatedStatement) bool {
	site, listed := ownerRowLockSiteOf(path, located)
	return listed && (!ownerRowLockSitesThatNeverWait[site] || lockClausesNeverWait(located.Statement))
}

// ownerRowLockSiteOf names the site of ownerRowLockSites the statement located, declared in the
// file at path, is in, as "<file> <function or value>", and whether it is in one.
func ownerRowLockSiteOf(path string, located sourcetest.LocatedStatement) (string, bool) {
	for file, sites := range ownerRowLockSites {
		if !strings.HasSuffix(path, "/"+file) {
			continue
		}
		if located.Function != "" && slices.Contains(sites, located.Function) {
			return file + " " + located.Function, true
		}
		if located.Value != "" && slices.Contains(sites, located.Value) {
			return file + " " + located.Value, true
		}
	}
	return "", false
}

// statementAt names a statement as a failure prints it: its file, the function or package-level
// value it is declared in when it is in one, and its text.
func statementAt(path string, located sourcetest.LocatedStatement) string {
	switch {
	case located.Function != "":
		path += " " + located.Function
	case located.Value != "":
		path += " " + located.Value
	}
	return path + ": " + located.Statement
}
