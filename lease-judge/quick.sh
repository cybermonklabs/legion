D=/legion/scratch/tmp/t9024/plan360/endings; cd $D/lib2/packages/envoy; export GOWORK=off GOMEMLIMIT=2GiB GOFLAGS="-p=2 -buildvcs=false"; gofmt -l nativeclient
go test -c -vet=off -o $D/late/n.test ./nativeclient || exit 1; cd nativeclient; time $D/late/n.test -test.run 'TestNoOrderOfLateAnswers' $1 > $D/late/out.txt 2>&1
python3 $D/late/show.py $D/late/out.txt ${2:-1} ${3:-40}
