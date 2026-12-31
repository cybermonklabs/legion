D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''	var mu sync.Mutex
	found, shortest, seen, played :=''','''	until := time.Now().Add(24 * time.Hour)
	if n := os.Getenv("SECONDS"); n != "" {
		var seconds int
		fmt.Sscan(n, &seconds)
		until = time.Now().Add(time.Duration(seconds) * time.Second)
	}
	var mu sync.Mutex
	found, shortest, seen, played :=''')
r('''			for i := range plays {
				synctest.Test(t, func(t *testing.T) {
					number :=''','''			for i := range plays {
				if time.Now().After(until) {
					break
				}
				synctest.Test(t, func(t *testing.T) {
					number :=''')
open(D+'late_orders_test.go','w').write(t)
p=D+'cluster.sh'; s=open(p).read()
s=s.replace("FIRST=\\$(( $3 + i * $2 )) PLAYS=$2 SHARES=1","FIRST=\\$(( $3 + i * 100000000 )) PLAYS=100000000 SECONDS=$2 SHARES=1").replace('# cluster.sh COMMIT PLAYS FIRST NAME: PLAYS random orders','# cluster.sh COMMIT SECONDS FIRST NAME: random orders for SECONDS').replace('LEGION_REMOTE_TEST_OWN_ACCOUNT=1 "$LEG','LEGION_REMOTE_TEST_OWN_ACCOUNT=1 LEGION_REMOTE_TEST_SRC_BUNDLE=off "$LEG')
open(p,'w').write(s)
