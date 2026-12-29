# cycle.sh: one round of measurement of the newest head, in the Job whose database the stage script built.
# Sourced in a subshell. A stage runs once for each head and each epoch; a newer head ends the round.
L=/work/tmp/live; S=/work/tmp/state; MIX=$KIT/mix.tsv; KIT=$L; N=$NAME; export Z_STOP=/work/tmp/stop; rc=0
grep -qx "$N" $L/GO || exit 0
BRANCH=infra-7377-search-rank; PAR=infra-7377-par-wip; SMALL=infra-7377-small-points
tip() { git ls-remote $URL refs/heads/$1 2>/dev/null | cut -c1-40; }
PINS=$(grep "^$N " $L/PINS 2>/dev/null); H=$(cut -d' ' -f2 <<< "$PINS"); [ -n "$PINS" ] || H=$(tip $BRANCH); [ ${#H} = 40 ] || exit 0  # a pinned round runs two named commits, whatever a branch does
[ $N != Rp ] || [ -n "$PINS" ] || exit 0
P=; [ -n "$PINS" ] && P=$(cut -d' ' -f3 <<< "$PINS") || { [ -e $L/WITH-PAR ] && P=$(tip $PAR); }; [ "$P" = "$H" ] && P=
E=$(grep "^$N " $L/EPOCH 2>/dev/null | cut -d' ' -f2); E=${E:-1}; T=$N-${H:0:8}; [ $E = 1 ] || T=$T-e$E
F=$(grep "^$N " $L/FIXTURE 2>/dev/null | cut -d' ' -f2); F=${F:-0}; [ $F = 0 ] || T=$T-f$F; RP=$O/replay-$N.json; [ $F = 0 ] || RP=$O/replay-$N-f$F.json
WANT=$(cat $L/STAGES-$N 2>/dev/null || cat $L/STAGES)
mark() { local again=$(grep "^$N $1 " $L/REDO 2>/dev/null | cut -d' ' -f3); echo "$S/$T-$1${again:+-again$again}"; }
left=; for s in $WANT; do [ -e $(mark $s) ] || left="$left $s"; done; [ -n "$left" ] || exit 0
q() { local db=$1; shift; psql "$(python3 -c 'import os,sys,urllib.parse as u; p=u.urlsplit(os.environ["DISPATCH_TEST_DATABASE_URL"]); print(u.urlunsplit(p._replace(path="/"+sys.argv[1])))' $db)" -v ON_ERROR_STOP=1 -At "$@"; }
dsn() { python3 -c 'import os,sys,urllib.parse as u; p=u.urlsplit(os.environ["DISPATCH_TEST_DATABASE_URL"]); print(u.urlunsplit(p._replace(path="/"+sys.argv[1])))' z_kept_$N; }
serve() { local name=$1 bin=$2 port=$3; (cd /work/tmp/base/$A && env Z_DB=z_kept_$N Z_PORT=$port ${4:-Z_X=1} ${5:-Z_Y=1} timeout 20000 /work/tmp/bins/$bin.test -test.v -test.timeout 0 -test.run '^TestTesterServe$' > $O/serve-$T-$name.log 2>&1) &
  for i in $(seq 900); do python3 -c "import urllib.request as r; r.urlopen('http://127.0.0.1:$port/_count', timeout=2)" 2>/dev/null && return 0; sleep 0.5; done; echo "PROVES NOTHING: server $name"; grep -a -m3 '^panic\|goexit\|_test.go:[0-9]*: ' $O/serve-$T-$name.log | cut -c1-300; tail -c 1500 $O/serve-$T-$name.log; rc=1; return 1; }
down() { touch $Z_STOP; wait; rm -f $Z_STOP; }
say() { stdbuf -oL sed "s/^/NAMED $1 /" | stdbuf -oL cut -c1-420; }
again() { local name=$1; shift; python3 $L/replay.py "$@" 2>&1 | tee $O/$name.txt | say $name; [ ${PIPESTATUS[0]} = 0 ] || { echo "PROVES NOTHING: $name"; rc=1; }; }
emit() { local f; for f; do [ -s $f ] && gzip -9c $f | base64 -w 3000 | awk -v n="$(basename $f)" '{printf "DATA %s %04d %s\n", n, NR, $0} END {printf "DATA %s end %d\n", n, NR}'; done; }
tree() { local side=$1 sha=$2 c t; git fetch -q --no-tags $URL $sha 2>/dev/null; git cat-file -e "$sha^{commit}" || { echo "PROVES NOTHING: no $sha"; return 1; }
  git worktree remove --force /work/tmp/$side 2>/dev/null; rm -rf /work/tmp/$side; git worktree prune
  t=$(git merge-tree --write-tree $B $sha | head -1) && c=$(mc $t $B $sha) || { echo "PROVES NOTHING: $sha conflicts with $B"; return 1; }
  git worktree add -q /work/tmp/$side $c && { [ $side != base ] || (cd /work/tmp/base && fix_build); }; overlay /work/tmp/$side || return 1
  if [ $side = final ] || [ $side = finaln ]; then python3 - /work/tmp/$side/$A/search_as_of.go <<'P' || return 1
import re,sys
p=sys.argv[1]; s=open(p).read()
if re.search(r'\bstrings\.', s) and '\t"strings"\n' not in s: open(p,'w').write(s.replace('\t"strconv"\n', '\t"strconv"\n\t"strings"\n', 1)); print('NAMED final: the import of strings is put back in search_as_of.go, which the merge of the two drops')
P
  fi
  if [ $side = par ] && grep -rq 'func FillSearchVectors' /work/tmp/par/$A/; then cp $L/probe-par/*_test.go /work/tmp/par/$A/ || return 1; fi
  if [ $side = pbroken ]; then python3 - /work/tmp/pbroken/packages/envoy/internal/dispatch/refs/issues.go <<'P' || { echo "PROVES NOTHING: the break does not fit"; return 1; }
import sys
p=sys.argv[1]; s=open(p).read(); a='jsonb_to_recordset(l.built) as one(key text, parent_key text, priority smallint)'; assert s.count(a)==1, s.count(a); open(p,'w').write(s.replace(a, a+' where one.priority is not null'))
P
  fi
  if [ $side = exact ] || [ $side = exactn ]; then python3 - /work/tmp/$side/$A/search_as_of.go <<'P' || { echo "PROVES NOTHING: the oracle's change does not fit"; return 1; }
import sys
p=sys.argv[1]; s=open(p).read(); a='x.embedding <=> $9::vector'; assert s.count(a)==2, s.count(a); open(p,'w').write(s.replace(a, '('+a+') + 0'))
P
  fi
  (cd /work/tmp/$side/packages/envoy && go test -tags testhooks -c -o /work/tmp/bins/$side.test $D/api/ 2>&1 | head -20; exit ${PIPESTATUS[0]}) || { echo "PROVES NOTHING: $side does not build"; return 1; }
  echo "NAMED TREE $side: $sha merged with main $B: tree $t"; }
migrate() { local tree=$1 dir=packages/envoy/internal/dispatch/store/migrations f; for f in $(comm -13 <(sort $S/built-migrations) <(ls /work/tmp/$tree/$dir | sort) | grep '\.up\.sql$'); do
    grep -qx "$f" $S/applied 2>/dev/null && continue; q z_kept_$N -f /work/tmp/$tree/$dir/$f > /dev/null && echo "$f" >> $S/applied && echo "NAMED migration $f of $tree is applied" || { echo "PROVES NOTHING: migration $f"; return 1; }; done; }
current() { [ -z "$PINS" ] || return 0; local now=$(tip $BRANCH); [ ${#now} != 40 ] || [ "$now" = "$H" ] || { echo "NAMED MOVED: $BRANCH stands at $now, so the round of $H ends"; exit 0; }; }
stage() { local s=$1; case " $WANT " in *" $s "*) ;; *) return 0;; esac; [ -e $(mark $s) ] && return 0; current; echo "NAMED STAGE $s of $T starts $(date -u +%T)"; local was=$rc; rc=0; do_$s; local c=$?
  [ $c = 0 ] && [ $rc = 0 ] || { down 2>/dev/null; echo "PROVES NOTHING: stage $s of $T ended $c, rc $rc $(date -u +%T)"; touch $(mark $s); [ $s = trees ] || [ $s = equal ] || [ $s = truth ] || [ $s = vectors ] || [ $s = load ] && exit 0; rc=1; return 1; }
  touch $(mark $s); echo "NAMED STAGE $s of $T is done $(date -u +%T)"; rc=$was; }
R=Z_REPLAY=$RP
do_trees() { true; }
ready() { local mt mb was ph; git fetch -q --no-tags $URL refs/heads/main && mt=$(git rev-parse FETCH_HEAD); git fetch -q --no-tags $URL $H; mb=$(git merge-base $mt $H) || return 1; B=$M; git merge-base --is-ancestor $mb $M || B=$mb
  local landed=$(git log --first-parent --format='%H %s' $M..$mt 2>/dev/null | grep -F '(#15601)' | tail -1 | cut -c1-40); if [ -n "$landed" ] && git merge-base --is-ancestor $landed $B; then B=$(git rev-parse $landed^); echo "NAMED REFERENCE: #15601 is on main as $landed, so answers are compared with the last main before it"; fi
  plans; echo "NAMED ROUND $T, fixture $F: head $H of $BRANCH, which holds main at $mb; answers are compared with main $B; kit $KITSHA; $(date -u +%T)"
  ph=$(cat $L/probe/*.go | sha256sum | cut -c1-12); pp=$(cat $L/probe-par/*.go | sha256sum | cut -c1-12); was=$(cat $S/base 2>/dev/null); if [ "$was" != "$B $ph" ] || [ ! -e /work/tmp/bins/exact.test ]; then tree base $B && tree exact $B && echo "$B $ph" > $S/base || return 1; fi; migrate base || return 1
  [ "$(cat $S/tree-rank 2>/dev/null)" = "$H $B $ph" ] || { tree rank $H && echo "$H $B $ph" > $S/tree-rank || return 1; }; migrate rank || return 1
  if [ -n "$P" ]; then git fetch -q --no-tags $URL $P; [ "$(cat $S/tree-par 2>/dev/null)" = "$P $B $ph $pp" ] || { tree par $P && echo "$P $B $ph $pp" > $S/tree-par || P=; }; fi; [ -z "$P" ] || migrate par || P=
  if [ -n "$PINS" ]; then [ $(wc -w <<< "$PINS") = 3 ] && [ -n "$P" ] || { echo 'PROVES NOTHING: two pinned heads are not built'; return 1; }; echo "NAMED HEADS $H and $P: $(git diff --stat $H $P -- . ':!*_test.go' | tail -1)"; git diff --name-status $H $P | sed 's/^/NAMED HEADS DIFFER /' | head -60
    diff -rq /work/tmp/rank/$A /work/tmp/par/$A | grep -E 'z_tester_|zz_|as_of_meaning_cost' | grep -v 'z_tester_fill_test.go' && { echo 'PROVES NOTHING: the rig is not the same in the two heads'; return 1; }; echo "NAMED HEADS: the tester's rig is the same in both"; fi
  q z_kept_$N -F $'\t' -c 'select name, setting, coalesce(unit, chr(32)) from pg_settings' > $O/settings-here.tsv; python3 $L/settings.py $L/production-settings.tsv $O/settings-here.tsv || [ $N != Rp ] || { echo 'PROVES NOTHING: a setting of this server is not production'"'"'s'; return 1; }
  q z_kept_$N -c "select 'NAMED SETTINGS $N: ' || string_agg(name || '=' || setting, ' ' order by name) from pg_settings where source <> 'default' or name like '%parallel%' or name in ('max_worker_processes', 'work_mem', 'effective_cache_size', 'jit', 'effective_io_concurrency')" | cut -c1-1800
  q z_kept_$N -c "select 'NAMED DATABASE $N: ' || (select count(*) from public.events) || ' events, ' || (select count(*) from public.embeddings) || ' windows, ' || pg_size_pretty(pg_database_size(current_database())) || ', PostgreSQL ' || current_setting('server_version') || ', shared_buffers ' || current_setting('shared_buffers') || ', random_page_cost ' || current_setting('random_page_cost') || ', workers per gather ' || current_setting('max_parallel_workers_per_gather')"; }
tally() { local name=$1; serve rank rank 18203 Z_REPLAY=$2 || return 1; python3 $L/replay.py count $2 $O/$name.jsonl rank=18203 > $O/$name.txt 2>&1; local c=$?; down; grep -av '^COUNT' $O/$name.txt | say "$name"; [ $c = 0 ] || [ $c = 3 ] || return 1; return $c; }
queries() { local name=$1; shift; run $name base TestTesterReplayBuild Z_DB=z_kept_$N Z_MIX=$MIX Z_PRODUCTION_SPAN_DAYS=74 Z_POSTINGS=/work/tmp/postings-$N Z_RAISE=$Z_RAISE "$@" > /dev/null; local c=$?
  grep -a '^ZZROW\|^ZZREPLAY\|_test.go:[0-9]*:\|^panic' $O/$name.log | grep -av 'cloned from' | say "$name"; return $c; }
REACH=1; SHORT=; [ $N != Rs ] || { REACH=0.02; SHORT=1; }
counted() { local d=$O/count-$N-f$F c; mkdir -p $d; ln -sf $RP $d/r.json; ln -sf $O/planted-$N-f$F.json $d/s.json; ln -sf $O/planted-$N-f$F.json.owed $d/s.json.owed; DSN="$(dsn)" REACH_SCALE=$REACH python3 $L/countback4.py $d $1 2>&1 | tr ';' '\n' | say $T-counted; c=${PIPESTATUS[0]}; [ $c = 0 ] || { [ $c = 3 ] && [ $N = Rs ]; }; }  # the small database may be short of texts, the measured one may not
asked() { local side=$1 name=$2; serve $side $side 18204 $R || return 1; rm -f $O/$T-$name.jsonl; TOGETHER=4 TURNS=1 python3 $L/replay.py time $RP $O/$T-$name.jsonl $side=18204 > $O/$T-$name.txt 2>&1; local c=$?; down; [ $c = 0 ] || tail -3 $O/$T-$name.txt | say $T-$name; return $c; }  # the 168 once, for the answers alone
exactly() { asked exact exact-$1 && cp $O/$T-exact-$1.jsonl $O/$N-f$F-exact-$1.jsonl; }  # the reference belongs to the fixture and not to a head
marked() { q $1 -c 'create schema if not exists corpus' -c 'create table if not exists corpus.thread_was (id uuid primary key, issue_key text)' -c 'create table if not exists corpus.touched (tab text, id text, primary key (tab, id))' > /dev/null && q $1 -c "\\copy corpus.touched from '$2'" > /dev/null; }
at_db() { python3 -c 'import os,sys,urllib.parse as u; p=u.urlsplit(os.environ["DISPATCH_TEST_DATABASE_URL"]); print(u.urlunsplit(p._replace(path="/"+sys.argv[1])))' $1; }
do_det() { [ $N = Rs ] || return 1; local d=z_kept_R2; q postgres -c "drop database if exists $d with (force)" > /dev/null 2>&1; run R2-build base TestTesterBuildS ZZ_SCALE=$SCALE Z_DB=$d Z_PLACES=$O/places-R2.json > /dev/null || { tail -5 $O/R2-build.log; return 1; }
  psql "$(dsn)" -XAtq -F $'\t' -v ON_ERROR_STOP=1 -f $L/touched.sql > $O/touched-det.tsv && psql "$(dsn)" -XAtq -F ' ' -f $L/tables.sql > $O/tables-det-1.txt && marked $d $O/touched-det.tsv && psql "$(at_db $d)" -XAtq -F ' ' -f $L/tables.sql > $O/tables-det-2.txt || return 1
  python3 $L/sametables.py <(grep ' built ' $O/tables-det-1.txt) <(grep ' built ' $O/tables-det-2.txt) 2>&1 | say $T-det; q postgres -c "drop database if exists $d with (force)" > /dev/null; true; }  # two builds of one seed, hours apart: a column that differs holds the clock
do_equal() { marked z_kept_$N $L/old-touched.tsv && psql "$(dsn)" -XAtq -F ' ' -f $L/tables.sql > $O/tables-$N-built.txt || return 1
  python3 $L/sametables.py <(grep ' built ' $L/old-tables.txt) <(grep ' built ' $O/tables-$N-built.txt) 2>&1 | say $T-equal; [ ${PIPESTATUS[0]} = 0 ]; }  # a rebuilt database is the old one, before anything is added to it
answers() { local c; serve exact ${1:-exact} 18204 || return 1; rm -f $O/$T-equal.jsonl; AT="early,middle,recent,8 minutes" QUERIES=2 python3 $L/turns3.py same $O/places-$N.json $O/$T-equal.jsonl exact=18204 > $O/$T-equal.txt 2>&1; c=$?; down; [ $c = 0 ] || { tail -3 $O/$T-equal.txt | say $T-equal; return 1; }
  python3 $L/equal.py $L/old-pairs.json $O/$T-equal.jsonl 2>&1 | say $T-equal; [ ${PIPESTATUS[0]} = 0 ]; }  # the old database's 368 answers to searches of real words, with the documents in
alike() { python3 $L/replay.py oracle $O/$T-exact-$1.jsonl $O/$T-exact-$2.jsonl 2>&1 | sed "s/as main made exact/with $3 as without/" | say $T-$2; [ ${PIPESTATUS[0]} = 0 ] || return 1; emit $O/$T-exact-$1.jsonl $O/$T-exact-$2.jsonl; }
fill() { REACH_SCALE=$REACH python3 $L/plant4.py fill "$(dsn)" $RP $O/planted-$N-f$F.json $F $L 2>&1 | say $T-fill; return ${PIPESTATUS[0]}; }
do_load() { local try c; plans; export Z_RAISE=$O/raise-$N-f$F.json; [[ $F =~ ^[1-9]$ ]] || { echo "PROVES NOTHING: a fixture has a number of one digit, since the planted words hold it and the longest question leaves no room for two"; return 1; }
  if [ "$(cat $S/fixture 2>/dev/null)" != "$F" ]; then echo "NAMED FIXTURE $F of $N begins $(date -u +%T): what was measured before it is of another epoch"
    [ $N != Rs ] || { psql "$(dsn)" -XAtq -v ON_ERROR_STOP=1 -f $L/unfill.sql 2>&1 | say $T-fixture; [ ${PIPESTATUS[0]} = 0 ] || return 1; }
    serve rank rank 18203 Z_NO_QUERIES=1 || return 1; python3 $L/fixture.py "$(dsn)" 18203 $SCALE 2>&1 | say $T-fixture; c=${PIPESTATUS[0]}; down; [ $c = 0 ] || return 1
    [ -s $O/replay-$N.json ] || { Z_RAISE=/none queries $T-first Z_REPLAY=$O/replay-$N.json || return 1; }
    tally $T-before $O/replay-$N.json; c=$?; [ $c = 0 ] || [ $c = 3 ] || return 1; cp $O/replay-$N.json $O/unplanted-$N.json; cp $O/$T-before.jsonl $O/$T-tally.jsonl; cp $O/unplanted-$N.json $RP; rm -f $O/planted-$N-f$F.json $Z_RAISE
    REACH_SCALE=$REACH ALLOW_SHORT=$SHORT python3 $L/plant4.py plant "$(dsn)" $RP $O/planted-$N-f$F.json $F $L 2>&1 | say $T-plant; [ ${PIPESTATUS[0]} = 0 ] || return 1; counted planted || return 1
    for try in $(seq ${TRIES:-6}); do
      queries $T-queries$try Z_REPLAY=$RP Z_PLANTED=$O/planted-$N-f$F.json || return 1
      tally $T-tally$try $RP; c=$?; [ $c = 0 ] || [ $c = 3 ] || return 1; cp $O/$T-tally$try.jsonl $O/$T-tally.jsonl; cp $O/$T-tally$try.txt $O/$T-tally.txt; [ $c = 0 ] && break
      [ $try -ge 3 ] && cmp -s $O/$T-tally$try.txt $O/$T-tally$((try - 1)).txt && { echo "NAMED LOAD $T: try $try found what try $((try - 1)) did, so no further try"; break; }; done
    exactly before || return 1; REACH_SCALE=$REACH python3 $L/plant4.py pad "$(dsn)" $RP $O/planted-$N-f$F.json $F $L 2>&1 | say $T-pad; [ ${PIPESTATUS[0]} = 0 ] || return 1; counted padded || return 1; exactly after || return 1
    alike before after 'the padding' || return 1; fill && exactly filled && alike after filled 'the added documents' || return 1; [ $N != Rp ] || answers || return 1
    q z_kept_$N -c 'vacuum analyze public.events' -c 'vacuum analyze public.comments' -c 'vacuum analyze public.messages' -c 'vacuum analyze public.asks' -c 'vacuum analyze public.artifacts' -c 'vacuum analyze public.artifact_versions' > /dev/null; counted filled || return 1; echo $F > $S/fixture
    grep -a '^COUNT\|^MISS' $O/$T-tally.txt | say "$T load"; emit $O/planted-$N-f$F.json; fi
  tally $T-count $RP; c=$?; [ $c = 0 ] || [ $c = 3 ] || return 1; grep -a '^MISS' $O/$T-count.txt | say "$T last"; if [ $c = 0 ]; then echo "NAMED LOAD $T: every row holds its load"; elif [ $N = Rs ]; then echo "NAMED LOAD $T: SHORT, rows miss their load, so nothing measured here qualifies"; else echo "PROVES NOTHING: rows of $T miss their load"; return 1; fi
  python3 -c "import json,sys; json.dump([{k: v for k, v in r.items() if k != 'vector'} for r in json.load(open(sys.argv[1]))], open(sys.argv[2], 'w'))" $RP $O/$T-rows.json; emit $O/$T-rows.json $O/$T-count.jsonl; }
CPU="null, null, null"; q z_kept_$N -c "select pg_read_file('/sys/fs/cgroup/cpu.stat')" > $O/cpu-stat.txt 2>&1 && grep -q '^usage_usec' $O/cpu-stat.txt && CPU="substring(s from 'usage_usec ([0-9]+)'), substring(s from 'nr_throttled ([0-9]+)'), substring(s from 'throttled_usec ([0-9]+)')"
watch() { local from=; [ "$CPU" = "null, null, null" ] || from=", pg_read_file('/sys/fs/cgroup/cpu.stat') s"; exec psql "$(dsn)" -XAtq > $1 2>&1 <<< "select extract(epoch from clock_timestamp()), count(*) filter (where backend_type = 'client backend' and state = 'active' and pid <> pg_backend_pid()), count(*) filter (where backend_type = 'parallel worker'), count(*) filter (where wait_event_type is not null and state = 'active' and pid <> pg_backend_pid()), $CPU from pg_stat_activity$from group by ${from:+s,} () \\watch 0.5"; }
lane() { local k=$1 name=$2 turns=$3 w; shift 3; rm -f $O/$name.jsonl; watch $O/$name-activity.tsv & w=$!; TOGETHER=$k TURNS=$turns again $name time $RP $O/$name.jsonl "$@"; kill $w; wait $w 2>/dev/null; emit $O/$name.jsonl
  python3 $L/activity.py $name $O/$name-activity.tsv; emit $O/$name-activity.tsv; }
judge() { local side=$1 name=$2; shift 2; python3 $L/verdict.py search $O/$T-rows.json $O/$T-count.jsonl "$side" "$@" 2>&1 | grep -v '^SHORT' | say "$name verdict"; return ${PIPESTATUS[0]}; }
twice() { local side=$1 port=$2; shift 2; serve $side $side $port $R "$@" || return 1; [ ! -e $L/TWO ] || serve $side-2 $side $((port + 10)) $R "$@"; }
ports() { [ -e $L/TWO ] && echo "$1+$(($1 + 10))" || echo $1; }
decided() { local side=$1 port=$2 name=$3; shift 3; twice $side $port "$@" || return 1; lane 8 $name-at8 3 $side=$(ports $port); if ! judge $side $name-at8 8:$O/$name-at8.jsonl; then
    grep -q 'FAIL.*\(p95\|p99\|failed\|degraded\)' <(python3 $L/verdict.py search $O/$T-rows.json $O/$T-count.jsonl $side 8:$O/$name-at8.jsonl) && { lane 5 $name-at5 3 $side=$(ports $port); judge $side $name-at5 8:$O/$name-at8.jsonl 5:$O/$name-at5.jsonl; }; fi; down; true; }
plans() { local d f; for d in $O/explain-*; do f=$O/plans-${d##*/explain-}.tar; [ -d $d ] && [ ! -e $f ] && [ -n "$(ls $d)" ] && tar cf $f -C $d . && emit $f; done; for f in $O/*-records.tsv $O/*-steps.jsonl; do [ -s $f ] && [ ! -e $f.sent ] && emit $f && touch $f.sent; done; true; }
do_eight() { { [ -z "$P" ] || decided par 18202 $T-par; } && decided rank 18203 $T; }
do_one() { local two=; [ -z "$P" ] || { two=par=$(ports 18202); twice par 18202 || return 1; }; mkdir -p $O/explain-$T; twice base 18201 && twice rank 18203 || return 1
  FEWER=main:1 EXPLAIN=$O/explain-$T BLOCKS=1 lane 1 $T-at1 ${PASSES:-3} main=$(ports 18201) $two rank=$(ports 18203); down
  serve exact exact 18204 $R || return 1; lane 4 $T-exact 1 exact=18204; down; again $T-oracle oracle $O/$T-at1.jsonl $O/$T-exact.jsonl
  q z_kept_$N -c "copy (select id, coalesce(shape, ''), coalesce(total_us, 0), coalesce(embed_us, 0), steps from public.search_records) to stdout" > $O/$T-records.tsv
  plans
  python3 $L/replay.py steps $RP $O/$T-at1.jsonl $O/$T-records.tsv $O/$T-steps.jsonl 2>&1 | say $T-steps; }
do_same() { local two=; [ -z "$P" ] || { two=par=18202; serve par par 18202 || return 1; }; serve main base 18201 && serve rank rank 18203 && serve exact exact 18204 || return 1
  AT="early,middle,recent,8 minutes" QUERIES=2 EXACT=exact PLANS=$([ $N = Rs ] && echo all || echo differ) python3 $L/turns3.py same $O/places-$N.json $O/$T-same.jsonl main=18201 $two rank=18203 exact=18204 2>&1 | tee $O/$T-same.txt | say $T-same; [ ${PIPESTATUS[0]} = 0 ] || rc=1; grep -q 'PROVES NOTHING' $O/$T-same.txt && rc=1; down; emit $O/$T-same.jsonl; }
do_lists() { local p=$(tip $SMALL); rm -rf /work/tmp/next; mkdir -p /work/tmp/next; cp -r $L/probe /work/tmp/next/ && cp $L/probe-next/* /work/tmp/next/probe/ && KIT=/work/tmp/next tree small $p && KIT=/work/tmp/next tree mainl $B || return 1; serve small small 18206 Z_NO_QUERIES=1 && serve main mainl 18201 Z_NO_QUERIES=1 || return 1  # its probe is compiled here alone, so a fault of it stops nothing else
  python3 $L/listplans.py "$(dsn)" $O/$T-lists.json main=18201 small=18206 2>&1 | say $T-lists; [ ${PIPESTATUS[0]} = 0 ] || rc=1; down; emit $O/$T-lists.json; }  # the pull request of the lists on the newest main it is compared with
do_shares() { serve main base 18201 Z_NO_QUERIES=1 && serve final final 18205 Z_NO_QUERIES=1 || return 1; LIST_SHARES=0.01,0.04,0.46 python3 $L/matrix.py "$(dsn)" $O/$T-shares.jsonl main=18201 final=18205 2>&1 | say $T-shares; [ ${PIPESTATUS[0]} = 0 ] || rc=1; down; emit $O/$T-shares.jsonl; }  # a diagnostic: the lists where production's share of the issues had changed
do_prev() { local p=$(tip $SMALL) x t c; [ -e /work/tmp/next/probe ] && [ -e /work/tmp/bins/mainl.test ] || return 1; git fetch -q --no-tags $URL $p; t=$(git merge-tree --write-tree $H $p | head -1) && c=$(mc $t $H $p) || return 1; KIT=/work/tmp/next tree finaln $c || return 1
  for x in a51a15f3ab6154bf2df7bf963a96640f78b2cc2f 00ee8b51d7565514b501ae88c483987efb5e2fe4; do B=$x KIT=/work/tmp/next tree prev $x && break; x=; done; [ -n "$x" ] || { echo "NAMED COMPARATOR unavailable: neither older commit builds with this rig"; return 1; }
  echo "NAMED COMPARATOR $x as it stood, without the main of today"; serve main mainl 18201 Z_NO_QUERIES=1 && serve prev prev 18207 Z_NO_QUERIES=1 && serve final finaln 18205 Z_NO_QUERIES=1 || return 1
  PAGES_ALONE=1 python3 $L/listplans.py "$(dsn)" $O/$T-prev.json main=18201 prev=18207 final=18205 2>&1 | say $T-prev; [ ${PIPESTATUS[0]} = 0 ] || rc=1; down; emit $O/$T-prev.json; }  # the lists of #15868 as they were first timed, on this database
do_matrix() { local p=$(tip $SMALL) c=$H t; [ ${#p} != 40 ] || { git fetch -q --no-tags $URL $p; git merge-base --is-ancestor $p $H || { t=$(git merge-tree --write-tree $H $p | head -1) && c=$(mc $t $H $p) && echo "NAMED final is $H with $p of $SMALL" || { c=$H; echo "NAMED final is $H alone: $p of $SMALL conflicts"; }; }; }
  tree final $c && migrate final && serve main base 18201 Z_NO_QUERIES=1 && serve final final 18205 Z_NO_QUERIES=1 || return 1; python3 $L/fixture.py "$(dsn)" 18205 $SCALE 2>&1 | say $T-fixture; [ ${PIPESTATUS[0]} = 0 ] || rc=1  # adds what an earlier kit did not know, and nothing where all of it stands
  python3 $L/matrix.py "$(dsn)" $O/$T-matrix.jsonl main=18201 final=18205 2>&1 | tee $O/$T-matrix.txt | say $T-matrix; [ ${PIPESTATUS[0]} = 0 ] || rc=1; down; emit $O/$T-matrix.jsonl; }
do_lanes() { local k; twice $CAND $CPORT || return 1; for k in 2 4; do lane $k $T-$CAND-at$k ${PASSES:-3} $CAND=$(ports $CPORT); done; down; }
do_slow() { decided $CAND $CPORT $T-$CAND-slow Z_SLOW_MEANING=1000; }
do_eval() { :; }
do_five() { local miss=0; decide5 rank 18203 $T-rank || return 1; [ -z "$P" ] || decide5 par 18202 $T-par || return 1; grep -q 'DECIDES' $O/$T-rank-verdict5.txt && grep -q '^VERDICT pass' $O/$T-*-verdict5.txt || miss=1; [ $miss = 0 ] || inner; }  # the head, then the other form, on one database
do_vectors() { [ -n "$P" ] && [ -e /work/tmp/par/$A/z_tester_fill_test.go ] || { echo "NAMED VECTORS: no head of this round has the table"; return 0; }; local v t0=$SECONDS
  run $T-fillvectors par TestTesterFillVectors Z_DB=z_kept_$N || { tail -5 $O/$T-fillvectors.log; return 1; }
  q z_kept_$N -c 'vacuum analyze public.search_vectors' > /dev/null; v=$(q z_kept_$N -F ' ' -c "select public.search_vectors_ready(), (select count(*) from (select kind, id, model, embedded_at, project_key, covers, embedding from public.embeddings where kind in ('issue', 'ask_part', 'message_block') and embedding is not null and model is not null and embedded_at is not null) e full join public.search_vectors v using (kind, id) where (e.model, e.embedded_at, e.project_key, e.covers, e.embedding) is distinct from (v.model, v.embedded_at, v.project_key, v.covers, v.embedding)), (select count(*) from public.search_vectors), pg_size_pretty(pg_total_relation_size('public.search_vectors'))")
  echo "NAMED VECTORS of $N: ready, rows unlike embeddings, rows, size: $v; $((SECONDS - t0)) s"; [[ $v == 't 0 '* ]]; }  # the second head's table is whole before anything is asked of it
table_now() { q z_kept_$N -F ' ' -c "select 'NAMED TABLE NOW $1:', public.search_vectors_ready(), f.ready, f.paused, coalesce(f.triggers, 'none') = coalesce(public.search_vectors_triggers(), 'none'), 'filled under', f.triggers, 'now', public.search_vectors_triggers(), 'rows', (select count(*) from public.search_vectors) from public.search_vectors_fill f" 2>&1 | cut -c1-400; }
do_why() { [ -e /work/tmp/par/$A/z_tester_fill_test.go ] || return 0; table_now why; q z_kept_$N -F ' ' -c "select 'NAMED TRIGGER', tgname, tgenabled, oid, xmin, age(xmin) from pg_trigger where tgrelid = 'public.embeddings'::regclass and not tgisinternal order by 2"; }
do_usage() { [ -e /work/tmp/par/$A/z_tester_fill_test.go ] || return 0; table_now usage; serve par par 18202 $R || return 1; python3 $L/tableuse.py $RP 18202 $O/$T-usage.jsonl 2>&1 | say $T-usage; [ ${PIPESTATUS[0]} = 0 ] || rc=1; down; emit $O/$T-usage.jsonl $O/$T-usage.jsonl.plan; table_now 'after usage'; }
do_prewalk() { local n=3fcf61e94dcd1aaf99123ca76712dac0472e03cb h=2f6c71b59b6d16bc92257cee9b467f11bce90336; [ -e /work/tmp/next/probe ] || { mkdir -p /work/tmp/next && cp -r $L/probe /work/tmp/next/ && cp $L/probe-next/* /work/tmp/next/probe/; } || return 1; git fetch -q --no-tags $URL $n && git fetch -q --no-tags $URL $h || return 1; B=$n KIT=/work/tmp/next tree mainw $n && B=$n KIT=/work/tmp/next tree headw $h && B=$n migrate headw && { [ ! -s $L/WALK ] || walked; }; }
walked() { local w=$(cat $L/WALK) n=3fcf61e94dcd1aaf99123ca76712dac0472e03cb; [ "$(cat $S/tree-walk 2>/dev/null)" = "$w" ] && return 0; git fetch -q --no-tags $URL $w && B=$n KIT=/work/tmp/next tree walk $w && migrate walk && echo $w > $S/tree-walk; }  # what the repair of the walk is compared with, built before it comes
do_walk() { local w=$(cat $L/WALK 2>/dev/null) n=3fcf61e94dcd1aaf99123ca76712dac0472e03cb; [ ${#w} = 40 ] || { echo 'PROVES NOTHING: no commit of the repair is named'; return 1; }; [ -e /work/tmp/bins/mainw.test ] && [ -e /work/tmp/bins/headw.test ] || return 1; walked || return 1
  serve main mainw 18201 Z_NO_QUERIES=1 && serve before headw 18205 Z_NO_QUERIES=1 && serve walk walk 18208 Z_NO_QUERIES=1 || return 1
  PAGES_ALONE=1 ALIKE=walk python3 $L/listplans.py "$(dsn)" $O/$T-walk.json main=18201 before=18205 walk=18208 2>&1 | say $T-walk; [ ${PIPESTATUS[0]} = 0 ] || rc=1; down; emit $O/$T-walk.json; }  # the first proof of the repaired walk, on the database that showed the miss
do_trials() { local w=$(cat $L/WALK) n=3fcf61e94dcd1aaf99123ca76712dac0472e03cb h= k f; rm -rf /work/tmp/next3 && mkdir -p /work/tmp/next3 /work/tmp/trials/done && cp -r $L/probe /work/tmp/next3/ && cp $L/probe-next/* /work/tmp/next3/probe/ || return 1; git fetch -q --no-tags $URL $n && git fetch -q --no-tags $URL $w && B=$n KIT=/work/tmp/next3 tree trialw $w || return 1
  serve trial trialw 18209 Z_NO_QUERIES=1 || return 1; echo "NAMED TRIALS are open $(date -u +%T)"
  while [ "$(date -u +%H%M)" -lt ${TRIALS_END:-1718} ]; do k=$(git ls-remote $URL refs/heads/infra-7377-list-trials 2>/dev/null | cut -c1-40)
    if [ ${#k} = 40 ] && [ "$k" != "$h" ]; then h=$k; git fetch -q --no-tags $URL $k && rm -rf /work/tmp/trials/now && mkdir -p /work/tmp/trials/now && git archive $k | tar x -C /work/tmp/trials/now
      for f in $(cd /work/tmp/trials/now && ls *.trial.py 2>/dev/null); do cmp -s /work/tmp/trials/now/$f /work/tmp/trials/done/$f && continue; cp /work/tmp/trials/now/$f /work/tmp/trials/done/$f; echo "NAMED TRIAL ${f%.trial.py} of $k starts $(date -u +%T)"; rm -f $O/trial-${f%.trial.py}.jsonl; timeout 900 python3 $L/sqltrial.py 18209 $L/list-targets.json $O/trial-${f%.trial.py}.jsonl /work/tmp/trials/now/$f 2>&1 | cut -c1-900 | sed 's/^/NAMED /'; emit $O/trial-${f%.trial.py}.jsonl; done; fi; sleep 4; done; down; echo "NAMED TRIALS are closed $(date -u +%T)"; }  # other forms of the lists' SQL, each pushed as a file by the implementer
do_prio() { local w=$(cat $L/WALK) n=3fcf61e94dcd1aaf99123ca76712dac0472e03cb h=2f6c71b59b6d16bc92257cee9b467f11bce90336 x; [ $N = Rs ] || return 1; for x in $n $h $w; do git fetch -q --no-tags $URL $x || return 1; done
  B=$n tree pmain $n && B=$n tree pbefore $h && B=$n tree pwalk $w && B=$n tree pbroken $w || return 1; q postgres -c 'drop database if exists z_prio with (force)' > /dev/null 2>&1; q postgres -c "create database z_prio template z_kept_$N" > /dev/null || return 1; psql "$(at_db z_prio)" -XAtq -v ON_ERROR_STOP=1 -f $L/prio.sql 2>&1 | say $T-prio; [ ${PIPESTATUS[0]} = 0 ] || return 1
  serve main pmain 18211 Z_DB=z_prio Z_NO_QUERIES=1 && serve before pbefore 18212 Z_DB=z_prio Z_NO_QUERIES=1 && serve walk pwalk 18213 Z_DB=z_prio Z_NO_QUERIES=1 && serve broken pbroken 18214 Z_DB=z_prio Z_NO_QUERIES=1 || return 1
  python3 $L/prio.py "$(at_db z_prio)" $O/$T-prio.jsonl main=18211 before=18212 walk=18213 broken=18214 2>&1 | say $T-prio; [ ${PIPESTATUS[0]} = 0 ] || rc=1; down; q postgres -c 'drop database if exists z_prio with (force)' > /dev/null; emit $O/$T-prio.jsonl; }  # inherited priorities at past times, on a copy, against main and against a reckoning from the events alone
do_newref() { local n=3fcf61e94dcd1aaf99123ca76712dac0472e03cb; git fetch -q --no-tags $URL $n; B=$n tree exactn $n && answers exactn; }  # the reference build on the main that both heads hold, against the stored answers
do_truth() { local two= heads=rank:$O/$T-rank-asked.jsonl old=none; asked rank rank-asked || return 1; [ -z "$P" ] || { two=par=18202; heads="$heads par:$O/$T-par-asked.jsonl"; asked par par-asked && serve par par 18202 || return 1; }; [ $N != Rp ] || old=$L/old-pairs.json; serve rank rank 18203 && serve exact exact 18204 || return 1; rm -f $O/$T-truth.jsonl
  AT="early,middle,recent,8 minutes" QUERIES=2 python3 $L/turns3.py same $O/places-$N.json $O/$T-truth.jsonl rank=18203 $two exact=18204 > $O/$T-truth.txt 2>&1; local c=$?; down; [ $c = 0 ] || { tail -3 $O/$T-truth.txt | say $T-truth; return 1; }; emit $O/$T-truth.jsonl
  python3 $L/truth.py $O/$T-truth.jsonl $old $O/$N-f$F-exact-filled.jsonl $heads 2>&1 | say $T-truth; [ ${PIPESTATUS[0]} = 0 ]; }  # on the filled database both heads against the reference build: this decides the answers
inner() { python3 $L/inner.py $RP > $O/inner.sql && psql "$(dsn)" -XAtq -v ON_ERROR_STOP=1 -f $O/inner.sql > $O/$T-inner.txt 2>&1; grep -aoE 'Workers (Planned|Launched): [0-9]+|"Workers (Planned|Launched)": [0-9]+|duration: [0-9.]+ ms' $O/$T-inner.txt | paste -sd' ' | cut -c1-600 | sed "s/^/NAMED $T INNER /"; emit $O/$T-inner.txt; true; }
decide5() { [ $1 != par ] || [ ! -e /work/tmp/par/$A/z_tester_fill_test.go ] || { table_now "before the lane"; [ "$(q z_kept_$N -c 'select public.search_vectors_ready()')" = t ] || { echo 'PROVES NOTHING: the table is not ready before the lane'; return 1; }; }; twice $1 $2 || return 1; lane 5 $3-at5 3 $1=$(ports $2); judge $1 $3-at5 5:$O/$3-at5.jsonl; again $3-at5-right oracle $O/$3-at5.jsonl $O/$N-f$F-exact-filled.jsonl; python3 $L/verdict.py search $O/$T-rows.json $O/$T-count.jsonl $1 5:$O/$3-at5.jsonl > $O/$3-verdict5.txt 2>&1; q z_kept_$N -c "copy (select id, coalesce(shape, ''), coalesce(total_us, 0), coalesce(embed_us, 0), steps from public.search_records) to stdout" > $O/$3-five-records.tsv; down; [ $1 != par ] || [ ! -e /work/tmp/par/$A/z_tester_fill_test.go ] || { table_now 'after the lane'; [ "$(q z_kept_$N -c 'select public.search_vectors_ready()')" = t ] || { echo 'PROVES NOTHING: the table was not ready through the lane'; return 1; }; }; true; }  # a lane of the second head that did not read its table says nothing about it
do_hand() { plans
  python3 $L/aggregates.py $RP $MIX $L/ages.txt $L/aggregates.sql > $O/aggregates.sql && psql "$(dsn)" -XAtq -F ' ' -v ON_ERROR_STOP=1 -f $O/aggregates.sql 2>&1 | sed "s/^/NAMED OF $N /"
  tr '\n' ' ' < $O/cpu-stat.txt | cut -c1-300 | sed 's/^/NAMED CPU COUNTER: /'; echo
  q z_kept_$N -F ' ' -c "select 'NAMED COMPARED $N', kind, model, count(*), count(distinct project_key), min(embedded_at), max(embedded_at) from public.embeddings where kind in ('ask_part', 'issue', 'message_block') and embedding is not null and embedded_at <= clock_timestamp() group by 2, 3 order by 2" -c "select 'NAMED KEYWORD TEXTS $N', kind, count(*) from public.search_text_versions group by 2 order by 2"
  echo "NAMED HANDED $T: $(cd $O && ls plans-*.tar *-records.tsv *-steps.jsonl 2>/dev/null | xargs sha256sum | awk '{print $2"="$1}' | paste -sd' ')"; }  # prints what a round left on the disk and changes nothing
do_base() { local t0=$SECONDS f; psql "$(dsn)" -XAtq -F ' ' -f $L/tables.sql > $O/tables-$N.txt 2> $O/tables-$N.err || { head -c 600 $O/tables-$N.err; echo 'PROVES NOTHING: the tables could not be hashed'; return 1; }
  psql "$(dsn)" -XAtq -F $'\t' -v ON_ERROR_STOP=1 -f $L/touched.sql > $O/touched-$N.tsv || return 1; echo "NAMED BASE $N: $(wc -l < $O/touched-$N.tsv) rows of the generator were changed by the tester's scripts"
  emit $O/tables-$N.txt $O/touched-$N.tsv; for f in replay-$N.json replay-$N-f$F.json planted-$N-f$F.json places-$N.json; do [ -s $O/$f ] && emit $O/$f; done
  echo "NAMED BASE $N: $(wc -l < $O/tables-$N.txt) tables, $(awk '{s+=$3} END {print s}' $O/tables-$N.txt) rows, hash of all $(sha256sum $O/tables-$N.txt | cut -c1-16), $((SECONDS - t0)) s; the queries of the answers are printed"; }  # what a rebuilt database is compared with; it changes nothing
ready || { echo "PROVES NOTHING: the round of $T could not start"; for s in $WANT; do touch $(mark $s); done; exit 0; }
CAND=rank; CPORT=18203; [ -z "$P" ] || { CAND=par; CPORT=18202; }  # the candidate is the parallel form while its branch stands apart
for s in why equal load vectors truth five usage eight one same matrix lanes slow hand base det lists prev shares newref prewalk walk trials prio; do stage $s; done
echo "NAMED ROUND $T is over $(date -u +%T)"; exit 0
