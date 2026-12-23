#!/usr/bin/env bash
# Submit only this Lake project to the build manager; no Bazel or merge-group target.
set -euo pipefail

here=$(cd -- "$(dirname -- "$0")" && pwd)
root=$(git -C "$here" rev-parse --show-toplevel)
ref=$(git -C "$root" rev-parse --verify "${1:-HEAD}^{commit}")
shift "$(( $# > 0 ? 1 : 0 ))"
controls=
if (( $# )); then
  [[ $1 == --controls && $# -gt 1 ]] || {
    printf 'usage: %s [commit [--controls rule=sha ...]]\n' "$0" >&2
    exit 2
  }
  shift
  for control; do
    [[ $control =~ ^[a-zA-Z0-9.-]+=[0-9a-f]{40}$ ]] || exit 2
    controls+="$control"$'\n'
  done
fi
session=${PI_SESSION_ID:-${OMP_SESSION_ID:?set PI_SESSION_ID or OMP_SESSION_ID}}
namespace=${ENGINE_BUILD_NAMESPACE:-builds}
image=ghcr.io/cybermonklabs/legion-worker@sha256:c9d5d67bc87299644ba26e40a5353bf85643e15437de120f9c2852298e01d6b9
source=$(git -C "$root" archive --format=tar.gz "$ref" models/engine | base64 -w0)
# Main container installs an exact, checksum-verified Lean release on Job scratch.
command='set -euo pipefail
cd /scratch
raw=$(mktemp)
for ((i=0; i<ENGINE_SOURCE_PARTS; i++)); do
  name=ENGINE_SOURCE_$i
  printf "%s" "${!name}"
done | base64 -d > "$raw"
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
if [[ -n $ENGINE_CONTROLS ]]; then
  bash build-controls.sh "$ENGINE_REF"
else
  lake build
  lake env lean -DwarningAsError=true AxiomAudit.lean
fi'
manifest=$(printf '%s' "$source" | jq -Rs --arg ns "$namespace" --arg image "$image" --arg session "$session" \
  --arg cmd "$command" --arg ref "$ref" --arg controls "$controls" '
  . as $input | [range(0; length; 48000) as $i | $input[$i:($i+48000)]] as $parts |
  ($parts | to_entries | map({name:("ENGINE_SOURCE_" + (.key | tostring)), value:.value})) as $sourceEnv |
  {apiVersion:"batch/v1", kind:"Job",
   metadata:{generateName:"engine-model-",namespace:$ns,
     labels:{"theorem.dev/omp-session":$session,"kueue.x-k8s.io/queue-name":"build-dispatch"},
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
           env:($sourceEnv + [{name:"ENGINE_SOURCE_PARTS",value:($parts | length | tostring)},
                {name:"ENGINE_REF",value:$ref},{name:"ENGINE_CONTROLS",value:$controls}]),
           volumeMounts:[{name:"scratch",mountPath:"/scratch"}],
           securityContext:{allowPrivilegeEscalation:false,capabilities:{drop:["ALL"]},seccompProfile:{type:"RuntimeDefault"}},
           resources:{requests:{cpu:"1",memory:"4Gi","ephemeral-storage":"10Gi"},
             limits:{cpu:"1",memory:"4Gi","ephemeral-storage":"10Gi"}}}]}}}}')
managed=$(printf '%s' "$manifest" | kubectl create --dry-run=server -f - -o jsonpath='{.spec.managedBy}')
[[ $managed == kueue.x-k8s.io/multikueue ]] || {
  printf 'Model Job was not admitted to MultiKueue (spec.managedBy=%s)\n' "${managed:-unset}" >&2
  exit 1
}
printf '%s' "$manifest" | kubectl create -f - -o name
