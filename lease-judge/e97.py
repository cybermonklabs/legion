D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
a='!k.released && !k.either && o.wish.open && !o.wish.goes.IsZero() && !o.claimHeard && o.waits(native.RoleCallVerbClaim) <= 0:'; assert t.count(a)==1
t=t.replace(a,'!k.released && !k.either && o.wish.open && (o.wish.goes.IsZero() || !o.claimHeard) && o.waits(native.RoleCallVerbClaim) <= 0:')
open(D+'late_orders_test.go','w').write(t)
