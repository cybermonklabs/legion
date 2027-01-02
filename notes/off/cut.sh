set -uo pipefail
# usage: cut.sh <head commit>; runs in a build pod, in a checkout of the head
head=$1; src=$PWD; work=$(mktemp -d)/real; out=/work/out; server=$DISPATCH_TEST_DATABASE_URL
mkdir -p $work $out
say() { echo "@@ $(date -u +%T) $*"; }
url() { python3 - "$server" "$1" <<'PY'
import sys
from urllib.parse import urlsplit,urlunsplit
p=urlsplit(sys.argv[1]); print(urlunsplit((p.scheme,p.netloc,'/'+sys.argv[2],p.query,'')))
PY
}
git clone -q --bare https://github.com/cybermonklabs/legion.git $work/hub.git || exit 9
git -C $work/hub.git fetch -q https://github.com/cybermonklabs/legion.git $head || exit 9
setup() { # dir, commit of main, newest tag
  mkdir -p $1/driver; git init -q --bare $1/origin.git; echo $work/hub.git/objects > $1/origin.git/objects/info/alternates
  git -C $1/origin.git update-ref refs/heads/main $2; git -C $1/origin.git symbolic-ref HEAD refs/heads/main
  git -C $work/hub.git for-each-ref --format='%(refname) %(objectname)' 'refs/tags/legion-envoy-v*' | while read -r ref object; do
    [ -n "$3" ] && [ "$(printf '%s\n%s\n' "${ref#refs/tags/}" "$3" | sort -V | tail -1)" != "$3" ] && continue
    echo "create $ref $object"; done | git -C $1/origin.git update-ref --stdin
  git clone -q --shared $1/origin.git $1/checkout; git -C $1/checkout switch -q -C trial origin/main
}
rows() { # dir, database
  psql "$server" -Xqc "create database $2 template template0"
  ( cd $1/checkout && mkdir packages/envoy/internal/dispatch/store/cmd/zzdriver && cp packages/envoy/internal/dispatch/store/cmd/baseline/release-driver.go.txt packages/envoy/internal/dispatch/store/cmd/zzdriver/main.go &&
    go -C packages/envoy build -o $1/driver/driver ./internal/dispatch/store/cmd/zzdriver; rm -r packages/envoy/internal/dispatch/store/cmd/zzdriver ) || return 9
  url $2 | $1/driver/driver || return 9
  psql "$(url $2)" -Xq -c "COPY (SELECT version, name, checksum, applied_checksum FROM schema_migrations ORDER BY version) TO STDOUT" > $1/rows.tsv
  say "$(wc -l < $1/rows.tsv) rows of schema_migrations in $2"
}
M=packages/envoy/internal/dispatch/store/migrations
newest() { ls $1/checkout/$M/*_baseline.up.sql | sort | tail -1; }
go -C $src/packages/envoy build -o $work/baseline ./internal/dispatch/store/cmd/baseline || exit 9
make_cut() { ( cd $1/checkout && git clean -fdq && git checkout -q . && $work/baseline cut --database-url "$server" --recorded production=$1/rows.tsv ) > $out/$2.txt 2>&1; say "$2: cut exit $?"; git -C $1/checkout status --porcelain; }

one=$work/one
merged=$(git -C $work/hub.git -c user.name=trial -c user.email=trial@example.com commit-tree $head^{tree} -p $(git -C $work/hub.git rev-parse refs/heads/main) -m "the head as a squash merge makes it")
behind=$(git -C $work/hub.git rev-list --count $head..refs/heads/main)
say "GitHub's main is $(git -C $work/hub.git rev-parse refs/heads/main), $behind commits that the head lacks; scratch main $merged"
say "migrations of main that the head lacks: $(git -C $work/hub.git diff --name-only --diff-filter=D refs/heads/main $head -- $M | wc -l)"
setup $one $merged ""; rows $one real_one || exit 9
say "the time zone of the server: $(psql "$server" -XAtc 'show timezone')"
make_cut $one cut-of-the-head
made=$(newest $one); cp $made $out/; say "made $(basename $made) $(sha256sum < $made | cut -c1-64) with $(grep -ac '^COMMENT ON' $made) comments: $(grep -a '^COMMENT ON' $made | cut -c1-90)"
git -C $one/checkout diff > $out/one.diff; git -C $one/checkout status --porcelain > $out/one.status
( cd $one/checkout && tar -cf $out/one.tar $(git status --porcelain | cut -c4-) )

say "the control without the comment"
cp $made $one/kept.sql; grep -av "^COMMENT ON COLUMN public.comments.note" $one/kept.sql > $made
( cd $one/checkout && go -C packages/envoy build -o $one/driver/without ./internal/dispatch/store/cmd/baseline && $one/driver/without prove --database-url "$server" --repo $one/checkout ) > $out/prove-without-comment.txt 2>&1; say "prove without the comment: exit $?"
grep -a FAILED -A4 $out/prove-without-comment.txt | cut -c1-300; cp $one/kept.sql $made

say "Ctrl-C in the replays"
left() { psql "$server" -XAtc "select count(*) from pg_database where datname like 'baseline%'"; }
( cd $one/checkout && git clean -fdq && git checkout -q . ); say "scratch databases before: $(left)"
( cd $one/checkout && exec $work/baseline cut --database-url "$server" --recorded production=$one/rows.tsv ) > $out/ctrl-c.txt 2>&1 & pid=$!
for i in $(seq 1 600); do [ "$(left)" -ge 2 ] && break; sleep 1; done; sleep 20
say "scratch databases while it runs: $(left)"; kill -INT $pid; wait $pid; say "the interrupted cut: exit $?"; say "scratch databases after: $(left)"; git -C $one/checkout status --porcelain; tail -4 $out/ctrl-c.txt | cut -c1-300

say "the same bytes"
two=$work/two; git -C $work/hub.git fetch -q https://github.com/cybermonklabs/legion.git a3b77741789a1b7689286f9e30a02631f0334ce0 7b35057825118f2dd3658f1efce6839e0fd72f76 || exit 9
setup $two 7b35057825118f2dd3658f1efce6839e0fd72f76 legion-envoy-v102.5.0; rows $two real_two || exit 9
git -C $work/hub.git show a3b77741789a1b7689286f9e30a02631f0334ce0:$M/20270102052021_baseline.up.sql > $two/wanted.sql
make_cut $two cut-of-the-older-main
made=$(newest $two); sha256sum $made $two/wanted.sql; cmp $made $two/wanted.sql && say "SAME BYTES: $(wc -c < $two/wanted.sql)"

say "the control with one more seeded row"
git -C $two/checkout clean -fdq; git -C $two/checkout checkout -q .
extra=$(git -C $two/checkout ls-files "$M/*.up.sql" | grep -v _baseline | sort | tail -1)
extra=$M/$(( $(basename $extra | cut -d_ -f1) + 1 ))_trial_row.up.sql
echo "insert into podview_metric_refreshes (metric, attempted_at, held_until) values ('trial', '-infinity', '-infinity');" > $two/checkout/$extra
git -C $two/checkout add -A; git -C $two/checkout -c user.name=trial -c user.email=trial@example.com commit -qm "one more row"
git -C $two/checkout push -q origin HEAD:refs/heads/main; git -C $two/checkout fetch -q; git -C $two/checkout switch -q -C trial origin/main
rows $two real_more || exit 9
make_cut $two cut-with-one-more-row
made=$(newest $two); diff <(grep -av '^-- ' $two/wanted.sql) <(grep -av '^-- ' $made) | cut -c1-300 | head -6; say "lines with the trial row: $(grep -ac "'trial'" $made) in the new one, $(grep -ac "'trial'" $two/wanted.sql) in the wanted one"; diff <(grep -av '^-- ' $two/wanted.sql) <(grep -av '^-- ' $made) | grep -a "trial" | cut -c1-200 | sed 's/^/@@ the line: /' | head -4; say "differs: $(cmp -s $made $two/wanted.sql && echo no || echo yes)"
say done
