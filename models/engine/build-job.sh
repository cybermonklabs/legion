#!/usr/bin/env bash
# Submit only this Lake project to the build manager; no Bazel or merge-group target.
set -euo pipefail

here=$(cd -- "$(dirname -- "$0")" && pwd)
root=$(git -C "$here" rev-parse --show-toplevel)
ref=$(git -C "$root" rev-parse --verify "${1:-HEAD}^{commit}")
session=${PI_SESSION_ID:-${OMP_SESSION_ID:?set PI_SESSION_ID or OMP_SESSION_ID}}
namespace=${ENGINE_BUILD_NAMESPACE:-formal-models}
image=ghcr.io/cybermonklabs/legion-worker@sha256:c9d5d67bc87299644ba26e40a5353bf85643e15437de120f9c2852298e01d6b9
source=$(git -C "$root" archive --format=tar.gz "$ref" models/engine | base64 -w0)
# Main container installs an exact, checksum-verified Lean release on Job scratch.
command='set -euo pipefail
cd /scratch
raw=$(mktemp)
printf "%s" "$ENGINE_SOURCE" | base64 -d > "$raw"
tar -xzf "$raw"
test -f models/engine/Engine.lean
pin=$(cat models/engine/lean-toolchain)
version=${pin#leanprover/lean4:v}
test "$version" = 4.35.0
curl -fsSL --retry 3 -o lean.tar.zst "https://github.com/leanprover/lean4/releases/download/v$version/lean-$version-linux.tar.zst"
printf "%s  lean.tar.zst\n" 7289597a44543246c9227b8cae501767e095ce17f6d448b95fc4a8dc97268f6d | sha256sum --check
tar --zstd -xf lean.tar.zst
export PATH="/scratch/lean-$version-linux/bin:$PATH"
printf "Engine model revision: %s\n" "$ENGINE_REF"
lean --version
cd models/engine
lake build'
manifest=$(jq -n --arg ns "$namespace" --arg image "$image" --arg session "$session" \
  --arg cmd "$command" --arg source "$source" --arg ref "$ref" '
  {apiVersion:"batch/v1", kind:"Job",
   metadata:{generateName:"engine-model-",namespace:$ns,
     labels:{"theorem.dev/omp-session":$session},
     annotations:{"theorem.dev/omp-session-title":"Lean engine model","theorem.dev/source-revision":$ref}},
   spec:{activeDeadlineSeconds:1200,ttlSecondsAfterFinished:86400,backoffLimit:1,
     podFailurePolicy:{rules:[{action:"Count",onPodConditions:[{type:"DisruptionTarget"}]},
         {action:"FailJob",onExitCodes:{containerName:"build",operator:"NotIn",values:[0]}}]},
     template:{metadata:{labels:{"theorem.dev/kind":"lean-engine-model","theorem.dev/omp-session":$session},
       annotations:{"size.theorem.dev/source":"placeholder"}},
       spec:{restartPolicy:"Never",automountServiceAccountToken:false,activeDeadlineSeconds:1200,
         terminationGracePeriodSeconds:30,nodeSelector:{"cloud.google.com/compute-class":"spot"},
         securityContext:{runAsNonRoot:true,runAsUser:1000,runAsGroup:1000,fsGroup:1000},
         volumes:[{name:"scratch",emptyDir:{sizeLimit:"8Gi"}}],
         containers:[{name:"build",image:$image,command:["/bin/bash","-c",$cmd],
           env:[{name:"ENGINE_SOURCE",value:$source},{name:"ENGINE_REF",value:$ref}],
           volumeMounts:[{name:"scratch",mountPath:"/scratch"}],
           securityContext:{allowPrivilegeEscalation:false,capabilities:{drop:["ALL"]},seccompProfile:{type:"RuntimeDefault"}},
           resources:{requests:{cpu:"1",memory:"4Gi","ephemeral-storage":"10Gi"},
             limits:{cpu:"1",memory:"4Gi","ephemeral-storage":"10Gi"}}}]}}}}')
managed=$(printf '%s' "$manifest" | kubectl create --dry-run=server -f - -o jsonpath='{.spec.managedBy}')
[[ $managed == kueue.x-k8s.io/multikueue ]]
printf '%s' "$manifest" | kubectl create -f - -o name
