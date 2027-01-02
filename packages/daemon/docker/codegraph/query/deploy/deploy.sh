#!/usr/bin/env bash
# A test instance only: production is the Deployment declared in agent-infra (namespace codegraph-query, the image's
# own code, no code ConfigMap). This directory starts a test instance of the hosted CodeGraph query service
# (INFRA-6812) in cluster theorem-us-central1, namespace engineering, with the code of
# packages/daemon/docker/codegraph/query at one exact legion commit, mounted from ConfigMap codegraph-query-code on a
# Legion worker image. Its server (engineering-pods@) may not create Secrets in engineering (2027-01-02: get, list
# and watch only), so there its build tokens must come from the Job's env: the ConfigMap carries build.token.source=env,
# which the server reads as it starts when CODEGRAPH_QUERY_BUILD_TOKEN_SOURCE is unset (src/config.mjs), so
# server-job.yaml needs no such variable (a change of server-job.yaml replaces the server Job and empties its store).
#
#   deploy.sh [--dry-run] [--image <ref@sha256:...>] [--entry <path>] [--repo <legion checkout>] <commit>
#
# --dry-run    check every object with the API server (dry run) and change nothing.
# --image      the worker image; default: legion-v59.3.0, through the project's ghcr.io proxy.
# --entry      the server's entry file under /opt/codegraph-query; default: src/main.mjs.
# --repo       a git checkout of cybermonklabs/legion that has <commit>; default: this file's.
#
# The server's store (/data) lives as long as its pod (see server-job.yaml). So a code change
# updates the ConfigMap and restarts the server's container in the same pod, which keeps /data;
# a commit whose src/ tree equals the live one changes neither; only a change of the rendered
# server-job.yaml (the image, the entry or any other field; the Job carries its SHA-256), or a
# failed Job, replaces the Job and its pod. A ConfigMap that holds another archive than the chosen
# one, or no build.token.source=env, is applied whether or not the server restarts (each new build Job
# and the server's next start read it); the server restarts when it does not run the chosen archive, or
# when it does not run with build.token.source=env: the server reads that only as it starts and reports
# what it loaded in /opt/codegraph-query/.build.token.source (src/main.mjs), which is compared apart from
# the mounted value (a deploy interrupted after its ConfigMap apply leaves env mounted on a server that runs
# with secret). The deploy succeeds only once the server pod both mounts and runs the chosen archive and
# build.token.source.
# Last, dispatch/deploy-dispatch.sh gives the service the same URL in cluster dispatch, where Legion
# issue pods run (CODEGRAPH_QUERY_DISPATCH_CONTEXT= with an empty value skips it).
set -euo pipefail

CONTEXT=${CODEGRAPH_QUERY_CONTEXT:-theorem-us-central1}
NAMESPACE=engineering
QUERY_PATH=packages/daemon/docker/codegraph/query
IMAGE=us-central1-docker.pkg.dev/theorem-agent-infra/ghcr/cybermonklabs/legion-worker@sha256:bbba827051c81e566848fcc99f67b172f8429f5c8936492cbef9f552177be8c2
ENTRY=/opt/codegraph-query/src/main.mjs
FIELD_MANAGER=codegraph-query-deploy
SELECTOR=batch.kubernetes.io/job-name=codegraph-query
# The build token source the test instance's server reads from the ConfigMap (see above).
TOKEN_SOURCE='env'
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=''
dry_run=0

die() { echo "deploy.sh: $*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) dry_run=1; shift ;;
    --image) IMAGE=${2:?--image needs a value}; shift 2 ;;
    --entry) ENTRY=${2:?--entry needs a value}; shift 2 ;;
    --repo) repo=${2:?--repo needs a value}; shift 2 ;;
    -h | --help) sed -n '2,/^[^#]/{/^#/p}' "$0"; exit 0 ;;
    -*) die "unknown option $1" ;;
    *) break ;;
  esac
done
[ $# -eq 1 ] || die "give exactly one legion commit (40 hex digits); see --help"
commit=$1

[[ "$commit" =~ ^[0-9a-f]{40}$ ]] || die "the commit must be 40 lowercase hex digits, not '$commit'"
[[ "$IMAGE" =~ ^[a-z0-9./_-]+(:[A-Za-z0-9._-]+)?@sha256:[0-9a-f]{64}$ ]] || die "--image must name a digest (<ref>@sha256:<64 hex>)"
[[ "$ENTRY" =~ ^/opt/codegraph-query/[A-Za-z0-9._/-]+$ && "$ENTRY" != *..* ]] || die "--entry must be a path under /opt/codegraph-query/ without '..'"

repo=${repo:-$(git -C "$here" rev-parse --show-toplevel)}
if ! git -C "$repo" cat-file -e "$commit^{commit}" 2>/dev/null; then
  git -C "$repo" fetch --quiet --no-tags origin "$commit" || die "commit $commit is not in $repo and origin did not give it"
fi
git -C "$repo" cat-file -e "$commit:$QUERY_PATH" 2>/dev/null || die "commit $commit has no $QUERY_PATH"
git -C "$repo" cat-file -e "$commit:$QUERY_PATH/${ENTRY#/opt/codegraph-query/}" 2>/dev/null \
  || die "commit $commit has no $QUERY_PATH/${ENTRY#/opt/codegraph-query/} (the --entry file)"

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

# The code: the tree of $QUERY_PATH at a commit, as git archive writes it, with the commit's time on every entry (an
# archive of a tree would carry the current time) and gzip without a timestamp, so one commit gives one SHA-256.
# test/deploy.test.mjs runs this one-line function and live_pod from this file.
code_archive() { git -C "$1" archive --format=tar --mtime="@$(git -C "$1" log -1 --format=%ct "$2")" "$2:$QUERY_PATH" | gzip -n -9; }
code_archive "$repo" "$commit" > "$work/code.tar.gz"
bytes=$(wc -c < "$work/code.tar.gz")
# A ConfigMap holds at most 1 MiB, and binaryData is stored base64-encoded.
[ $(( 4 * ((bytes + 2) / 3) )) -lt 1000000 ] || die "the code archive is $bytes bytes, too large for a ConfigMap"
sha=$(sha256sum "$work/code.tar.gz" | cut -d' ' -f1)
# The files the server and its build Jobs run: the git tree of src/. test/deploy.test.mjs runs this one-line function
# and code_action: keep (the live ConfigMap records the same tree and the server runs that ConfigMap's code, so a
# test-only or docs-only commit restarts nothing and kills no build) or update. Args: the live tree, this deploy's
# tree, the live ConfigMap's SHA-256, the running server's.
served_tree() { git -C "$1" rev-parse "$2:$QUERY_PATH/src"; }
code_action() { if [ -n "$1" ] && [ "$1" = "$2" ] && [ -n "$3" ] && [ "$3" = "$4" ]; then echo keep; else echo update; fi; }
tree=$(served_tree "$repo" "$commit")

kubectl create configmap codegraph-query-code --namespace "$NAMESPACE" \
  --from-file=code.tar.gz="$work/code.tar.gz" --from-literal=code.sha256="$sha" --from-literal=code.commit="$commit" \
  --from-literal=code.tree="$tree" --from-literal=build.token.source="$TOKEN_SOURCE" --dry-run=client -o yaml \
  | kubectl label --local -f - -o yaml app.kubernetes.io/name=codegraph-query app.kubernetes.io/component=code \
  > "$work/code-configmap.yaml"

# The Job as server-job.yaml gives it, with the image and entry filled. Its SHA-256 (taken before the Job's own
# template-sha256 annotation is filled) names the template: a Job whose annotation differs runs another pod template,
# which a Job cannot change in place. test/deploy.test.mjs runs these one-line functions and job_action.
template_sha() { sed -e "s|@IMAGE@|$2|g" -e "s|@ENTRY@|$3|g" "$1" | sha256sum | cut -d' ' -f1; }
render_job() { sed -e "s|@IMAGE@|$2|g" -e "s|@ENTRY@|$3|g" -e "s|@TEMPLATE_SHA256@|$4|g" "$1"; }
template=$(template_sha "$here/server-job.yaml" "$IMAGE" "$ENTRY")
render_job "$here/server-job.yaml" "$IMAGE" "$ENTRY" "$template" > "$work/server-job.yaml"
! grep -n '@[A-Z_0-9]*@' "$work/server-job.yaml" || die "server-job.yaml has a field deploy.sh does not fill"

kc() { kubectl --context "$CONTEXT" --namespace "$NAMESPACE" "$@"; }
apply() { kc apply --server-side --force-conflicts --field-manager="$FIELD_MANAGER" "$@"; }

# The name of the live (Running) server pod, or nothing (and success) while none runs.
live_pod() { local names; names=$(kc get pods -l "$SELECTOR" --field-selector=status.phase=Running -o jsonpath='{.items[*].metadata.name}'); echo "${names%% *}"; }

# What to do with the Job: create (none), replace: <why> (it failed, or its image, entry or template differs from this
# deploy's), or update (the code only, in place). Args: the Job's name or nothing, its "image entry template-sha256"
# annotations, its Failed condition status, and this deploy's "image entry template-sha256".
job_action() { if [ -z "$1" ]; then echo create; elif [ "$3" = True ]; then echo "replace: the Job failed"; elif [ "$2" != "$4" ]; then echo "replace: its image, entry or template differs (live: $2; new: $4)"; else echo update; fi; }

# Waits up to 15 minutes until a live server pod is Ready (its /healthz probe passes), runs the code $sha with the build
# token source $TOKEN_SOURCE (as the server reports it) and mounts the ConfigMap of the code $sha with build.token.source
# $TOKEN_SOURCE; prints that pod's name.
wait_ready() {
  local deadline=$(( $(date +%s) + 900 )) pod ready running='' mounted='' source='' effective=''
  while :; do
    pod=$(live_pod)
    if [ -n "$pod" ]; then
      ready=$(kc get pod "$pod" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')
      running=$(kc exec "$pod" -c server -- cat /opt/codegraph-query/.code.sha256 2>/dev/null || true)
      effective=$(kc exec "$pod" -c server -- cat /opt/codegraph-query/.build.token.source 2>/dev/null || true)
      mounted=$(kc exec "$pod" -c server -- cat /code-archive/code.sha256 2>/dev/null || true)
      source=$(kc exec "$pod" -c server -- cat /code-archive/build.token.source 2>/dev/null || true)
      if [ "$ready" = True ] && [ "$running" = "$sha" ] && [ "$effective" = "$TOKEN_SOURCE" ] && [ "$mounted" = "$sha" ] \
        && [ "$source" = "$TOKEN_SOURCE" ]; then echo "$pod"; return 0; fi
    fi
    [ "$(date +%s)" -lt "$deadline" ] || { kc get pods -l "$SELECTOR" -o wide >&2; die "no Ready server pod that runs and mounts code $sha with build.token.source $TOKEN_SOURCE after 15 minutes (last seen: runs ${running:-nothing} with build.token.source ${effective:-none}, mounts ${mounted:-nothing} with build.token.source ${source:-none})"; }
    sleep 10
  done
}

echo "deploy.sh: commit $commit, code $bytes bytes sha256 $sha, image $IMAGE, entry $ENTRY, template sha256 $template" >&2

job=$(kc get job codegraph-query --ignore-not-found -o jsonpath='{.metadata.name}')
job_spec='' job_failed=''
if [ -n "$job" ]; then
  job_spec=$(kc get job codegraph-query -o jsonpath='{.metadata.annotations.codegraph-query/image} {.metadata.annotations.codegraph-query/entry} {.metadata.annotations.codegraph-query/template-sha256}')
  job_failed=$(kc get job codegraph-query -o jsonpath='{.status.conditions[?(@.type=="Failed")].status}')
fi
action=$(job_action "$job" "$job_spec" "$job_failed" "$IMAGE $ENTRY $template")

if [ "$dry_run" = 1 ]; then
  apply --dry-run=server -f "$here/service.yaml" -f "$work/code-configmap.yaml"
  if [ -n "$job" ]; then
    # A Job's pod template cannot change, so check the new one under another name.
    sed -e 's|^  name: codegraph-query$|  name: codegraph-query-dry-run|' "$work/server-job.yaml" > "$work/server-job-check.yaml"
    kc create --dry-run=server -f "$work/server-job-check.yaml" -o name
    echo "deploy.sh: dry run; a Job codegraph-query exists; a deploy would ${action}" >&2
  else
    kc create --dry-run=server -f "$work/server-job.yaml" -o name
  fi
  # The same address in cluster dispatch, for Legion issue pods (dispatch/deploy-dispatch.sh).
  "$here/dispatch/deploy-dispatch.sh" --dry-run
  exit 0
fi

apply -f "$here/service.yaml"

if [ "$action" != update ]; then
  if [ -n "$job" ]; then
    echo "deploy.sh: replacing Job codegraph-query (${action#replace: }); its /data goes with its pod" >&2
    kc delete job codegraph-query --cascade=foreground --wait=true --timeout=10m
  fi
  apply -f "$work/code-configmap.yaml"
  kc create -f "$work/server-job.yaml"
else
  pod=$(live_pod)
  running='' effective=''
  if [ -n "$pod" ]; then
    running=$(kc exec "$pod" -c server -- cat /opt/codegraph-query/.code.sha256 2>/dev/null || true)
    # The build token source the running server loaded as it started (src/main.mjs), whatever the mount holds now.
    effective=$(kc exec "$pod" -c server -- cat /opt/codegraph-query/.build.token.source 2>/dev/null || true)
  fi
  IFS=/ read -r live_tree live_commit live_sha live_source <<< "$(kc get configmap codegraph-query-code --ignore-not-found -o jsonpath='{.data.code\.tree}/{.data.code\.commit}/{.data.code\.sha256}/{.data.build\.token\.source}')" || true
  [[ "$ENTRY" == /opt/codegraph-query/src/* ]] || live_tree=''
  if [ -n "$pod" ] && [ "$live_source" = "$TOKEN_SOURCE" ] && [ "$effective" = "$TOKEN_SOURCE" ] \
    && [ "$(code_action "$live_tree" "$tree" "$live_sha" "$running")" = keep ]; then
    echo "deploy.sh: live code commit $live_commit has the same served tree (src/ $tree) as $commit; the ConfigMap and the server stay as they are" >&2
    sha=$live_sha commit=$live_commit
  fi
  # The ConfigMap, on its own: an interrupted deploy (or a hand edit) can leave it on another archive than the server's,
  # which the server's next start and each new build Job would read; one written before build.token.source lacks it.
  if [ "$live_sha" != "$sha" ] || [ "$live_source" != "$TOKEN_SOURCE" ]; then
    echo "deploy.sh: ConfigMap codegraph-query-code holds code ${live_sha:-nothing}, build.token.source ${live_source:-none}; applying code $sha, build.token.source $TOKEN_SOURCE" >&2
    apply -f "$work/code-configmap.yaml"
  fi
  if [ -n "$pod" ] && { [ "$running" != "$sha" ] || [ "$live_source" != "$TOKEN_SOURCE" ] || [ "$effective" != "$TOKEN_SOURCE" ]; }; then
    # The kubelet swaps a mounted ConfigMap within about a minute; wait for it, then restart the
    # server container (SIGTERM to its shell), which unpacks the new code in the same pod.
    deadline=$(( $(date +%s) + 300 ))
    until [ "$(kc exec "$pod" -c server -- cat /code-archive/code.sha256 2>/dev/null || true)" = "$sha" ] \
      && [ "$(kc exec "$pod" -c server -- cat /code-archive/build.token.source 2>/dev/null || true)" = "$TOKEN_SOURCE" ]; do
      [ "$(date +%s)" -lt "$deadline" ] || die "pod $pod did not see the new ConfigMap within 5 minutes"
      sleep 5
    done
    echo "deploy.sh: restarting the server container of $pod for code $sha and build.token.source $TOKEN_SOURCE (it runs ${running:-nothing} with ${effective:-none})" >&2
    kc exec "$pod" -c server -- kill -TERM 1
  fi
  # With no live pod (the Job is between pods), the next pod reads the ConfigMap as it starts.
fi

pod=$(wait_ready)
echo "deploy.sh: $pod is Ready; it runs and mounts code $commit (sha256 $sha)" >&2
kc get pods -l "$SELECTOR" -o wide
# The same address in cluster dispatch, for Legion issue pods (dispatch/deploy-dispatch.sh).
"$here/dispatch/deploy-dispatch.sh"
