# join2.sh: the join with main, with the resolved files of join/, and w-login brought to it
W=/legion/scratch/tmp/impl; L=$W/login-answer; g() { git -C $W/w-lossj "$@"; }
T=8fac81af4218775c00910800182368365cdbf6f4; d=$(mktemp -d)
GIT_INDEX_FILE=$d/ix g read-tree $T || exit 1
while read -r a b; do printf '100644 %s\t%s\n' "$(g hash-object -w --path="$b" "$L/join/$a")" "$b"; done <<X | GIT_INDEX_FILE=$d/ix g update-index --index-info || exit 1
introspect.go packages/envoy/internal/ciphertoken/introspect.go
ARCHITECTURE.md packages/envoy/ARCHITECTURE.md
nats-hub.md packages/envoy/infra/docs/nats-hub.md
BUILD.bazel packages/envoy/cmd/cipherd/BUILD.bazel
X
t=$(GIT_INDEX_FILE=$d/ix g write-tree --missing-ok) || exit 1
c=$(printf 'merge: main into the start of envoy-login\n\nThree imports that only the unix tests of cmd/cipherd use go into the lists of\nthe platforms, as Gazelle writes them.\n' | g commit-tree "$t" -p 386b3996c3d9235d080c57d1ab26de4596ed2d35 -p d0ada8198158daf6218a37e88066314cf96c5ffe) || exit 1
g update-ref refs/keep/login-start-3m "$c"; echo "join $c"; rm -f "$d/ix"; rmdir "$d"
g merge-base --is-ancestor 06aea8bb3c06785d100effcf2be14843bb78f53b "$c" && echo "has #21699"
g push origin "$c:refs/heads/legion/INFRA-9351.wip-start-4" 2>&1; echo "push $?"
(cd $W/w-login && find . -path ./.git -prune -o -type d -print | sed 's|^\./||' | sort) > $L/wl-dirs
g diff --name-status --no-renames d59d1da988dca656e32b1ea54e3b5ac64045bb05 "$c" > $L/wl-diff
python3 -I - $L/wl-dirs $L/wl-diff $L/wl-get $L/wl-del <<'P'
import sys,os
dirs=set(open(sys.argv[1]).read().split('\n')); get=[];rm=[]
for l in open(sys.argv[2]):
    s,f=l.rstrip('\n').split('\t')
    q=os.path.dirname(f)
    ok=q in dirs or any(q.startswith(x) for x in ('packages/envoy/cmd/cipherd/','packages/envoy/internal/cipher/','packages/envoy/internal/ciphertoken/'))
    if ok: (rm if s=='D' else get).append(f)
open(sys.argv[3],'w').write('\n'.join(get)+'\n'); open(sys.argv[4],'w').write('\n'.join(rm)+('\n' if rm else ''))
print(len(get),'files to take',len(rm),'to delete')
P
mapfile -t f < $L/wl-get; g archive "$c" -- "${f[@]}" | tar -x -C $W/w-login; echo "tar ${PIPESTATUS[*]}"
while read -r x; do rm -f "$W/w-login/$x"; done < $L/wl-del
git -C $W/w-login update-ref --no-deref HEAD "$c"; sleep 1; touch $L/stamp5; echo done
