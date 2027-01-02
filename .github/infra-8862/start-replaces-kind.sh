#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
here=$root/.github/infra-8862
job=${1:?usage: start-replaces-kind.sh <arm>-<case>}
tested=${TESTED_SHA:?the commit of the change}
base=${BASE_SHA:?the commit of main without the change}
export TMPDIR=${TMPDIR:-${RUNNER_TEMP:?set TMPDIR to a scratch directory}}
evidence=${EVIDENCE_DIR:-$(mktemp -d "$TMPDIR/start-replaces-evidence.XXXXXXXX")}
mkdir -p "$evidence"

case $job in
  head-added | head-drift | head-floor | base-drift | base-floor | no-round-added) ;;
  any-round-drift | any-round-floor) ;;
  head-named | head-again | head-waits | base-named | base-again) ;;
  *)
    printf 'no job %s\n' "$job" >&2
    exit 2
    ;;
esac
arm=${job%-*} name=${job##*-}

# shellcheck source=/dev/null
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source=/dev/null
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source=/dev/null
. "$root/scripts/e2e/lib/kind-broker.sh"
# shellcheck source=/dev/null
. "$root/scripts/e2e/lib/nats-image.sh"
# shellcheck source=/dev/null
. "$root/scripts/e2e/lib/run-verdict.sh"

work=$(mktemp -d "$TMPDIR/start-replaces.XXXXXXXX")
cluster=legion-start-replaces-$$
pg=$cluster-pg nats=$cluster-nats driver=$cluster-driver
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037
account=legion-worker next_account=legion-worker-next
check=prerequisites
started=$SECONDS
export GOCACHE=$work/cache/go-build GOMODCACHE=$work/cache/go-mod GOFLAGS=-modcacherw
mkdir -p "$GOCACHE" "$GOMODCACHE"
note() { printf '   %s\n' "$*"; }
fail() {
  printf 'SETUP-FAIL %s: %s\n' "$check" "$*" >&2
  exit 1
}
begin() {
  check=$1
  printf '== %s\n' "$check"
}
cleanup() {
  local status=$?
  docker rm -f -v "$driver" "$nats" "$pg" >/dev/null 2>&1 || true
  kind_broker_logs "$evidence/fake-broker.log"
  kind_sandbox_teardown "$(run_status "$status")" "$evidence"
  rm -rf -- "$work"
  run_verdict "$status" "start-replaces $job: AS EXPECTED in $((SECONDS - started))s" \
    "start-replaces $job: NOT AS EXPECTED at $check after $((SECONDS - started))s"
}
trap cleanup EXIT

eval "$(declare -f kind_broker_lists | sed '1s/kind_broker_lists/kind_broker_first_lists/')"
kind_broker_lists() {
  kind_broker_first_lists
  local subject=system:serviceaccount:legion:$next_account
  kind_broker_pod_registrars="$kind_broker_pod_registrars $kind_broker_registrar=$subject"
  kind_broker_exchange_accounts="$kind_broker_exchange_accounts $subject=KIND=kind-proof-operator@example.com"
  kind_broker_services="$kind_broker_services $next_account=$subject"
  kind_broker_service_enrollers="$kind_broker_service_enrollers legion-daemon=$next_account"
}

begin prerequisites
[ "$(uname -s)-$(uname -m)" = Linux-x86_64 ] || fail 'amd64 Linux is required'
for tool in go git bun tar docker kubectl curl jq zstd openssl sha256sum sha512sum; do
  command -v "$tool" >/dev/null || fail "$tool is not installed"
done
declare -A images=()
image_of() {
  local revision=$1 named version build
  named=${SERVED_IMAGE:-}
  [ -n "$named" ] || named=$(kind_sandbox_worker_image "$revision") || fail "no worker image is published for $revision"
  docker pull "$named" >/dev/null
  version=$(docker run --rm --entrypoint /opt/legion/bin/legion "$named" version)
  IFS= read -r build <<<"$version"
  [[ $build == "legion "*" commit $revision" ]] || fail "$named must be built from $revision; it reports: $build"
  printf '%s %s\n%s\n' "$revision" "$named" "$version" >>"$evidence/worker-images.txt"
  images[$revision]=$named
}
revision=$tested
[ "$arm" != base ] || revision=$base
image_of "$revision"

begin drivers
tree() {
  local commit=$1 to=$2
  mkdir -p "$to"
  git -C "$root" cat-file -e "$commit^{commit}" 2>/dev/null || git -C "$root" fetch --depth 1 --no-tags origin "$commit"
  git -C "$root" archive "$commit" | tar -C "$to" -xf -
  cp "$root"/packages/daemon/internal/daemon/start_replaces_*_test.go "$to/packages/daemon/internal/daemon/"
}
build() {
  CGO_ENABLED=1 go -C "$1/packages/daemon" test -c -tags e2e,netgo,osusergo -ldflags '-linkmode external -extldflags "-static"' -o "$2" ./internal/daemon
  sha256sum "$2" | tee -a "$evidence/drivers.sha256"
}
tree "$revision" "$work/tree"
[[ $arm != *-round ]] || bun "$here/controls.ts" "$arm" "$work/tree"
mkdir -p "$work/plain"
git -C "$root" archive "$revision" packages/daemon | tar -C "$work/plain" -xf -
diff -ru "$work/plain/packages/daemon" "$work/tree/packages/daemon" >"$evidence/tree-against-$revision.diff" || true
rm -rf "$work/plain"
note "the daemon under test differs from $revision in: $(grep -aoE '^(Only in .*|\+\+\+ [^	]*)' "$evidence/tree-against-$revision.diff" | sed "s#$work/tree/##; s#$work/tree##" | tr '\n' ';')"
build "$work/tree" "$work/driver.test"

begin cluster
kind_sandbox_install_kind "$work"
kind_sandbox_create "$cluster" "$work"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
for named in "${images[@]}"; do kind_sandbox_load_image "$named"; done
kind_broker_start "$root" "$work" "${images[$revision]}"
kind_k -n legion create serviceaccount "$next_account" >/dev/null || fail "could not create $next_account"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
docker run -d --name "$pg" --network kind --cpus 2 --memory 2g --shm-size 1g --tmpfs /var/lib/postgresql \
  -e POSTGRES_PASSWORD=p "$pg_image" >/dev/null
docker run -d --name "$nats" --network kind --cpus 1 --memory 512m "$nats_image" -js -m 8222 >/dev/null
for _ in $(seq 1 60); do
  if docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null || fail 'Postgres did not become ready'
docker exec "$pg" createdb -U postgres proof

begin "$job"
mkdir -p "$evidence/home" "$evidence/tmp" "$evidence/case"
(umask 077 && printf 'LEGION_E2E_STORE_DSN=postgres://postgres:p@%s:5432/proof?sslmode=disable\n' "$pg" >"$work/driver.env")
{
  printf 'set -uo pipefail\n'
  printf 'export LEGION_E2E_STREAM_HOST=$(getent ahostsv4 "$(cat /etc/hostname)" | awk "NR==1{print \\$1}")\n'
  printf '[ -n "$LEGION_E2E_STREAM_HOST" ] || { echo "SETUP-FAIL driver: the container has no IPv4 address"; exit 3; }\n'
  printf 'LEGION_E2E_ARM=%q LEGION_E2E_CASE=%q LEGION_E2E_IMAGE=%q LEGION_E2E_REVISION=%q timeout 60m %q -test.run "^TestStartReplacesLive$" -test.v -test.timeout 59m\n' \
    "$arm" "$name" "${images[$revision]}" "$revision" "$work/driver.test"
} >"$work/run.sh"
status=0
docker run --rm --name "$driver" --network kind --cpus 2 --memory 3g --user "$(id -u):$(id -g)" \
  --entrypoint /bin/bash -v "$work:$work" -v "$evidence:$evidence" \
  -e HOME="$evidence/home" -e TMPDIR="$evidence/tmp" -e XDG_CACHE_HOME="$evidence/tmp/cache" \
  -e LEGION_E2E_WORK="$evidence/case" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
  -e LEGION_E2E_ACCOUNT="$account" -e LEGION_E2E_NEXT_ACCOUNT="$next_account" \
  -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
  -e LEGION_TEST_NATS_URL="nats://$nats:4222" -e LEGION_TEST_NATS_MONITOR_URL="http://$nats:8222" \
  --env-file "$work/driver.env" "${images[$revision]}" "$work/run.sh" >"$evidence/driver.log" 2>&1 || status=$?
printf '%s\n' "$status" >"$evidence/driver.status"
grep -aE '^(==|ok |FAIL |SETUP-FAIL|OBSERVATIONS-COMPLETE|IMAGE-PROBE-STAND-IN|--- |PASS|panic)' "$evidence/driver.log" || true
kind_k -n legion get pods,sandboxes -o yaml >"$evidence/pods-at-end.yaml" 2>&1 || true
kind_k -n legion logs --all-containers --prefix --tail=2000 --max-log-requests=50 -l legion.dev/project >"$evidence/pods.log" 2>&1 || true

begin verdict
bun "$here/verdict.ts" "$job" "$evidence/driver.log" "$status" | tee "$evidence/verdict.txt"
[ "${PIPESTATUS[0]}" -eq 0 ] || exit 1
run_end
