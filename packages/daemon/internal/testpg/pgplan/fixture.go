package pgplan

import _ "embed"

//go:embed testdata/history-claims.sql
var historyClaims string

var HistoryFixture = historyClaims + "analyze claims;\nanalyze issues"

//go:embed testdata/live-fixture.sql
var liveFixture string

var ClaimsFixture = historyClaims + liveFixture

const (
	FixtureRetired = 10000
	FixtureLive    = 204
	FixtureOther   = 1000
	FixtureLegion  = FixtureRetired + FixtureLive
)

//go:embed testdata/poison-claims.sql
var PoisonClaims string

//go:embed testdata/project-fixture.sql
var ProjectFixture string

const ProjectLegion = 2500
