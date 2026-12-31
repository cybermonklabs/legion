D=/legion/scratch/tmp/t9024/plan360/endings; cd $D/olds/$1/packages/envoy/nativeclient; ORDER="$2 " $D/olds/$1.test -test.run TestTheKnownOrders 2>&1 | python3 -c '
import re,sys
for x in sys.stdin.read().split("\n"):
    m=re.match(r"(.*?(?:is served|is answered): )(\{.*)",x)
    if m:
        j=m[2]; g=lambda p:(re.search(p,j) or [None,""])[1]
        s=g(r"905(\w{4})\"|905(\w{4})\"" if 0 else r"905(\w{4})\""); who={"fe01":"MINE"}.get(s,s)
        x=m[1]+" ".join(y for y in (g(r"\"result\":\"(\w+)\""),who,g(r"client_instance_id\":\"(process-0)"),g(r"\"holder_epoch\":(\d+)"),g(r"\"reason\":\"(\w+)\""),g(r"\"retry_after_ms\":(\d+)")) if y)
    print(x[:130])' | grep -v '^PASS\|^ok' | sed -n "1,${3:-46}p"
