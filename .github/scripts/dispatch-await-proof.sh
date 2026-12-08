#!/usr/bin/env bash
# Only the dispatch-await-proof workflow calls this isolated fixture driver.
set -euo pipefail

repo=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
module=$repo/packages/envoy/infra
fixture=$module/gcp/awaitproof
: "${PROOF_WORK:?the workflow must set PROOF_WORK under RUNNER_TEMP}"
: "${SDK_VERSION:?the workflow must select SDK_VERSION}"
: "${APP_UPDATE_DELAY_SECONDS:?the workflow must set APP_UPDATE_DELAY_SECONDS}"
: "${GITHUB_RUN_ID:?}"
: "${GITHUB_RUN_ATTEMPT:?}"
work=$PROOF_WORK
evidence=$work/evidence
cluster=dispatch-await-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT
stack=await-proof
sdk=github.com/pulumi/pulumi-kubernetes/sdk/v4

export KUBECONFIG=$work/kubeconfig
export PULUMI_HOME=$work/pulumi-home
export PULUMI_BACKEND_URL=file://$work/backend
export PULUMI_CONFIG_PASSPHRASE=test
export PULUMI_SKIP_UPDATE_CHECK=true
# Only the explicitly installed Kubernetes plugin may run. The module also lists
# cloud SDKs, but this program registers no cloud resource or cloud provider.
export PULUMI_DISABLE_AUTOMATIC_PLUGIN_ACQUISITION=true
export ENVOY_DISPATCH_AWAIT_PROOF=1
export PATH=$work/bin:$PATH

# An observation records errors as well as output; it never decides an Apply.
observe_command() {
  local file=$1 status=0
  shift
  "$@" >"$file" 2>&1 || status=$?
  printf '%s\n' "$status" >"$file.exit"
}

prepare() {
  case "$SDK_VERSION" in
    4.34.2|4.35.0) ;;
    *) printf 'SDK_VERSION must be 4.34.2 or 4.35.0\n' >&2; exit 2 ;;
  esac
  if [[ ! "$APP_UPDATE_DELAY_SECONDS" =~ ^[0-9][0-9]?[0-9]?$ ]] || (( 10#$APP_UPDATE_DELAY_SECONDS > 120 )); then
    printf 'APP_UPDATE_DELAY_SECONDS must be a whole number from 0 to 120\n' >&2
    exit 2
  fi
  mkdir -m 700 "$work"
  mkdir -p "$evidence" "$work/bin" "$work/image" "$PULUMI_HOME" "$work/backend"
  cd "$module"
  # This edits only the disposable CI checkout, not a committed dependency pin.
  go mod edit -require="$sdk@v$SDK_VERSION"
  go mod download "$sdk"
  go list -m -json "$sdk" >"$evidence/kubernetes-sdk.json"
  go list -m github.com/pulumi/pulumi/sdk/v3 >"$evidence/pulumi-sdk.txt"
  cp go.mod "$evidence/program-go.mod"
  go test -c -o "$fixture/dispatch-await-proof.test" ./gcp
  go version -m "$fixture/dispatch-await-proof.test" >"$evidence/program-build.txt"
  sha256sum "$fixture/dispatch-await-proof.test" >"$evidence/program-sha256.txt"
  CGO_ENABLED=0 go build -o "$work/image/fixture" "$fixture/image/main.go"
  cp "$fixture/kind.yaml" "$evidence/kind.yaml"
  printf 'revision=%s\nrequested_sdk=%s\napp_update_delay_seconds=%s\ncluster=%s\n' \
    "$GITHUB_SHA" "$SDK_VERSION" "$APP_UPDATE_DELAY_SECONDS" "$cluster" >"$evidence/inputs.txt"
  pulumi version >"$evidence/pulumi-cli.txt"
}

# kind imports a Docker archive's manifest, but a locally built Docker image has
# no registry repoDigest. Alias the actual imported manifest by that digest on
# every node, so the component's digest-only image input needs no registry.
image_reference() {
  local tag=$1 node=$2 name _media digest _rest
  while read -r name _media digest _rest; do
    if [[ "$name" == "$tag" ]]; then
      printf '%s@%s\n' "${tag%:*}" "$digest"
      return
    fi
  done < <(docker exec "$node" ctr --namespace k8s.io images list)
  printf 'kind did not import image %s on %s\n' "$tag" "$node" >&2
  return 1
}

create() {
  # shellcheck source=scripts/e2e/lib/kind-sandbox.sh
  . "$repo/scripts/e2e/lib/kind-sandbox.sh"
  kind_sandbox_install_kind "$work/bin"
  "$kind_bin" create cluster --name "$cluster" --kubeconfig "$KUBECONFIG" \
    --image "$kind_node_image" --config "$fixture/kind.yaml" --wait 180s
  "$kind_bin" version >"$evidence/kind-version.txt"
  printf '%s\n' "$kind_node_image" >"$evidence/kind-node-image.txt"
  # Use kubectl from the pinned node image, not the hosted runner's version.
  docker cp "$cluster-control-plane:/usr/bin/kubectl" "$work/bin/kubectl"
  chmod +x "$work/bin/kubectl"
  # The fixture owns the namespace before observers or Pulumi start.
  kubectl --kubeconfig "$KUBECONFIG" --context "kind-$cluster" create namespace dispatch-await-proof
  kubectl --kubeconfig "$KUBECONFIG" --context "kind-$cluster" version -o json >"$evidence/kubernetes-version.json"
  kubectl --kubeconfig "$KUBECONFIG" --context "kind-$cluster" get nodes -o json >"$evidence/nodes.json"
  local -a nodes
  "$kind_bin" get nodes --name "$cluster" >"$work/nodes.txt"
  mapfile -t nodes <"$work/nodes.txt"
  local target tag reference node
  for target in healthy never-ready proxy; do
    tag=example.invalid/dispatch-await-proof/$target:local
    "$kind_bin" load docker-image --name "$cluster" "$tag"
    reference=$(image_reference "$tag" "${nodes[0]}")
    for node in "${nodes[@]}"; do
      docker exec "$node" ctr --namespace k8s.io images tag --force "$tag" "$reference"
    done
    printf '%s\n' "$reference" >"$work/$target-image.txt"
    docker image inspect --format '{{.Id}}' "$tag" >"$evidence/$target-image-id.txt"
    printf '%s\n' "$reference" >"$evidence/$target-image-reference.txt"
  done
  pulumi plugin install resource kubernetes "$SDK_VERSION" --non-interactive
  pulumi plugin ls --json >"$evidence/installed-plugins.json"
  cd "$fixture"
  pulumi login "$PULUMI_BACKEND_URL" --non-interactive
  pulumi stack init "$stack" --secrets-provider passphrase --non-interactive
}

history_start() {
  local out=$evidence/history-$1
  mkdir -p "$out"
  observe_command "$out/setup.log" python3 "$fixture/observe.py" start \
    --directory "$out" --kubectl "$work/bin/kubectl" \
    --kubeconfig "$KUBECONFIG" --context "kind-$cluster"
}

history_stop() {
  local out=$evidence/history-$1
  mkdir -p "$out"
  observe_command "$out/cleanup.log" python3 "$fixture/observe.py" stop --directory "$out"
}

apply() {
  local phase=$1 image=$2 delay=$3 status
  cd "$fixture"
  date -u +%Y-%m-%dT%H:%M:%S.%NZ >"$evidence/$phase.started.txt"
  set +e
  pulumi up --stack "$stack" --yes --skip-preview --non-interactive --color never --diff \
    --config "dispatch-await-proof:envoyImage=$(cat "$work/$image-image.txt")" \
    --config "dispatch-await-proof:proxyImage=$(cat "$work/proxy-image.txt")" \
    --config "dispatch-await-proof:listenerImage=$(cat "$work/healthy-image.txt")" \
    --config "dispatch-await-proof:phase=$phase" \
    --config "dispatch-await-proof:appUpdateDelaySeconds=$delay" \
    2>&1 | tee "$evidence/$phase.log"
  status=${PIPESTATUS[0]}
  set -e
  printf '%s\n' "$status" >"$evidence/$phase.exit"
  date -u +%Y-%m-%dT%H:%M:%S.%NZ >"$evidence/$phase.finished.txt"
  # The workflow step has exactly pulumi up's status, including its failure.
  exit "$status"
}

observe() {
  local out=$evidence/$1 raw=$work/$1-stack.private.json
  mkdir -p "$out"
  cd "$fixture"
  observe_command "$out/objects.json" kubectl --kubeconfig "$KUBECONFIG" --context "kind-$cluster" \
    --namespace dispatch-await-proof get deployments,replicasets,pods --show-managed-fields=true -o json
  observe_command "$out/describe.txt" kubectl --kubeconfig "$KUBECONFIG" --context "kind-$cluster" \
    --namespace dispatch-await-proof describe deployments,replicasets,pods
  observe_command "$out/events.json" kubectl --kubeconfig "$KUBECONFIG" --context "kind-$cluster" \
    --namespace dispatch-await-proof get events -o json
  observe_command "$out/app-logs.txt" kubectl --kubeconfig "$KUBECONFIG" --context "kind-$cluster" \
    --namespace dispatch-await-proof logs --selector app=example-dispatch --all-containers=true --prefix=true --tail=100
  observe_command "$out/listener-logs.txt" kubectl --kubeconfig "$KUBECONFIG" --context "kind-$cluster" \
    --namespace dispatch-await-proof logs --selector app=example-dispatch-listener --all-containers=true --prefix=true --tail=100
  observe_command "$out/export.log" pulumi stack export --stack "$stack" --file "$raw" --non-interactive
  if [[ -f "$raw" ]]; then
    # Allowlist the metadata. Never upload raw stack state, kubeconfig, Secret data,
    # projected tokens, backend files or the Pulumi home.
    observe_command "$out/stack-metadata.json" jq '
      def container: {name, image, command, args, resources, securityContext,
        startupProbe, livenessProbe, readinessProbe};
      {version, deployment: {
        manifest: (.deployment.manifest | {time, version,
          plugins: [.plugins[]? | {name, type, version}]}),
        pendingOperations: [.deployment.pending_operations[]? |
          {type, urn: .resource.urn, resourceType: .resource.type}],
        resources: [.deployment.resources[] |
          if .type == "pulumi:providers:kubernetes" then
            {urn, type, id, version: .inputs.version,
              enableServerSideApply: .inputs.enableServerSideApply,
              enableConfigMapMutable: .inputs.enableConfigMapMutable}
          elif .type == "kubernetes:apps/v1:Deployment" then
            {urn, type, id, provider, customTimeouts,
              inputs: {metadata: .inputs.metadata, spec: (.inputs.spec |
                {replicas, strategy, minReadySeconds, selector, template: {
                  metadata: .template.metadata, spec: (.template.spec |
                    {affinity, topologySpreadConstraints, serviceAccountName,
                      containers: [.containers[] | container],
                      initContainers: [.initContainers[]? | container]})}})}}
          else {urn, type, provider} end]
      }}' "$raw"
    rm -f "$raw"
  fi
  # Logs and state describe what happened; no observation is a readiness gate.
  printf 'Observation saved to %s (not an Apply verdict).\n' "$out"
}

cleanup_pulumi() {
  local destroy_status=0 remove_status=0
  mkdir -p "$evidence"
  cd "$fixture"
  set +e
  pulumi destroy --stack "$stack" --yes --skip-preview --non-interactive --color never \
    2>&1 | tee "$evidence/destroy.log"
  destroy_status=${PIPESTATUS[0]}
  pulumi stack rm "$stack" --yes --force --non-interactive \
    2>&1 | tee "$evidence/stack-remove.log"
  remove_status=${PIPESTATUS[0]}
  set -e
  printf '%s\n' "$destroy_status" >"$evidence/destroy.exit"
  printf '%s\n' "$remove_status" >"$evidence/stack-remove.exit"
  if (( destroy_status != 0 )); then
    return "$destroy_status"
  fi
  return "$remove_status"
}

cleanup_kind() {
  mkdir -p "$evidence"
  if [[ -x "$work/bin/kind" ]]; then
    local status
    set +e
    "$work/bin/kind" delete cluster --name "$cluster" --kubeconfig "$KUBECONFIG" \
      2>&1 | tee "$evidence/kind-delete.log"
    status=${PIPESTATUS[0]}
    set -e
    printf '%s\n' "$status" >"$evidence/kind-delete.exit"
    return "$status"
  fi
  printf 'kind was not installed; cluster creation was not reached.\n' >"$evidence/kind-delete.log"
}

case "${1:-}" in
  prepare) prepare ;;
  create) create ;;
  start-history-healthy) history_start apply-1 ;;
  stop-history-healthy) history_stop apply-1 ;;
  start-history-never-ready) history_start apply-2 ;;
  stop-history-never-ready) history_stop apply-2 ;;
  start-history-healthy-control) history_start apply-3 ;;
  stop-history-healthy-control) history_stop apply-3 ;;
  cleanup-observers)
    history_stop apply-1
    history_stop apply-2
    history_stop apply-3
    ;;
  apply-healthy) apply apply-1 healthy 0 ;;
  apply-never-ready) apply apply-2 never-ready "$((10#$APP_UPDATE_DELAY_SECONDS))" ;;
  apply-healthy-control) apply apply-3 healthy 0 ;;
  observe-healthy) observe after-apply-1 ;;
  observe-never-ready) observe after-apply-2 ;;
  observe-healthy-control) observe after-apply-3 ;;
  cleanup-pulumi) cleanup_pulumi ;;
  cleanup-kind) cleanup_kind ;;
  cleanup-files)
    history_stop apply-1
    history_stop apply-2
    history_stop apply-3
    rm -f "$fixture/dispatch-await-proof.test" "$fixture/Pulumi.$stack.yaml"
    rm -rf "$work"
    ;;
  *) printf 'Unknown dispatch-await-proof subcommand: %s\n' "${1:-<none>}" >&2; exit 2 ;;
esac
