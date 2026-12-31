D='/legion/scratch/tmp/t9024/plan360/endings/late/'
import re
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:120]); t=t.replace(a,b)
def R(p,b,n=1):
    global t
    assert len(re.findall(p,t))==n,(len(re.findall(p,t)),p[:120]); t=re.sub(p,lambda m:b,t)
i=t.index('		case a.Holder != nil && a.Holder.HandedBack && a.Holder.Session == mySession:'); j=t.index('		case a.HolderEpoch < was.top && (!was.lowers(c, a.HolderEpoch)',i)
t=t[:i]+'''		case lateHolder(a.Holder) == nobodyKnown:
			if a.HolderEpoch != 0 && a.HolderEpoch < was.top && !was.lowers(c, a.HolderEpoch) {
				return
			}
			if o.wish.goes.IsZero() {
				o.wish.looked = a.HolderEpoch
			}
			if a.HolderEpoch == 0 {
				o.wish.nobody = time.Now()
			}
			if o.wish.found.IsZero() {
				o.wish.found = time.Now()
			}
			return
'''+t[j:]
r('''		mine := lateHolder(a.Holder) == mineKnown
		switch waited''','''		if o.wish.goes.IsZero() {
			o.wish.looked = a.HolderEpoch
		}
		mine := lateHolder(a.Holder) == mineKnown
		switch waited''')
R(r'\t// back is the epoch [^\n]*\n\tback +uint64\n','''	// looked is the epoch that the last read before a claim by force gave, whether it named a holder or nobody.
	looked uint64
''')
i=t.index('	case byForce && o.wish.back != 0'); j=t.index('	case byForce && q.claim.IfEpoch == nil && (o.wish.nobody',i)
t=t[:i]+'''	case byForce && o.wish.looked != 0 && o.wish.epoch == 0 && !o.known.either && (q.claim.IfEpoch == nil || *q.claim.IfEpoch != o.wish.looked):
		o.early = fmt.Sprintf("a claim by force does not name the epoch %d that the look before it gave", o.wish.looked)
'''+t[j:]
i=t.index('	case byForce && q.claim.IfEpoch != nil && o.wish.epoch == 0 && o.known.at != 0'); j=t.index('	case byForce && q.claim.IfEpoch != nil && o.wish.epoch != 0',i)
t=t[:i]+t[j:]
open(D+'late_orders_test.go','w').write(t)
