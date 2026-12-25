#!/usr/bin/env bash
# Submit only this Lake project to the build manager; no Bazel or merge-group target.
# The Job fetches the exact public commit by SHA instead of carrying the source.
set -euo pipefail

here=$(cd -- "$(dirname -- "$0")" && pwd)
root=$(git -C "$here" rev-parse --show-toplevel)
ref=$(git -C "$root" rev-parse --verify "${1:-HEAD}^{commit}")
shift "$(( $# > 0 ? 1 : 0 ))"
memory=4Gi
controls=
control_base=$ref
control_prefix=refs/heads/infra-6532/engine-model-control
control_rows=
usage() {
  printf 'usage: %s [commit [--memory size] [--controls [--control-base commit] [--control-prefix refs/heads/prefix] [--rows rows] rule=sha ...]]\n' "$0" >&2
  exit 2
}
if [[ ${1:-} == --memory ]]; then
  [[ $# -ge 2 && -n $2 && $2 != --* ]] || usage
  memory=$2
  shift 2
fi
if (( $# )); then
  [[ $1 == --controls ]] || usage
  shift
  while [[ ${1:-} == --* ]]; do
    [[ $# -ge 2 && -n $2 ]] || usage
    case $1 in
      --control-base) control_base=$(git -C "$root" rev-parse --verify --end-of-options "$2^{commit}") ;;
      --control-prefix) control_prefix=$2 ;;
      --rows) control_rows=$2 ;;
      *) usage ;;
    esac
    shift 2
  done
  (( $# )) || usage
  [[ $control_prefix == refs/heads/* ]] && git check-ref-format "$control_prefix" || usage
  for control; do
    [[ $control =~ ^[a-zA-Z0-9.-]+=[0-9a-f]{40}$ ]] || exit 2
    controls+="$control"$'\n'
  done
fi
session=${PI_SESSION_ID:-${OMP_SESSION_ID:?set PI_SESSION_ID or OMP_SESSION_ID}}
namespace=${ENGINE_BUILD_NAMESPACE:-builds}
image=ghcr.io/cybermonklabs/legion-worker@sha256:c9d5d67bc87299644ba26e40a5353bf85643e15437de120f9c2852298e01d6b9
repo=https://github.com/cybermonklabs/legion.git
# Main container installs an exact, checksum-verified Lean release on Job scratch.
command='set -euo pipefail
cd /scratch
git init --quiet src
git -C src remote add origin "$ENGINE_REPO"
git -C src config remote.origin.promisor true
git -C src config remote.origin.partialclonefilter blob:none
git -C src sparse-checkout set models/engine
git -C src fetch --quiet --no-tags --depth=1 --filter=blob:none origin "$ENGINE_REF"
git -C src switch --quiet --detach "$ENGINE_REF"
test "$(git -C src rev-parse HEAD)" = "$ENGINE_REF"
test -f src/models/engine/Engine.lean
pin=$(cat src/models/engine/lean-toolchain)
version=${pin#leanprover/lean4:v}
test "$version" = 4.35.0
curl -fsSL --retry 3 -o lean.tar.zst "https://github.com/leanprover/lean4/releases/download/v$version/lean-$version-linux.tar.zst"
printf "%s  lean.tar.zst\n" 7289597a44543246c9227b8cae501767e095ce17f6d448b95fc4a8dc97268f6d | sha256sum --check
tar --zstd -xf lean.tar.zst
export PATH="/scratch/lean-$version-linux/bin:$PATH"
printf "Engine model revision: %s\n" "$ENGINE_REF"
lean --version
cd src/models/engine
if [[ -n $ENGINE_CONTROLS ]]; then
  bash build-controls.sh "$ENGINE_CONTROL_BASE"
else
  lake build
  lake env lean -DwarningAsError=true AxiomAudit.lean
fi'
manifest=$(jq -n --arg ns "$namespace" --arg image "$image" --arg session "$session" \
  --arg cmd "$command" --arg ref "$ref" --arg repo "$repo" --arg controls "$controls" --arg controlBase "$control_base" \
  --arg controlPrefix "$control_prefix" --arg controlRows "$control_rows" --arg memory "$memory" --arg cpu "${ENGINE_BUILD_CPUS:-1}" '
  {apiVersion:"batch/v1", kind:"Job",
   metadata:{generateName:"engine-model-",namespace:$ns,
     labels:{"theorem.dev/omp-session":$session,"kueue.x-k8s.io/queue-name":"build-dispatch"},
     annotations:{"theorem.dev/omp-session-title":"Lean engine model","theorem.dev/source-revision":$ref}},
   spec:{activeDeadlineSeconds:3600,ttlSecondsAfterFinished:86400,backoffLimit:1,
     podFailurePolicy:{rules:[{action:"Count",onPodConditions:[{type:"DisruptionTarget"}]},
         {action:"FailJob",onExitCodes:{containerName:"build",operator:"NotIn",values:[0]}}]},
     template:{metadata:{labels:{"theorem.dev/kind":"lean-engine-model","theorem.dev/omp-session":$session},
       annotations:{"size.theorem.dev/source":"placeholder"}},
       spec:{restartPolicy:"Never",automountServiceAccountToken:false,activeDeadlineSeconds:3600,
         terminationGracePeriodSeconds:30,nodeSelector:{"cloud.google.com/compute-class":"spot"},
         securityContext:{runAsNonRoot:true,runAsUser:1000,runAsGroup:1000,fsGroup:1000},
         volumes:[{name:"scratch",emptyDir:{sizeLimit:"8Gi"}}],
         containers:[{name:"build",image:$image,command:["/bin/bash","-c",$cmd],
           env:[{name:"ENGINE_REPO",value:$repo},
                {name:"ENGINE_REF",value:$ref},{name:"ENGINE_CONTROLS",value:$controls},
                {name:"ENGINE_CONTROL_BASE",value:$controlBase},{name:"ENGINE_CONTROL_PREFIX",value:$controlPrefix},
                {name:"ENGINE_CONTROL_ROWS",value:$controlRows}],
           volumeMounts:[{name:"scratch",mountPath:"/scratch"}],
           securityContext:{allowPrivilegeEscalation:false,capabilities:{drop:["ALL"]},seccompProfile:{type:"RuntimeDefault"}},
           resources:{requests:{cpu:$cpu,memory:$memory,"ephemeral-storage":"10Gi"},
             limits:{cpu:$cpu,memory:$memory,"ephemeral-storage":"10Gi"}}}]}}}}')
managed=$(printf '%s' "$manifest" | kubectl create --dry-run=server -f - -o jsonpath='{.spec.managedBy}')
[[ $managed == kueue.x-k8s.io/multikueue ]] || {
  printf 'Model Job was not admitted to MultiKueue (spec.managedBy=%s)\n' "${managed:-unset}" >&2
  exit 1
}
printf '%s' "$manifest" | kubectl create -f - -o name
