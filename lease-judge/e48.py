D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:120]); t=t.replace(a,b)
r('''	p, err := c.connection.Send(subject, header, body, id)
	if err != nil || strings.Split(subject, ".")[3] == native.HeartbeatVerb {
''','''	if verb := strings.Split(subject, ".")[3]; c.o.script != nil && c.o.cannotSend(verb) {
		return nil, errUnsent
	}
	p, err := c.connection.Send(subject, header, body, id)
	if err != nil || strings.Split(subject, ".")[3] == native.HeartbeatVerb {
''')
r('func (o *lateOrder) goes(conn *connection) *latePending {\n	q := o.last\n','''func (o *lateOrder) goes(conn *connection) *latePending {
	q := o.last
	switch {
	case q.Verb == native.RoleCallVerbCatchup && o.barredUnder == o.rights+1 && o.early == "" && !o.ended:
		o.early = "a call for mail goes out, and the service has said that these rights don't reach the role"
	case q.Verb == native.RoleCallVerbCatchup && q.Epoch == o.known.top && !o.known.over:
		o.mailRuns = true
	case q.Verb == native.RoleCallVerbRelease:
		o.mailRuns = false
	}
''')
r('	case last == nativeclient.WordPending && since(o.claimedAt) > mostPause:\n','''	case last == nativeclient.WordHeld && o.known.isMine() && !o.known.either && !o.mailRuns && o.barredUnder != o.rights+1 && o.waits(native.RoleCallVerbCatchup) <= 0 && since(latest(latest(o.turned, o.wish.since), latest(o.rightsAt, o.heldAt))) > mostDoubt:
		o.early = "the host holds the role, and no call for its mail goes out"
	case last == nativeclient.WordPending && since(o.claimedAt) > mostPause:
''')
r('	besideHold               time.Time\n','''	besideHold               time.Time
	heldAt                   time.Time
	// mailRuns says that a call for the mail of the present hold has gone out on this connection, and barredUnder which rights
	// the service has called too narrow for the role, counted from 1.
	mailRuns    bool
	barredUnder int
''')
r('				p.o.known.takes(p.o.t, p.c, isLast)\n','''				p.o.known.takes(p.o.t, p.c, isLast)
				if strings.Contains(string(p.c.raw), `"`+string(native.LeaseResultNotAllowed)+`"`) && p.c.rights == p.o.rights {
					p.o.barredUnder = p.o.rights + 1
				}
				p.o.mailRuns = p.o.mailRuns && !p.o.known.over
''')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
def q(a,b,n=1):
    global s
    assert s.count(a)==n,(s.count(a),a[:100]); s=s.replace(a,b)
q('func (o *lateOrder) does(what string) {\n','''var errUnsent = errors.New("the call can't be sent")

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
''')
q('	"context"\n','	"context"\n	"errors"\n')
q('//	quick        as if no rule named it\n','//	unsent       the connection refuses it\n//	quick        as if no rule named it\n')
q('	"N9": "only, claim@30-45",\n','	"N8": "read@15.3-20",\n	"N9": "only, claim@30-45",\n')
q('	{"N9 a claim again,','	{"N8 a claim that cannot be sent, and the refusal of an earlier try", "the reviewer on the lease, 8", "held", 90, "claim@10 arrives 15.3, claim@15 quick, claim@15.2 unsent", "10 host claim, 15.2 host claim, 15.25 B takes", 120},\n	{"N9 a claim again,')
q('			o.gaveUp, o.wanted, o.saidBefore,','			o.mailRuns = false\n			o.gaveUp, o.wanted, o.saidBefore,')
open(D+'late_scripts_test.go','w').write(s)
