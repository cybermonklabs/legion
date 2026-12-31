# form.sh DIR NAME: my search on the four files of a lease form in DIR, laid over the tree of a794 by an overlay, in $D/olds/part-NAME.test.
D=/legion/scratch/tmp/t9024/plan360/endings; T=$D/olds/part-a794700e13af; N=$T/packages/envoy/nativeclient; F=$1; X=$D/olds/form-$2; mkdir -p $X
export GOWORK=off GOMEMLIMIT=2GiB GOFLAGS="-p=2 -buildvcs=false"
cp $D/late/part_driver_test.go.txt $X/part_driver_test.go; python3 $D/late/fit_driver.py $X/part_driver_test.go
printf 'package nativeclient_test\n\nfunc init() { noStandstill = true }\n' > $X/part_newer_test.go
cp $D/late/service_test.go $X/service_test.go; sed -i 's/^\t\*nativeclient\.Session$/\t*nativeclient.Part/; s/s, err := nativeclient\.Start(r\.config)/s, err := nativeclient.StartPart(r.config, reviewer)/; s/^\tr\.Session = s$/\tr.Part = s/' $X/service_test.go
python3 - "$N" "$F" "$X" "$D/late" <<'P'
import glob,json,os,sys
N,F,X,L=sys.argv[1:5]; r={}
for f in glob.glob(N+'/lease*.go'): r[f]=''
for f in glob.glob(N+'/*_test.go'): r[f]=''
for f in glob.glob(F+'/lease*.go'):
    if not f.endswith('_test.go'): r[N+'/'+os.path.basename(f)]=f
for f in glob.glob(L+'/late_*_test.go')+glob.glob(X+'/*_test.go'): r[N+'/'+os.path.basename(f)]=f
json.dump({'Replace':r},open(X+'/overlay.json','w'),indent=1)
P
rm -f $D/olds/part-$2.test; cd $T/packages/envoy && go test -c -vet=off -overlay $X/overlay.json -o $D/olds/part-$2.test ./nativeclient 2>&1 | head -30; ls -la --time-style=+%T $D/olds/part-$2.test 2>/dev/null | awk '{print $6,$7}'
