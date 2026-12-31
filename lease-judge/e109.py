import sys,re; sys.path.insert(0,'/legion/scratch/tmp/t9024'); from edlib import ed
D='/legion/scratch/tmp/t9024/plan360/endings/late/'; F=D+'late_orders_test.go'
t=open(F).read()
# 1: a wait that the service named has a random quarter (rule 5): what the library owes, it owes only after that
for a in ('o.waits(native.RoleCallVerbRead) <= 0','o.waits(native.RoleCallVerbRelease) <= 0','o.waits(native.RoleCallVerbClaim) <= 0','o.waits(native.RoleCallVerbCatchup) <= 0','o.waits(native.RoleCallVerbRelease) > 0'):
    n=t.count(a); assert n>0,a; t=t.replace(a,a.replace('o.waits(','o.mayWait(')); print(n,a)
a='lateHolder(a.Holder) == o.known.holder && o.waits(native.RoleCallVerbClaim) > 0 {'; assert t.count(a)==1; t=t.replace(a,'lateHolder(a.Holder) == o.known.holder && o.claimMayWait() {')
a='o.wish.goes.IsZero() || o.waits(native.RoleCallVerbClaim) > 0 || o.wish.blind'; assert t.count(a)==1; t=t.replace(a,'o.wish.goes.IsZero() || o.claimMayWait() || o.wish.blind')
a='o.known.isOther() && o.waits(native.RoleCallVerbClaim) > 0:'; assert t.count(a)==1; t=t.replace(a,'o.known.isOther() && o.claimMayWait():')
a='o.known.holder == twinKnown && o.waits(native.RoleCallVerbClaim) > 0:'; assert t.count(a)==1; t=t.replace(a,'o.known.holder == twinKnown && o.claimMayWait():')
a='func (o *lateOrder) waits(verb string) time.Duration { return time.Until(o.heldAt[verb]) }\n'; assert t.count(a)==1
t=t.replace(a,'''// waits is how long no such call may go, and mayWait how long none has to, with the random quarter of a named wait (rule 5).
func (o *lateOrder) waits(verb string) time.Duration   { return time.Until(o.heldAt[verb]) }
func (o *lateOrder) mayWait(verb string) time.Duration { return time.Until(o.mostAt[verb]) }

// claimMayWait says that a claim was told to wait, and that none has gone out since.
func (o *lateOrder) claimMayWait() bool {
	return o.mayWait(native.RoleCallVerbClaim) > 0 && !o.claimedAt.After(o.claimWaitsAt)
}
''')
# 3: a claim that wins after the end is known only if an answer has said so (rule 16)
a='	case !wants && how != flowsOn && mine && !releases &&'; assert t.count(a)==1
t=t.replace(a,'	case !wants && how != flowsOn && mine && !releases && (how != programEnds || o.known.top == l.epoch || !o.namedMine[l.epoch].IsZero()) &&')
# 4: the answer to an earlier try of a read may be left out (rule 2)
a='a.Holder != nil && lateHolder(a.Holder) == mineKnown {\n					p.o.namedMine'; assert t.count(a)==1
t=t.replace(a,'a.Holder != nil && lateHolder(a.Holder) == mineKnown && !p.c.settled {\n					p.o.namedMine')
# 7: a claim by force that had its answer is over: the next one names the epoch of the newest read
a='	case byForce && q.claim.IfEpoch != nil && o.wish.epoch != 0 && *q.claim.IfEpoch != o.wish.epoch:\n'; assert t.count(a)==1
t=t.replace(a,'	case byForce && q.claim.IfEpoch != nil && o.wish.epoch != 0 && *q.claim.IfEpoch != o.wish.epoch && !(o.claimHeard && *q.claim.IfEpoch == o.known.top):\n')
# 8: rule 13, version 87: the word that the role moves again comes with the word that ends the standing still, or never
a='	o.sees("the host hears %s", w)\n'; assert t.count(a)==1
t=t.replace(a,a+'''	switch now := time.Now(); {
	case w == nativeclient.WordStill:
		o.stillAt, o.stillOver = now, time.Time{}
	case w == nativeclient.WordMoves && !o.stillOver.IsZero() && !o.stillOver.Equal(now) && o.early == "":
		o.early = "the host hears that the role moves again after the word that has ended its standing still"
	case w == nativeclient.WordMoves:
		o.stillAt, o.stillOver = time.Time{}, time.Time{}
	case w == nativeclient.WordLost || w == nativeclient.WordNotAllowed:
		o.endsStill()
	}
''')
a='// judgesWord judges a word as the host hears it.'; assert t.count(a)==1
t=t.replace(a,'''// endsStill notes that a word has ended the wish or the hold of a role that stood still.
func (o *lateOrder) endsStill() {
	if !o.stillAt.IsZero() && o.stillOver.IsZero() {
		o.stillOver = time.Now()
	}
}

'''+a)
m=re.search(r'\n(\t+)heldAt +map\[string\]time\.Time\n',t); assert m
t=t[:m.end()]+m[1]+'// stillAt is when the host heard that the role stands still, and stillOver when a word has ended that.\n'+m[1]+'stillAt, stillOver time.Time\n'+t[m.end():]
b='o.wanted, o.saidBefore, o.owesLoss, o.lastSaid = false, len(o.words), false, wordAt{} })'; assert t.count(b)==2
t=t.replace(b,'o.wanted, o.saidBefore, o.owesLoss, o.lastSaid = false, len(o.words), false, wordAt{}; o.endsStill() })')
open(F,'w').write(t)
