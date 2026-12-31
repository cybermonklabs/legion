package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// lateScript is one order of events in plain words, at fixed times in seconds. It is judged like a random order.
//
// A call goes by the first rule left for its verb whose time has come: "claim@10 arrives 16" is the first claim that
// goes at 10 s or later. "read@91-99 lost" is each read of that time. What no rule names is served and answered at once.
//
//	arrives T    the request comes to the service at T, and its answer to the library at once
//	answers T    the answer comes at T; +4 is four seconds after the call went out
//	lost         the request never arrives
//	unheard      the service acts on it, and the answer never arrives
//	firsts N     the first try of a claim is answered after N seconds, and no repeat of it is
//	anew         a claim gets a new epoch, whoever holds the role
//	blocked      a claim is refused in the name of another process of the session
//	stolen       as anew, and another process of the session takes the role right after it
//	waits N      the service says "not now, and wait N seconds"
//	nameless     a refusal does not say who holds the role
//	unsent       the connection refuses it
//	quick        as if no rule named it
type lateScript struct {
	name   string
	from   string
	starts string
	beats  float64
	calls  string
	steps  string
	until  float64
}

type lateRule struct {
	verb     string
	from, to float64
	what     []string
}

func seconds(s string) float64 {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		panic(err)
	}
	return v
}

func (s *lateScript) rules() (all []lateRule) {
	for _, line := range strings.Split(s.calls, ",") {
		words := strings.Fields(line)
		if len(words) == 0 {
			continue
		}
		verb, when, _ := strings.Cut(words[0], "@")
		from, to, window := strings.Cut(when, "-")
		rule := lateRule{verb: map[string]string{"claim": native.RoleCallVerbClaim, "read": native.RoleCallVerbRead, "release": native.RoleCallVerbRelease, "page": native.RoleCallVerbCatchup}[verb], from: seconds(from), what: words[1:]}
		if window {
			rule.to = seconds(to)
		}
		all = append(all, rule)
	}
	return all
}

func (o *lateOrder) clock() float64 { return time.Since(o.begun).Seconds() }

func (o *lateOrder) scripted(c *lateCall) *latePending {
	var what []string
	for i, rule := range o.rules {
		if rule.verb == c.q.Verb && o.clock() >= rule.from-0.001 && (rule.to == 0 || o.clock() <= rule.to) {
			if what = rule.what; rule.to == 0 {
				o.rules = append(o.rules[:i:i], o.rules[i+1:]...)
			}
			break
		}
	}
	o.says("%s goes: %s", c.name, strings.Join(what, " "))
	at := func(text string) time.Duration {
		if later, isLater := strings.CutPrefix(text, "+"); isLater {
			return time.Duration(seconds(later) * float64(time.Second))
		}
		return time.Until(o.begun.Add(time.Duration(seconds(text) * float64(time.Second))))
	}
	arrives, answers := lag, 2*lag
	if len(what) == 0 {
		what = []string{"quick"}
	}
	for i := 0; i < len(what); i++ {
		switch what[i] {
		case "quick":
		case "lost":
			return o.waitsFor(c)
		case "unheard":
			answers = -1
		case "arrives":
			i++
			arrives = at(what[i])
			answers = arrives + lag
		case "answers":
			i++
			answers = at(what[i])
		case "firsts":
			if i++; o.repeats {
				return o.waitsFor(c)
			}
			answers = at("+" + what[i])
		case "blocked":
			c.blocked = true
		case "anew":
			c.anew = true
		case "stolen":
			c.anew, c.stolen = true, true
		case "nameless":
			c.nameless = true
		case "waits":
			i++
			c.wait = time.Duration(seconds(what[i]) * float64(time.Second))
			c.raw, c.served = unavailable(c.q.Verb, c.wait), true
		default:
			panic("no such word: " + what[i])
		}
	}
	time.AfterFunc(arrives, func() { o.with(func() { o.serves(c) }) })
	if answers >= 0 {
		time.AfterFunc(max(answers, arrives), func() { o.with(func() { o.serves(c); o.answers(c) }) })
	}
	return o.waitsFor(c)
}

var errUnsent = errors.New("the call can't be sent")

// cannotSend says that the first rule left for this verb is "unsent": the connection refuses the call.
func (o *lateOrder) cannotSend(verb string) bool {
	for i, rule := range o.rules {
		if rule.verb == verb && o.clock() >= rule.from-0.001 && (rule.to == 0 || o.clock() <= rule.to) {
			if len(rule.what) == 0 || rule.what[0] != "unsent" {
				return false
			}
			o.rules = append(o.rules[:i:i], o.rules[i+1:]...)
			o.says("a %s can't be sent", verb)
			return true
		}
	}
	return false
}

func (o *lateOrder) does(what string) {
	svc, said := o.r.svc, func(wants bool) {
		o.with(func() {
			o.spokeAt = append(o.spokeAt, time.Now())
			if o.spoke = len(o.words); wants {
				return
			}
			o.mailRuns = false
			o.gaveUp, o.wanted, o.saidBefore, o.owesLoss, o.lastSaid = o.spoke, false, len(o.words), false, wordAt{}
			o.endsStill()
		})
	}
	o.with(func() { o.says("%s", what) })
	switch what {
	case "host claim", "host force":
		force := what == "host force"
		said(true)
		o.with(func() { o.wants(force) })
		_ = o.r.Claim(reviewer, force)
	case "host release":
		said(false)
		o.r.Release(reviewer)
	case "host back":
		said(false)
		o.r.HandBack(reviewer)
	case "B takes", "C takes", "D takes":
		svc.with(func() { svc.grant(reviewer, lateOthers[what[0]-'B'], "other") })
	case "twin takes":
		svc.with(func() { svc.grant(reviewer, mySession, twinProcess) })
	case "free":
		svc.with(func() { svc.leases[reviewer].free = true })
	case "gone":
		svc.with(func() { delete(svc.leases, reviewer) })
	case "save":
		svc.with(func() { o.saved = *svc.leases[reviewer] })
	case "restored":
		svc.with(func() { l := o.saved; svc.leases[reviewer] = &l })
	case "push":
		pushesOwn(o)
	case "break":
		svc.lose(nil)
	case "rights":
		o.with(func() { o.rights++; o.rightsAt = time.Now() })
		o.r.SetRights(rights([]string{"full", "other"}[o.rights%2]))
	case "narrow", "full again":
		o.reaches(what != "narrow")
	case "B back", "C back":
		svc.with(func() { l := svc.leases[reviewer]; l.handedBack, l.backAt = true, time.Now() })
	case "B goes", "C goes":
		svc.with(func() { svc.leases[reviewer].state = native.HolderGone })
	case "remember":
		var raw []byte
		svc.with(func() { raw = svc.serve(request{Verb: native.RoleCallVerbRead, Role: reviewer, Authority: "full"}) })
		o.with(func() { o.oldLook = raw })
	case "seem free":
		var raw []byte
		svc.with(func() {
			was := svc.leases[reviewer].free
			svc.leases[reviewer].free = true
			raw = svc.serve(request{Verb: native.RoleCallVerbRead, Role: reviewer, Authority: "full"})
			svc.leases[reviewer].free = was
		})
		o.with(func() { o.oldLook = raw })
	case "old looks":
		o.with(func() { o.oldLookTill = time.Now().Add(24 * time.Hour) })
	case "own name":
		o.with(func() { o.ownNameTill = time.Now().Add(24 * time.Hour) })
	case "right again":
		o.with(func() { o.ownNameTill, o.oldLookTill = time.Time{}, time.Time{} })
	case "end":
		o.with(func() { o.ended = true })
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		o.r.End(ctx)
	default:
		panic("no such step: " + what)
	}
}

func playLateScript(t *testing.T, s *lateScript) (wrong string, o *lateOrder) {
	var roles []nativeclient.Role
	if s.starts != "none" {
		roles = append(roles, reviewer)
	}
	how := flowsOn
	if s.beats > 0 {
		how = flowsLong
	}
	o = newLateOrder(t, rand.New(rand.NewPCG(1, 9024)), how, roles...)
	o.script, o.rules, o.flows = s, s.rules(), true
	if s.beats > 0 {
		o.beats = time.Duration(s.beats * float64(time.Second))
		o.r.config.Times.Heartbeat = o.beats
	}
	if s.starts == "twin" {
		o.r.svc.with(func() { o.r.svc.grant(reviewer, mySession, twinProcess) })
	}
	if s.starts == "last" {
		o.r.config.PreviousSession = lastSession
		o.r.svc.with(func() { o.r.svc.grant(reviewer, lastSession, myProcess) })
	}
	o.r.start(t)
	runs := func(till float64) {
		for left := till - o.clock(); left > 1e-6; left = till - o.clock() {
			after(min(time.Duration(left*float64(time.Second)), 5*time.Second))
			o.with(o.judgesDue)
		}
	}
	for _, step := range strings.Split(s.steps, ",") {
		at, what, _ := strings.Cut(strings.TrimSpace(step), " ")
		runs(seconds(at))
		o.does(what)
	}
	runs(s.until)
	if o.with(o.judgesDue); o.early != "" {
		return o.early, o
	}
	if o.ended {
		how = programEnds
	}
	return o.finds(how, o.wanted, o.spoke, o.gaveUp), o
}

// lateWants says of some orders what has to be seen in them: "catchup@10-20" is a call for mail between those seconds, "no"
// and "once" say how often, and "hears lost" is a word to the host. An order with "only" is judged by that alone: its rights
// refuse the role for a time, which the judge does not know.
var lateWants = map[string]string{
	"N1": "catchup@10.06-20",
	"N2": "only, no catchup@29-90",
	"N3": "only, no claim@30-200, once hears lost@0-200",
	"N4": "only, claim@14-25",
	"N5": "once hears lost@0-200",
	"N8": "read@15.3-20",
	"N9": "only, claim@30-45",
}

func (o *lateOrder) misses(wants string) string {
	for _, want := range strings.Split(wants, ", ") {
		text, when, ok := strings.Cut(want, "@")
		if !ok {
			continue
		}
		from, till, _ := strings.Cut(when, "-")
		least, most := 1, 1<<30
		if rest, is := strings.CutPrefix(text, "no "); is {
			text, least, most = rest, 0, 0
		} else if rest, is := strings.CutPrefix(text, "once "); is {
			text, most = rest, 1
		}
		n := 0
		for _, line := range o.traced {
			at, what, _ := strings.Cut(strings.TrimSpace(line), " ")
			what = strings.TrimSpace(what)
			if s := seconds(at); s < seconds(from) || s > seconds(till) {
				continue
			}
			if strings.HasPrefix(what, text+" ") && strings.Contains(what, " goes") || strings.HasPrefix(what, "the host "+text) {
				n++
			}
		}
		if n < least || n > most {
			return fmt.Sprintf("wants %s, and it is there %d times", want, n)
		}
	}
	return ""
}

var lateScripts = []lateScript{
	{"A1 the named wait of the last try is lost", "856d466f, the lost wait", "none", 0, "claim@0 answers 8, claim@4 waits 60 answers 9", "0 host claim, 15 host claim", 200},
	{"A2 a late look names the next holder", "856d466f, the dropped look", "held", 90, "read@78 arrives 92", "78 B takes, 78 push, 84 free, 84 host claim, 91 C takes", 200},
	{"B1 a late look after a refusal", "4bb1f62b, 1", "held", 90, "read@10 arrives 24", "10 B takes, 10 push, 16 host claim, 18 free, 18 host claim, 20 C takes", 120},
	{"B2 the last claim's refusal", "4bb1f62b, 2", "held", 90, "claim@10 answers 18, claim@14 arrives 19", "10 host claim, 13 C takes", 200},
	{"B3 a named wait after a late held", "4bb1f62b, 3", "none", 0, "claim@0 answers 8, claim@4 waits 1800 answers 9", "0 host claim, 15 host release, 18 host claim", 400},
	{"B4 an old claim won the epoch that a look names", "4bb1f62b, 4", "none", 90, "claim@0 unheard, read@1-1799 lost, claim@1799 arrives +8", "0 host claim, 3 host release, 1799.5 host claim, 1801 host release, 1801.6 end", 1870},
	{"B5 the refusal comes before the late held", "4bb1f62b, checked and right there", "none", 90, "claim@0 answers 12", "0 host claim, 3 B takes", 120},
	{"C1 a look for an epoch that is over", "55e728e1, 1", "held", 90, "claim@10 arrives 16, read@14 answers 18", "10 host claim, 14 host force, 15.5 B takes", 200},
	{"C2 a look after a claim without an epoch is overtaken", "55e728e1, 2", "held", 90, "read@10 arrives 22, read@10 quick, read@10 answers +5, claim@11 lost", "10 B takes, 10 push, 11 gone, 11 host force, 21.5 C takes, 200 free, 201 break", 400},
	{"C3 an old look leaves out the epoch", "55e728e1, 3", "held", 90, "claim@10 arrives +6, read@11 answers +3", "10 host claim, 11 host force, 15.5 gone, 17 C takes", 200},
	{"C4 a claim by itself on a new connection", "55e728e1, 4", "held", 90, "claim@82 lost, claim@86 arrives 93", "82 host claim, 91 B takes, 200 free, 300 break", 330},
	{"D1 by force after an overtaken held", "19397a65, 1a", "held", 90, "read@10 arrives 17.5, claim@15 answers +4", "10 B takes, 10 push, 11 gone, 15.5 host force, 17 C takes", 200},
	{"D2 by force after a named wait", "19397a65, 1b; version 81, K4.5", "none", 90, "claim@0 waits 120", "0 host claim, 1 host force, 5 B takes, 100 C takes", 330},
	{"D3 a look without an answer after a refusal", "19397a65, 2; version 81, K14.4", "held", 90, "claim@82 lost, claim@86 arrives +4, read@91-99 lost", "82 host claim, 90.5 B takes, 94 free", 330},
	{"D4 old answers to each look", "19397a65, 3; version 81, K10.2", "held", 90, "", "5 remember, 10 B takes, 10 push, 20 old looks, 130 right again", 330},
	{"D5 refused in the own name", "19397a65, 4", "held", 90, "", "10 gone, 10 own name, 10 push, 11 host claim, 21 right again", 330},
	{"D6 a pending role that nobody claims", "19397a65, 5; version 81, K2.2", "twin", 14, "claim@4 lost, claim@9 arrives 16", "18 free", 500},
	{"D7 a hold after an overtaken refusal", "19397a65, 5b", "held", 90, "claim@82 lost, claim@86 arrives 91", "82 gone, 82 push, 90.5 B takes", 200},
	{"D8 softly after an overtaken held", "55e728e1, the fifth order", "held", 90, "claim@10 arrives 17, claim@14 answers +6", "10 host claim, 16.4 B takes, 18.5 free", 200},
	{"D9 by force after an overtaken renewal", "the fifth order with a claim by force", "held", 90, "claim@10 arrives 17, claim@14 answers +6", "10 host force, 16.4 B takes", 200},
	{"E1 one old look before a claim by force", "19397a65, this search", "held", 90, "claim@10 answers 10.3", "5 gone, 5.5 remember, 10 push, 10.12 host force, 10.15 old looks, 11 right again", 200},
	{"E2 one old look at a heartbeat", "19397a65, this search", "none", 90, "", "0 remember, 1 host claim, 85 old looks, 95 right again", 400},
	{"E3 a claim that waits goes after a loss", "19397a65, this search", "held", 0, "claim@0 arrives 1 answers 14.6, claim@4 answers 14.9, claim@9 waits 120 answers 15.1", "1.2 host claim, 7.9 B takes", 330},
	{"V1 a claim by force waits, and a read names a holder", "version 81, K4.4", "none", 90, "claim@0 waits 120", "0 host force, 5 B takes, 100 C takes", 330},
	{"V2 refused in the own name, the host silent", "version 81, K10.3", "held", 90, "", "10 gone, 10 own name, 10 push, 200 right again", 400},
	{"V3 a held behind a new holder", "version 81, K13.9", "none", 90, "claim@88 answers 92", "88 host claim, 89 B takes", 330},
	{"V4 a held behind a holder that has gone", "version 81, K13.10", "none", 90, "claim@88 answers 92", "88 host claim, 89 B takes, 89.5 free", 330},
	{"V5 the library's own claim after a claim by force", "version 81, K14.5", "held", 90, "claim@10 lost", "10 host force, 12 B takes, 12 push", 200},
	{"X1 a refusal that names a newer holder", "19397a65, the reviewer's crossing answers", "held", 90, "claim@82 lost, claim@86 arrives 92", "10 B takes, 10 push, 82 host claim, 91 C takes", 170},
	{"V6 the library's claim is refused after no lease", "version 81, K3.4", "held", 90, "claim@88 arrives 92", "88 gone, 88 push, 91 B takes", 170},
	{"V7 the leases come back from a restore", "version 81, K3.5", "held", 90, "claim@90 arrives 91", "5 save, 89 gone, 90.5 restored", 400},
	{"V8 a read from before the word names the holder", "version 81, K4.6", "held", 90, "read@90 arrives 97, read@90 quick, claim@90 waits 120", "80 host release, 90.5 host force, 95 B takes", 400},
	{"V9 the epoch that a claim by force names", "version 81, K4.7", "none", 90, "claim@10 waits 120", "5 B takes, 10 host force, 20 C takes", 330},
	{"V10 a claim by force waits, and no read has named the holder", "version 81, K4.8", "none", 90, "claim@0 waits 120", "0 host claim, 1 host force, 100 B takes", 330},
	{"V11 a read names the older holder once more", "version 81, K13.11", "held", 90, "claim@88 arrives 92", "10 B takes, 10 push, 88 host claim, 91 C takes", 170},
	{"V12 a held behind another process", "version 81, K13.12", "none", 90, "claim@88 answers 92", "88 host claim, 89 twin takes, 200 free", 400},
	{"V13 a held after superseded, and no read is answered", "version 81, K13.13", "held", 90, "claim@10 answers 14, read@11-60 lost", "10 host claim, 11 B takes, 11 push", 80},
	{"V14 a restore brings an old lease back", "version 81, K3.6", "held", 90, "", "5 save, 10 B takes, 10 push, 84 restored", 200},
	{"V15 a restore, and then a claim by force", "version 81, K3.7", "held", 90, "", "5 save, 10 B takes, 10 push, 84 restored, 85 host force", 200},
	{"V16 old answers after a claim by force", "version 81, K10.2", "held", 90, "", "5 remember, 10 B takes, 10 push, 20 old looks, 30 host force, 130 right again", 330},
	{"V17 a refusal behind a holder that has gone", "version 81, K13.14", "none", 90, "claim@88 answers 92", "5 B takes, 88 host claim, 89 free", 330},
	{"V18 a refusal without a name", "version 81, K13.15", "held", 90, "claim@10 arrives 17 nameless, claim@14 answers 17.5, read@17 lost, read@17 lost", "10 host claim, 16.4 B takes", 85},
	{"K1 a release is carried out before a newer holder comes", "the third reading of the list", "held", 90, "release@10 answers 13, read@10 quick", "10 host release, 11 B takes", 200},
	{"K2 a slow read shows the epoch as released", "the third reading of the list", "held", 90, "read@90 answers 93", "85 save, 90.02 free, 90.06 restored", 300},
	{"P1 lost in place of pending", "19397a65, the implementer's search", "held", 90, "claim@10-60 lost", "10 twin takes, 10.5 host force", 80},
	{"P2 a refusal overtaken by another process", "19397a65, the implementer's search", "held", 90, "claim@10 answers 14", "10 B takes, 10 host claim, 12 twin takes, 12 push", 200},
	{"K3 no lease, asked before a renewal", "the third reading of the list", "held", 90, "read@90 arrives 91 answers 93, claim@90 answers 92", "90.02 host claim, 90.1 gone", 300},
	{"V19 the service goes by an older lease, which is free", "version 82, K3", "held", 90, "", "5 save, 10 B takes, 10 push, 20 restored, 20.5 free, 21 host force", 200},
	{"V20 a hold, and the service goes by another's older lease", "version 82, K3", "none", 90, "", "0 B takes, 1 save, 2 free, 3 host claim, 80 restored", 330},
	{"V21 a hold, and the service goes by an older lease, which is free", "version 82, K3", "none", 90, "", "0 B takes, 1 save, 2 free, 3 host claim, 80 restored, 80.1 free", 330},
	{"R1 a held of an older lease, softly", "the reader, 1", "held", 90, "", "5 save, 10 B takes, 10 push, 84 restored, 85 host claim", 330},
	{"R3 superseded, and nobody has the role any more", "the reader, 3; version 81, K17", "held", 90, "", "10 B takes, 10 free, 10 push", 330},
	{"R4 a claim beside a release", "the reader, 4; version 81, K5.1", "held", 90, "release@10 arrives 30, release@10 quick", "10 host release, 11 host claim", 200},
	{"R7 a claim waits half an hour, and an earlier try has won", "the reader, 7; version 81, K22.1", "none", 90, "claim@0 arrives 6 answers 500, claim@5 waits 1800", "0 host claim", 400},
	{"R15 a release waits, and the host claims", "the reader, 15; version 81, K5.3", "held", 90, "release@10 waits 60", "10 host release, 11 host claim", 200},
	{"K4 another session takes a role that was handed back", "version 82, K7", "held", 90, "claim@10 arrives 14", "5 host back, 10 host force, 12 C takes", 200},
	{"W1 a look waits two minutes, and the host claims softly", "the implementer's judge; version 81, rule 11", "held", 0, "read@10 waits 120, claim@20 quick", "10 B takes, 10 push, 15 free, 20 host claim", 125},
	{"W2 a look says released, and a refusal from before comes later", "the third judge, T1", "none", 90, "claim@89 answers 92, read@90 answers 91", "0 B takes, 0.5 host claim, 89.9 host claim, 89.97 free", 200},
	{"W3 a claim again soon after a refusal in the own name", "INFRA-9025; version 82, rule 10", "none", 90, "", "0 own name, 0.1 host claim, 3 right again, 8 gone, 8 push", 120},
	{"N1 a release waits, and the host claims again", "the reviewer on the lease, 1; version 81, K5", "held", 90, "release@10 waits 60", "10 host release, 10.05 host claim", 200},
	{"N2 the rights are gone, and a new connection comes", "the reviewer on the lease, 2; version 81, A1", "held", 90, "release@20-25 waits 60", "20 narrow, 30 break", 90},
	{"N3 the rights come back after a loss", "the reviewer on the lease, 3", "held", 90, "", "10 B takes, 10 push, 20 narrow, 25 free, 30 full again", 200},
	{"N4 the rights come back after a claim by force", "the reviewer on the lease, 4; version 81, K20", "none", 90, "", "0 B takes, 0.5 host claim, 10 narrow, 12 host force, 14 full again", 200},
	{"N5 another session hands the role back", "the reviewer on the lease, 5", "none", 90, "", "0 B takes, 0.5 host claim, 60 B back", 200},
	{"N6 an outdated no lease comes after a released epoch", "the reviewer on the lease, 6; version 81, rule 2", "none", 90, "read@0.5 answers 5.9, read@5 answers 6", "0 B takes, 0 free, 0.5 host force, 1.5 host force, 5.52 gone, 6 C takes", 120},
	{"N7 the release of a restored epoch waits half an hour", "the reviewer on the lease, 7", "held", 90, "release@10-20 waits 1800", "5 save, 10 gone, 10 push, 10.12 restored, 80 B takes, 100 host claim, 170 free", 500},
	{"W5 a release waits half an hour, and each look finds nobody", "both architects, 30 December; version 82, rule 10", "held", 90, "release@10-20 waits 1800", "5 save, 10 gone, 10 push, 10.12 restored, 60 free", 500},
	{"W6 each first try is answered after a minute, and no repeat", "both architects, 30 December; version 82, K10", "held", 90, "claim@10-2000 firsts 61", "5 save, 10 gone, 10 push, 10.12 restored", 900},
	{"W7 each hold is put in doubt by an old lease", "both architects, 30 December; version 82, K10", "held", 1, "claim@9-900 anew", "5 remember, 6 old looks, 10 gone, 10 push", 400},
	{"W8 each hold is put in doubt by an old free lease", "both architects, 30 December; version 82, K10", "held", 1, "claim@9-900 anew", "5 free, 5.02 remember, 5.04 host claim, 8 old looks, 10 gone, 10 push", 400},
	{"W9 the role is pending again after each hold", "both architects, 30 December; version 82, K2", "none", 90, "claim@1-900 stolen", "5 host claim", 900},
	{"K13 a slow read names a holder whose release is known", "both architects, 30 December; version 82, K13.19", "held", 90, "read@90-94 answers 100.6, claim@90.2-99 answers 101", "5 B takes, 5 push, 90.3 host claim, 97 free", 300},
	{"W10 each look finds nobody, and each claim is refused by the other process", "both architects, 30 December; version 83, K2", "twin", 90, "claim@0-1200 blocked", "5 twin takes, 6 seem free, 6 old looks", 1200},
	{"W11 a release has no answer for a minute, and the host claims", "both architects, 30 December; version 83, K5.5", "held", 20, "release@10-69 lost", "10 host release, 15 B takes, 45 host claim", 160},
	{"W12 as W11, and the other session lets it go", "both architects, 30 December; version 83, K5.5", "held", 20, "release@10-69 lost", "10 host release, 15 B takes, 45 host claim, 45.02 free", 160},
	{"S1 a loss that answered no wish, and then rights that do not reach the role", "version 83, K20.4; the reviewer on the lease part, 1", "held", 90, "read@10-16.9 lost, claim@10-16.9 lost", "10 B takes, 10 push, 11 host force, 17 narrow, 18 free, 3600 full again", 4000},
	{"S2 a loss that ended the wish, and then rights that do not reach the role", "version 83, K20.5", "held", 90, "", "10 B takes, 10 push, 20 narrow, 21 free, 3600 full again", 4000},
	{"S3 an older read names the session after a new word by force", "version 83, K21.8; the reviewer on the lease part, 3", "none", 90, "claim@0-1.5 unheard, read@2-6.9 answers 8", "1 host claim, 2 host release, 6.5 B takes, 7 host force", 200},
	{"S4 a new word under rights that do not reach the role", "the reviewer on the lease part, 9", "held", 90, "", "10 narrow, 12 host claim, 14 host claim", 400},
	{"S5 nobody between two refusals of the other process", "the reviewer on the lease part, 10; version 83, K2", "twin", 1, "claim@0-300 blocked", "5 twin takes, 6 seem free, 6 old looks", 300},
	{"S6 the done of an older release once the epoch is back", "version 84, rule 8", "held", 90, "page@896 arrives 898.5, release@897 arrives 897.1 answers 906, release@900-905.9 lost", "5 save, 300 host claim, 896 push, 897 host release, 898 gone, 899 restored", 1200},
	{"S7 the claim for new rights has to wait, and another session takes the role", "the reviewer on the lease part, second reading, 1", "held", 90, "claim@100-101 waits 1800", "100 rights, 101 B takes", 600},
	{"S8 a refusal crosses the release of its holder", "the reviewer on the lease part, second reading, 2", "none", 10, "claim@10-14 lost, claim@14.5 answers 24.5", "0 B takes, 0 narrow, 1 host claim, 10 full again, 18 free", 900},
	{"S9 a held comes after another session has had the role", "the reviewer on the lease part, third reading, 2", "none", 10, "claim@10-14 lost, claim@14.5 answers 24.5", "0 narrow, 1 host claim, 10 full again, 17.5 B takes, 18 free", 900},
	{"S10 a read from before the word by force names another session", "the reviewer on the lease part, third reading, 3", "none", 90, "read@0 arrives 12 answers 14.5, claim@5 waits 36", "0 host force, 3 host force, 6.6 B takes, 27 gone", 400},
	{"S11 the host's claim has to wait, and the looks name a holder that it knew before", "the reviewer on the form, 30 December; version 84, rule 11", "none", 90, "claim@110-111 waits 1800", "0 B takes, 1 host claim, 95 narrow, 100 host claim, 110 full again", 800},
	{"S12 the host's claim has to wait, and a look names another session", "INFRA-9025's play of S11; version 84, section 2", "none", 90, "claim@5-6 waits 1800", "5 host claim, 6 B takes", 600},
	{"S13 a claim by force has to wait, and its holder has a newer epoch", "both architects, 30 December; version 84, section 2", "none", 90, "claim@5-6 waits 1800", "1 B takes, 5 host force, 6 C takes", 600},
	{"S14 a claim by force has to wait, and its holder stays", "both architects, 30 December; version 84, section 2", "none", 90, "claim@5-6 waits 300", "1 B takes, 5 host force", 600},
	{"S15 the claim for new rights has to wait, and nobody has the role any more", "both architects, 30 December; version 84, rule 8", "held", 90, "claim@100-101 waits 1800", "100 rights, 101 B takes, 102 free", 2400},
	{"S16 a restore brings an older epoch back while a release waits", "the reviewer's order after a restore, 30 December; version 84, rule 2", "held", 90, "release@10 waits 1800", "0.5 save, 3 gone, 3.1 push, 10 host release, 24 restored", 2700},
	{"S17 the release of a role that another session has taken", "both architects, 30 December; version 84, rule 8", "held", 90, "", "800 B takes, 900 host release", 1300},
	{"S18 a refusal names the other process after a look has named another session", "version 84, K13.20", "none", 2, "claim@5 lost, claim@9-11 arrives 17", "5 host claim, 11 C takes, 16.5 twin takes", 300},
	{"S23 as S18, and the host held the role before", "version 84, K13.20", "held", 2, "claim@100 lost, claim@104-106 arrives 112", "100 host claim, 106 C takes, 111.5 twin takes", 400},
	{"S19 the host claims beside a hold that is over, and has to wait", "version 84, K21.9, second play", "held", 90, "claim@102-103 waits 1800", "100 B takes, 101 free, 102 host claim", 2400},
	{"S20 the look before a claim by force finds nobody, and the claim has to wait", "version 84, K21.9, third play", "held", 90, "claim@102-103 waits 1800", "100 B takes, 101 free, 102 host force", 2400},
	{"S21 a soft claim is refused late, and the claim by force could not be sent", "version 84, K13.22", "none", 90, "claim@5 answers 14, claim@10-10.5 unsent", "0 B takes, 5 host claim, 5.5 free, 5.6 gone, 6 host force", 300},
	{"S22 the host claims by force beside a hold that is over", "version 84, K21.9, first play", "held", 90, "", "100 B takes, 101 free, 102 host force", 300},
	{"S24 the host claims behind a release that has to wait", "version 84, K5.7", "held", 90, "release@10 lost, release@14-17 waits 1800", "10 host release, 20 host claim", 2400},
	{"S25 a look names the session before its late release arrives", "version 84, K5.8", "held", 10, "release@10 unheard arrives 40, release@14-17 waits 60", "10 host release, 21 host claim", 400},
	{"S26 a claim by force has to wait, and nobody has the role any more", "version 84, K22.6, by force, nobody", "none", 90, "claim@5-6 waits 300", "1 B takes, 5 host force, 6 C takes, 7 free", 600},
	{"S27 the host's claim has to wait, and a look names the other process", "version 84, K22.6, the other process", "none", 90, "claim@5-6 waits 300", "5 host claim, 6 twin takes", 600},
	{"S28 the host claims what it has handed back, and has to wait", "version 84, K22.8", "held", 90, "claim@20-21 waits 300", "10 host back, 20 host claim", 600},
	{"S29 a claim by force has to wait, and the other process has a newer epoch", "version 84, section 2", "none", 90, "claim@5-6 waits 300", "1 B takes, 5 host force, 6 twin takes", 600},
	{"S30 rights that do not reach a role that the host has", "version 84, section 2, third draft", "held", 90, "", "100 narrow, 1000 full again", 1300},
	{"S31 as S30, and nobody has the role any more", "version 84, rule 8, third draft", "held", 90, "", "99 B takes, 99.5 free, 100 narrow, 1000 full again", 1300},
	{"S32 the host's claim has to wait, and a look names a holder that has gone", "version 85, K22.6", "none", 90, "claim@5-6 waits 1800", "5 host claim, 6 B takes, 7 B goes", 2400},
	{"S33 as S32, and the holder hands the role back", "version 85, K22.6", "none", 90, "claim@5-6 waits 1800", "5 host claim, 6 B takes, 80 B back", 2400},
	{"S34 the claim of a new session has to wait, and its last session has the role", "version 85, K22.6 and K8", "last", 90, "claim@0-1 waits 200", "1 push", 700},
	{"S35 a claim by force has to wait, and a newer holder has gone", "version 85, K22.6, by force", "none", 90, "claim@5-6 waits 1800", "1 B takes, 5 host force, 6 C takes, 7 C goes", 2400},
	{"S36 as S35, and the holder hands the role back", "version 85, K22.6, by force", "none", 90, "claim@5-6 waits 1800", "1 B takes, 5 host force, 6 C takes, 80 C back", 2400},
	{"S37 a claim by force without an epoch has to wait, and the holder has gone", "version 85, K4.4", "none", 90, "claim@5-6 waits 1800", "5 host force, 6 B takes, 7 B goes", 2400},
	{"S38 as S37, and the holder hands the role back", "version 85, K4.4", "none", 90, "claim@5-6 waits 1800", "5 host force, 6 B takes, 80 B back", 2400},
	{"S39 a claim by force is refused in the name of a holder that has gone", "version 86, section 2", "none", 90, "claim@5-6 arrives 8", "1 B takes, 5 host force, 6 C takes, 7 C goes", 300},
	{"S40 the holder of a role that the host held goes before the host hears of him", "version 86, section 2", "held", 90, "claim@101-102 waits 300", "95 B takes, 96 B goes, 100 push, 101 host claim", 700},
	{"S41 a held comes after another session has had the role, and it has gone", "version 86, rule 2", "none", 90, "claim@5 answers 12, read@5-8 quick", "5 host claim, 6 B takes, 7 B goes, 8 push", 400},
	{"S42 the holder hands the role back before the host claims it", "version 86, section 2", "none", 90, "", "1 B takes, 4 B back, 5 host claim", 700},
	{"S44 a session has handed the role back a minute before the host claims it", "version 86, K2.5", "none", 90, "", "1 B takes, 5 B back, 65 host claim", 700},
	{"S45 as S44, and that session takes the role again", "version 86, K2.5", "none", 90, "", "1 B takes, 5 B back, 65 host claim, 185 B takes", 700},
	{"S47 a held comes after another session has had the role and handed it back", "version 86, K13.23", "none", 5, "claim@5 answers 12, claim@9-11.9 lost", "5 host claim, 6 C takes, 7 C back", 700},
	{"S48 as S47, and that session has gone by then", "version 86, K13.23", "none", 5, "claim@5 answers 12, claim@9-11.9 lost", "5 host claim, 6 C takes, 7 C goes", 400},
	{"S49 the host claims beside a hold that is over, and its holder has handed the role back", "version 87, section 2", "held", 90, "", "100 B takes, 101 B back, 102 host claim", 700},
	{"S50 as S49, and the host claims nothing", "version 87, section 2", "held", 90, "", "100 B takes, 101 B back", 700},
	{"S51 a claim wins, its answer is lost, and the rights go", "version 86, A8", "none", 90, "claim@1-1.9 unheard", "1 host claim, 2.5 narrow", 400},
	{"S52 as S51, and the rights come back", "version 86, A8", "none", 90, "claim@1-1.9 unheard", "1 host claim, 2.5 narrow, 200 full again", 700},
	{"S53 the host has handed the role back, and claims it under rights that do not reach it", "version 86, A12", "held", 90, "", "20 host back, 40 narrow, 50 host claim", 400},
	{"S54 the library's own claim is refused without a name at its first try, and its second try wins", "version 87, section 2, the architect at 23:17Z", "held", 90, "claim@88-88.5 arrives 92 answers 97 nameless, claim@93-95 answers 98", "88 gone, 88 push, 89 B takes, 92.5 free", 400},
	{"S55 as S54, and the refusal comes after the win", "version 87, section 2, the architect at 23:17Z", "held", 90, "claim@88-88.5 arrives 92 answers 97 nameless", "88 gone, 88 push, 89 B takes, 92.5 free", 400},
	{"S56 as S54, and the refusal names the other session", "version 87, section 2, the architect at 23:17Z", "held", 90, "claim@88-88.5 arrives 92 answers 97, claim@93-95 answers 98", "88 gone, 88 push, 89 B takes, 92.5 free", 400},
	{"S57 a release is done late, and a restore has brought its epoch back", "the reviewer on the frozen lease, 11a; rule 11", "held", 90, "release@716-717 answers 721.3", "10 save, 716 host release, 717 restored", 2000},
	{"S58 a restore brings a lower epoch back, a claim waits, and the host asks by force", "the reviewer on the frozen lease, 11b; section 2", "none", 90, "claim@5-5.5 waits 1800", "0 B takes, 0.3 save, 1 free, 2 host claim, 3 host release, 4 restored, 5 host claim, 6 host force, 10 free", 2600},
	{"S59 the refusal of a role that is handed back comes behind an older read", "the implementer's judge, 20027497; section 2", "none", 90, "read@1.9 answers 8.8, claim@2-8 answers 8.85", "1.7 B takes, 1.9 host force, 2 B back, 2.1 host claim, 302 free", 700},
	{"S60 lost without a name while the host's last claim is still out", "the implementer's judge, 20082317; section 2", "held", 90, "claim@1-1.1 anew answers 14.7, claim@14-15 answers 21.5, read@14-21.4 lost, read@14-21.4 lost", "1 twin takes, 1 host force, 1.2 host claim, 2.2 twin takes, 2.2 host claim, 14.75 push, 120 free", 700},
	{"S61 refused in the other process's name, and an older read names a third session", "the implementer's judge, 20012215; rule 2", "held", 90, "release@1 lost, release@2 lost, release@8 lost, release@20 lost, release@45 lost, release@70 lost, release@100 lost, read@90 arrives 121.6 answers 121.6, read@94-97 lost, claim@108-109 lost, claim@117-121.3 answers 122.2", "1 host release, 7.9 twin takes, 108.1 host claim, 121.4 D takes, 122.1 gone", 700},
	{"S62 an older claim is held, the newer one is refused, and then nobody has the role", "the tester, 9000142017; rule 2", "none", 90, "claim@0-1.1 answers 8.3, claim@4-7 answers 8.36", "0 host claim, 1.2 host claim, 1.3 twin takes, 8.1 free", 700},
	{"S63 an older claim is held, and the newer one is refused by one who hands back", "the tester, 8100708324; rule 2", "none", 90, "claim@0.9-1.1 answers 7.9, claim@5-7.65 answers 7.705, claim@7.69-7.8 answers +0.08, catchup@7.7-7.8 answers +0.12", "0.9 host claim, 7.6 B takes, 7.7 B back, 7.7 host claim, 310 free", 900},
	{"S64 pending with another process, and then refused by one who hands back", "INFRA-9025, comment c7f3be36; section 2", "twin", 90, "", "3 B takes, 3.5 B back, 320 free", 700},
	{"S65 an overtaken refusal, and the read after the superseded has no answer", "the architect, 731982fc; rule 2, before the 5 seconds of rule 8", "none", 90, "claim@0.9-1.1 answers 7.9, claim@5-7.65 answers 7.705, claim@7.69-7.8 answers +0.08, read@7.7-12.6 lost", "0.9 host claim, 7.6 B takes, 7.7 B back, 7.7 host claim, 310 free", 900},
	{"N8 a claim that cannot be sent, and the refusal of an earlier try", "the reviewer on the lease, 8", "held", 90, "claim@10 arrives 15.3, claim@15 quick, claim@15.2 unsent", "10 host claim, 15.2 host claim, 15.25 B takes", 120},
	{"N9 a claim again, and the rights are gone for a time", "the reviewer on the lease, 9", "held", 90, "", "9.9 gone, 10 push, 10.08 narrow, 30 full again", 200},
	{"W4 lost without a name, and then the claim is refused", "both architects, 30 December; version 82, section 2", "held", 0, "read@10-30 lost, claim@12 lost, claim@15 answers 22", "10 B takes, 10 push, 12 host claim", 60},
	{"F1 a release waits, and the program ends", "19397a65, this search", "held", 0, "release@1 waits 12", "1 host release, 1.2 end", 120},
	{"T1 five seconds of margin before the end", "lease.ts, 1", "none", 0, "claim@0 arrives 12, claim@5 arrives +9.4, read@5 quick", "0 host claim, 6 host release, 12.5 end", 80},
	{"T2 the refusal of an earlier try", "lease.ts, 2; K13.3", "none", 90, "claim@10 answers 16, claim@14 answers 18", "5 B takes, 10 host claim, 13 free", 200},
	{"T3 an older holder last", "lease.ts, 3; K13.2", "held", 90, "read@10 answers 17, claim@15 answers 16", "10 B takes, 10 push, 14 C takes, 15 host claim", 85},
	{"T4 the held first, and then the refusal", "lease.ts, 4; K13.7", "held", 90, "claim@10 arrives 17, claim@14 answers 17.5", "10 host claim, 16.4 B takes", 85},
}

// playsOfAnOrder is how often each order is played: the library draws the length of its pauses, and not each one leads to
// the fault.
const playsOfAnOrder = 8

func TestTheKnownOrders(t *testing.T) {
	for _, s := range lateScripts {
		if only := os.Getenv("ORDER"); only != "" && !strings.HasPrefix(s.name, only) {
			continue
		}
		wrong, traced := "", []string(nil)
		for play := 0; play < playsOfAnOrder && wrong == ""; play++ {
			synctest.Test(t, func(t *testing.T) {
				said, o := playLateScript(t, &s)
				wants := lateWants[strings.Fields(s.name)[0]]
				if strings.HasPrefix(wants, "only") {
					said = ""
				}
				if said == "" {
					said = o.misses(wants)
				}
				wrong, traced = said, o.traced
			})
		}
		fmt.Printf("ORDER %s | %s\n", s.name, wrong)
		if wrong != "" {
			t.Errorf("%s: %s", s.name, wrong)
		}
		if os.Getenv("ORDER") != "" {
			fmt.Println(strings.Join(traced, "\n"))
		}
	}
}
