# patchcheck.sh REV: does each stored fault of packages/envoy apply to REV? Names those that do not.
cd /legion/scratch/tmp/impl/judge-prog; G="git -C ../w-lossj"; d=$(mktemp -d /legion/scratch/tmp/impl/judge-prog/p8/check.XXXXXX)
$G grep -lE '^\+\+\+ b/packages/envoy/(internal/cipher/(natslogin|natscallout|config|sessionpath|sessionlist|ends)|cmd/cipherd)/' $1 -- 'packages/envoy/**/*.patch' | cut -d: -f2- > $d/list; 
$G archive $1 $(cat $d/list) $(for p in $(cat $d/list); do $G show $1:$p; done | sed -n 's#^+++ b/##p' | sort -u) | tar -x -C $d || exit 1
n=0; bad=0; for p in $(cat $d/list); do n=$((n+1)); out=$(cd $d && patch -p1 --dry-run --force --fuzz=0 < $p 2>&1) || { bad=$((bad+1)); echo "DOES NOT APPLY $p"; echo "$out" | grep -i 'fail' | head -3; }; done
echo "checked $n, $bad do not apply"; rm -rf "$d"
