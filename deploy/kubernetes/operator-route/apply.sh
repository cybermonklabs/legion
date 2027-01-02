#!/usr/bin/env bash
set -euo pipefail

me=operator-route/apply.sh
namespace=legion
name=legion-operator-route
manager=legion-operator-route-apply

refuse() {
  echo "$me: $*" >&2
  exit 2
}
fail() {
  echo "$me: $*" >&2
  exit 1
}

context=
dir=
while [ $# -gt 0 ]; do
  case "$1" in
  --context)
    [ $# -ge 2 ] || refuse "--context needs a kube context"
    context=$2
    shift 2
    ;;
  -*) refuse "unknown argument '$1'" ;;
  *)
    [ -z "$dir" ] || refuse "one directory, not '$dir' and '$1'"
    dir=$1
    shift
    ;;
  esac
done

[ -n "$context" ] || refuse "--context is required: name the kube context whose cluster should hold the route"
[ -n "$dir" ] || refuse "name the directory holding the operator's models.yml and overlay.yml"
[ -d "$dir" ] || fail "$dir is not a directory"
models=$dir/models.yml
overlay=$dir/overlay.yml
for file in "$models" "$overlay"; do
  [ -f "$file" ] && [ -r "$file" ] || fail "$file is not a readable file"
done
unfilled() {
  if grep -qE "^[^#]*\\\$\\{$1\\}" "$models"; then
    fail "$models still holds \${$1}: $2"
  fi
}
unfilled MODEL_BASE_URL "put the model endpoint's base URL in its place"
unfilled OPENAI_MODEL_BASE_URL "put the OpenAI-compatible endpoint's base URL in its place, or remove the openai provider"

cluster=$(kubectl config view -o jsonpath="{.contexts[?(@.name==\"$context\")].context.cluster}") ||
  fail "could not read the kubeconfig to resolve --context $context"
[ -n "$cluster" ] || fail "--context $context names no context in the kubeconfig"
target="namespace $namespace of cluster $cluster (context $context)"
kube=(kubectl --context "$context" --namespace "$namespace")

work=$(mktemp -d /tmp/legion-operator-route.XXXXXXXX)
trap 'rm -rf "$work"' EXIT
"${kube[@]}" create configmap "$name" \
  --from-file=models.yml="$models" --from-file=overlay.yml="$overlay" \
  --dry-run=client -o yaml >"$work/configmap.yaml"
# shellcheck disable=SC2016  # Go template variables, not shell expansions
holders='{{range .metadata.managedFields}}{{.manager}}{{"\t"}}{{range $key, $_ := index .fieldsV1 "f:data"}}{{$key}} {{end}}{{"\n"}}{{end}}'
held=$("${kube[@]}" get configmap "$name" --ignore-not-found --show-managed-fields -o go-template="$holders") ||
  fail "could not read ConfigMap $name in $target"
while IFS=$'\t' read -r holder fields; do
  case "$holder" in "" | "$manager" | kubectl-client-side-apply) continue ;; esac
  taken=
  case " $fields " in *" f:models.yml "*) taken=data.models.yml ;; esac
  case " $fields " in *" f:overlay.yml "*) taken+="${taken:+ and }data.overlay.yml" ;; esac
  [ -z "$taken" ] ||
    echo "$me: field manager $holder holds $taken of ConfigMap $name in $target, which this apply writes as $manager: while that tool still declares the ConfigMap, its next apply writes its own copy back if it forces conflicts, and fails on any value that differs if it does not" >&2
done <<<"$held"
"${kube[@]}" apply --server-side --force-conflicts --field-manager="$manager" -f "$work/configmap.yaml" >/dev/null ||
  fail "could not apply ConfigMap $name in $target"
echo "$me: applied ConfigMap $name in $target: models.yml and overlay.yml from $dir; pods started from now on read them, and a running pod keeps its own until it restarts"
