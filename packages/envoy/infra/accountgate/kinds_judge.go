package accountgate

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natsproof"
)

const (
	loginLasts    = 15 * time.Minute
	clocksApart   = time.Minute
	globalAccount = natslayout.SourceGlobal
)

type pace struct{ logins, reconnects time.Duration }

var livePace = pace{logins: loginLasts + 5*time.Minute, reconnects: 30 * time.Second}

type question struct {
	program     string
	asked       setting
	rollout     time.Duration
	newPath     []string
	roleService bool
	fits        bool
	fileShared  int
	look        ClientsLook
	records     records
	pace        pace
}

type answer struct {
	refusals       []string
	countsSessions bool
}

func (a *answer) no(format string, arguments ...any) {
	if text := fmt.Sprintf(format, arguments...); !slices.Contains(a.refusals, text) {
		a.refusals = append(a.refusals, text)
	}
}

func (q question) answer() (given answer) {
	now := q.look.now()
	instants := []time.Time{now}
	near := func(s setting) bool {
		return slices.ContainsFunc(natslayout.ChangingKinds(), func(kind string) bool {
			until := s.of(kind, now.Add(-clocksApart)).until
			return !until.IsZero() && !until.After(now.Add(clocksApart))
		})
	}
	if near(q.asked) || slices.ContainsFunc(q.replaced(), near) || slices.ContainsFunc(q.records.entries(), near) ||
		slices.ContainsFunc(q.look.running(), func(c loginCopy) bool { return near(c.setting) }) {
		instants = append(instants, now.Add(-clocksApart), now.Add(clocksApart))
	}
	for _, at := range instants {
		j := judgement{question: q, now: now, at: at, first: q.stopped()}
		j.judge()
		given.countsSessions = given.countsSessions || j.countsSessions
		if len(j.refusals) > 0 {
			return j.answer
		}
	}
	return given
}

func (q question) stopped() bool {
	return len(q.look.silent()) == 0 && !slices.ContainsFunc(q.look.running(), func(c loginCopy) bool { return c.Program == q.program })
}

func (q question) replaced() (replaced []setting) {
	add := func(s setting) {
		if !slices.ContainsFunc(replaced, s.shownAs) {
			replaced = append(replaced, s)
		}
	}
	for _, c := range q.look.running() {
		if c.Program == q.program {
			add(c.setting)
		}
	}
	held := q.records.logins[q.program]
	if held.shown != nil && (len(replaced) == 0 || len(q.look.silent()) > 0) {
		add(*held.shown)
	}
	if len(q.look.silent()) > 0 {
		for _, entry := range held.let {
			add(entry)
		}
	}
	return replaced
}

type judgement struct {
	question
	answer
	now, at time.Time
	first   bool
}

func (j *judgement) judge() {
	for _, c := range j.look.running() {
		if c.Unreadable && c.Program == j.program {
			j.no("a running copy of %s shows a setting of the kinds that this release cannot read. Deploy with a release of envoy-infra that is not older than that of the copy", j.program)
			return
		}
	}
	replaced := j.replaced()
	if len(replaced) == 0 {
		if !j.judgeFirst() {
			return
		}
		replaced = []setting{{}}
	}
	for _, kind := range natslayout.ChangingKinds() {
		next := j.asked.of(kind, j.at)
		for _, from := range replaced {
			j.judgeChange(kind, from, next)
			j.judgeTimes(kind, from, next)
		}
	}
}

func (j *judgement) judgeFirst() (goesOn bool) {
	if !j.answers() {
		return false
	}
	beside := false
	for _, c := range j.look.running() {
		beside = true
		if c.Unreadable || natslayout.KindsWord(c.setting.kinds) != natslayout.KindsWord(j.asked.kinds) {
			j.no("%s has no copy yet, and its first one gets exactly the kinds that each running copy of the other login programs shows. A copy of %s shows %s", j.program, c.Program, c.shows())
		}
	}
	return !beside
}

func (c loginCopy) shows() string {
	if c.Unreadable {
		return "a setting that this release cannot read"
	}
	return c.setting.String()
}

func (j *judgement) answers() bool {
	silent := j.look.silent()
	if len(silent) > 0 {
		j.no("%s did not answer, and a change that moves a kind needs an answer of each server", strings.Join(silent, " and "))
	}
	return len(silent) == 0
}

func (j *judgement) fitting() {
	if !j.fits {
		j.no("the key %s of the ConfigMap %s was not the hash of the hub's file when this deploy began, so no server is shown to run the accounts of now. Deploy the hub first", natsproof.LayoutKey, natsproof.ProofsConfigMap)
	}
}

func (j *judgement) wrongWay(kind string, next standing) {
	if next.own {
		j.no("%s has not changed over, so it takes no time for the way back. The way that is open is a time for the way there (%s@<time>), or no word", kind, kind)
	} else {
		j.no("%s has changed over, so it takes no time for the way there. The way that is open is a time for the way back (%s@until:<time>), or the word alone", kind, kind)
	}
}

func (j *judgement) judgeChange(kind string, from setting, next standing) {
	way := from.of(kind, j.at).to(next)
	if way != unchanged && next.timed() {
		if j.rollout <= 0 {
			j.no("%s is to move at a time, and the stack does not say how long a rollout of %s can take: set rolloutSeconds", kind, j.program)
		}
		if slices.ContainsFunc(j.look.running(), func(c loginCopy) bool { return !c.Unreadable && c.setting.of(kind, j.at).own != next.own }) {
			j.wrongWay(kind, next)
			return
		}
	}
	switch way {
	case forward:
		j.fitting()
		if j.answers() && !j.returned(from) {
			j.judgeForward(kind)
		}
	case back:
		if j.answers() && !j.returned(from) {
			j.judgeBack(kind)
		}
	case sooner:
		if !next.own {
			j.fitting()
		}
		j.answers()
	case gone:
		j.wrongWay(kind, next)
	}
}

func (j *judgement) returned(from setting) bool {
	held := j.records.logins[j.program]
	return held.shown != nil && j.asked.sameAt(*held.shown, j.at) && !slices.ContainsFunc(held.let, from.shownAs)
}

func (j *judgement) judgeForward(kind string) {
	for _, before := range natslayout.KindsBefore(kind) {
		j.judgeThrough(kind, before, true)
	}
	if !natslayout.NativeNeeds(kind) || kind == natslayout.KindSession {
		return
	}
	if count := j.clients(false, func(k string) bool { return k == ClientShared }); count != "" {
		j.no("%s may not change over while a shared login is left: %s", kind, count)
	}
	if j.fileShared > 0 {
		j.no("%s may not change over while a shared login is left: the hub's file holds %d", kind, j.fileShared)
	}
	if j.asked.shared {
		j.no("%s may not change over while %s admits a shared login", kind, j.program)
	}
	for _, c := range j.look.running() {
		if _, known := j.records.logins[c.Program]; !known && c.Program != j.program {
			j.no("%s may not change over yet: whether %s admits a shared login is not known until an update of it has asked this check once", kind, c.Program)
		}
	}
	for program, held := range j.records.logins {
		if j.first && program == j.program {
			continue
		}
		if slices.ContainsFunc(held.let, func(entry setting) bool { return entry.shared }) {
			j.no("%s may not change over while %s admits a shared login, or was let go with one and no later update of it went on to its end", kind, program)
		}
	}
}

func (j *judgement) judgeBack(kind string) {
	for _, after := range natslayout.KindsAfter(kind) {
		j.judgeThrough(kind, after, false)
	}
	switch {
	case natslayout.NativeNeeds(kind):
		j.judgeNative(kind)
	case kind == natsgrant.KindJSRead:
		for _, server := range j.look.Servers {
			for _, account := range server.Stores {
				if account != globalAccount {
					j.no("%s does not go back any more: a store stands in the account %s", kind, account)
				}
			}
		}
	case kind == natsgrant.KindDaemon && j.roleService:
		j.no("%s may not go back while a project of the stack uses the role service", kind)
	}
}

func (j *judgement) judgeNative(kind string) {
	offers := func(who string) {
		j.no("%s may not go back while %s offers native. Take the offer away first, in an update of its own", kind, who)
	}
	if j.asked.native {
		offers("this update of " + j.program)
	}
	for _, c := range j.look.running() {
		if c.setting.native {
			offers("a running copy of " + c.Program)
		}
	}
	for program, held := range j.records.logins {
		if held.last().native {
			offers(program + ", as it was last let go,")
		}
	}
	if slices.Contains(j.newPath, kind) {
		j.no("%s may not go back while its settings use a store or a service of the new path", kind)
	}
	j.countsSessions = true
}

func (j *judgement) judgeThrough(kind, other string, own bool) {
	moved, account := "gone back", "an account of its own"
	if own {
		moved, account = "changed over", globalAccount
	}
	not := func(who string) {
		j.no("%s may not move yet: %s has not %s in the setting of %s. One update takes one step of an order", kind, other, moved, who)
	}
	settled := func(s setting) bool { return s.of(other, j.at).settled(own) }
	if !settled(j.asked) {
		not("this update")
	}
	if !j.first && slices.ContainsFunc(j.replaced(), func(from setting) bool { return !settled(from) }) {
		not("a copy of " + j.program + " that it replaces")
	}
	var last time.Time
	for _, c := range j.look.copies() {
		if c.runs() && (c.Unreadable || !settled(c.setting)) {
			not("a running copy of " + c.Program)
			continue
		}
		if placed, ever := c.lastPlaced(other, !own); ever && placed.After(last) {
			last = placed
		}
	}
	for program, held := range j.records.logins {
		if j.first && program == j.program {
			continue
		}
		if slices.ContainsFunc(held.let, func(entry setting) bool { return !settled(entry) }) {
			not(program + " as it was let go last, or a copy may still have it,")
		}
	}
	if count := j.clients(!own, func(k string) bool { return k == other || k == ClientUnknown }); count != "" {
		j.no("%s may not move yet: %s is still in %s: %s", kind, other, account, count)
	}
	if passes := last.Add(j.pace.logins); passes.After(j.now) {
		j.no("%s may not move yet: a login of %s from before can last until %s, since a login program let one into %s until %s", kind, other, clockText(passes), account, clockText(last))
	}
	if short := j.look.shortLists(j.now.Add(-j.pace.logins)); len(short) > 0 {
		since, noted := j.records.left[leftKey(other, !own)]
		if passes := since.Add(j.pace.logins); !noted || passes.After(j.now) {
			until := ""
			if noted {
				until = ", which will be so at " + clockText(passes)
			}
			j.no("%s may not move yet: %s cannot tell which connections ended in the last %s, so this needs a look %s after the first one that found no copy letting %s into %s%s", kind, strings.Join(short, " and "), j.pace.logins, j.pace.logins, other, account, until)
		}
	}
}

func clockText(at time.Time) string { return at.UTC().Truncate(time.Second).Format(time.RFC3339) }

func (j *judgement) clients(own bool, counts func(kind string) bool) string {
	var found []string
	for _, server := range j.look.Servers {
		for _, clients := range server.Clients {
			if counts(clients.Kind) && clients.Account != natslayout.SystemAccount && (clients.Account != globalAccount) == own {
				found = append(found, fmt.Sprintf("%d of %s in %s on %s", clients.Count, clients.Kind, clients.Account, server.Name))
			}
		}
	}
	return strings.Join(found, ", ")
}

func (j *judgement) judgeTimes(kind string, from setting, next standing) {
	before := from.of(kind, j.at)
	if before.own == next.own && before.until.Equal(next.until) {
		return
	}
	if next.timed() {
		later := before.own == next.own && before.timed() && before.until.Before(next.until)
		if room := j.now.Add(j.rollout + loginLasts); !later && next.until.Before(room) && !j.earliest(kind, next) {
			j.no("the time of %s is too near: a login from before could outlast it. It would pass with a time from %s on", kind, clockText(room))
		}
	}
	if !before.timed() {
		return
	}
	rollouts, unknown := j.rolloutsOf(kind, before)
	if unknown != "" {
		j.no("a copy shows a time of %s that this update changes, and nothing says how long a rollout of %s can take: set rolloutSeconds there", kind, unknown)
		return
	}
	if latest := before.until.Add(-rollouts); !latest.After(j.now) {
		j.no("the time of %s that this update changes, %s, comes before each copy can have the new setting. It would have passed before %s, and passes once that time has come where it asks nothing else", kind, clockText(before.until), clockText(latest))
	}
}

func (j *judgement) earliest(kind string, next standing) bool {
	shown := false
	for _, c := range j.look.running() {
		at := c.setting.of(kind, j.at)
		if at.own != next.own || !at.timed() {
			continue
		}
		if at.until.Before(next.until) {
			return false
		}
		shown = shown || at.until.Equal(next.until)
	}
	return shown
}

func (j *judgement) rolloutsOf(kind string, before standing) (total time.Duration, unknown string) {
	lengths := map[string]time.Duration{j.program: j.rollout}
	shows := func(program string, s setting) {
		at := s.of(kind, j.at)
		if program != j.program && at.own == before.own && at.until.Equal(before.until) {
			lengths[program] = j.records.logins[program].rollout
		}
	}
	for _, c := range j.look.running() {
		shows(c.Program, c.setting)
	}
	for program, held := range j.records.logins {
		shows(program, held.last())
	}
	for program, length := range lengths {
		if length <= 0 {
			return 0, program
		}
		total += length
	}
	return total, ""
}
