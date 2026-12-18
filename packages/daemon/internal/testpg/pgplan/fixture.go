package pgplan

import _ "embed"

// The fixtures of the plan rows, each one statement over a database the daemon's migrations built,
// followed by `analyze claims`. Each fixture's SQL is embedded from its file in testdata/.

// historyClaims are the claims of a long-running deployment's finished work: 10,000 over claims of
// project legion, each queued on a done issue whose row the fixture writes, on 2,000 issues
// (LEGION-1000 to LEGION-2999, five roles each) under 500 trees (each fourth issue a root), two of
// them recording the sessions ses-77384 and ses-78507, whose hashtext is equal, and 1,000 claims of
// project other, whose tokens sort after every legion token in byte order.
//
//go:embed testdata/history-claims.sql
var historyClaims string

// HistoryFixture writes historyClaims alone: the fixture's over claims of other issues and trees
// with their done issues, and its claims of project other, for a test that seeds the live claims
// and the issues of its own beside them, on keys below LEGION-1000 (internal/daemon's claims-read
// tests). PoisonClaims takes only over claims of keys numbered from 1000 up, so a test's own key
// below LEGION-1000 is never poisoned, whatever its tokens' order, and neither is a key whose
// tokens sort after LEGION-1099's (LEGION-2000).
var HistoryFixture = historyClaims + "analyze claims;\nanalyze issues"

// liveFixture is what ClaimsFixture writes after historyClaims: its live claims and its issues
// rows.
//
//go:embed testdata/live-fixture.sql
var liveFixture string

// ClaimsFixture writes "the fixture": historyClaims; 200 live claims on 40 issues of legion
// (LEGION-1 to LEGION-40, five roles each, in five live states) under 10 trees (LEGION-1,
// LEGION-5, …, LEGION-37), each recording the session ses-<n>; two live claims of one role on
// LEGION-41; and the session ses-shared that the live architects of LEGION-42 and LEGION-43
// record. It writes the issues rows of LEGION-1 to LEGION-43 in their trees.
var ClaimsFixture = historyClaims + liveFixture

// The counts of ClaimsFixture.
const (
	// FixtureRetired is its over claims, all of project legion: queued, each of a done issue.
	FixtureRetired = 10000
	// FixtureLive is its live claims of project legion.
	FixtureLive = 204
	// FixtureOther is its claims of project other.
	FixtureOther = 1000
	// FixtureLegion is every claim of project legion.
	FixtureLegion = FixtureRetired + FixtureLive
)

// PoisonClaims makes ClaimsFixture "poisoned": 500 of the over claims of other issues, the first in
// token order of the keys numbered from 1000 up (LEGION-1000 to LEGION-1099), carry a locator that
// names the tmux runtime and holds no tmux member, which the store's scanClaim refuses, so a
// statement that returns one of them to Go fails, naming its token.
//
//go:embed testdata/poison-claims.sql
var PoisonClaims string

// ProjectFixture writes "the project fixture": 2,500 claims of project legion on 500 issues
// (LEGION-1 to LEGION-500, five roles each), the 200 of LEGION-1 to LEGION-40 live and the rest
// queued, of issues the fixture writes no row of, among 30,000 claims of 30 other projects, 1,000 each (alpha1 to alpha15, other, zeta16
// to zeta29), whose tokens sort before and after legion's, so a read of the whole table costs the
// planner more than claims_project, in the plan with the project's value and in the generic plan,
// which knows only that a project holds one claim in 31. At four to one over four other projects
// (10,000 claims), PostgreSQL 18.7 reads the project's fifth of a table this small in one
// sequential scan in both plans.
//
//go:embed testdata/project-fixture.sql
var ProjectFixture string

// ProjectLegion is ProjectFixture's claims of project legion.
const ProjectLegion = 2500
