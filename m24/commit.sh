set -eu
M=/legion/scratch/tmp/m24; cd /legion/repos/github.com/cybermonklabs/legion; A=$(cat /legion/scratch/tmp/m23/headpair); X=2ebd1003528025ff0a32b25f8afb87c87ba690f2; R=$(cat $M/tree); I=packages/envoy/internal/dispatch/processes
mkdir -p $M/w/$I; git show $R:$I/processes_test.go > $M/w/$I/processes_test.go; git show $R:$I/fact_tables_test.go > $M/w/$I/fact_tables_test.go
python3 -I - $M/w/$I <<'P'
import sys
d=sys.argv[1]
def sub(f,*rs):
    p=f'{d}/{f}'; t=open(p).read()
    for a,b in rs: assert t.count(a)==1,(f,a,t.count(a)); t=t.replace(a,b)
    open(p,'w').write(t)
sub('processes_test.go',("'earlier-build', $1, 3, 3, $2, now()","'earlier-build', $1, 25, 25, $2, now()"))
sub('fact_tables_test.go',('"build-older", fingerprints(t, "K0"), 3, 3, "", false,','"build-older", fingerprints(t, "K0"), 25, 25, "", false,'),('unstored, Instance{SigningKeys: fingerprints(t, "K0")})','unstored, Instance{SchemaVersion: 25, SigningKeys: fingerprints(t, "K0")})'))
P
gofmt -l $M/w/$I
export GIT_INDEX_FILE=$M/index2; rm -f $GIT_INDEX_FILE; git read-tree $R; for f in processes_test.go fact_tables_test.go; do git update-index --cacheinfo 100644,$(git hash-object -w $M/w/$I/$f),$I/$f; done; T=$(git write-tree); unset GIT_INDEX_FILE
D=$(git ls-tree -r --name-only $T packages/envoy/internal/dispatch/store/migrations | sed 's#.*/##' | grep '\.up\.sql$' | cut -d_ -f1 | sort | uniq -d); echo "numbers used twice: ${D:-none}"; [ -z "$D" ]
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
K=$(git commit-tree $T -p $A -p $X -F $M/msg); [ ${#K} = 40 ]; echo $K > $M/head; echo "join $K"
