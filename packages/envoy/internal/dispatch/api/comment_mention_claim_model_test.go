//go:build !race

package api

import (
	"context"
	"errors"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	cmLapsePeriods = 3
	cmSlots        = 2
	cmLapseSlots   = cmLapsePeriods * cmSlots
)

const cmSlot = mentionClaimRefresh / cmSlots

var cmBase = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

var cmComments = [2]string{"A-1", "A-2"}

var (
	cmEarlier = model.MentionCopyHolder{EventID: 1}
	cmBetween = model.MentionCopyHolder{EventID: 2}
)

func (r *cmRun) holder(c int) (model.MentionCopyHolder, bool) {
	switch {
	case !r.published:
		return cmEarlier, true
	case c == 1 && !r.publishedBetween:
		return cmBetween, true
	}
	return model.MentionCopyHolder{}, false
}

var cmChecks = []string{"stale", "dropped", "order", "twice", "unnamed"}

var errCmLost = errors.New("the model loses the answer: the connection dropped")

type cmStepKind uint8

const (
	cmCommit cmStepKind = iota
	cmLockRuns
	cmRereadRuns
	cmRereadAnswers
	cmRereadFails
	cmTryRuns
	cmTryAnswers
	cmTimerRuns
	cmTimePasses
	cmRefreshRereadRuns
	cmRefreshRereadAnswers
	cmRefreshRereadFails
	cmRefreshWrites
	cmRefreshFailsUncommitted
	cmRefreshRecords
	cmRefreshAnswerLost
	cmPublish
	cmPublishBetween
	cmSweepClaims
	cmSweepHandsOver
)

type cmStep struct {
	kind    cmStepKind
	comment int
	g       int
}

type cmVariant struct {
	name                         string
	alwaysLoses                  bool
	readFailures                 int
	outages                      int
	blind                        bool
	revivesLapsed, takeNeedsLive bool
}

var (
	cmAsBuilt     = cmVariant{name: "the sender as built: any refresh answer lost, two re-reads failed", readFailures: 2}
	cmBlindRepair = cmVariant{
		name: "control: every refresh answer lost, every re-read answers no row", alwaysLoses: true, blind: true,
	}
	cmOutage = cmVariant{
		name: "the sender as built: up to two refreshes failed uncommitted, any answer lost", outages: 2,
	}
	cmLapseBlindStatements = cmVariant{
		name:    "control: the same, with a refresh that writes a lapsed claim and a take that needs a live one",
		outages: 2, revivesLapsed: true, takeNeedsLive: true,
	}
)

type cmRow struct {
	committed, pending bool
	created, claim     time.Time
}

type cmRead struct {
	named []mentionClaim
	lost  map[string]uint64
	reply chan cmReadAnswer
	ran   bool
	found []mentionClaim
}

func (r *cmRun) newRead(named []mentionClaim, reply chan cmReadAnswer) *cmRead {
	read := &cmRead{named: named, reply: reply, lost: map[string]uint64{}}
	r.lock.Mutex.Lock()
	for _, claim := range named {
		read.lost[claim.key.comment] = r.sender.held[claim.key].lost
	}
	r.lock.Mutex.Unlock()
	return read
}

func (r *cmRun) readsInFlight() []*cmRead {
	var reads []*cmRead
	for _, try := range r.tries {
		if try.read != nil {
			reads = append(reads, try.read)
		}
	}
	if r.refresh != nil && r.refresh.read != nil {
		reads = append(reads, r.refresh.read)
	}
	for _, g := range r.gs {
		if g.answered != nil {
			reads = append(reads, g.answered)
		}
	}
	return reads
}

type cmReadAnswer struct {
	claims []mentionClaim
	err    error
}

type cmTry struct {
	g      *cmG
	began  int
	read   *cmRead
	item   mentionSend
	reply  chan cmAnswer
	ran    bool
	answer cmAnswer
	took   bool
}

type cmAnswer struct {
	item  mentionSend
	waits bool
}

type cmRefresh struct {
	read  *cmRead
	stmt  *cmStatement
	named bool
}

type cmStatement struct {
	queued   []mentionClaim
	reply    chan cmWritten
	wrote    bool
	written  []mentionClaim
	answered bool
	lost     bool
}

type cmWritten struct {
	claims []mentionClaim
	err    error
}

type cmTimer struct {
	run   func()
	began int
}

type cmG struct {
	refresh    bool
	born       int
	lock       chan struct{}
	site       string
	running    bool
	last       int
	ended      *cmTry
	givenUp    bool
	lane       laneKey
	carried    mentionSend
	answered   *cmRead
	readFailed bool
	tried      bool
}

type cmSweep struct {
	item mentionSend
}

type cmArrival struct {
	refresh bool
	item    mentionSend
	try     chan cmAnswer
	queued  []mentionClaim
	stmt    chan cmWritten
	named   []mentionClaim
	reread  chan cmReadAnswer
}

type cmLockArrival struct {
	refresh bool
	grant   chan struct{}
	site    string
}

type cmLock struct {
	sync.Mutex
	r        *cmRun
	sections uint64
}

// Lock's arrival goes into a buffer settle empties on every step, so it tries that send alone
// first, which never waits there, before the one that also watches for the run's end.
func (l *cmLock) Lock() {
	switch site := cmCaller(1); {
	case site.lane || site.refresh:
		grant := make(chan struct{})
		arrival := cmLockArrival{refresh: site.refresh, grant: grant, site: site.name}
		select {
		case l.r.locks <- arrival:
		default:
			select {
			case l.r.locks <- arrival:
			case <-l.r.done:
				grant = nil
			}
		}
		if grant != nil {
			select {
			case <-grant:
			case <-l.r.done:
			}
		}
	case !site.model:
		panic("the claim model: the sender takes its lock at " + site.name +
			", which is neither a step of a lane goroutine or the refresh nor a call of the model's own (cmCaller)")
	}
	l.Mutex.Lock()
	l.sections++
}

type cmSite struct {
	name                 string
	lane, refresh, model bool
}

var cmSites sync.Map

//go:noinline
func cmCaller(skip int) cmSite {
	var pc [1]uintptr
	if runtime.Callers(skip+2, pc[:]) == 0 {
		return cmSite{}
	}
	if site, ok := cmSites.Load(pc[0]); ok {
		return site.(cmSite)
	}
	frame, _ := runtime.CallersFrames(pc[:]).Next()
	function := frame.Function[strings.LastIndex(frame.Function, ".")+1:]
	site := cmSite{name: function + ":" + strconv.Itoa(frame.Line)}
	switch mentionSenderLockSites[function] {
	case lockSiteLane:
		site.lane = true
	case lockSiteRefresh:
		site.refresh = true
	case lockSiteModel:
		site.model = true
	}
	cmSites.Store(pc[0], site)
	return site
}

type cmRun struct {
	fault            string
	v                cmVariant
	slots            int
	sender           *mentionSender
	lock             *cmLock
	stop             context.CancelFunc
	done             chan struct{}
	arrivals         chan cmArrival
	locks            chan cmLockArrival
	mu               sync.Mutex
	started          []func()
	timer            *cmTimer
	slot             int
	seq              time.Duration
	published        bool
	publishedBetween bool
	readFailures     int
	outages          int
	rows             [2]cmRow
	took             []int
	sweptFirst       bool
	gs               []*cmG
	released         *cmG
	tries            map[int]*cmTry
	refresh          *cmRefresh
	sweeps           map[int]*cmSweep
	broke, fresh     []string
	trusted          []cmTrusted
	heads            []cmLaneHead
	tracing          bool
	trace            []string
	k                cmKey
	reported         uint64
}
