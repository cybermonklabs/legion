package cievents

import (
	"cmp"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
)

func usedCeiling(limit int) int {
	return limit/100*CIRepairUsedCeiling + limit%100*CIRepairUsedCeiling/100
}

func repairCeiling(w githubrate.Window) int {
	return usedCeiling(w.Limit)
}

type repairMoment struct {
	window      githubrate.Window
	counted     bool
	outstanding int64
	sent        int
	passesBegun int
}

func repairRoom(m repairMoment) int {
	if !m.counted {
		return 0
	}
	under := int64(repairCeiling(m.window)-m.window.Used) - m.outstanding
	return int(max(min(under, int64(passRoom(m.sent, m.passesBegun))), 0))
}

type needMoment struct {
	sent, passesBegun int
	needs, queries    int
	silent            bool
	silentNeeds       int
	graphQL, lostOwed bool
	published, most   int
}

func needRoom(m needMoment) int {
	if !mayPublishMore(m.published, cmp.Or(m.most, CIRepairNeedAnswerBytesPerPass)) {
		return 0
	}
	room := passRoom(m.sent, m.passesBegun)
	if m.lostOwed {
		room = min(room, NeedReadsPerPass-m.needs)
	}
	if m.graphQL {
		room = min(room, NeedGraphQLReadsPerPass-m.queries)
	}
	if m.silent {
		room = min(room, SilentRunReadsPerPass-m.silentNeeds)
	}
	return max(room, 0)
}

const (
	objectsPerPage          = 100
	suitesPerPage           = 30
	jobsPerPage             = 30
	statusesPerQuery        = 20
	statusQueriesPerPass    = 13
	passesWithStatusesAlone = 4
)

type repairRequest int

const (
	readAlone repairRequest = iota
	listRuns
	listSuites
	listChecks
	listJobs
)

type owedBeside struct {
	runs, suites, checks, jobs    int
	startedAgain, attemptUnproved bool
}

func requestFor(kind string, beside owedBeside) repairRequest {
	request, owed := readAlone, 0
	switch {
	case kind == contracts.GithubWorkflowRun && !beside.startedAgain:
		request, owed = listRuns, beside.runs
	case kind == contracts.GithubCheckSuite:
		request, owed = listSuites, beside.suites
	case kind == contracts.GithubWorkflowJob && beside.attemptUnproved:
		request, owed = listJobs, beside.jobs
	case kind == contracts.GithubCheckRun, kind == contracts.GithubWorkflowJob:
		request, owed = listChecks, beside.checks
	}
	if owed < 2 {
		return readAlone
	}
	return request
}

func (r repairRequest) onPage() int {
	switch r {
	case listSuites:
		return suitesPerPage
	case listJobs:
		return jobsPerPage
	default:
		return objectsPerPage
	}
}

func (r repairRequest) pageThatShows(before int) int {
	return before/r.onPage() + 1
}

const (
	needTurnsOfTen = 4
	lostTurnsOfTen = 10 - needTurnsOfTen
	openTurnsOfSix = 4
)

type repairTurn int

const (
	forOpenHead repairTurn = iota
	forOldest
	forNeed
)

type turnOffer struct {
	openHead, oldest, need bool
}

type repairTurns struct {
	lost, openHeads int
}

type turnStep struct {
	lost, openHeads             int
	lostUnused, openHeadsUnused bool
}

func (t repairTurns) choose(has turnOffer, openOfSix int) (turn repairTurn, step turnStep, ok bool) {
	needsTurn, oldestTurn, lost := t.lost > 0, t.openHeads > 0, has.openHead || has.oldest
	switch {
	case !lost && !has.need:
		return 0, turnStep{}, false
	case has.need && (needsTurn || !lost):
		return forNeed, turnStep{lost: -lostTurnsOfTen, lostUnused: !needsTurn}, true
	case has.oldest && (oldestTurn || !has.openHead):
		return forOldest, turnStep{lost: needTurnsOfTen, lostUnused: needsTurn, openHeads: -openOfSix, openHeadsUnused: !oldestTurn}, true
	}
	return forOpenHead, turnStep{lost: needTurnsOfTen, lostUnused: needsTurn, openHeads: lostTurnsOfTen - openOfSix, openHeadsUnused: oldestTurn}, true
}

func (t repairTurns) after(step turnStep) repairTurns {
	t.lost, t.openHeads = t.lost+step.lost, t.openHeads+step.openHeads
	if step.lostUnused {
		t.lost = 0
	}
	if step.openHeadsUnused {
		t.openHeads = 0
	}
	return t
}

func restGoesNext(restSends, graphQLSends, restWentLast bool) bool {
	return restSends && !(graphQLSends && restWentLast)
}

type repairLimit int

const (
	onREST repairLimit = iota
	onGraphQL
)

func (l repairLimit) resource() string {
	if l == onGraphQL {
		return githubrate.GraphQL
	}
	return githubrate.Core
}

func (l repairLimit) alone() gitHubLimits {
	return gitHubLimits{rest: l != onREST, graphQL: l != onGraphQL}
}

type limitTurns struct {
	on           [2]repairTurns
	restWentLast bool
}

type readMoment struct {
	turns     limitTurns
	takes     [3][2]int
	silent    [2]int
	room      [2]int
	needs     needMoment
	openOfSix int
}

func fitsIn(requests, room int) bool {
	return requests > 0 && requests <= room
}

func (m readMoment) lostOwed() bool {
	for limit, room := range m.room {
		if fitsIn(m.takes[forOpenHead][limit], room) || fitsIn(m.takes[forOldest][limit], room) {
			return true
		}
	}
	return false
}

func (m readMoment) needRoom(limit repairLimit, silent bool) int {
	needs := m.needs
	needs.graphQL, needs.silent, needs.lostOwed = limit == onGraphQL, silent, m.lostOwed()
	return min(m.room[limit], needRoom(needs))
}

func (m readMoment) needsThatFit() (fit [2]bool, silent bool) {
	for limit, requests := range m.takes[forNeed] {
		fit[limit] = fitsIn(requests, m.needRoom(repairLimit(limit), false))
	}
	if fit != [2]bool{} {
		return fit, false
	}
	for limit, requests := range m.silent {
		fit[limit] = fitsIn(requests, m.needRoom(repairLimit(limit), true))
	}
	return fit, true
}

type chosenRead struct {
	turn   repairTurn
	limit  repairLimit
	silent bool
	step   turnStep
}

func nextRead(m readMoment) (read chosenRead, ok bool) {
	var offers [2]turnOffer
	needs, silent := m.needsThatFit()
	for limit, room := range m.room {
		offers[limit] = turnOffer{openHead: fitsIn(m.takes[forOpenHead][limit], room), oldest: fitsIn(m.takes[forOldest][limit], room),
			need: needs[limit]}
	}
	read.limit = onGraphQL
	if restGoesNext(offers[onREST] != turnOffer{}, offers[onGraphQL] != turnOffer{}, m.turns.restWentLast) {
		read.limit = onREST
	}
	read.turn, read.step, ok = m.turns.on[read.limit].choose(offers[read.limit], m.openOfSix)
	read.silent = silent && read.turn == forNeed
	return read, ok
}

func (t *limitTurns) went(read chosenRead) {
	t.on[read.limit] = t.on[read.limit].after(read.step)
	t.restWentLast = read.limit == onREST
}

func mayPublishMore(published, most int) bool {
	return published < most
}

func mayAskTogether(queries int, oneFailedWhole bool) bool {
	return !oneFailedWhole && queries < statusQueriesPerPass
}

func mayAskAlone(passesAlone int) bool {
	return passesAlone < passesWithStatusesAlone
}

type gitHubLimits struct {
	rest, graphQL bool
}

func limitOf(kind string) string {
	if kind == contracts.GithubStatusKind {
		return githubrate.GraphQL
	}
	return githubrate.Core
}
