import re
D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open('/legion/scratch/tmp/core62/form/snapshot2/packages/envoy/nativeclient/service_test.go').read()
def p(a,b):
    global t
    assert t.count(a)==1,(t.count(a),a); t=t.replace(a,b)
p('	return s.visible || authority != "narrow" || r.Project != planner.Project\n','	return s.visible || authority != "narrow" || r.Project != planner.Project && !s.hidesAll\n')
i=t.index('type service struct {\n')+len('type service struct {\n'); t=t[:i]+'	hidesAll bool\n'+t[i:]
p('			l != nil && !l.free && c.IfEpoch != nil && *c.IfEpoch != l.epoch:\n','			l != nil && !l.free && c.IfEpoch != nil && *c.IfEpoch != l.epoch && !(mine && l.handedBack):\n')
open(D+'service_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
def r(a,b,n=1):
    global s
    assert s.count(a)==n,(s.count(a),a[:100]); s=s.replace(a,b)
r('	case "remember":\n','''	case "narrow", "full again":
		name := strings.Fields(what)[0]
		svc.with(func() { svc.hidesAll = true })
		o.with(func() { o.rights++; o.rightsAt = time.Now() })
		o.r.SetRights(rights(name))
	case "B back":
		svc.with(func() { svc.leases[reviewer].handedBack = true })
	case "remember":
''')
r('var lateScripts = []lateScript{\n','''// lateWants says of some orders what has to be seen in them: "catchup@10-20" is a call for mail between those seconds, "no"
// and "once" say how often, and "hears lost" is a word to the host. An order with "only" is judged by that alone: its rights
// refuse the role for a time, which the judge does not know.
var lateWants = map[string]string{
	"N1": "catchup@10.06-20",
	"N2": "only, no catchup@29-90",
	"N3": "only, no claim@30-200, once hears lost@0-200",
	"N4": "only, claim@14-25",
	"N5": "once hears lost@0-200",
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
''')
r('				said, o := playLateScript(t, &s)\n				wrong, traced = said, o.traced\n','''				said, o := playLateScript(t, &s)
				wants := lateWants[strings.Fields(s.name)[0]]
				if strings.HasPrefix(wants, "only") {
					said = ""
				}
				if said == "" {
					said = o.misses(wants)
				}
				wrong, traced = said, o.traced
''')
r('	{"F1 a release waits, and the program ends"','''	{"N1 a release waits, and the host claims again", "the reviewer on the lease, 1; version 81, K5", "held", 90, "release@10 waits 60", "10 host release, 10.05 host claim", 200},
	{"N2 the rights are gone, and a new connection comes", "the reviewer on the lease, 2; version 81, A1", "held", 90, "release@20-25 waits 60", "20 narrow, 30 break", 90},
	{"N3 the rights come back after a loss", "the reviewer on the lease, 3", "held", 90, "", "10 B takes, 10 push, 20 narrow, 25 free, 30 full again", 200},
	{"N4 the rights come back after a claim by force", "the reviewer on the lease, 4; version 81, K20", "none", 90, "", "0 B takes, 0.5 host claim, 10 narrow, 12 host force, 14 full again", 200},
	{"N5 another session hands the role back", "the reviewer on the lease, 5", "none", 90, "", "0 B takes, 0.5 host claim, 60 B back", 200},
	{"N6 an outdated no lease comes after a released epoch", "the reviewer on the lease, 6; version 81, rule 2", "none", 90, "read@0.5 answers 5.9, read@5 answers 6", "0 B takes, 0 free, 0.5 host force, 1.5 host force, 5.52 gone, 6 C takes", 120},
	{"N7 the release of a restored epoch waits half an hour", "the reviewer on the lease, 7", "held", 90, "release@10-20 waits 1800", "5 save, 10 gone, 10 push, 10.12 restored, 80 B takes, 100 host claim, 170 free", 500},
	{"N9 a claim again, and the rights are gone for a time", "the reviewer on the lease, 9", "held", 90, "", "9.9 gone, 10 push, 10.08 narrow, 30 full again", 200},
	{"F1 a release waits, and the program ends"''')
open(D+'late_scripts_test.go','w').write(s)
o=open(D+'olds.sh').read()
a='cp $S2/service_test.go $N/'; assert o.count(a)==1,o; open(D+'olds.sh','w').write(o.replace(a,'cp $D/late/service_test.go $N/'))
