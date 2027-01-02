set -u
export TMPDIR=/work/tmp; mkdir -p $TMPDIR; echo "on $(git rev-parse HEAD)"
git update-index -q --really-refresh > /dev/null 2>&1
fail=0
step() { local name=$1; shift; "$@" > $TMPDIR/step.log 2>&1; local s=$?; echo "$name: exit $s"; [ $s = 0 ] || { fail=1; grep -vE "^go: downloading" $TMPDIR/step.log | cut -c1-400 | tail -60; }; return $s; }
put() { # <patch> <tree> <what>
  git apply --index --unidiff-zero $TMPDIR/$1 || { echo "$3: the patch does not apply"; exit 1; }
  [ "$(git write-tree)" = "$2" ] || { echo "$3: another tree"; exit 1; }
  echo "$3: $(git diff --cached --name-only | wc -l) files, tree $2"; git -c user.name=trial -c user.email=trial@localhost commit -q --no-verify -m "$3"; }
