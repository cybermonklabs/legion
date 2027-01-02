#!/usr/bin/env bash
set -euo pipefail

scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
root=${1:-"$scripts/../.."}
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/release-publication-policy.XXXXXXXX")
worker=.github/workflows/worker-image.yaml
release=.github/workflows/release.yaml
listener=.github/workflows/release-envoy-listener.yaml
provider=.github/workflows/aws-provider.yaml
backfill=.github/workflows/dispatch-grant-backfill.yaml

new_fixture() {
  local dir=$1 changed=$2 edit=$3 path relative
  mkdir -p "$dir/.github/workflows" "$dir/.github/scripts"
  for path in check-release-credentials.sh check-release-publication.sh shell_commands.py workflow_conditions.py; do
    ln -s "$root/.github/scripts/$path" "$dir/.github/scripts/$path"
  done
  shopt -s nullglob
  for path in "$root"/.github/workflows/*.y*ml "$root"/.github/actions/*/action.y*ml; do
    relative=${path#"$root/"}
    mkdir -p "$dir/$(dirname -- "$relative")"
    if [[ $relative == "$changed" ]]; then
      # Patch expanded JSON so serializing folded YAML cannot change other steps.
      yq -e -o=json 'explode(.)' "$path" | jq -e "$edit" > "$dir/$relative"
      if cmp -s <(yq -o=json 'explode(.)' "$path" | jq -S .) \
        <(yq -o=json 'explode(.)' "$dir/$relative" | jq -S .); then
        printf 'Control did not change %s.\n' "$relative" >&2
        return 1
      fi
    elif [[ $relative == .github/actions/* ]]; then
      cp "$path" "$dir/$relative"
    else
      ln -s "$path" "$dir/$relative"
    fi
  done
  if [[ -n $changed ]]; then [[ -f $dir/$changed && ! -L $dir/$changed ]]; fi

  if [[ $edit == *./.github/actions/fixture-nested* ]]; then
    mkdir -p "$dir/.github/actions/fixture-nested"
    printf '%s\n' '{"runs":{"using":"composite","steps":[{"uses":"actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9"}]}}' > "$dir/.github/actions/fixture-nested/action.yml"
  fi
}

check() {
  local id=$1 file=$2 edit=$3 diagnostic=$4 dir=$work/$1 rc=0
  new_fixture "$dir" "$file" "$edit"
  env -i PATH="$PATH" LC_ALL=C PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="${PYTHONPATH:-}" \
    bash "$dir/.github/scripts/check-release-credentials.sh" > "$work/$id.log" 2>&1 || rc=$?
  if [[ -z $diagnostic ]]; then
    [[ $rc == 0 ]] || { cat "$work/$id.log" >&2; return 1; }
  else
    [[ $rc == 1 ]] && grep -Fq -- "$diagnostic" "$work/$id.log" || { cat "$work/$id.log" >&2; return 1; }
  fi
  printf '%s exit=%s%s\n' "$id" "$rc" "${diagnostic:+ $diagnostic}"
}

check healthy '' '' ''
check cancel-outer "$release" '.concurrency."cancel-in-progress" = true' 'must keep the exact separate urgent and ordinary build lanes'
check cancel-listener "$listener" '.jobs.publish_test_images.concurrency."cancel-in-progress" = true' "job 'publish_test_images' must hold release-publish-test-images without cancellation"
check foreign-queue "$release" '.jobs.worker_image.concurrency.group = "${{ format(\"release-publish-worker\", github.run_id) }}"' "job 'worker_image' must not hold a signer"
check provider-lock "$provider" '.jobs.reserve.concurrency.group = "release-provider-separate"' 'must reserve under release-production'
check publish-lock "$release" '.jobs.publish.concurrency.group = "release-packages-main"' "job 'publish' must not hold the group of release.yaml"
check publish-single "$release" '.jobs.publish.concurrency.queue = "single"' "job 'publish' must hold release-production"
check publish-cancel "$release" '.jobs.publish.concurrency."cancel-in-progress" = true' "job 'publish' must hold release-production"
check publish-target "$release" '.jobs.publish.uses = "./.github/workflows/release-envoy-infra.yaml"' 'publication must call worker-image.yaml'
check publish-second "$release" '.jobs.duplicate_writer = .jobs.publish | del(.jobs.duplicate_writer.concurrency)' 'publication must call worker-image.yaml'
check nested-lock "$worker" '.jobs.publish_dispatch.concurrency.group = "release-production"' "job 'publish_dispatch' must run outside the shared production lock"
check pair-single "$worker" '.jobs.publish_claude.concurrency.queue = "single"' "job 'publish_claude' must hold release-publish-claude-envoy"
check dispatch-cancel "$worker" '.jobs.publish_dispatch.concurrency."cancel-in-progress" = true' "job 'publish_dispatch' must hold release-publish-pi-dispatch"
check repair-lock "$release" '.jobs.repair_worker_alias.concurrency.group = "release-publish-worker"' "job 'repair_worker_alias' must not hold a signer"
check reserve-attempt "$backfill" '(.jobs.reserve_releases.steps[] | select(.id=="reserve")).env.PLAN_ATTEMPT="${{ github.run_attempt }}"' 'reservation retries must compare the original planning attempt'
check planning-input "$backfill" '.on.workflow_call.inputs.extra = {"required":false,"type":"string"}' 'planning must accept only its own read-only notice evidence'
check planning-binding "$release" '.jobs.plan_and_reserve.with.notices = "{}"' 'planning must accept only its own read-only notice evidence'
check notice-credential "$release" '.jobs.notice_current.permissions.packages = "write"' 'notice and sibling proof callers may only run in the authorized read-only build scopes'
check dist-credential "$release" '.jobs.dist_build.permissions.packages = "write"' "job 'dist_build' must grant contents: read only"
check action "$worker" '.jobs.publish_worker.steps += [{"uses":"actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9"}]' "job 'publish_worker' may upload only the exact reservation receipt"
check scope-package-upload "$worker" '.jobs.publish.steps += [{"uses":"actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9","with":{"name":"unapproved","path":"unexpected"}}]' "job 'publish' may upload only the exact reservation receipt"
check nested-action "$worker" '.jobs.publish.steps += [{"uses":"./.github/actions/fixture-nested"}]' 'may not invoke an extended credential capability through a composite action'
check artifact-path "$backfill" '(.jobs.reserve_releases.steps[] | select(.name == "Keep the worker reservation receipt for exact-job recovery")).with.path = ".github/workflows/release.yaml"' "job 'reserve_releases' may upload only the exact reservation receipt"
check artifact-pin "$backfill" '(.jobs.reserve_releases.steps[] | select(.name == "Keep the worker reservation receipt for exact-job recovery")).uses = "actions/upload-artifact@v7"' "job 'reserve_releases' may upload only the exact reservation receipt"
check artifact-id "$worker" '(.jobs.publish_worker.steps[] | select(.id == "dist_archive")).with."artifact-ids" = "15"' 'worker provenance subjects and distribution artifact identities'
check signer-subject "$worker" '(.jobs.publish_worker.steps[] | select(.id == "worker_attest")).with."subject-digest" = "sha256:other"' 'worker provenance subjects and distribution artifact identities'
check artifact-producer "$release" '.jobs.dist_build.name = "unbound-producer"' 'worker provenance subjects and distribution artifact identities'
check helper "$worker" '.jobs.publish.steps += [{"run":"\"$GITHUB_WORKSPACE/.github/scripts/release-worker-draft.sh\" finish legion-v1.0.0"}]' "job 'publish' has an unauthorized release-worker-draft operation or credential scope"
check helper-mode "$worker" '(.jobs.publish_dispatch.steps[] | select(.id == "pi_dispatch_origins")).run |= sub("origin pi-dispatch"; "prepare claude-envoy")' "job 'publish_dispatch' has an unauthorized release-package-notes operation or credential scope"
check scope-second-helper "$worker" '(.jobs.publish_dispatch.steps[] | select(.id == "pi_dispatch_origins")).run |= (split(" origin pi-dispatch") | join(" origin pi-dispatch ; \"$GITHUB_WORKSPACE/.github/scripts/release-package-notes.sh\" prepare claude-envoy"))' "job 'publish_dispatch' has an unauthorized release-package-notes operation or credential scope"
check scope-split-helper "$worker" '.jobs.publish_dispatch.steps += [{"run":"\"$GITHUB_WORKSPACE/.github/scripts/release-package-\"notes.sh prepare claude-envoy"}]' "job 'publish_dispatch' has an unauthorized release-package-notes operation or credential scope"
check command "$worker" '.jobs.publish_worker.steps += [{"run":"go env"}]' "job 'publish_worker' holds a credential, but"
check signer-scope "$worker" '.jobs.publish_worker.permissions.actions = "write"' 'must retain the release environment, its exact scopes and no cache'
check deploy-key "$worker" '.jobs.publish_worker.env.DEPLOY_KEY = "${{ secrets.DEPLOY_KEY }}"' 'only the checkout'
check cancellation "$worker" '.jobs.publish_worker.if |= sub("!cancelled\\(\\) && "; "")' 'worker writes require uncancelled verified readiness'
check rollback "$worker" '(.jobs.publish.steps[] | select(.id=="worker_ready")).if |= sub("fromJSON\\(inputs.builds\\).daemon_rollback.result == .success. && "; "")' 'publish must return checked-tip and release-key readiness only after rollback'
check claude-release "$worker" '(.jobs.publish_claude.steps[] | select(.id=="claude_release")).if |= sub(" && steps.claude.outcome == .success."; "")' 'publish must return checked-tip and release-key readiness'
check dispatch-digest "$worker" '(.jobs.publish_dispatch.steps[] | select(.id=="pi_dispatch")).env.PACKAGE_DIGEST="other"' 'each independent package writer requires its own valid source'
check dispatch-output "$worker" '.jobs.publish_dispatch.outputs.published = "true"' 'publish must return checked-tip'
check dispatch-no-op "$worker" '.jobs.publish_dispatch.outputs.published = "${{ steps.pi_dispatch.outcome == \u0027success\u0027 }}"' 'publish must return checked-tip'
check dispatch-early "$worker" '(.jobs.publish_dispatch.steps[] | select(.id=="pi_dispatch")).run |= sub("exit 0";"echo published=true >> \"$GITHUB_OUTPUT\"; exit 0")' 'each independent package writer requires its own valid source'
check dispatch-edge "$worker" '.jobs.publish.needs -= ["publish_dispatch"]' 'publish must return checked-tip'
check stale-write "$worker" '(.jobs.publish_worker.steps[] | select(.id=="worker_version")).run |= (split("\n") | .[1:] | join("\n"))' 'each final worker, release and distribution write must use the relayed tip'
check stale-provenance "$worker" '(.jobs.publish_worker.steps[] | select(.id=="worker_attest")).if |= sub(" && steps.worker_attest_source.outcome == .success."; "")' 'each worker or archive attestation requires the real successful unpublished-tip readback'
check unrelated-write "$worker" '.jobs.publish_dispatch.steps += [{"id":"unverified","run":"gh release create not-the-planned-tag"}]' 'each independent package writer requires its own valid source'
check duplicate-notes-origin "$worker" '(.jobs.publish_dispatch.steps[] | select(.id=="pi_dispatch_origins")).run += "\"$GITHUB_WORKSPACE/.github/scripts/release-package-notes.sh\" origin pi-dispatch\n"' "job 'publish_dispatch' has an unauthorized release-package-notes operation or credential scope"
check early-dist-publish "$worker" '.jobs.publish_worker.steps |= ([{"name":"Attempt distribution before attestation","run":"\"$GITHUB_WORKSPACE/.github/scripts/release-distribution.sh\" publish"}] + .)' "job 'publish_worker' has an unauthorized release-distribution operation or credential scope"
check package-gh-spaces "$worker" '.jobs.publish_dispatch.steps += [{"id":"unexpected","run":"gh  release create fixture-only"}]' 'each independent package writer requires its own valid source'
check package-gh-quote-join "$worker" '.jobs.publish_dispatch.steps += [{"id":"unexpected","run":"g\u0027h\u0027 re\u0027lease\u0027 cr\u0027eate\u0027 fixture-only"}]' 'each independent package writer requires its own valid source'
check notes-origin-secret "$worker" '(.jobs.publish_dispatch.steps[] | select(.id=="pi_dispatch_origins")).env.PRIVATE_NAME_TERMS = "${{ secrets.PRIVATE_NAME_TERMS }}"' 'the worker workflow must not use private-name credentials'
check dist-archive-action "$worker" '(.jobs.publish_worker.steps[] | select(.id=="dist_archive")).uses = "actions/download-artifact@v8"' 'worker provenance subjects and distribution artifact identities'
check display-name-for-id "$worker" '(.jobs.publish_worker.steps[] | select(.id=="select_legion_assets")) |= (.name = .id | del(.id))' 'approved helper step IDs must be unique'
check duplicate-helper-id "$worker" '.jobs.publish_worker.steps |= (. + [.[]|select(.id=="select_legion_assets")])' 'approved helper step IDs must be unique'
check skipped-bundle-scan "$worker" '(.jobs.publish_worker.steps[] | select(.id=="worker_bundle_names")).run = "printf \"digest=%s\\n\" \"$BUNDLE_DIGEST\" >> \"$GITHUB_OUTPUT\""' 'worker provenance requires the exact installed Claude and Codex checks'
check unnamed-duplicate-distribution "$worker" '.jobs.publish_worker.steps |= (. + [.[]|select(.name=="Publish the attested distribution version tag")])' 'approved helper step IDs must be unique'

mkdir "$work/empty"
rc=0
(cd "$work/empty"; bash "$root/.github/scripts/check-release-publication.sh") > "$work/empty.log" 2>&1 || rc=$?
[[ $rc == 1 ]] && grep -Fq 'enumerated no workflow or action inputs' "$work/empty.log"
printf 'empty-input exit=1 enumerated no workflow or action inputs\n'
