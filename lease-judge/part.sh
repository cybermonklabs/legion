# part.sh COMMIT: the search and the scripts on the lease part of a commit alone, in $D/olds/part-COMMIT.test.
D=/legion/scratch/tmp/t9024/plan360/endings; G=/legion/scratch/tmp/infra9024-r12.Vz7asB/rolemail/.git; v=$1; T=$D/olds/part-$v; N=$T/packages/envoy/nativeclient
export GOWORK=off GOMEMLIMIT=2GiB GOFLAGS="-p=2 -buildvcs=false"
[ -d $T/packages/envoy ] || { mkdir -p $T; git --git-dir=$G archive $v packages/envoy packages/contracts/fixtures | tar x -C $T; }
rm -f $N/*_test.go; cp $D/late/service_test.go $D/late/late_orders_test.go $D/late/late_scripts_test.go $D/late/late_helpers_test.go $N/; cp $D/late/part_driver_test.go.txt $N/part_driver_test.go
sed -i 's/^\t\*nativeclient\.Session$/\t*nativeclient.Part/; s/s, err := nativeclient\.Start(r\.config)/s, err := nativeclient.StartPart(r.config, reviewer)/; s/^\tr\.Session = s$/\tr.Part = s/' $N/service_test.go
if ! grep -q "func leaseDefaults" $N/*.go; then python3 $D/late/fit_driver.py $N/part_driver_test.go; echo "package nativeclient_test

func init() { noStandstill = true }" | sed "s/\\\\n/\n/g" > $N/part_newer_test.go; fi
if grep -q "func leaseDefaults" $N/*.go && ! grep -q "lease) stillSince" $N/lease*.go; then python3 $D/late/fit_driver.py $N/part_driver_test.go; sed -i 's/DefaultTimes()/leaseDefaults()/' $N/part_driver_test.go; printf 'package nativeclient_test\n\nfunc init() { noStandstill = true }\n' > $N/part_newer_test.go; fi
(cd $T/packages/envoy && go test -c -vet=off -o $D/olds/part-$v.test ./nativeclient 2>&1 | head -30); ls -la --time-style=+%T $D/olds/part-$v.test 2>/dev/null | awk '{print $6,$7}'
