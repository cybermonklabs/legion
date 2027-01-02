# solve.sh: the pair joined with #22458's join: #20148's deletions stand, with block schema 25 and the later list where both count
set -eu
M=/legion/scratch/tmp/m24; cd /legion/repos/github.com/cybermonklabs/legion; A=$(cat /legion/scratch/tmp/m23/headpair); X=2ebd1003528025ff0a32b25f8afb87c87ba690f2; T=$(head -1 $M/mt.out); E=packages/envoy; I=$E/internal/dispatch
F="$E/cmd/dispatch/version_pass_setting_test.go $I/api/tests/legion/legion_fence_test.go $I/api/tests/projects/rank_across_projects_test.go $I/legion/fence_test.go $I/processes/lock_waits_test.go $I/processes/processes_test.go $I/store/migrations_written_once_test.go $I/textversions/specvectors_test.go $I/upkeep/gate_test.go"
GONE="$I/api/tests/issuestate/rank_close_refusal_test.go $I/processes/excerpt_registration_test.go $I/processes/legion_fence_test.go $I/processes/version_forms_test.go"
rm -rf $M/w; mkdir $M/w; for f in $F; do mkdir -p $M/w/$(dirname $f); git show $T:$f > $M/w/$f; done
python3 -I - $M/w $F <<'P'
import re,sys
root=sys.argv[1]; pat=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S); n=0
for f in sys.argv[2:]:
    p=f'{root}/{f}'; t=open(p).read(); hunks=pat.findall(t); base=f.rsplit('/',1)[1]
    def pick(m):
        a,b=m[1],m[2]
        if base=='migrations_written_once_test.go':
            la={re.match(r'\s*"([^"]+)"',l)[1]:l for l in a.splitlines(True)}; lb={re.match(r'\s*"([^"]+)"',l)[1]:l for l in b.splitlines(True)}
            only=[k for k in la if k not in lb]; assert only==['20270101032000_search_term_queue_off.up.sql'],only
            for k in la:
                if k in lb: assert la[k].split(':',1)[1].strip()==lb[k].split(':',1)[1].strip(),k
            key=only[0]; text=la[key].split(':',1)[1].strip(); width=len(re.match(r'\t"[^"]+":\s+',b)[0])
            line=('\t"%s":'%key).ljust(width)+text+'\n'
            after=next(l for k,l in lb.items() if k.startswith('20261231231143')); return b.replace(after,after+line)
        if base=='gate_test.go':
            assert '{"key"}, 1, 1, "", false' in a; return a.replace('{"key"}, 1, 1, "", false','{"key"}, 25, 25, "", false')
        if base=='processes_test.go' and a.strip():
            r=a.replace('SchemaVersion != 3 ','SchemaVersion != 28 ').replace('SchemaCreatable != 2 ','SchemaCreatable != 27 ').replace('schema version 3, creatable 2,','schema version 28, creatable 27,'); assert r.count('28')==2 and r.count('27')==2; return r
        return a
    t=pat.sub(pick,t); assert '<<<<<<<' not in t and '>>>>>>>' not in t and '\n=======\n' not in t; open(p,'w').write(t); n+=len(hunks)
print(n,'hunks')
P
gofmt -l $(for f in $F; do echo $M/w/$f; done) > $M/gofmt.out 2>&1 || true; cat $M/gofmt.out
export GIT_INDEX_FILE=$M/index; rm -f $GIT_INDEX_FILE; git read-tree $T; for f in $GONE; do git update-index --force-remove $f; done
for f in $F; do git update-index --cacheinfo 100644,$(git hash-object -w $M/w/$f),$f; done; R=$(git write-tree); unset GIT_INDEX_FILE; echo $R > $M/tree; echo "tree $R"
