//go:build !race

// The guard is static: it reads the module's source, so the race detector adds nothing to it,
// and leaving it out of the -race run spares that job compiling the guard and running its scan
// over every .go file of packages/envoy a second time.
//
// The tag is here for that saving rather than for the compiler. What this guard and the
// others share - moduleSource, moduleSources, stringConstants, sqlStatements, sqlStatementsIn,
// literalText, sqlWhitespace - is declared in module_source_test.go, which carries no tag
// because tests of this package use declarations of it untagged and so must have them under
// -race too (ask_asked_of_test.go:480, which normalises a migration's SQL with sqlWhitespace, and
// the item-writer census, which walks the module). Declarations alone compile wherever nothing
// calls them, so keeping them there costs the race build one file's compile and, of the walk,
// only what the census asks of it (module_source_test.go's header says why it is the one caller
// left in). The work stays behind the tag: the constant fixpoint and the statement walk this
// guard runs over the whole module, and
// TestNoForUpdateOnOwnerTables, which would otherwise run twice, once under the detector and
// once in the text-check run that names the tests of these guards and
// one_expression_guard_test.go. That file is where the module's second walk went: main had it
// as a subtest of who_waits_test.go, parsing the same tree in the race binary, and its subject
// is the module's text, which R15 of dispatch://INFRA-1066 has run in the text-check job rather
// than inside a product suite - so it is on this side of the tag now.

package api

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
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
// store's four owner lock levels, the package-level variables ownerLockExclusive,
// ownerLockShared and ownerLockTry, whose row locks are the statements the owner lock runs right
// after its advisory lock, before the read it guards, while its fleet read answers that a process
// of an earlier build is live (store.lockOwnerRows), and ownerLockSharedTry, whose `for share skip
// locked` a held transaction's owner call runs the same way on the rows of the owners it holds
// shared, trying them without waiting (store.tryOwnerRows); and an issue create's `for share` of its
// parent's row (createIssueFrom, the create both versions run). That one runs only with the
// parent-status rule on, in the create's write phase, after the update of the project's
// next_number gave the transaction its id, as the statement just before `insert into issues`. It
// orders the create against a close of that parent: a close whose update ran first makes it wait
// and read `done`, and a create whose share lock ran first makes the close's update wait, and the
// close's second read then sees the new child. It takes no lock in the read phase and replaces no
// advisory lock. Every other declaration and function of ownerlock.go is under the rule.
var ownerRowLockSites = map[string][]string{
	"internal/dispatch/api/issue_create.go": {"createIssueFrom"},
	"internal/dispatch/events/broker.go":    {"lockEventOwner"},
	"internal/dispatch/store/ownerlock.go":  {"ownerLockExclusive", "ownerLockShared", "ownerLockTry", "ownerLockSharedTry"},
}

var (
	forUpdateClause = regexp.MustCompile(`\bfor update\b`)
	rowLockClause   = regexp.MustCompile(`\bfor (?:update|no key update|share|key share)\b`)
	ownerLockTable  = regexp.MustCompile(`\b(?:` + strings.Join(ownerLockTables, "|") + `)\b`)
	ownerRowTable   = regexp.MustCompile(`\b(?:` + strings.Join(ownerRowTables, "|") + `)\b`)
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
// makes. The parentheses and quotes of a spliced literal count as the statement's own: where they
// leave its parentheses or quotes unpaired, a clause is matched against the whole statement
// (lockedLevel), and where they pair up around a clause the query never puts in parentheses, as
// `"select key from issues " + f("(") + " for update " + f(")")` does, they set the clause apart
// from the table, which is a review matter too.
//
// Row locks elsewhere are untouched: doc_checkpoints is read plainly under the document lock, and
// message_deliveries, comment_mentions, comment_deliveries and architecture_sources still use
// `for update`. A targeted message's own row is taken `for no key update` (message_delivery.go),
// so the session's reply, whose foreign key takes it `for key share`, never waits on it. The
// viewer's own state row takes none: its route serialises on the project's advisory owner lock
// (state.go, store.LockOwner).
//
// The match is conservative, and it prints the statement rather than naming a table, because
// which row a lock clause takes is a property of the query around it. A clause is matched against
// the query level it locks (lockedLevel): inside parentheses, the closest group around it - a WITH
// query's body or a subquery, its own subqueries included - and outside every group, the whole
// statement. Postgres applies a clause to its own select's FROM, the subqueries and views there
// included, and never to a WITH query that select reads, so an owner table that only a sibling
// WITH query reads is outside the clause's level: internal/dispatch/embedqueue's
// claimOwedStatement, whose WITH query due locks owed rows `for update` while its WITH query item
// joins issues, is no offence. A lock clause with no `of` locks rows in every table of the FROM,
// so an owner table reached through a join is really locked and that red is a true positive;
// Postgres refuses a lock on the nullable side of an outer join, so
// `left join artifacts ... for update` cannot exist in working code. Three shapes can red without
// a real offence, and each has its own tell in the printed statement. A lock `of <alias>` where
// the alias names a table outside this rule and an owner table is merely joined beside it: the
// tell is the `of <alias>` the statement carries, which names the row the lock really takes. A
// statement concatenated with an expression this scan cannot resolve, whose own string literals
// are folded in - a literal that never reaches the query can put an owner table's name into the
// scanned text, as `... doc_checkpoints ... for update` + strings.Repeat("issues", 0) prints
// `... for update issues`: the tell is a word the statement did not spell, an owner table outside
// its `from` or a lock clause the query never assembles. A clause outside every parenthesis, or in
// a statement whose parentheses or quotes do not pair up, with an owner table only in a WITH
// query, in a subquery of a condition or past the unpaired mark: the tell is an owner table inside
// parentheses the clause stands outside of.
//
// Its controls hold the match to that reach. Each statement control is one shape of a lock clause
// and the tables around it, with the verdict of each prohibition; each planted control is a source
// the scan assembles - literals, a constant, a call it cannot resolve - with the offences the
// guard must find in it.
func TestNoForUpdateOnOwnerTables(t *testing.T) {
	t.Parallel()
	sources := moduleSources(t)
	constants, err := stringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	forUpdates, rowLocks := ownerLockOffences(sources, constants)
	if len(forUpdates) > 0 {
		t.Errorf("`for update` is refused on %s:\n\t%s\n"+
			"Take a weaker level - unless this transaction deletes the row or changes a key "+
			"column, which the weaker levels do not cover: then revisit the rule at lockDocumentRoom.",
			strings.Join(ownerLockTables, ", "), strings.Join(forUpdates, "\n\t"))
	}
	if len(rowLocks) > 0 {
		t.Errorf("a row lock on %s is refused outside the owner lock's own owner-row locks (events.lockEventOwner; store.ownerLockExclusive, ownerLockShared, ownerLockTry and ownerLockSharedTry, the owner lock levels):\n\t%s\n"+
			"Take the owner's advisory lock (store.LockOwner, LockOwners, LockOwnersShared or TryLockOwners) "+
			"and read the row plainly in the statement after it.",
			strings.Join(ownerRowTables, ", "), strings.Join(rowLocks, "\n\t"))
	}

	// owedClaim is claimOwedStatement's shape: owed rows locked `for update` in one WITH query,
	// the issues' embeddings rows `for share of e` in another, and issues joined in a third that
	// locks nothing.
	owedClaim := "with due as ( select o.issue_key from embeddings_issue_owed o where o.next_attempt_at <= now() " +
		"order by o.next_attempt_at, o.issue_key limit $1 for update skip locked ), " +
		"held as materialized ( select e.id, e.content_hash from embeddings e join due d on e.kind = 'issue' " +
		"and e.id = d.issue_key for share of e skip locked ), " +
		"item as ( select d.issue_key, i.key is not null as live, t.text from due d " +
		"left join issues i on i.key = d.issue_key " +
		"cross join lateral (select issue_embedding_text(i.title, issue_embedding_spec(i.key)) as text) t ) " +
		"select issue_key from item"
	for _, control := range []struct {
		name, statement     string
		forUpdate, rowLocks bool
	}{
		{name: "for update on issues", statement: "select key from issues where key = $1 for update",
			forUpdate: true, rowLocks: true},
		{name: "for update on asks, outside the owner-row rule", statement: "select id from asks where id = $1 for update",
			forUpdate: true},
		{name: "for no key update on artifacts", statement: "select id from artifacts where id = $1 for no key update",
			rowLocks: true},
		{name: "for share on projects", statement: "select id from projects where id = $1 for share", rowLocks: true},
		{name: "for key share on issues", statement: "select key from issues where key = $1 for key share", rowLocks: true},
		{name: "a plain read of issues", statement: "select key from issues where key = $1"},
		{name: "for update on a table outside both rules", statement: "select id from doc_checkpoints where id = $1 for update"},
		{name: "an owner table joined beside the locked one", forUpdate: true, rowLocks: true,
			statement: "select m.id from message_deliveries m join issues i on i.key = m.issue_key where m.id = $1 for update"},
		{name: "a lock of another alias, an owner table joined beside it", forUpdate: true, rowLocks: true,
			statement: "select m.id from message_deliveries m join issues i on i.key = m.issue_key where m.id = $1 for update of m"},
		{name: "a WITH query that locks issues", forUpdate: true, rowLocks: true,
			statement: "with picked as (select key from issues where key = $1 for update) select key from picked"},
		{name: "a lock of a subquery over issues", forUpdate: true, rowLocks: true,
			statement: "select s.key from (select key from issues) s for update"},
		{name: "a subquery that locks issues inside a condition", forUpdate: true, rowLocks: true,
			statement: "update embeddings set dead = true where id in (select key from issues where key = $1 for update)"},
		{name: "a lock outside every parenthesis, issues only in a WITH query", forUpdate: true, rowLocks: true,
			statement: "with o as (select key from issues) select d.id from doc_checkpoints d join o on o.key = d.id for update"},
		{name: "owed rows locked beside issues joined in another WITH query", statement: owedClaim},
		{name: "issues joined in the WITH query that locks the owed rows", forUpdate: true, rowLocks: true,
			statement: "with due as ( select o.issue_key from embeddings_issue_owed o join issues i on i.key = o.issue_key " +
				"for update of o skip locked ) select issue_key from due"},
		{name: "a parenthesis inside a literal of the locking WITH query",
			statement: "with due as (select key from embeddings_issue_owed where note <> ')' for update) " +
				"select key from issues where key in (select key from due)"},
		{name: "a literal that holds a parenthesis beside a lock of issues", forUpdate: true, rowLocks: true,
			statement: "with due as (select key from issues where note <> '(' for update) select key from due"},
		{name: "a parenthesis left open", forUpdate: true, rowLocks: true,
			statement: "with due as (select key from embeddings_issue_owed for update skip locked) " +
				"select key from issues where key in (select key from due"},
		{name: "a parenthesis closed twice", forUpdate: true, rowLocks: true,
			statement: "with due as (select key from embeddings_issue_owed for update skip locked)) " +
				"select key from issues where key in (select key from due)"},
		{name: "a quote left open", forUpdate: true, rowLocks: true,
			statement: "with due as (select key from embeddings_issue_owed where note = ' for update) " +
				"select key from issues where key in (select key from due)"},
		{name: "a doubled quote inside a literal",
			statement: "with due as (select key from embeddings_issue_owed where note <> 'it''s (' for update) " +
				"select key from issues where key in (select key from due)"},
	} {
		t.Run("control: "+control.name, func(t *testing.T) {
			if got := locksOwnerTableForUpdate(control.statement); got != control.forUpdate {
				t.Errorf("locksOwnerTableForUpdate(%q) = %t, want %t", control.statement, got, control.forUpdate)
			}
			if got := locksOwnerRow(control.statement); got != control.rowLocks {
				t.Errorf("locksOwnerRow(%q) = %t, want %t", control.statement, got, control.rowLocks)
			}
		})
	}

	for _, control := range []struct {
		name, code           string
		forUpdates, rowLocks []string
	}{
		{name: "a constant that locks issues", forUpdates: []string{"plantedLock"},
			code: "const plantedLock = \"select key from issues where key = $1 for update\"\n"},
		{name: "a lock spelled by the literals of a call", forUpdates: []string{"plantedSpelled"},
			code: "var plantedSpelled = \"select key from issues where key = $1 \" + strings.Join([]string{\"for\", \"update\"}, \" \")\n"},
		{name: "a lock that forms across a splice", forUpdates: []string{"plantedWelded"},
			code: "var plantedWelded = \"select key from issues for\" + strings.Join([]string{\"update\"}, \"\")\n"},
		{name: "a share lock on a project in a function and its constant", rowLocks: []string{"plantedShare", "plantedShareSQL"},
			code: "func plantedShare(ctx context.Context, tx pgx.Tx, id string) error {\n" +
				"\t_, err := tx.Exec(ctx, plantedShareSQL, id)\n\treturn err\n}\n\n" +
				"const plantedShareSQL = `select id from projects\n\twhere id = $1\n\tfor share`\n"},
		{name: "owed rows locked beside issues joined in another WITH query, around calls",
			code: "var plantedClaim = `with due as (\n\tselect o.issue_key from embeddings_issue_owed o\n\tfor update skip locked\n), item as (\n" +
				"\tselect d.issue_key, ` + contentHash(\"t.text\") + ` as hash from due d\n\tleft join issues i on i.key = d.issue_key\n" +
				"\tcross join lateral (select ` + plantedText + ` as text) t\n)\nselect issue_key from item`\n\n" +
				"const plantedText = `issue_embedding_text(i.title, issue_embedding_spec(i.key))`\n"},
		{name: "a parenthesis a call splices leaves the statement unpaired", forUpdates: []string{"plantedUnpaired"},
			code: "var plantedUnpaired = \"with due as (select key from embeddings_issue_owed for update) \" +\n" +
				"\t\"select key from issues where key in \" + fmt.Sprint(\"(\") + \"select key from due\"\n"},
		{name: "a quote a call splices leaves the statement unpaired", forUpdates: []string{"plantedUnquoted"},
			code: "var plantedUnquoted = \"with due as (select key from embeddings_issue_owed where note = \" + quote(\"'\") +\n" +
				"\t\" for update) select key from issues where key in (select key from due)\"\n"},
	} {
		t.Run("control: "+control.name, func(t *testing.T) {
			planted := []moduleSource{plantedSource(t, control.code)}
			constants, err := stringConstants(planted)
			if err != nil {
				t.Fatal(err)
			}
			forUpdates, rowLocks := ownerLockOffences(planted, constants)
			if !offencesName(forUpdates, control.forUpdates) {
				t.Errorf("the `for update` offences with %s planted =\n\t%s\nwant one in each of %q",
					control.name, strings.Join(forUpdates, "\n\t"), control.forUpdates)
			}
			if !offencesName(rowLocks, control.rowLocks) {
				t.Errorf("the owner-row offences with %s planted =\n\t%s\nwant one in each of %q",
					control.name, strings.Join(rowLocks, "\n\t"), control.rowLocks)
			}
		})
	}
}

// ownerLockOffences runs both prohibitions over every statement of sources, assembled with
// constants, and returns each statement that offends, as statementAt prints it, once: a `for
// update` on an owner table of the room lock's rule (locksOwnerTableForUpdate), and otherwise a row
// lock on an owner row outside the owner lock's own sites (locksOwnerRow, ownerRowLockSite).
func ownerLockOffences(sources []moduleSource, constants map[string]string) (forUpdates, rowLocks []string) {
	seen := map[string]struct{}{}
	for _, source := range sources {
		path := filepath.ToSlash(source.path)
		for _, located := range sqlStatementsByFunction(source.file, constants) {
			offence := statementAt(path, located)
			if _, repeat := seen[offence]; repeat {
				continue
			}
			if locksOwnerTableForUpdate(located.statement) {
				seen[offence] = struct{}{}
				forUpdates = append(forUpdates, offence)
				continue
			}
			if locksOwnerRow(located.statement) && !ownerRowLockSite(path, located) {
				seen[offence] = struct{}{}
				rowLocks = append(rowLocks, offence)
			}
		}
	}
	return forUpdates, rowLocks
}

// offencesName reports whether offences holds exactly one offence for each name of names, each
// declared in that function or package-level value (statementAt).
func offencesName(offences, names []string) bool {
	if len(offences) != len(names) {
		return false
	}
	for _, name := range names {
		if !slices.ContainsFunc(offences, func(offence string) bool { return strings.Contains(offence, " "+name+": ") }) {
			return false
		}
	}
	return true
}

// locksOwnerTableForUpdate reports whether one normalised statement has a `for update` clause
// with an in-scope table in the query level it locks (lockedLevel). It matches within that level
// of the whole statement rather than one line or one literal: the SQL is written across several
// lines of a raw string, and a row shape is often concatenated from constants, so the clause and
// its table routinely sit apart.
func locksOwnerTableForUpdate(statement string) bool {
	return locksTableAtItsLevel(statement, forUpdateClause, ownerLockTable)
}

// locksOwnerRow reports whether one normalised statement has a row lock clause of any level with
// an owner table in the query level it locks, matched as locksOwnerTableForUpdate matches.
func locksOwnerRow(statement string) bool {
	return locksTableAtItsLevel(statement, rowLockClause, ownerRowTable)
}

// locksTableAtItsLevel reports whether a lock clause of statement that clause matches has a table
// that table matches in the query level it locks (lockedLevel).
func locksTableAtItsLevel(statement string, clause, table *regexp.Regexp) bool {
	clauses := clause.FindAllStringIndex(statement, -1)
	if clauses == nil {
		return false
	}
	groups, paired := sqlGroups(statement)
	for _, at := range clauses {
		if table.MatchString(lockedLevel(statement, groups, paired, at[0])) {
			return true
		}
	}
	return false
}

// lockedLevel is the text of statement a lock clause at offset at is matched against. A clause
// locks rows of its own select's FROM: each table there, and each table of a subquery or a view
// there, but no table of a WITH query the select reads, which locks rows only by a clause of its
// own. So a clause inside parentheses - a WITH query's body, a subquery - is matched against the
// closest group around it, the groups nested in it included, which holds the whole of its select.
// A clause outside every group is matched against the whole statement, its WITH queries and the
// subqueries of its conditions included, which is wider than the rows it locks; so is any clause of
// a statement whose parentheses or quotes do not pair up (sqlGroups), as a splice of an unresolved
// operand's literals can leave them.
func lockedLevel(statement string, groups [][2]int, paired bool, at int) string {
	if !paired {
		return statement
	}
	level, innermost := statement, -1
	for _, group := range groups {
		if group[0] < at && at < group[1] && group[0] > innermost {
			level, innermost = statement[group[0]:group[1]+1], group[0]
		}
	}
	return level
}

// sqlGroups returns the span of each parenthesised group of statement, the offsets of its "(" and
// its ")", and whether the statement's parentheses and quotes pair up. A parenthesis inside a
// quoted literal or identifier is no group's; a quote doubled inside a literal, which escapes it,
// closes the literal and opens it again, which leaves the pairing as it was.
func sqlGroups(statement string) ([][2]int, bool) {
	var groups [][2]int
	var open []int
	var quote byte
	for at := range len(statement) {
		mark := statement[at]
		switch {
		case quote != 0:
			if mark == quote {
				quote = 0
			}
		case mark == '\'' || mark == '"':
			quote = mark
		case mark == '(':
			open = append(open, at)
		case mark == ')':
			if len(open) == 0 {
				return nil, false
			}
			groups = append(groups, [2]int{open[len(open)-1], at})
			open = open[:len(open)-1]
		}
	}
	return groups, quote == 0 && len(open) == 0
}

// ownerRowLockSite reports whether the statement located, declared in the file at path, is in a
// function or a package-level value the owner-row rule allows (ownerRowLockSites).
func ownerRowLockSite(path string, located locatedStatement) bool {
	for file, sites := range ownerRowLockSites {
		if !strings.HasSuffix(path, "/"+file) {
			continue
		}
		if located.function != "" && slices.Contains(sites, located.function) ||
			located.value != "" && slices.Contains(sites, located.value) {
			return true
		}
	}
	return false
}

// statementAt names a statement as a failure prints it: its file, the function or package-level
// value it is declared in when it is in one, and its text.
func statementAt(path string, located locatedStatement) string {
	switch {
	case located.function != "":
		path += " " + located.function
	case located.value != "":
		path += " " + located.value
	}
	return path + ": " + located.statement
}
