# olds.sh [VERSIONS]: builds the search and the scripts over each old version, in $D/olds/V.test
D=/legion/scratch/tmp/t9024/plan360/endings; G=/legion/scratch/tmp/infra9024-r12.Vz7asB/rolemail/.git; S2=/legion/scratch/tmp/core62/form/snapshot2/packages/envoy/nativeclient
export GOWORK=off GOMEMLIMIT=2GiB GOFLAGS="-p=2 -buildvcs=false"; mkdir -p $D/olds
for v in ${1:-856d466f 4bb1f62b 55e728e1 19397a65}; do
  T=$D/olds/$v; [ -d $T/packages/envoy ] || { mkdir -p $T; git --git-dir=$G archive $v packages/envoy packages/contracts/fixtures | tar x -C $T; }
  N=$T/packages/envoy/nativeclient; mkdir -p $T/aside; mv $N/*_test.go $T/aside/ 2>/dev/null
  cp $D/late/service_test.go $N/; cp $D/late/late_orders_test.go $D/late/late_scripts_test.go $D/late/late_helpers_test.go $N/
  (cd $T/packages/envoy && go test -c -vet=off -o $D/olds/$v.test ./nativeclient 2>&1 | head -${LINES_:-14}) ; ls -la --time-style=+%T $D/olds/$v.test 2>/dev/null | awk '{print $6,$7}'
done
