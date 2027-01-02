cd /legion/scratch/tmp/impl; g() { git -C w-lossj "$@"; }; M=a81f3478b34d4d3633df8fcad93d7294aec41c52; T=c7f8d593d069aa3c5884dded6583e2d38bcbdc99; J=login-answer/j5; d=$(mktemp -d)
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
python3 -I - $J <<'P' || exit 1
import re,sys
J=sys.argv[1]
def one(f,new):
    s=open(J+'/'+f).read(); s,n=re.subn(r'^<<<<<<< .*?^>>>>>>> [^\n]*\n',lambda m:new,s,flags=re.S|re.M); assert n==1; open(J+'/'+f,'w').write(s)
one('main.go','		NATSEnds:     endRoutes(cfg.NATS, cfg.Identity, login),\n		NATSLogin:    &api.NATSLogin{Introspect: introspect, Database: login.readID},\n')
one('config.go','	if err := cfg.loadNATSLoginAccount(getenv(natsLoginAccountSetting)); err != nil {\n		return Config{}, err\n	}\n')
P
gofmt -l $J; GIT_INDEX_FILE=$d/ix g read-tree $T
for x in cmd/cipherd/main.go internal/cipher/config/config.go; do printf '100644 %s\tpackages/envoy/%s\n' "$(g hash-object -w "$PWD/$J/$(basename $x)")" $x; done | GIT_INDEX_FILE=$d/ix g update-index --index-info
c=$(g log -1 --format=%B acaf9216900 | g commit-tree "$(GIT_INDEX_FILE=$d/ix g write-tree --missing-ok)" -p $M); g update-ref refs/keep/login2-main-2 $c; echo "part 2 on main $c"; rm -f $d/ix; rmdir $d
o=$(g merge-tree --write-tree --name-only --merge-base=38400e7282d7c4fed790bf11cabba304ff9a04d1 $c 630f1f51ca12cdd9093be4304d8a9e879760009e); echo "part 5 on it: exit $?"; grep -v '^Auto' <<<"$o"; t=$(head -1 <<<"$o"); echo "$t" > $J/tree5
for f in $(sed -n '2,/^$/{/./p}' <<<"$o"); do g show $t:$f > $J/5-$(basename $f); echo "#### $f"; grep -n -B3 -A25 '^<<<<<<<' $J/5-$(basename $f) | cut -c1-240; done
echo "== old names and signatures"; g grep -n -E 'ParseAccount\(|ParseNATSAccount\(' $c -- packages/envoy/internal/cipher packages/envoy/cmd/cipherd | grep -v _test.go | cut -c42-260
g grep -n -E 'natsSets\b|loginDatabase\b|endsPoolSize|onNewServers|issuerKeys\(|openLoginDatabase|newSessionPaths|signInOptions|databaseSignIn' $t -- packages/envoy/cmd/cipherd packages/envoy/internal | grep -v 'testdata' | cut -c42-240
