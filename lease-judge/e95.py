D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
a='p.c.q.Epoch == was.top && !was.over && !o.ended {'; assert t.count(a)==1
t=t.replace(a,'p.c.q.Epoch == was.top && !was.over && o.heldTop >= p.c.q.Epoch && !o.ended {')
open(D+'late_orders_test.go','w').write(t)
