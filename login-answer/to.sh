#!/usr/bin/env bash
# to.sh REF: w-login's files become REF's (in its sparse directories), from the commit that its HEAD names and whatever was written since stamp5
W=/legion/scratch/tmp/impl; L=$W/login-answer; g() { git -C $W/w-lossj "$@"; }; c=$(g rev-parse "$1^{commit}"); h=$(git -C $W/w-login rev-parse HEAD)
(cd $W/w-login && find . -path ./.git -prune -o -type d -print | sed 's|^\./||' | sort) > $L/wl-dirs
{ g diff --name-only --no-renames "$h" "$c"; (cd $W/w-login && find packages docs bazel .github -newer $L/stamp5 -type f -not -path '*/node_modules/*')
  for x in cmd/cipherd internal/cipher/natslogin internal/cipher/identity/boot; do g ls-tree -r --name-only "$c" -- packages/envoy/$x; (cd $W/w-login; find packages/envoy/$x -type f); done; } | sort -u > $L/wl-all
g ls-tree -r --name-only "$c" -- packages docs bazel .github | sort > $L/wl-have
python3 -I - $L <<'P'
import os,sys
L=sys.argv[1]; rd=lambda n:[l for l in open(L+'/'+n).read().split('\n') if l]
dirs=set(rd('wl-dirs')); have=set(rd('wl-have')); get=[];rm=[]
for f in rd('wl-all'):
    d=os.path.dirname(f)
    if d in dirs or any(d.startswith(x) for x in ('packages/envoy/cmd/cipherd','packages/envoy/internal/cipher/','packages/envoy/internal/ciphertoken')): (get if f in have else rm).append(f)
open(L+'/wl-get','w').write('\n'.join(get)+'\n'); open(L+'/wl-del','w').write(''.join(x+'\n' for x in rm)); print(len(get),'to take',len(rm),'to delete')
P
mapfile -t f < $L/wl-get; g archive "$c" -- "${f[@]}" | tar -x -m -C $W/w-login; echo "tar ${PIPESTATUS[*]}"
while read -r x; do rm -f "$W/w-login/$x"; done < $L/wl-del
git -C $W/w-login update-ref --no-deref HEAD "$c"; sleep 1; touch $L/stamp5; echo "w-login is $c"
