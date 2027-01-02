# pair.sh <#20148's join>: one commit of #21499's join (m23/head5b) and #20148's, both on g0102-5b
set -eu
M=/legion/scratch/tmp/m23; export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git; P=packages/envoy/internal/dispatch
B=eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882; A=$(cat $M/headfix); SR=$1
git merge-base --is-ancestor $B $SR && git merge-base --is-ancestor $B $A
git merge-tree --write-tree --merge-base=$B $A $SR > $M/pair.mt && { echo "no conflict?"; exit 3; } || true
grep '^CONFLICT' $M/pair.mt | cut -c1-150; [ "$(grep -c '^CONFLICT' $M/pair.mt)" = 4 ] || { echo "not the four files"; exit 3; }
T=$(sed -n 1p $M/pair.mt); C=$M/cp; rm -rf $C; mkdir -p $C
git show $T:packages/dispatch/e2e/reset.ts > $C/reset.ts; git show $T:$P/store/pool_leases.go > $C/pool_leases.go; git show $T:scripts/search-measure/load_fixture.py > $C/load_fixture.py
python3 -I - $C <<'P'
import re,sys
d=sys.argv[1]; pat=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def do(f,fn):
    t=open(f'{d}/{f}').read(); assert len(pat.findall(t))==1,f
    t=pat.sub(lambda m: fn(m[1],m[2]),t); assert '<<<<<<<' not in t and '>>>>>>>' not in t; open(f'{d}/{f}','w').write(t)
def reset(a,b):
    k=b.index('        -- refs_forms_owed is such a table too'); assert 'search_term_queue' not in b[:k]; return b[:k]
def leases(a,b):
    i=a.index('//   - search-term-stats:'); assert a[i:].count('\n')==1 and 'refs-forms-scope' in a[:i] and 'refs-forms-one-source' in b; return a[:i]
def fixture(a,b):
    assert a=='    "search_term_queue",\n' and b=='    "block_grammar_owed",\n'; return ''
do('reset.ts',reset); do('pool_leases.go',leases); do('load_fixture.py',fixture)
P
gofmt -l $C/pool_leases.go; python3 -I -c 'import ast,sys; ast.parse(open(sys.argv[1]).read())' $C/load_fixture.py
export GIT_INDEX_FILE=$M/indexp; rm -f $GIT_INDEX_FILE; git read-tree $T; git update-index --force-remove $P/refs/refs_grammar_owed_test.go
mode() { git ls-tree $T $1 | cut -d' ' -f1; }
git update-index --cacheinfo $(mode packages/dispatch/e2e/reset.ts),$(git hash-object -w $C/reset.ts),packages/dispatch/e2e/reset.ts
git update-index --cacheinfo $(mode $P/store/pool_leases.go),$(git hash-object -w $C/pool_leases.go),$P/store/pool_leases.go
git update-index --cacheinfo $(mode scripts/search-measure/load_fixture.py),$(git hash-object -w $C/load_fixture.py),scripts/search-measure/load_fixture.py
T=$(git write-tree); unset GIT_INDEX_FILE
D=$(git ls-tree -r --name-only $T $P/store/migrations | sed 's#.*/##' | grep '\.up\.sql$' | cut -d_ -f1 | sort | uniq -d); echo "== numbers used twice: ${D:-none}"; [ -z "$D" ] || exit 7
rm -rf $M/train $M/cand2; mkdir $M/train; git diff --name-only --diff-filter=AM $B $SR -- $P/store/migrations > $M/sr.list; git archive $SR $(cat $M/sr.list) | tar -x -C $M/train --strip-components=6; echo "migrations of #20148: $(ls $M/train | tr '\n' ' ')"; python3 -I $M/clash2.py | cut -c1-700 | grep -v '^my queues\|^mine write'
echo "== files that both change"; comm -12 <(git diff --name-only $B $A | sort) <(git diff --name-only $B $SR | sort)
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
K=$(git commit-tree $T -p $A -p $SR -F $M/msgpair); [ ${#K} = 40 ]; echo $K > $M/headpair; echo "pair $K"
