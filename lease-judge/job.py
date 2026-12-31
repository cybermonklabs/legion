# job.py OUT.sh PATCH PLAYS FIRST: the version of a patch on 4bb1f62b, with the search alone over it.
import base64,gzip,sys
D='/legion/scratch/tmp/t9024/plan360/endings/'
z=lambda f: base64.b64encode(gzip.compress(open(f,'rb').read())).decode()
files=''.join("echo '%s' | base64 -d | gzip -d > nativeclient/%s\n"%(z(D+'late/'+f),f) for f in ('late_orders_test.go','late_scripts_test.go','late_helpers_test.go'))
files+="echo '%s' | base64 -d | gzip -d > nativeclient/service_test.go\n"%z('/legion/scratch/tmp/t9024/plan360/endings/late/service_test.go')
open(sys.argv[1],'w').write("""set -uo pipefail
mkdir -p /work/tmp; echo '%s' | base64 -d | gzip -d > /work/tmp/form.patch; git apply /work/tmp/form.patch; echo "PATCH $?"
cd packages/envoy; rm nativeclient/*_test.go
%s
go test -c -vet=off -o /work/tmp/n.test ./nativeclient; echo "BUILD $?"; cd nativeclient
/work/tmp/n.test -test.run TestTheKnownOrders | grep '^ORDER' > /work/tmp/orders.txt; echo "ORDERS $(grep -c . /work/tmp/orders.txt)"
S=$(date +%%s); SHARES=30 PLAYS=%s FIRST=%s GOGC=400 /work/tmp/n.test -test.timeout 80m -test.run TestNoOrderOfLateAnswers > /work/tmp/late.txt 2>&1; echo "LATE $? $(( $(date +%%s)-S )) s"
echo LATE_BEGIN; head -c 9000000 /work/tmp/late.txt; echo; echo LATE_DONE
"""%(z(sys.argv[2]),files,sys.argv[3],sys.argv[4]))
