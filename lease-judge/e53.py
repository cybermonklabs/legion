import re
D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:120]); t=t.replace(a,b)
i=t.index('type known struct {'); j=t.index('type fate int')
head,k,tail=t[:i],t[i:j],t[j:]
def rk(a,b,n=1):
    global k
    assert k.count(a)==n,(k.count(a),a[:120]); k=k.replace(a,b)
rk('	asked   time.Time\n','	asked   int\n'); rk('	refusal time.Time\n','	refusal int\n')
rk('	goneSince time.Time\n','	goneSince int\n'); rk('	refusedAt time.Time\n','	refusedAt int\n	// turn numbers each call that goes out and each answer that comes, so that two in one moment have an order too. asked,\n	// refusal, goneSince and refusedAt are such numbers, and asksFrom is the one of asks.\n	turn, asksFrom int\n')
k=k.replace('!c.q.At.Before(k.asks)','c.went > k.asksFrom')
k=re.sub(r'!c\.q\.At\.Before\(k\.(asked|refusal)\)',r'c.went >= k.\1',k)
k=re.sub(r'!c\.q\.At\.Before\(k\.(refusedAt|goneSince)\)',r'c.went > k.\1',k)
k=re.sub(r'c\.q\.At\.Before\(k\.(asked|goneSince)\)',r'c.went < k.\1',k)
k=re.sub(r'c\.q\.At\.After\(k\.asked\)','c.went > k.asked',k)
k=k.replace('k.goneAt, k.goneSince = epoch, time.Now()','k.goneAt, k.goneSince = epoch, k.turn')
k=k.replace('holder, epoch, c.q.At, c.q.Verb, false','holder, epoch, c.went, c.q.Verb, false').replace('k.asked = c.q.At\n','k.asked = c.went\n').replace('holder, epoch, c.q.At, k.over ||','holder, epoch, c.went, k.over ||')
rk('*k = known{top: epoch, at: epoch, holder: holder, asked: c.q.At, over:','*k = known{turn: k.turn, top: epoch, at: epoch, holder: holder, asked: c.went, over:')
rk('k.refusedAt = time.Now()','k.refusedAt = k.turn')
rk('holder, 0, true, c.q.Verb, time.Now(), c.q.At\n','holder, 0, true, c.q.Verb, k.turn, c.went\n')
rk('k.asks, k.within = time.Now(), 0\n','k.asks, k.asksFrom, k.within = time.Now(), k.turn, 0\n')
rk('func (k *known) takes(t *testing.T, c *lateCall, isLast bool) {\n','''// goes notes what is known as a call goes out.
func (k *known) goes(c *lateCall) {
	k.turn++
	c.went, c.knew, c.holder, c.overThen = k.turn, k.top, k.holder, k.over
	c.wasOver = c.q.Epoch != 0 && (c.q.Epoch < k.top || c.q.Epoch == k.top && k.over)
}

func (k *known) takes(t *testing.T, c *lateCall, isLast bool) {
	k.turn++
''')
assert 'q.At' not in k,[l for l in k.split('\n') if 'q.At' in l]
t=head+k+tail
r(', knew: o.known.top, holder: o.known.holder, conn: conn,',', conn: conn,')
m=re.search(r'\tc\.overThen = o\.known\.over\n\tc\.wasOver = [^\n]*\n',t); assert m; t=t[:m.start()]+'	o.known.goes(c)\n'+t[m.end():]
r('	overThen bool\n','	overThen bool\n	went     int\n')
open(D+'late_orders_test.go','w').write(t)
