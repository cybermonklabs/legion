set -uo pipefail
# usage: rehearse.sh <head commit> <commit that production serves>; runs in a build pod, in a checkout of the head
head=$1; deployed=$2; src=$PWD; work=$(mktemp -d)/real; out=/work/out; server=$DISPATCH_TEST_DATABASE_URL
mkdir -p $work $out
say() { echo "@@ $(date -u +%T) $*"; }
url() { python3 - "$server" "$1" <<'PY'
import sys
from urllib.parse import urlsplit,urlunsplit
p=urlsplit(sys.argv[1]); print(urlunsplit((p.scheme,p.netloc,'/'+sys.argv[2],p.query,'')))
PY
}
git clone -q --bare --single-branch --no-tags --branch main https://github.com/cybermonklabs/legion.git $work/hub.git || exit 9
git -C $work/hub.git fetch -q https://github.com/cybermonklabs/legion.git '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*' || exit 9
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
B=packages/envoy/internal/dispatch/store/cmd/baseline
newest() { ls $1/checkout/$M/*_baseline.up.sql | sort | tail -1; }
make_cut() { ( cd $1/checkout && git clean -fdq && git checkout -q . && $work/baseline cut --database-url "$server" --recorded production=$1/rows.tsv ) > $out/$2.txt 2>&1; say "$2: cut exit $?"; git -C $1/checkout status --porcelain; }


main=$(git -C $work/hub.git rev-parse refs/heads/main); prod=$work/prod; one=$work/one
say "GitHub's main is $main; production serves $(git -C $work/hub.git rev-parse $deployed)"
setup $prod $(git -C $work/hub.git rev-parse $deployed) ""; rows $prod real_prod || exit 9
setup $one $main ""
git -C $one/checkout fetch -q $work/hub.git $head || git -C $one/checkout cat-file -e $head || exit 9
git -C $one/checkout switch -q -c rehearsal $head || exit 9
git -C $one/checkout -c user.name=trial -c user.email=trial@example.com merge -q -m "merge main" origin/main || { say "the merge with main conflicts"; exit 9; }
say "the branch is $(git -C $one/checkout rev-list --count origin/main..HEAD) commits ahead of main, and holds main"
cp $prod/rows.tsv $one/rows.tsv
go -C $one/checkout/packages/envoy build -o $work/baseline ./internal/dispatch/store/cmd/baseline || exit 9
make_cut $one rehearsal; grep -a "^cut: \(the source\|it adds\|[0-9]* files of main\|this run stopped\)\|FAILED\|rounds a time\|for the reviewer" $out/rehearsal.txt | cut -c1-400 | sed "s/^/@@ printed: /"
made=$(newest $one); cp $made $out/; say "newest baseline $(basename $made), $(wc -c < $made) bytes, $(sha256sum < $made | cut -c1-64)"
( cd $one/checkout && tar -cf $out/one.tar $(git status --porcelain | cut -c4-) )
cd $one/checkout; git add $M $B; git -c user.name=trial -c user.email=trial@example.com commit -q -m "feat(dispatch): a rehearsal" -m "the reads" || say "nothing to commit"
$work/baseline cut > $out/next-steps.txt 2>&1; say "the same command after the commit: exit $?"; sed -n 1,25p $out/next-steps.txt | cut -c1-300 | sed "s/^/@@ next: /"
say done
