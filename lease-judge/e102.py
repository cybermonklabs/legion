import sys; sys.path.insert(0,'/legion/scratch/tmp/t9024'); import edlib
D='/legion/scratch/tmp/t9024/plan360/endings/late/'
def ed(p,*rs): edlib.ed(D+p,*rs)
ed('late_orders_test.go',
# 1: after a not_allowed the mail waits for an answer that says that this session holds the role
('last == nativeclient.WordHeld && o.known.isMine() && !o.known.either && !o.mailRuns &&','last == nativeclient.WordHeld && o.known.isMine() && !o.known.either && !o.mailRuns && !o.mailBarred &&'),
('					p.o.oldNews = true\n','					p.o.oldNews, p.o.mailBarred = true, true\n'),
('					p.o.oldNews = false\n				}\n','''					p.o.oldNews = false
				}
				if h := holderOf(p.c); p.c.rights == p.o.rights && p.o.barredUnder != p.o.rights+1 && (h != nil && lateHolder(h) == mineKnown && p.c.q.Verb == native.RoleCallVerbRead || strings.Contains(string(p.c.raw), `"`+native.RoleClaimResultHeld+`"`)) {
					p.o.mailBarred = false
				}
'''),
('	heldBefore bool\n','	heldBefore bool\n	// mailBarred says that no answer since the last not_allowed has said that this session holds the role.\n	mailBarred bool\n'),
# 2: the waits of a pending role count from the word to the host
('		if w != nativeclient.WordHeld {\n			o.owesLoss = false\n		}\n','''		if w != nativeclient.WordHeld {
			o.owesLoss = false
		}
		if w == nativeclient.WordPending && last.kind != nativeclient.WordPending {
			o.twinRow, o.twinAsked = 0, 0
		}
'''),
# 3: a claim by force that has to wait knows the epoch that the look before it gave
('		case o.wish.epoch != 0 && a.HolderEpoch > o.wish.epoch && o.known.isOther() && o.waits','		case o.wish.named() != 0 && a.HolderEpoch > o.wish.named() && o.known.isOther() && o.waits'),
('		case o.wish.epoch != 0 && a.HolderEpoch > o.wish.epoch && o.known.holder == twinKnown','		case o.wish.named() != 0 && a.HolderEpoch > o.wish.named() && o.known.holder == twinKnown'),
('func (w *wish) looks1(epoch uint64) {\n','''// named is the epoch that a claim by force names, or will name once its wait is over.
func (w *wish) named() uint64 {
	if w.epoch != 0 || !w.byForce {
		return w.epoch
	}
	return w.lookedFirst
}

func (w *wish) looks1(epoch uint64) {
'''),
# 4: a word of this moment ends the looks
('	if o.early == "" && !o.ended && o.looks && o.wanted && (o.wish.open ||','	if o.early == "" && !o.ended && o.looks && o.wanted && !(o.lastSaid.kind == nativeclient.WordLost && o.lastSaid.at.Equal(time.Now())) && (o.wish.open ||'),
# 5: the wait comes after the read that named the holder
('''					p.o.claimWaitsAt = time.Now()
''','''					p.o.claimWaitsAt = time.Now()
					if o := p.o; o.wish.open && !o.wish.byForce && o.named != "" && o.named == o.known.holder && !o.namedAt.Before(o.wish.since) && !yields(o.lastNamed) {
						o.wish.mayEnd = true
						for _, w := range wordsOf(o.r, reviewer, nativeclient.WordLost) {
							if !w.At.Before(o.wish.since) && w.Holder != nil && w.Holder.Session == o.named {
								o.wish.open, o.wish.held = false, false
							}
						}
					}
'''),
# 6: an answer that comes after a quarter of an hour may count or not
('				p.o.known.takes(p.o.t, p.c, isLast)\n','''				p.o.known.takes(p.o.t, p.c, isLast)
				if time.Since(p.c.q.At) > 12*time.Minute {
					p.o.known.either = true
				}
'''),
)
ed('late_orders_test.go',('	case h == nil || h.HandedBack && h.Session == mySession:\n','	case h == nil || h.HandedBack && h.Session == mySession && h.ClientInstanceID == myProcess:\n'))

ed('late_orders_test.go',(' || !o.wish.goes.IsZero() && !c.q.At.Before(o.wish.goes) && strings.Contains(string(c.raw), `"`+native.RoleClaimResultHeld+`"`)):\n',' || !o.wish.goes.IsZero() && !c.q.At.Before(o.wish.goes)):\n'))
import re
for f in ('late_orders_test.go','late_scripts_test.go','service_test.go'):
    s=open(D+f).read()
    s=s.replace('noneHolds','isNobodys').replace('l.handedBack, l.at','l.handedBack, l.backAt').replace('time.Since(l.at)','time.Since(l.backAt)')
    s=s.replace('l.isLive()','isLive(l)').replace('(&l).isLive()','isLive(&l)')
    if f=='service_test.go':
        s=re.sub(r'\n\tat +time\.Time\n',"\n\tbackAt time.Time\n",s).replace('func (l *lease) isLive() bool { return l.state == "" || l.state == native.HolderLive }\n\n','')
    open(D+f,'w').write(s)
s=open(D+'late_helpers_test.go').read()
if 'func isLive' not in s: open(D+'late_helpers_test.go','w').write(s+'\nfunc isLive(l *lease) bool { return l.state == "" || l.state == native.HolderLive }\n')
