#!/usr/bin/env bash
# shellcheck disable=SC2016 # each single-quoted $name below is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.
set -euo pipefail
shopt -s inherit_errexit

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly check="${OPERATOR_MINTERS_SCRIPT:-$script_dir/operator-token-minters.sh}"

readonly row_files=(run-1 run-2 code rbac-1 rbac-2 rbac-3 rbac-4 rbac-5 iam-1 iam-2 iam-3 iam-4 iam-5
  iam-6 iam-7 pool-1 pool-2 pool-3 admission-1 admission-2 admission-3 admission-4 admission-5 become
  fence-1 fence-2 fence-3 fence-4)
# The parts of the row files: NAME:N is the Nth share of test-rows-NAME.sh. harness.sh gives the part at
# place i to shard i modulo the 28 shards, so a part of the second group shares a shard with the part at
# its place in the first. The first group starts with its shortest parts and the second with its longest.
readonly parts=(
  iam-6:1 iam-5:2 fence-4:1 iam-4:2 fence-3:1 fence-3:2 iam-7:3 rbac-3:1 rbac-1:1 iam-2:1 code:1 pool-2:2
  become:1 pool-1:2 run-1:2 rbac-2:1 fence-2:1 fence-2:2 admission-5:2 pool-3:1 fence-1:2 iam-4:1 iam-7:1
  rbac-4:1 pool-2:1 admission-5:1 run-2:2 iam-6:3

  iam-5:3 admission-4:2 admission-4:1 iam-6:2 pool-3:2 fence-1:1 run-2:1 fence-2:5 fence-2:4 fence-2:3
  admission-3:1 iam-3:1 admission-2:1 iam-5:1 pool-1:1 iam-1:2 iam-7:2 admission-1:1 rbac-5:1 run-2:3 rbac-3:2
  iam-1:1 run-1:1 run-1:3 iam-3:2 run-1:4 rbac-1:2)
declare -A slice_counts=()
for name in "${parts[@]%:*}"; do slice_counts[$name]=$((${slice_counts[$name]:-0} + 1)); done
numbered="$(for name in "${!slice_counts[@]}"; do seq -f "$name:%g" "${slice_counts[$name]}"; done | sort)"
if [ "$(printf '%s\n' "${parts[@]}" | sort)" != "$numbered" ]; then
  echo "FAIL: the parts of a row file are not numbered from 1 to their count, each once, so some of its rows would run in no part: ${parts[*]}" >&2
  exit 1
fi
on_disk=("$script_dir"/operator-token-minters/test-rows-*.sh)
on_disk=("${on_disk[@]##*/test-rows-}")
on_disk=("${on_disk[@]%.sh}")
if [ "$(printf '%s\n' "${row_files[@]}" | sort)" != "$(printf '%s\n' "${!slice_counts[@]}" | sort)" ] ||
  [ "$(printf '%s\n' "${row_files[@]}" | sort)" != "$(printf '%s\n' "${on_disk[@]}" | sort)" ]; then
  echo "FAIL: the row files in reading order (${row_files[*]}), in the parts (${!slice_counts[*]}) and on disk (${on_disk[*]}) differ" >&2
  exit 1
fi
part=""
slice=all
if [ "$#" -gt 1 ]; then
  echo "usage: operator-token-minters.test.sh [--parts | PART | ROW-FILE]" >&2
  echo "operator-token-minters.test.sh: $# arguments, where it takes one at most; --parts lists the part names" >&2
  exit 2
elif [ "${1-}" = --parts ]; then
  printf '%s\n' "${parts[@]}"
  exit 0
elif [ "$#" -eq 1 ]; then
  part=${1%:*}
  [ "$part" = "$1" ] || slice=${1##*:}
  if [[ " ${row_files[*]} " != *" $part "* ]] || { [ "$slice" != all ] && [[ " ${parts[*]} " != *" $1 "* ]]; }; then
    echo "operator-token-minters.test.sh: no part $1; --parts lists the part names" >&2
    exit 2
  fi
fi
slots="${OPERATOR_MINTERS_TEST_SLOTS:-$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 4)}"
[[ $slots =~ ^[1-9][0-9]*$ ]] || {
  echo "FAIL: OPERATOR_MINTERS_TEST_SLOTS is $slots, which is no count of row files to run at a time" >&2
  exit 2
}

test_root="$(mktemp -d "${TMPDIR:-/tmp}/operator-token-minters-test.XXXXXX")"
readonly test_root
trap 'rm -rf "$test_root"' EXIT
temporary_dir="$test_root"
readonly fake_bin="$test_root/bin"
world="$temporary_dir/world"
mkdir -p "$fake_bin"
export REVIEW_WORKERS=1

readonly project=example-project
readonly number=123456789012
readonly org=100
readonly gsa=envoy-operator@example-project.iam.gserviceaccount.com
readonly control_gsa=envoy-operator-control@example-project.iam.gserviceaccount.com
readonly broker=secrets-broker@example-project.iam.gserviceaccount.com
readonly worker_gsa=worker@example-project.iam.gserviceaccount.com
readonly ci_gsa=ci-runner@example-project.iam.gserviceaccount.com
readonly grade_ci=grade-ci@example-grade.iam.gserviceaccount.com
readonly grade_ci_res="//iam.googleapis.com/projects/example-grade/serviceAccounts/$grade_ci"
readonly grade_res="//cloudresourcemanager.googleapis.com/projects/example-grade"
readonly relay=relay@example-project.iam.gserviceaccount.com
readonly relay_res="//iam.googleapis.com/projects/example-project/serviceAccounts/relay@example-project.iam.gserviceaccount.com"
readonly route_pair=envoy-route/envoy-route-password-reader
readonly fixture="${OPERATOR_MINTERS_FIXTURE:-$script_dir/testdata/operator-token-minters-report.json}"
readonly wi_member="serviceAccount:example-project.svc.id.goog[envoy-operator/envoy-operator]"
readonly control_wi_member="serviceAccount:example-project.svc.id.goog[envoy-operator-control/envoy-operator]"
readonly broker_wi_member="serviceAccount:example-project.svc.id.goog[secrets-broker/secrets-broker]"
readonly project_res="//cloudresourcemanager.googleapis.com/projects/$project"
readonly org_res="//cloudresourcemanager.googleapis.com/organizations/$org"
readonly gsa_res="//iam.googleapis.com/projects/$project/serviceAccounts/$gsa"
readonly control_gsa_res="//iam.googleapis.com/projects/$project/serviceAccounts/$control_gsa"
readonly broker_res="//iam.googleapis.com/projects/$project/serviceAccounts/$broker"
readonly sql_res="//sqladmin.googleapis.com/projects/$project/instances/example-instance"
readonly signing_res="//secretmanager.googleapis.com/projects/$number/secrets/hold-signing-example"
readonly bucket_res="//storage.googleapis.com/projects/_/buckets/example-state"
readonly broker_uid=3f6c2a9e-8b1d-4e7a-9c5f-0d2b4a6e8c10
readonly other_uid=7a1e5c3b-2d4f-4a6b-8e9d-1c3f5a7b9d20
readonly ci_uid=5d2e8f1a-6b3c-4d7e-9f0a-1b2c3d4e5f60
readonly ci_uid2=8c4a2e6f-1d3b-4f5a-a7c9-2e4f6a8c0b12
readonly runner_uid=2b7d9f1c-3e5a-4c6b-8d0f-a1c3e5f7b9d2
readonly unlisted_uid=9e8d7c6b-5a4f-4e3d-b2c1-0f9e8d7c6b5a

# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/test-fakes.sh
. "$script_dir/operator-token-minters/test-fakes.sh"


edit() {
  local file="$1" program="$2" next
  shift 2
  next="$(jq "$program" "$file" "$@")"
  printf '%s' "${next:+$next$'\n'}" >"$file"
}
subject_grant() {
  local cluster="$1" subject="$2" verb="$3" group="$4" resource="$5" sub="$6" namespace="$7" name="$8"
  edit "$world/clusters/$cluster/grants.json" '. + [{subject: $s, verb: $v, group: $g, resource: $r, subresource: $sub,
      namespace: (if $ns == "" then null else $ns end), name: (if $n == "" then null else $n end),
      binding: "a planted binding"}]' \
    --argjson s "$subject" --arg v "$verb" --arg g "$group" --arg r "$resource" --arg sub "$sub" --arg ns "$namespace" --arg n "$name"
}
plain() {
  local value
  for value in "$@"; do
    [[ "$value" != *[!abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._:@/-]* ]] || return 1
  done
}
sa_subject() {
  if plain "$1" "$2"; then
    printf '{"kind":"ServiceAccount","namespace":"%s","name":"%s"}\n' "$1" "$2"
  else
    jq -nc --arg ns "$1" --arg n "$2" '{kind: "ServiceAccount", namespace: $ns, name: $n}'
  fi
}
group_subject() {
  if plain "$1"; then printf '{"kind":"Group","name":"%s"}\n' "$1"; else jq -nc --arg n "$1" '{kind: "Group", name: $n}'; fi
}
user_subject() {
  if plain "$1"; then printf '{"kind":"User","name":"%s"}\n' "$1"; else jq -nc --arg n "$1" '{kind: "User", name: $n}'; fi
}
iam() {
  local attached="$1" role="$2"
  shift 2
  edit "$world/iam.json" '. + [{attached: $a, role: $r, members: $ARGS.positional}]' --arg a "$attached" --arg r "$role" --args "$@"
}
unbind() { edit "$world/iam.json" 'map(select((.attached == $a and .role == $r) | not))' --arg a "$1" --arg r "$2"; }
edit_roles() {
  local program="$1" input=(-n) out entry name gone=()
  shift
  [ ! -e "$world/roles.json" ] || input=("$world/roles.json")
  out="$(jq -r 'def answer_file: "role-" + (gsub("%"; "%25") | gsub("/"; "%2F") | gsub("\n"; "%0A"));
    (. // {} | keys) as $before | ('"$program"') as $t
    | $t,
      ($t | to_entries[] | "+\(.key | answer_file)", {name: .key, title: .key, stage: "GA", etag: "AA==", includedPermissions: .value}),
      ($before - ($t | keys) | .[] | "-\(answer_file)")' "${input[@]}" "$@")"
  entry="${out%%$'\n'[-+]*}"
  printf '%s' "${entry:+$entry$'\n'}" >"$world/roles.json"
  out="${out:${#entry}}"
  while [ -n "$out" ]; do
    out="${out:1}"
    entry="${out%%$'\n'[-+]*}"
    out="${out:${#entry}}"
    name="${entry%%$'\n'*}"
    if [ "${name:0:1}" = + ]; then
      printf '%s\n' "${entry#*$'\n'}" >"$world/describe/${name:1}"
    else
      gone+=("$world/describe/${name:1}")
    fi
  done
  [ "${#gone[@]}" -eq 0 ] || rm -f -- "${gone[@]}"
}
role() { edit_roles '. + {($r): $ARGS.positional}' --arg r "$1" --args "${@:2}"; }
add_sa() {
  edit "$world/clusters/$1/serviceaccounts.json" '. + [{namespace: $ns, name: $n}]' --arg ns "$2" --arg n "$3"
  grep -qxF -- "$2" "$world/clusters/$1/namespaces" || echo "$2" >>"$world/clusters/$1/namespaces"
}
sa_uid() {
  jq -e --arg ns "$2" --arg n "$3" 'any(.[]; .namespace == $ns and .name == $n)' "$world/clusters/$1/serviceaccounts.json" >/dev/null ||
    fail "sa_uid: cluster $1 holds no ServiceAccount $2/$3"
  edit "$world/clusters/$1/serviceaccounts.json" 'map(if .namespace == $ns and .name == $n then .uid = $u else . end)' \
    --arg ns "$2" --arg n "$3" --arg u "$4"
}
uid_member() {
  printf '%s\n' "principal://iam.googleapis.com/projects/${3:-$number}/locations/global/workloadIdentityPools/${2:-$project.svc.id.goog}/kubernetes.serviceaccount.uid/$1"
}
add_cluster() {
  edit "$world/clusters.json" '. + [{name: $n, location: $l, status: "RUNNING"}]' --arg n "$1" --arg l "$2"
  make_cluster "$1"
}
make_cluster() {
  mkdir -p "$world/clusters/$1"
  printf '%s\n' default kube-system gke-managed-system gmp-system apps >"$world/clusters/$1/namespaces"
  jq -n '[{namespace: "kube-system", name: "namespace-controller"}, {namespace: "gke-managed-system", name: "addon-manager"},
          {namespace: "gmp-system", name: "collector"}, {namespace: "default", name: "default"}, {namespace: "apps", name: "deployer"}]' \
    >"$world/clusters/$1/serviceaccounts.json"
  echo '[]' >"$world/clusters/$1/grants.json"
  subject_grant "$1" "$(sa_subject kube-system namespace-controller)" create "" namespaces "" "" ""
  subject_grant "$1" "$(sa_subject gke-managed-system addon-manager)" create "" serviceaccounts "" "" ""
  subject_grant "$1" "$(sa_subject gmp-system collector)" create "" namespaces "" "" ""
}
add_member() { edit "$world/fleet.json" '.memberships += [$m]' --argjson m "$1"; }
grade_member() {
  make_cluster grade-cluster
  add_member '{"id": "grade", "location": "global", "gke": {"project": "example-grade", "location": "us-east1", "cluster": "grade-cluster"}}'
  mkdir -p "$world/numbers"
  echo 222222222222 >"$world/numbers/example-grade"
}
# need_cluster adds one of the clusters above for the first item of a shared run that needs it. A member
# that is no GKE cluster prints a line of its own, which is the cluster's and no item's.
edge_unread="UNKNOWN live: Workload Identity on fleet member edge: it is no GKE cluster, so its own cloud's authorizers and token issuer may grant beside the RBAC read here; --rbac-only-member edge says it has none"
need_cluster() {
  local item="$1"
  [ ! -d "$world/clusters/$1" ] || return 0
  case "$1" in
    other-cluster) add_cluster other-cluster us-east1 ;;
    edge-cluster)
      edge_member
      wants "$edge_unread"
      ;;
    grade-cluster) grade_member ;;
  esac
}
readonly -A cluster_suffix=(
  ["operator-cluster"]=""
  ["other-cluster"]=" on cluster $project/us-east1/other-cluster"
  ["edge-cluster"]=" on fleet member $project/global/edge"
  ["grade-cluster"]=" on cluster example-grade/us-east1/grade-cluster"
)
cluster_admin() { subject_grant "$1" "$2" "*" "*" "*" "*" "" ""; }
grade_step="live: Workload Identity on fleet member grade (cluster example-grade/us-east1/grade-cluster)"
# shellcheck disable=SC2034 # test-rows-pool-1.sh and test-rows-pool-3.sh read it
fleet_step="live: Workload Identity: the fleet of project $project"
edge_member() {
  make_cluster edge-cluster
  add_member '{"id": "edge", "location": "global", "cluster": "edge-cluster"}'
}
refuse_live() {
  : >"$world/clusters/operator-cluster/refuse-sar"
  : >"$world/refuse-analyze"
}
hook_config() {
  jq -n --arg selector "${1:-}" --argjson client "$2" --argjson rules "${3:-null}" '[{kind: "MutatingWebhookConfiguration", metadata: {name: "hook-config"},
    webhooks: [{name: "pods.example.com", clientConfig: $client}
      + (if $selector == "exclude" then {namespaceSelector: {matchExpressions: [{key: "kubernetes.io/metadata.name", operator: "NotIn",
          values: ["envoy-operator", "secrets-broker"]}]}}
         elif $selector == "legion" then {namespaceSelector: {matchLabels: {"kubernetes.io/metadata.name": "legion"}}}
         else {} end)
      + (if $rules != null then {rules: $rules} else {} end)]}]'
}
# item_hook adds an item's own webhook configuration to CLUSTER, with hook_config's arguments.
item_hook() {
  local file="$world/clusters/$1/webhooks.json" config
  config="$(hook_config "${@:2}")"
  [ -e "$file" ] || echo '[]' >"$file"
  edit "$file" '. + ($config | map(.metadata.name = $n))' --argjson config "$config" --arg n "$item"
}
readonly comment_delivery=comment-delivery@example-project.iam.gserviceaccount.com
readonly comment_delivery_res="//iam.googleapis.com/projects/$project/serviceAccounts/$comment_delivery"
readonly fence_wi_member="serviceAccount:example-project.svc.id.goog[dispatch/envoy-broker]"
fence_contract="$(dirname "$check")/operator-token-minters/broker-fence.json"
readonly fence_contract
fence_objects() {
  jq '
    [["apps", "deployments"], ["apps", "replicasets"], ["apps", "statefulsets"], ["apps", "daemonsets"], ["batch", "jobs"], ["batch", "cronjobs"]] as $workloads
    | "request.userInfo.username == \u0027broker-ci@example-project.iam.gserviceaccount.com\u0027 || !(has(object.spec.template.spec.serviceAccountName) && object.spec.template.spec.serviceAccountName == \u0027envoy-broker\u0027)" as $workload
    | [.objects[] | {apiVersion: "admissionregistration.k8s.io/v1", kind, metadata: {name}}
       + if .digest then
           (if .name == "broker-workload-create" then "CREATE" else "UPDATE" end) as $op
           | {spec: {failurePolicy: "Fail",
               matchConstraints: {resourceRules: [$workloads[] | {apiGroups: [.[0]], apiVersions: ["v1"], operations: [$op], resources: [.[1]]}]},
               validations: [{expression: $workload, message: "only broker CI names the broker'"'"'s account in a workload"}]}}
         else {spec} end]' "$fence_contract"
}
script_copy() {
  local copy="$temporary_dir/copy-$1"
  rm -rf "$copy"
  mkdir -p "$copy"
  cp "$check" "$copy/operator-token-minters.sh"
  cp -r --no-preserve=mode "$(dirname "$check")/operator-token-minters" "$copy/"
  printf '%s' "$copy/operator-token-minters.sh"
}
fence_check="$(script_copy fence-check)"
readonly fence_check
fence_objects | jq -c -L "$(dirname "$check")/operator-token-minters" --slurpfile contract "$fence_contract" \
  'include "rec"; include "broker-fence"; [objs] | fence_read($contract[0]) | if .state == "read" then . else error("the example fence is \(.state)") end' \
  >"$temporary_dir/fence-example-read.json"
example_digests() {
  local text lines sums files=() i sum
  text="$(jq -S -c '.objects[] | select(.digest != "") | (.name | tostring), .spec' "$1")"
  fence_example_digests=null
  [ -n "$text" ] || return 0
  mapfile -t lines <<<"$text"
  for ((i = 1; i < ${#lines[@]}; i += 2)); do
    files+=("$temporary_dir/fence-example-spec-$i")
    printf '%s\n' "${lines[i]}" >"${files[-1]}"
  done
  text="$(sha256sum -- "${files[@]}")"
  mapfile -t sums <<<"$text"
  fence_example_digests=""
  for ((i = 0; i < ${#sums[@]}; i++)); do
    sum="${sums[i]%% *}"
    fence_example_digests+=",${lines[2 * i]}:\"sha256:${sum#\\}\""
  done
  fence_example_digests="{${fence_example_digests:1}}"
}
example_digests "$temporary_dir/fence-example-read.json"
readonly fence_example_digests
jq --argjson digests "$fence_example_digests" '.objects |= map(if .digest then .digest = $digests[.name] else . end)' "$fence_contract" \
  >"$(dirname "$fence_check")/operator-token-minters/broker-fence.json"

fence_world() { world_once fence-world fence_world_build; }
fence_world_build() {
  base_world
  edit "$world/clusters/operator-cluster/serviceaccounts.json" '. + [{namespace: "dispatch", name: "envoy-broker", gsa: $b}, {namespace: "dispatch", name: "dispatch"},
    {namespace: "legion", name: "dispatch-measure"}]' --arg b "$broker"
  echo dispatch >>"$world/clusters/operator-cluster/namespaces"
  unbind "$broker_res" roles/iam.workloadIdentityUser
  iam "$broker_res" roles/iam.workloadIdentityUser "$fence_wi_member"
  jq -n '[{metadata: {namespace: "dispatch", name: "envoy-broker-7c9d5f-abcde"},
           spec: {serviceAccountName: "envoy-broker", containers: [{name: "broker",
             env: [{name: "BROKER_DATABASE_URL", valueFrom: {secretKeyRef: {name: "envoy-broker-db", key: "url"}}}]}]}},
          {metadata: {namespace: "dispatch", name: "dispatch-6b8f4c-fghij"},
           spec: {serviceAccountName: "dispatch", containers: [{name: "dispatch", envFrom: [{secretRef: {name: "dispatch-dispatch"}}]}]}}]' \
    >"$world/clusters/operator-cluster/pods.json"
  fence_objects >"$world/fence.json"
  edit "$world/render.json" '.items += $f[0]
    + [{apiVersion: "rbac.authorization.k8s.io/v1", kind: "Role", metadata: {name: "comment-delivery", namespace: "dispatch"},
        rules: [{apiGroups: [""], resources: ["pods/exec"], verbs: ["get", "create"]}]},
       {apiVersion: "rbac.authorization.k8s.io/v1", kind: "RoleBinding", metadata: {name: "comment-delivery", namespace: "dispatch"},
        roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "Role", name: "comment-delivery"},
        subjects: [{apiGroup: "rbac.authorization.k8s.io", kind: "User", name: $cd}]}]' \
    --slurpfile f "$world/fence.json" --arg cd "$comment_delivery"
  jq '[.[] | .metadata += {uid: "uid-\(.metadata.name)", resourceVersion: "7001", generation: (if .kind == "ValidatingAdmissionPolicy" then 3 else 1 end)}
        | .spec |= (if has("matchConstraints") then
                 .matchConstraints += {matchPolicy: "Equivalent", objectSelector: {}, namespaceSelector: {matchExpressions: [
                   {key: "kubernetes.io/metadata.name", operator: "NotIn", values: ["kube-system", "gke-gmp-system", "gke-managed-cim"]}]}}
                 | .matchConstraints.resourceRules |= map(. + {scope: "*"})
               else .matchResources += {matchPolicy: "Equivalent", objectSelector: {}} end)]' \
    "$world/fence.json" >"$world/clusters/operator-cluster/admission-policies.json"
  subject_grant operator-cluster "$(user_subject "$comment_delivery")" create "" pods exec dispatch ""
  subject_grant operator-cluster "$(user_subject "$comment_delivery")" get "" pods exec dispatch ""
  subject_grant operator-cluster "$(sa_subject legion dispatch-measure)" create "" pods exec dispatch ""
  subject_grant operator-cluster "$(sa_subject legion worker)" create "" pods portforward dispatch ""
}
fence_edit() {
  local where="$1" program="$2"
  shift 2
  [ "$where" = live ] || edit "$world/render.json" ".items |= map($program)" "$@"
  [ "$where" = declared ] || edit "$world/clusters/operator-cluster/admission-policies.json" "map($program)" "$@"
}
fence_run() { run_script="${run_script:-$fence_check}" run --broker-workload dispatch/envoy-broker --db-secret dispatch/envoy-broker-db "$@"; }
credit_line() { echo "CREDIT $1: $2, its use on envoy-broker-* pods refused by the ValidatingAdmissionPolicy $3 (bound Deny, failurePolicy Fail), declared and live alike"; }
fence_residual="$(jq -r .residual.text "$fence_contract")"
readonly fence_residual
allowance_line() { echo "ALLOWANCE $1: $2, $fence_residual"; }
fence_credits_want=(
  "serviceAccount:$comment_delivery|create pods/exec in dispatch|broker-pod-connect"
  "serviceAccount:$comment_delivery|get pods/exec in dispatch|broker-pod-connect"
  "system:serviceaccount:legion:dispatch-measure|create pods/exec in dispatch|broker-pod-connect"
  "system:serviceaccount:legion:worker|create pods/portforward in dispatch|broker-pod-connect"
  "serviceAccount:$comment_delivery|create pods/exec in dispatch, declared by RoleBinding dispatch/comment-delivery|broker-pod-connect"
  "serviceAccount:$comment_delivery|get pods/exec in dispatch, declared by RoleBinding dispatch/comment-delivery|broker-pod-connect"
)
want_fence_credits() {
  local entry principal right policy
  for entry in "${fence_credits_want[@]}"; do
    IFS='|' read -r principal right policy <<<"$entry"
    want_line "$(credit_line "$principal" "$right" "$policy")" "$1"
    want_line "$(allowance_line "$principal" "$right")" "$1"
  done
}
want_fence_findings() {
  local entry principal right policy
  for entry in "${fence_credits_want[@]}"; do
    IFS='|' read -r principal right policy <<<"$entry"
    want_line "FINDING $principal: $right" "$1"
  done
  [ "$(count_prefix "CREDIT ")" -eq 0 ] || fail "$1: a CREDIT line"
  [ "$(count_prefix "ALLOWANCE ")" -eq 0 ] || fail "$1: an ALLOWANCE line"
}
become_shared() {
  local resource_line="$1" way verb group resource sub name i=0
  shift
  base_world
  [ -z "$resource_line" ] || echo "$resource_line" >"$world/clusters/operator-cluster/api-resources"
  add_sa operator-cluster ci runner
  subject_grant operator-cluster "$(sa_subject ci runner)" create "" pods "" envoy-operator ""
  for way in "$@"; do
    i=$((i + 1))
    IFS='|' read -r verb group resource sub name <<<"${way%%=*}"
    add_sa operator-cluster deploy "bot-$i"
    subject_grant operator-cluster "$(sa_subject deploy "bot-$i")" "$verb" "$group" "$resource" "$sub" ci "$name"
  done
  run
  want_status 1 "deploy/bot-1 to bot-$#, each with one way to become ci/runner in ci"
  want_recorded "deploy/bot-1 to bot-$#, each with one way to become ci/runner in ci"
  i=0
  for way in "$@"; do
    i=$((i + 1))
    want_line "FINDING system:serviceaccount:deploy:bot-$i: ${way#*=} in ci, so it can become system:serviceaccount:ci:runner, which can create pods in envoy-operator" \
      "deploy/bot-$i with ${way#*=} in ci"
  done
}
# pod_change gives legion/WHO a VERB of RIGHT in dispatch, which the fence never credits.
pod_change() {
  local verb="$1" who="$2" sub="${3:-}" right
  right="pods${sub:+/$sub}"
  subject_grant operator-cluster "$(sa_subject legion "$who")" "$verb" "" pods "$sub" dispatch ""
  wants "FINDING system:serviceaccount:legion:$who: $verb $right in dispatch"
  uncredited+=("system:serviceaccount:legion:$who: $verb $right in dispatch")
}
uncredited=()
want_uncredited() {
  local grant
  for grant in "${uncredited[@]}"; do
    ! has_prefix "CREDIT $grant" || fail "the grant is credited: $grant"
  done
  uncredited=()
}

readonly container_admin=(
  container.clusterRoleBindings.create container.clusterRoleBindings.get container.clusterRoleBindings.update
  container.clusterRoles.bind container.clusterRoles.escalate container.clusters.get container.clusters.impersonate
  container.cronJobs.create container.cronJobs.update container.daemonSets.create container.daemonSets.update
  container.deployments.create container.deployments.update container.jobs.create container.jobs.update
  container.namespaces.create container.namespaces.update container.nodes.proxy container.pods.attach container.pods.create container.pods.exec container.pods.get
  container.pods.portForward container.pods.update container.replicaSets.create container.replicaSets.update
  container.replicationControllers.create container.replicationControllers.update
  container.mutatingWebhookConfigurations.create container.mutatingWebhookConfigurations.update
  container.validatingWebhookConfigurations.create container.validatingWebhookConfigurations.update
  container.certificateSigningRequests.approve container.certificateSigningRequests.create container.clusters.update
  container.roleBindings.create container.roleBindings.update container.roles.bind container.roles.escalate
  container.secrets.create container.secrets.get container.secrets.list container.secrets.update container.serviceAccounts.create
  container.serviceAccounts.createToken container.serviceAccounts.update
  container.statefulSets.create container.statefulSets.update container.subjectAccessReviews.create
  resourcemanager.projects.get
)

build_world() {
  mkdir -p "$world/clusters/operator-cluster" "$world/secrets" "$world/describe"
  printf '%s\n' "$project" >"$world/project"
  printf '%s\n' "$number" >"$world/number"
  jq -n '[{name: "operator-cluster", location: "us-central1", status: "RUNNING", autopilot: {enabled: true}}]' >"$world/clusters.json"
  jq -n --arg p "$project" '{project: $p, unreachable: [],
    memberships: [{id: "operator-cluster", location: "global", gke: {project: $p, location: "us-central1", cluster: "operator-cluster"}}]}' \
    >"$world/fleet.json"
  printf '%s\n' default kube-system legion agent-sessions legion-abc123-sessions envoy-operator secrets-broker example-db \
    >"$world/clusters/operator-cluster/namespaces"
  jq -n --arg worker "$worker_gsa" --arg gsa "$gsa" --arg broker "$broker" '[
    {namespace: "legion", name: "default"}, {namespace: "legion", name: "worker", gsa: $worker},
    {namespace: "agent-sessions", name: "agent-session"}, {namespace: "legion-abc123-sessions", name: "default"},
    {namespace: "kube-system", name: "generic-garbage-collector"}, {namespace: "envoy-operator", name: "envoy-operator", gsa: $gsa},
    {namespace: "secrets-broker", name: "secrets-broker", gsa: $broker}]' >"$world/clusters/operator-cluster/serviceaccounts.json"
  echo '[]' >"$world/clusters/operator-cluster/grants.json"
  local user
  user="$(user_subject "$gsa")"
  subject_grant operator-cluster "$user" create "" serviceaccounts token envoy-operator envoy-operator
  subject_grant operator-cluster "$user" create "" pods "" envoy-operator ""
  subject_grant operator-cluster "$user" create batch jobs "" envoy-operator ""

  local owner_perms=("${container_admin[@]}" iam.serviceAccounts.getAccessToken iam.serviceAccounts.getOpenIdToken
    iam.serviceAccounts.signJwt iam.serviceAccounts.signBlob iam.serviceAccounts.actAs iam.serviceAccounts.implicitDelegation
    iam.serviceAccountKeys.create cloudsql.users.create cloudsql.users.update secretmanager.versions.access storage.objects.get
    gkehub.memberships.create gkehub.memberships.update resourcemanager.projects.setIamPolicy resourcemanager.folders.setIamPolicy
    resourcemanager.organizations.setIamPolicy iam.serviceAccounts.setIamPolicy secretmanager.secrets.setIamPolicy iam.roles.update
    deploymentmanager.deployments.create deploymentmanager.deployments.update)
  local base_roles=(
    roles/container.admin: "${container_admin[@]}"
    roles/owner: "${owner_perms[@]}"
    roles/iam.serviceAccountTokenCreator: iam.serviceAccounts.get iam.serviceAccounts.getAccessToken iam.serviceAccounts.getOpenIdToken
      iam.serviceAccounts.implicitDelegation iam.serviceAccounts.list iam.serviceAccounts.signBlob iam.serviceAccounts.signJwt
      resourcemanager.projects.get resourcemanager.projects.list
    roles/iam.serviceAccountKeyAdmin: iam.serviceAccountKeys.create iam.serviceAccountKeys.delete iam.serviceAccountKeys.disable
      iam.serviceAccountKeys.enable iam.serviceAccountKeys.get iam.serviceAccountKeys.list iam.serviceAccounts.get iam.serviceAccounts.list
      resourcemanager.projects.get resourcemanager.projects.list
    roles/iam.serviceAccountUser: iam.serviceAccounts.actAs iam.serviceAccounts.get iam.serviceAccounts.list resourcemanager.projects.get
      resourcemanager.projects.list
    roles/iam.workloadIdentityUser: iam.serviceAccounts.get iam.serviceAccounts.getAccessToken iam.serviceAccounts.getOpenIdToken
      iam.serviceAccounts.list
    roles/cloudsql.admin: cloudsql.instances.get cloudsql.users.create cloudsql.users.delete cloudsql.users.get cloudsql.users.list
      cloudsql.users.update resourcemanager.projects.get
    roles/secretmanager.secretAccessor: resourcemanager.projects.get resourcemanager.projects.list secretmanager.versions.access
    roles/storage.objectViewer: resourcemanager.projects.get resourcemanager.projects.list storage.objects.get storage.objects.list
    roles/container.serviceAgent: container.pods.create container.pods.update container.serviceAccounts.createToken container.secrets.get
    roles/viewer: container.pods.get resourcemanager.projects.get storage.objects.list
    roles/deploymentmanager.editor: deploymentmanager.deployments.cancelPreview deploymentmanager.deployments.create
      deploymentmanager.deployments.delete deploymentmanager.deployments.get deploymentmanager.deployments.list
      deploymentmanager.deployments.stop deploymentmanager.deployments.update resourcemanager.projects.get
    roles/gkehub.admin: gkehub.features.create gkehub.features.update gkehub.memberships.create gkehub.memberships.delete
      gkehub.memberships.get gkehub.memberships.list gkehub.memberships.update gkehub.membershipbindings.create
      gkehub.membershipbindings.update gkehub.namespaces.create gkehub.namespaces.update gkehub.rbacrolebindings.create
      gkehub.rbacrolebindings.update gkehub.scopes.create gkehub.scopes.list gkehub.scopes.setIamPolicy gkehub.scopes.update
      resourcemanager.projects.get
    roles/resourcemanager.projectIamAdmin: resourcemanager.projects.get resourcemanager.projects.getIamPolicy
      resourcemanager.projects.setIamPolicy
    roles/resourcemanager.folderIamAdmin: resourcemanager.folders.get resourcemanager.folders.getIamPolicy
      resourcemanager.folders.setIamPolicy
    roles/resourcemanager.organizationAdmin: resourcemanager.organizations.get resourcemanager.organizations.getIamPolicy
      resourcemanager.organizations.setIamPolicy
    roles/iam.serviceAccountAdmin: iam.serviceAccounts.create iam.serviceAccounts.get iam.serviceAccounts.getIamPolicy
      iam.serviceAccounts.setIamPolicy
    roles/secretmanager.admin: secretmanager.secrets.get secretmanager.secrets.getIamPolicy secretmanager.secrets.setIamPolicy
      secretmanager.versions.access
    roles/iam.roleAdmin: iam.roles.create iam.roles.get iam.roles.list iam.roles.update
  )
  edit_roles 'reduce $ARGS.positional[] as $w ({table: {}};
      if $w | endswith(":") then .role = $w[:-1] | .table[.role] = [] else .table[.role] += [$w] end)
    | .table' --args "${base_roles[@]}"

  echo '[]' >"$world/iam.json"
  jq -n '{"group:cluster-admins@example.com": ["user:admin@example.com"]}' >"$world/groups.json"
  iam "$org_res" roles/owner user:owner@example.com
  iam "$project_res" roles/container.admin group:cluster-admins@example.com
  iam "$project_res" roles/container.serviceAgent "serviceAccount:service-$number@container-engine-robot.iam.gserviceaccount.com"
  iam "$project_res" roles/cloudsql.admin user:dba@example.com
  iam "$project_res" roles/viewer "serviceAccount:$ci_gsa"
  iam "$gsa_res" roles/iam.workloadIdentityUser "$wi_member"
  iam "$gsa_res" roles/iam.serviceAccountTokenCreator "serviceAccount:$broker"
  iam "$control_gsa_res" roles/iam.workloadIdentityUser "$control_wi_member"
  iam "$broker_res" roles/iam.workloadIdentityUser "$broker_wi_member"
  iam "$signing_res" roles/secretmanager.secretAccessor "serviceAccount:$gsa"
  iam "$bucket_res" roles/storage.objectViewer user:admin@example.com

  local name admin
  for name in ENVOY_OPERATOR ENVOY_OPERATOR_CONTROL; do
    admin=""
    [ "$name" = ENVOY_OPERATOR_CONTROL ] || admin=true
    jq -n --arg name "$name" --arg admin "$admin" --arg slug "agent-secrets-$(printf '%s' "$name" | tr 'A-Z_' 'a-z-')" '{
      name: $name, store: "GCP Secret Manager project 123456789012", secret_name: "projects/123456789012/secrets/\($slug)",
      owner: "owner@example.com", tier: "human", type: "google-service-account", github_owners: "",
      requesters: "owner@example.com", scopes: "", admin: $admin, max_grant: "1h", default_grant: "", has_value: true,
      created: "2026-11-17T12:00:00Z", last_changed: "2026-11-17T12:00:00Z", versions: {"1": ["ENABLED"]}}' >"$world/secrets/$name.json"
  done

  jq -n --arg gsa "$gsa" '{apiVersion: "v1", kind: "List", items: [
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "Role", metadata: {name: "envoy-operator-runtime", namespace: "envoy-operator"},
     rules: [{apiGroups: [""], resources: ["serviceaccounts/token"], resourceNames: ["envoy-operator"], verbs: ["create"]},
             {apiGroups: [""], resources: ["pods"], verbs: ["create"]}, {apiGroups: ["batch"], resources: ["jobs"], verbs: ["create"]}]},
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "RoleBinding", metadata: {name: "envoy-operator-runtime", namespace: "envoy-operator"},
     roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "Role", name: "envoy-operator-runtime"},
     subjects: [{apiGroup: "rbac.authorization.k8s.io", kind: "User", name: $gsa}]},
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRoleBinding", metadata: {name: "everyone-views"},
     roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "ClusterRole", name: "view"},
     subjects: [{apiGroup: "rbac.authorization.k8s.io", kind: "Group", name: "system:authenticated"}]},
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "Role", metadata: {name: "sessions", namespace: "legion"},
     rules: [{apiGroups: [""], resources: ["pods", "pods/exec"], verbs: ["create", "delete"]}]},
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "RoleBinding", metadata: {name: "sessions", namespace: "legion"},
     roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "Role", name: "sessions"},
     subjects: [{kind: "ServiceAccount", name: "worker", namespace: "legion"}]}]}' >"$world/render.json"
  jq -n --arg p "$project" --arg gsa "$gsa" --arg broker "$broker" --arg wi "$wi_member" --arg ci "$ci_gsa" '
    def step($name; $type; $inputs): {op: "same", urn: "urn:pulumi:example::iam::\($type)::\($name)", provider: "example-provider",
                                      newState: {urn: "urn:pulumi:example::iam::\($type)::\($name)", custom: true, type: $type, inputs: $inputs}};
    {steps: [
      step("admin-container"; "gcp:projects/iAMMember:IAMMember"; {project: $p, role: "roles/container.admin", member: "user:admin@example.com"}),
      step("admins-container"; "gcp:projects/iAMMember:IAMMember"; {project: $p, role: "roles/container.admin", member: "group:cluster-admins@example.com"}),
      step("operator-workload"; "gcp:serviceaccount/iAMMember:IAMMember";
           {serviceAccountId: "projects/\($p)/serviceAccounts/\($gsa)", role: "roles/iam.workloadIdentityUser", member: $wi}),
      step("broker-mints-operator"; "gcp:serviceaccount/iAMMember:IAMMember";
           {serviceAccountId: "projects/\($p)/serviceAccounts/\($gsa)", role: "roles/iam.serviceAccountTokenCreator", member: "serviceAccount:\($broker)"}),
      step("operator-reads-signing-key"; "gcp:secretmanager/secretIamMember:SecretIamMember";
           {project: $p, secretId: "projects/\($p)/secrets/hold-signing-example", role: "roles/secretmanager.secretAccessor", member: "serviceAccount:\($gsa)"}),
      step("ci-uses-a-key"; "gcp:kms/cryptoKeyIAMMember:CryptoKeyIAMMember";
           {cryptoKeyId: "projects/\($p)/locations/global/keyRings/example/cryptoKeys/example", role: "roles/cloudkms.cryptoKeyEncrypterDecrypter", member: "serviceAccount:\($ci)"}),
      {op: "delete", urn: "urn:pulumi:example::iam::gcp:projects/iAMMember:IAMMember::gone", provider: "example-provider",
       oldState: {type: "gcp:projects/iAMMember:IAMMember", inputs: {project: $p, role: "roles/owner", member: "serviceAccount:\($ci)"}}}
    ]}' >"$world/preview.json"
}
readonly base="$temporary_dir/base"
build_world
mv "$world" "$base"
base_world() {
  rm -rf "$world"
  cp -a "$base" "$world"
}
world_once() {
  local built="$temporary_dir/$1" building="$temporary_dir/$1.$BASHPID"
  if [ ! -d "$built" ]; then
    world="$building" "$2"
    mv -T "$building" "$built" 2>/dev/null || rm -rf "$building"
  fi
  rm -rf "$world"
  cp -a "$built" "$world"
}
uid_world() { world_once uid-world uid_world_build; }
uid_world_build() {
  base_world
  sa_uid operator-cluster secrets-broker secrets-broker "$broker_uid"
}
uid_unknown() {
  printf '%s\n' "UNKNOWN $1: $2, and whether $3 names the broker's ServiceAccount secrets-broker/secrets-broker by its UID cannot be told: $4"
}
readonly uid_refused="the UID of secrets-broker/secrets-broker is not read: the API server refused the list of ServiceAccounts named secrets-broker in secrets-broker (it needs list on serviceaccounts, container.serviceAccounts.list on GKE): Error from server (Forbidden): serviceaccounts is forbidden: User \"reader@example-project.iam.gserviceaccount.com\" cannot list resource \"serviceaccounts\" in API group \"\" at the cluster scope: requires one of [\"container.serviceAccounts.list\"] permission(s)."
preview_step() {
  edit "$world/preview.json" '.steps += [{op: "same", urn: "urn:pulumi:example::iam::\($t)::\($n)", provider: "example-provider",
    newState: {urn: "urn:pulumi:example::iam::\($t)::\($n)", custom: true, type: $t, inputs: $i}}]' --arg n "$1" --arg t "$2" --argjson i "$3"
}
broker_member_step() {
  preview_step "$1" gcp:serviceaccount/iAMMember:IAMMember \
    "$(jq -nc --arg sa "projects/$project/serviceAccounts/$broker" --arg m "$2" '{serviceAccountId: $sa, role: "roles/iam.workloadIdentityUser", member: $m}')"
}
# shellcheck disable=SC2034 # the row files read them
{
  uid_N="$broker_wi_member"
  uid_U="$(uid_member "$broker_uid")"
  uid_U2="$(uid_member "$other_uid")"
  uid_broker_step="live: minters of the broker account $broker"
  uid_gsa_step="live: minters of $gsa"
  uid_signing_step="live: hold writers: the signing key hold-signing-example"
  uid_pair_note="the broker's ServiceAccount secrets-broker/secrets-broker is allowed as"
  uid_neither="UNKNOWN $uid_broker_step: the analysis lists neither $uid_N nor $uid_U, one of which holds a permission on it by design, so it cannot be read as complete"
  uid_number_reason="the number of the pool project $project is not read: gcloud projects describe $project gave no number (it needs resourcemanager.projects.get)"
  uid_signing_unknown="UNKNOWN $uid_signing_step: the project number, which the key's resource name holds, is unknown: gcloud projects describe $project was refused (it needs resourcemanager.projects.get): ERROR: (gcloud.projects.describe) PERMISSION_DENIED: Permission 'resourcemanager.projects.get' denied on resource '//cloudresourcemanager.googleapis.com/projects/$project' (or it may not exist)."
}
uid_b() { printf '%s\n' "iam.serviceAccounts.getAccessToken, iam.serviceAccounts.getOpenIdToken on $broker_res through roles/iam.workloadIdentityUser, granted at $broker_res"; }
uid_g() {
  printf '%s\n' "iam.serviceAccounts.getAccessToken, iam.serviceAccounts.getOpenIdToken, iam.serviceAccounts.signJwt, iam.serviceAccounts.signBlob, iam.serviceAccounts.implicitDelegation on $gsa_res: $1 -> impersonates serviceAccount:$broker (roles/iam.workloadIdentityUser) -> roles/iam.serviceAccountTokenCreator, granted at $gsa_res"
}
uid_k() {
  printf '%s\n' "secretmanager.versions.access on $signing_res: $1 -> impersonates serviceAccount:$broker (roles/iam.workloadIdentityUser) -> impersonates serviceAccount:$gsa (roles/iam.serviceAccountTokenCreator) -> roles/secretmanager.secretAccessor, granted at $signing_res"
}
uid_bgk() { printf '%s\n' "FINDING $1: $(uid_b)" "FINDING $1: $(uid_g "$1")" "FINDING $1: $(uid_k "$1")"; }
uid_workload() {
  unbind "$broker_res" roles/iam.workloadIdentityUser
  [ "$#" -eq 0 ] || iam "$broker_res" roles/iam.workloadIdentityUser "$@"
}
uid_pass() {
  awk -v p="PASS $1: " -v t="$2" 'index($0, p) == 1 && index($0, t) > 0 { found = 1 } END { exit !found }' <<<"$output" ||
    fail "$3: no line 'PASS $1: …' holding '$2'"
}

uid_follow_world() { world_once uid-follow-world uid_follow_world_build; }
uid_follow_world_build() {
  base_world
  grade_member
  cluster_admin grade-cluster "$(user_subject "$grade_ci")"
  add_sa operator-cluster ci runner
  sa_uid operator-cluster ci runner "$ci_uid"
  subject_grant operator-cluster "$(sa_subject legion worker)" create "" pods "" ci ""
}
uid_become() { printf '%s\n' ", so it can become system:serviceaccount:$1, which can act as $grade_ci through Workload Identity${2:+ on cluster $2}"; }
# shellcheck disable=SC2034 # the row files read them
{
  uid_ci_name="serviceAccount:$project.svc.id.goog[ci/runner]"
  uid_grade_cluster="example-grade/us-east1/grade-cluster"
  uid_wf="FINDING system:serviceaccount:legion:worker: create pods in ci$(uid_become ci:runner)"
}
uid_follow_member() {
  case "$1" in
    va-name | vc-name | vd-name | ve-name) printf '%s\n' "$uid_ci_name" ;;
    va-uid | vc-uid | ve-uid) uid_member "$ci_uid" ;;
    vc-uid2) uid_member "$ci_uid2" ;;
    vd-uid) uid_member "$unlisted_uid" ;;
    vd-numeric) uid_member 1e3 ;;
    vf-pool) uid_member "$ci_uid" other-project.svc.id.goog ;;
    vf-number) uid_member "$ci_uid" "" 999999999999 ;;
    vf-name) printf '%s\n' "serviceAccount:other-project.svc.id.goog[ci/runner]" ;;
    un-name) printf '%s\n' "$uid_N" ;;
    un-uid) printf '%s\n' "$uid_U" ;;
  esac
}
uid_follow_run() {
  case "$1" in
    un-*)
      uid_world
      grade_member
      cluster_admin grade-cluster "$(user_subject "$grade_ci")"
      subject_grant operator-cluster "$(sa_subject legion worker)" create "" pods "" secrets-broker ""
      ;;
    *) uid_follow_world ;;
  esac
  case "$1" in
    vc-*)
      add_cluster other-cluster us-east1
      add_sa other-cluster ci runner
      sa_uid other-cluster ci runner "$ci_uid2"
      subject_grant other-cluster "$(sa_subject apps deployer)" create "" pods "" ci ""
      ;;
    vd-numeric) sa_uid operator-cluster ci runner 1000 ;;
    ve-*)
      : >"$world/refuse-project-describe"
      unbind "$project_res" roles/container.serviceAgent
      ;;
  esac
  iam "$grade_ci_res" roles/iam.workloadIdentityUser "$(uid_follow_member "$1")"
  run
  printf '%s\n' "$status" >"$temporary_dir/uid-follow-$1.status"
  printf '%s\n' "$output" >"$temporary_dir/uid-follow-$1.out"
}
uid_follow_load() { status="$(<"$temporary_dir/uid-follow-$1.status")" output="$(<"$temporary_dir/uid-follow-$1.out")"; }
# shellcheck disable=SC2034 # UID_TWIN is for the row files, which read it
uid_twin() {
  local control="$1" a="$2" b="$3" line end
  local -A ended=()
  shift 3
  UID_TWIN=()
  while IFS= read -r line; do
    for end in "$@"; do
      if [[ "$line" == *"$end" ]]; then
        ended[$end]=1
        continue 2
      fi
    done
    UID_TWIN+=("${line//"$a"/"$b"}")
  done < <(grep -E '^(FINDING|UNKNOWN|ALLOWANCE) ' "$temporary_dir/uid-follow-$control.out" || true)
  for end in "$@"; do
    [ -n "${ended[$end]:-}" ] || fail "the control $control printed no line ending '$end'"
  done
}


full_args() {
  printf '%s\n' --project "$project" --cluster operator-cluster --gsa "$gsa" \
    --agent-namespace legion --agent-namespace agent-sessions --agent-namespace 'legion-*-sessions' \
    --broker-account "$broker" --broker-workload secrets-broker/secrets-broker \
    --sql-instance example-instance --db-secret example-db/broker-db-login --broker-state gs://example-state/broker \
    --signing-secret hold-signing-example \
    --rbac-render "$world/render.json" --iam-preview "$world/preview.json"
}
output=""
status=0
run() {
  local args
  mapfile -t args < <(full_args)
  run_only "${args[@]}" "$@"
}
args_without() {
  local args drop i keep=()
  mapfile -t args < <(full_args)
  for ((i = 0; i < ${#args[@]}; i++)); do
    for drop in "$@"; do
      if [ "${args[$i]}" = "$drop" ]; then
        i=$((i + 1))
        continue 2
      fi
    done
    keep+=("${args[$i]}")
  done
  printf '%s\n' "${keep[@]}"
}
run_only() {
  status=0
  output="$(env PATH="$fake_bin:$PATH" OPERATOR_MINTERS_WORLD="$world" TMPDIR="$temporary_dir" bash "${run_script:-$check}" "$@" 2>&1)" || status=$?
}
plant() {
  local text
  text="$(<"$1")"
  [ "$(grep -cF -- "$2" "$1")" -eq 1 ] || fail "the plant's line is not in $(basename "$1") once: $2"
  printf '%s\n' "${text/"$2"/"$3"}" >"$1"
}
fail() {
  echo "FAIL: $*" >&2
  printf 'the check printed (exit %s):\n%s\n' "$status" "$output" >&2
  exit 1
}
has_line() {
  if [[ $1 == *$'\n'* || $1 == *[![:ascii:]]* ]]; then
    grep -qxF -- "$1" <<<"$output"
  else
    [[ $'\n'$output$'\n' == *$'\n'"$1"$'\n'* ]]
  fi
}
has_prefix() {
  if [[ $1 == *$'\n'* || $1 == *[![:ascii:]]* ]]; then
    grep -qF -- "$1" <<<"$output"
  else
    [[ $output == *"$1"* ]]
  fi
}
count_prefix() {
  if [[ -z $1 || $1 == *$'\n'* || $1 == *[![:ascii:]]* || $1 == *[]*.^\$\\[]* ]]; then
    grep -c "^$1" <<<"$output" || true
  else
    local all=$'\n'"$output" rest
    rest=${all//$'\n'"$1"/$'\n'}
    printf '%s\n' "$(((${#all} - ${#rest}) / ${#1}))"
  fi
}
want_status() { [ "$status" -eq "$1" ] || fail "$2: exit $status, want $1"; }
want_line() { has_line "$1" || fail "$2: no line '$1'"; }
want_text() { has_prefix "$1" || fail "$2: no line holding '$1'"; }
want_line_with() {
  line_prefix="$1" line_suffix="$2" awk '
    BEGIN { prefix = ENVIRON["line_prefix"]; suffix = ENVIRON["line_suffix"] }
    index($0, prefix) == 1 && substr($0, length($0) - length(suffix) + 1) == suffix { found = 1; exit }
    END { exit !found }' <<<"$output" ||
    fail "$3: no line starting '$1' and ending '$2'"
}
want_lines() {
  local what="$1" kinds="$2" got want missing beside
  shift 2
  got="$(awk -v kinds=" $kinds " 'index(kinds, " " $1 " ") > 0' <<<"$output" | LC_ALL=C sort)"
  want="$(if [ "$#" -gt 0 ]; then printf '%s\n' "$@" | LC_ALL=C sort; fi)"
  missing="$(LC_ALL=C comm -13 <(printf '%s\n' "$got") <(printf '%s\n' "$want") | sed '/^$/d')"
  beside="$(LC_ALL=C comm -23 <(printf '%s\n' "$got") <(printf '%s\n' "$want") | sed '/^$/d')"
  [ -z "$missing$beside" ] || fail "$what: its $kinds lines are not the ones wanted; missing: ${missing//$'\n'/ | }; beside them: ${beside//$'\n'/ | }"
}
want_step_unknown() {
  want_status 2 "$3"
  want_text "UNKNOWN live: $1: $2" "$3"
  has_prefix "operator-token-minters: no finding, " ||
    fail "$3: the run did not reach its end with no finding; its last line is '$(tail -n 1 <<<"$output")'"
  ! has_prefix "PASS live: $1: " || fail "$3: the step $1 passed"
}
want_rbac_unknown() { want_step_unknown "RBAC on operator-cluster" "$1" "$2"; }
OWN_FINDINGS=()
plant_rights() {
  local cluster="$1" ns="$2" suffix="$3" entry verb group resource sub gns name i=0
  shift 3
  for entry in "$@"; do
    i=$((i + 1))
    IFS='|' read -r verb group resource sub gns name <<<"${entry%%=*}"
    add_sa "$cluster" "$ns" "right-$i"
    subject_grant "$cluster" "$(sa_subject "$ns" "right-$i")" "$verb" "$group" "$resource" "$sub" "$gns" "$name"
    OWN_FINDINGS+=("system:serviceaccount:$ns:right-$i"$'\t'"${entry#*=}$suffix")
  done
}
plant_permissions() {
  local attached="$1" member="$2" permission only
  shift 2
  for permission in "$@"; do
    only="projects/$project/roles/only.$permission"
    edit_roles 'if has($r) then error("the role \($r) is already in roles.json") else . + {($r): $ARGS.positional} end' \
      --arg r "$only" --args "$permission"
    iam "$attached" "$only" "$member"
    OWN_FINDINGS+=("$member"$'\t'"$permission on $attached through $only, granted at $attached")
  done
}
planted_problems() {
  local planted="$temporary_dir/planted-${world##*/}.tsv"
  printf '%s\n' "${OWN_FINDINGS[@]}" >"$planted"
  awk -F'\t' -v mode="$1" '
    FNR == NR { want[$0] = 1; planted[$1] = 1; owned[$2] = 1; split($2, w, " "); stem[$1 "\t" w[1] " " w[2]] = 1; next }
    /^FINDING / {
      line = substr($0, 9); at = index(line, ": ")
      if (!at) next
      who = substr(line, 1, at - 1); right = substr(line, at + 2)
      if ((who "\t" right) in want) { seen[who "\t" right] = 1; next }
      if (who in planted) {
        split(right, w, " ")
        if (mode != "lines" && (right in owned || !((who "\t" w[1] " " w[2]) in stem))) print "misread: " $0
      } else if (mode == "only") print "unplanted: " $0
    }
    END { for (k in want) if (!(k in seen)) { sub(/\t/, ": ", k); print "missing: FINDING " k } }' "$planted" - <<<"$output"
}
want_own_principals() {
  local entry principal
  local -A seen=()
  for entry in "${OWN_FINDINGS[@]}"; do
    principal="${entry%%$'\t'*}"
    [ -z "${seen["p$principal"]:-}" ] || fail "$1: two entries of OWN_FINDINGS share the principal $principal"
    seen["p$principal"]=1
  done
}
want_planted() {
  local problems last first moved
  problems="$(planted_problems "$2")"
  [ -z "$problems" ] || fail "$1: ${problems//$'\n'/; }"
  want_status 1 "$1"
  first="${OWN_FINDINGS[0]%%$'\t'*}" last="${OWN_FINDINGS[-1]}"
  if [ "$2" != lines ] && [ "$first" != "${last%%$'\t'*}" ]; then
    moved="${output/$'\n'"FINDING ${last/$'\t'/: }"$'\n'/$'\n'"FINDING $first: ${last#*$'\t'}"$'\n'}"
    [ "$moved" != "$output" ] || fail "$1: the control could not move the line 'FINDING ${last/$'\t'/: }'"
    problems="$(output="$moved" planted_problems "$2")"
    [[ "$problems" == *"misread: FINDING $first: ${last#*$'\t'}"* && "$problems" == *"missing: FINDING ${last/$'\t'/: }"* ]] ||
      fail "$1: the control, the finding of ${last%%$'\t'*} moved onto $first, read as: ${problems:-nothing}"
  fi
  OWN_FINDINGS=()
}
new_container_rows() {
  base_world
  plant_permissions "$project_res" "serviceAccount:$worker_gsa" "$@"
  run
  want_planted "$* held by $worker_gsa, each through a role of its own" lines
  [ "$(count_prefix 'UNKNOWN ')" -eq 0 ] || fail "$* held by $worker_gsa: an UNKNOWN beside the findings"
}
recorded_differ() {
  local last="${output##*$'\n'}" findings unknowns printed_findings printed_unknowns
  local exit1='^operator-token-minters: ([1-9][0-9]*) finding\(s\), (0|[1-9][0-9]*) unknown: exit 1$'
  local exit2='^operator-token-minters: no finding, ([1-9][0-9]*) unknown: exit 2$'
  if [[ $last =~ $exit1 ]]; then
    findings="${BASH_REMATCH[1]}" unknowns="${BASH_REMATCH[2]}"
  elif [[ $last =~ $exit2 ]]; then
    findings=0 unknowns="${BASH_REMATCH[1]}"
  elif [ "$last" = "operator-token-minters: no finding and nothing unknown: exit 0" ]; then
    findings=0 unknowns=0
  else
    printf "the run did not reach the exit block; its last line is '%s'\n" "$last"
    return 0
  fi
  printed_findings="$(count_prefix 'FINDING ')"
  printed_unknowns="$(count_prefix 'UNKNOWN ')"
  if [ "$findings" -ne "$printed_findings" ] || [ "$unknowns" -ne "$printed_unknowns" ]; then
    printf 'the last line counts %s finding(s) and %s unknown; the run printed %s FINDING and %s UNKNOWN lines\n' \
      "$findings" "$unknowns" "$printed_findings" "$printed_unknowns"
  fi
}
want_recorded() {
  local differ
  differ="$(recorded_differ)"
  [ -z "$differ" ] || fail "$1: $differ"
}
# shared audits one world that holds the facts of several items, each on an account, a cluster or a list
# of its own. PLANT ITEM puts an item's facts in the world and names what the audit prints for them:
# wants a whole line, wants_start the start of a line, wants_with its start and its end, wants_unread the
# start of a STEP's UNKNOWN with no PASS of that step, owns the start of further lines, and prints_nothing
# that the item has no line. An item that names none of them fails. Every FINDING and UNKNOWN line has to
# be exactly one item's, so no item passes on another's. A check that judges a cluster by another's answer
# prints the wanted lines where both hold the same fact. So two clusters of one world hold the same fact
# only where its line prints a value that one of them alone has, or where a third cluster without the fact
# has to pass in the same audit.
# shared_args are further flags for the next shared run; fence_shared is shared in the fence's world.
claims=()
shared_args=()
wants() { claims+=("$item"$'\t'line$'\t'"$1"); }
wants_start() { claims+=("$item"$'\t'start$'\t'"$1"); }
wants_unread() { claims+=("$item"$'\t'unread$'\t'"UNKNOWN live: $1: $2"); }
wants_with() { claims+=("$item"$'\t'with$'\t'"$1"$'\x1f'"$2"); }
owns() { claims+=("$item"$'\t'owns$'\t'"$1"); }
prints_nothing() { claims+=("$item"$'\t'nothing$'\t'); }
shared() {
  local want="$1" what="$2" plant="$3" item
  shift 3
  claims=()
  "${shared_world:-base_world}"
  for item in "$@"; do
    "$plant" "$item"
    [[ $'\n'"$(printf '%s\n' "${claims[@]}")" == *$'\n'"$item"$'\t'* ]] || fail "$what: the item $item names no line, and does not say that it prints none"
  done
  "${shared_run:-run}" "${shared_args[@]}"
  shared_args=()
  want_status "$want" "$what ($*)"
  want_recorded "$what ($*)"
  want_claims "$what"
}
fence_shared() {
  shared_world=fence_world shared_run=fence_run shared "$@"
  want_fence_credits "$2"
}
# holds gives an item's rights, each as in plant_rights, to its own ServiceAccount NAMESPACE/ITEM on
# CLUSTER; finds then wants that account's finding for each line.
holds() {
  local cluster="$1" ns="$2" right verb group resource sub gns name
  shift 2
  need_cluster "$cluster"
  add_sa "$cluster" "$ns" "$item"
  for right in "$@"; do
    IFS='|' read -r verb group resource sub gns name <<<"$right"
    subject_grant "$cluster" "$(sa_subject "$ns" "$item")" "$verb" "$group" "$resource" "$sub" "$gns" "$name"
  done
  holder="system:serviceaccount:$ns:$item" holder_at="${cluster_suffix[$cluster]}"
}
finds_with() { wants_with "FINDING $holder: $1" "$2$holder_at"; }
finds() {
  local line
  for line in "$@"; do wants "FINDING $holder: $line$holder_at"; done
}
# item_gsa names an item's own Google service account ITEM@, of PROJECT where one is given, as finds'
# holder; alone gives that account each PERMISSION on RESOURCE through a role that grants it alone.
item_gsa() { holder="serviceAccount:$item@${1:-$project}.iam.gserviceaccount.com" holder_at=""; }
alone() {
  local entry
  plant_permissions "$1" "$holder" "${@:2}"
  for entry in "${OWN_FINDINGS[@]}"; do wants "FINDING ${entry/$'\t'/: }"; done
  OWN_FINDINGS=()
}
claim_holds() {
  case "$1" in
    line) [ "$3" = "$2" ] ;;
    with) [[ $3 == "${2%%$'\x1f'*}"* && $3 == *"${2#*$'\x1f'}" ]] ;;
    nothing) return 1 ;;
    *) [[ $3 == "$2"* ]] ;;
  esac
}
want_claims() {
  local claim item kind text line
  local -A owners
  for claim in "${claims[@]}"; do
    item="${claim%%$'\t'*}" text="${claim#*$'\t'}" kind="${claim#*$'\t'}"
    kind="${kind%%$'\t'*}" text="${text#*$'\t'}"
    case "$kind" in
      line) want_line "$text" "$1 ($item)" ;;
      start | unread) [[ $'\n'$output == *$'\n'"$text"* ]] || fail "$1 ($item): no line that starts with '$text'" ;;
      with) want_line_with "${text%%$'\x1f'*}" "${text#*$'\x1f'}" "$1 ($item)" ;;
    esac
    [ "$kind" != unread ] || [[ ! $text =~ ^UNKNOWN\ (live:\ [^:]+:\ ) ]] || ! has_prefix "PASS ${BASH_REMATCH[1]}" ||
      fail "$1 ($item): the step passed: PASS ${BASH_REMATCH[1]}"
  done
  while IFS= read -r line; do
    [[ $line == "FINDING "* || $line == "UNKNOWN "* ]] || continue
    owners=()
    for claim in "${claims[@]}"; do
      item="${claim%%$'\t'*}" text="${claim#*$'\t'}"
      ! claim_holds "${text%%$'\t'*}" "${text#*$'\t'}" "$line" || owners["$item"]=1
    done
    [ "${#owners[@]}" -eq 1 ] || fail "$1: the line of ${!owners[*]:-no item}, where it has to be one item's: $line"
  done <<<"$output"
}
rows=0
passed() {
  rows=$((rows + 1))
  echo "PASS: $1"
}
asked() {
  local id
  for id in "$@"; do
    [ -n "${OPERATOR_MINTERS_TEST_ROWS:-}" ] && [[ " $OPERATOR_MINTERS_TEST_ROWS " != *" $id "* ]] || return 0
  done
  return 1
}
# in_slice deals the rows, and the items of each matrix, to the parts of their file in turn.
in_slice() {
  dealt=$((dealt + 1))
  [ "$slice" = all ] || (((dealt - 1) % ${slice_counts[$part]} == slice - 1))
}
# row is one row, or the rows that share a run.
row() { matrix_row="" && asked "$@" && in_slice; }
# matrix is row for a row whose items are each judged alone, so another part can run some of them.
matrix() { matrix_row="$1" && asked "$1"; }
each() {
  local fn="$1" i=0 each_slots=$((slots < 8 ? slots : 8)) item finished rc failure
  local -A running=()
  local -a failed=()
  shift
  if [ -n "$matrix_row" ] && [ "$slice" != all ]; then
    local -a mine=()
    for item in "$@"; do
      ! in_slice || mine+=("$item")
    done
    set -- "${mine[@]}"
    echo "($matrix_row) part $slice of ${slice_counts[$part]} runs $fn on: ${*:-none}"
  fi
  while (( $# || ${#running[@]} )); do
    if (( $# && ${#running[@]} < each_slots )); then
      item=$1
      shift
      i=$((i + 1))
      (
        set -e
        world="$temporary_dir/world-$fn-$i" "$fn" "$item"
      ) >"$temporary_dir/$fn-$i.out" 2>&1 &
      running[$!]=$i
      continue
    fi
    rc=0
    finished=""
    if (( ${#running[@]} > 1 )); then
      wait -n -p finished "${!running[@]}" 2>/dev/null || rc=$?
    fi
    if [ -z "${finished:-}" ]; then
      for finished in "${!running[@]}"; do break; done
      rc=0
      wait "$finished" || rc=$?
    fi
    [ "$rc" -eq 0 ] || failed["${running[$finished]}"]=1
    unset "running[$finished]"
  done
  for failure in "${!failed[@]}"; do
    cat "$temporary_dir/$fn-$failure.out" >&2
  done
  [ "${#failed[@]}" -eq 0 ] || { echo "FAIL: ${#failed[@]} of the $i items of $fn failed" >&2; exit 1; }
}

cpus_first() { printf '%s\n' "${1%%[,-]*}"; }
cpus_one() { [[ $1 =~ ^[0-9]+$ ]]; }


now_ms() {
  local now
  now=$(date +%s%3N)
  [[ $now =~ ^[0-9]+$ ]] || now=$(($(date +%s) * 1000))
  printf '%s\n' "$now"
}
run_row_file() {
  local name="$1" started
  started=$(now_ms)
  set +e
  (
    set -e
    readonly passed_file="$test_root/rows-$name.passed"
    temporary_dir="$test_root/rows-$name"
    world="$temporary_dir/world"
    rows=0 dealt=0
    mkdir "$temporary_dir"
    # shellcheck source=/dev/null # operator-token-minters/test-rows-NAME.sh, one of row_files
    . "$script_dir/operator-token-minters/test-rows-$name.sh"
    echo "$rows" >"$passed_file"
  )
  echo "$?" >"$test_root/rows-$name.status"
  echo "$(($(now_ms) - started))" >"$test_root/rows-$name.ms"
}
running=0
for name in "${row_files[@]}"; do
  [ -z "$part" ] || [ "$name" = "$part" ] || continue
  if [ "$running" -ge "$slots" ]; then
    wait -n || true
    running=$((running - 1))
  fi
  if [ -n "$part" ]; then
    run_row_file "$name" &
  else
    run_row_file "$name" >"$test_root/rows-$name.out" 2>"$test_root/rows-$name.err" &
  fi
  running=$((running + 1))
done
wait

failed=()
for name in "${row_files[@]}"; do
  [ -z "$part" ] || [ "$name" = "$part" ] || continue
  if [ -z "$part" ]; then
    cat "$test_root/rows-$name.out"
    cat "$test_root/rows-$name.err" >&2
  fi
  exited="$(cat "$test_root/rows-$name.status" 2>/dev/null || echo none)"
  file_rows="$(cat "$test_root/rows-$name.passed" 2>/dev/null || true)"
  milliseconds="$(cat "$test_root/rows-$name.ms" 2>/dev/null || echo 0)"
  if [ "$exited" != 0 ] || [[ ! $file_rows =~ ^(0|[1-9][0-9]*)$ ]]; then
    failed+=("test-rows-$name.sh (exit $exited)")
    continue
  fi
  rows=$((rows + file_rows))
  echo "rows of test-rows-$name.sh: $file_rows passed, $((milliseconds / 1000)).$(((milliseconds % 1000) / 100)) s"
done
[ "${#failed[@]}" -eq 0 ] || { echo "FAIL: the rows of ${failed[*]} failed" >&2; exit 1; }
[ "$rows" -gt 0 ] || { echo "FAIL: OPERATOR_MINTERS_TEST_ROWS=${OPERATOR_MINTERS_TEST_ROWS:-} names no row" >&2; exit 1; }
echo "all $rows rows passed"
