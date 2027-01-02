cd /legion/scratch/tmp/impl; g() { git -C w-lossj "$@"; }; P=$(g rev-parse refs/keep/login2-main-2); J=login-answer/j5; T=$(cat $J/tree5); d=$(mktemp -d)
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
for f in main.go connection_cut.go BUILD.bazel; do g show $T:packages/envoy/cmd/cipherd/$f > $J/5-$f; done
python3 -I - $J <<'P' || exit 1
import re,sys
J=sys.argv[1]
def all_(f,*new):
    s=open(J+'/5-'+f).read(); it=iter(new); s,n=re.subn(r'^<<<<<<< .*?^>>>>>>> [^\n]*\n',lambda m:next(it),s,flags=re.S|re.M); assert n==len(new),(f,n); open(J+'/5-'+f,'w').write(s)
all_('BUILD.bazel','        "program_records_check.go",\n','        "//packages/envoy/natslayout",\n')
all_('connection_cut.go','func endRoutes(cfg config.NATSCallout, identities identityboot.Settings, login *natslogin.Database) api.NATSEnds {\n')
all_('main.go','''		NATSHold:     holdRoutes(cfg, login.Database, cfg.NATS.Services, natsTokens, identities.Registry.Callers(identity.UseAPI), holdFloor),
		NATSEnds:     endRoutes(cfg.NATS, cfg.Identity, login.Database),
		NATSLogin:    &api.NATSLogin{Introspect: introspect, Database: login.Database.KnownID},
		SessionPaths: pathRoutes(cfg, login.Paths, natsTokens),
''')
P
GIT_INDEX_FILE=$d/ix g read-tree $T; for f in main.go connection_cut.go BUILD.bazel; do printf '100644 %s\tpackages/envoy/cmd/cipherd/%s\n' "$(g hash-object -w "$PWD/$J/5-$f")" $f; done | GIT_INDEX_FILE=$d/ix g update-index --index-info
c=$({ cat login-answer/m5-one.txt; printf '\nLegion-Role: implementer\nOmp-Session: 01a2b865-3517-7e94-9c3c-86325a5224dd\n'; } | g commit-tree "$(GIT_INDEX_FILE=$d/ix g write-tree --missing-ok)" -p $P); g update-ref refs/keep/login-part5-main $c; echo "part 5 on main $c on $P"; g diff --shortstat $P $c
g push -q -f origin "$c:refs/heads/legion/INFRA-9351.wip-part5-main" 2>&1 | grep -v ^remote; echo "push ${PIPESTATUS[0]}"
mkdir $d/t; g archive $c -- packages/envoy/cmd/cipherd packages/envoy/internal/cipher packages/envoy/natsgrant | tar -x -C $d/t; cd $d/t; L=/legion/scratch/tmp/impl/login-answer
echo "== gofmt"; gofmt -l packages/envoy/cmd/cipherd packages/envoy/internal/cipher/natslogin packages/envoy/internal/cipher/identity packages/envoy/internal/cipher/config packages/envoy/internal/cipher/store/signin
echo "== imports"; (cd packages/envoy; python3 -I $L/imports.py cmd/cipherd/{main,connection_cut,natscallout_boot,program_records_check}.go cmd/cipherd/{natscallout_login,login_database_live,pod_audiences}_test.go internal/cipher/natslogin/*.go internal/cipher/identity/boot/boot.go internal/cipher/config/config.go)
echo "== old names"; grep -rnE 'natsSets\b|loginDatabase\b|onNewServers|issuerKeys\(|openLoginDatabase|newSessionPaths|signInOptions|databaseSignIn|login\.readID|paths\.routes' packages/envoy --include='*.go' | cut -c1-200
echo "== deps"; sed "s|^os.chdir(.*|os.chdir('$d/t/packages/envoy')|" $L/deps.py > $d/deps.py; python3 -I $d/deps.py cmd/cipherd internal/cipher/natslogin internal/cipher/identity/boot internal/cipher/store/signin 2>&1 | grep missing | cut -c1-260
echo "== stored faults"; n=0; for f in $(grep -rlE '^\+\+\+ b/packages/envoy/(cmd/cipherd/|internal/cipher/(natslogin|identity/boot|store/signin)/)' packages/envoy --include='*.patch'); do n=$((n+1)); patch -p1 --batch --forward --dry-run -d . -i "$f" >$d/o 2>&1 || { echo "FAIL $f"; grep -v ^checking $d/o | head -3; }; done; echo "tried $n"; cd /; rm -rf "$d"
