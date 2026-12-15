#!/usr/bin/env bash
# Live checks of GitHub for `release-push.sh push-tag`, which pushes over SSH and accepts only the
# host keys release-push.sh pins for github.com (github_known_hosts):
# - the keys github.com's SSH service serves now, all three types (`ssh-keyscan -t
#   ed25519,ecdsa,rsa github.com`), are the pinned keys;
# - push-tag, run as it is, to github.com:22 with a throwaway key that no repository trusts, gets
#   past the host key and is refused at login (`Permission denied (publickey)`).
# Both talk to github.com:22 alone: no token, and no read of GitHub's REST API, whose
# unauthenticated budget is 60 calls an hour for an address. They read GitHub, so their Bazel target
# is tagged requires-network, which makes it external: its result is never served from a cache. A
# check that cannot reach GitHub fails; none prints SKIP.
#
# When GitHub rotates a host key, these fail before a release does. Without them the first sign
# would be push-tag failing in release.yaml after "pi-envoy: Publish to npm", which leaves an npm
# version with no tag and no GitHub release. Change github_known_hosts to the keys github.com
# serves, which GitHub also publishes at `gh api meta --jq .ssh_keys`.
#
# release-push.test.sh holds push-tag's refusals on loopback, with no network.
#
# Run from anywhere: .github/scripts/release-push-host-keys.test.sh
set -euo pipefail
# Hermetic: the developer's git config must not reach the repository below or the script.
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
release_push=$script_dir/release-push.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

echo "Case: the host keys release-push.sh pins are the ones github.com serves"
pinned=$(sed -n 's/^github\.com //p' "$release_push" | sort)
check "release-push.sh pins github.com host keys" "$([ -n "$pinned" ] && echo true || echo false)"
# ssh-keyscan writes the keys on standard output, as `github.com <type> <key>`, and its own
# comment and error lines on standard error. The log shows those when it fails, returns no key,
# or returns keys other than the pins: a connection for one key type can drop while ssh-keyscan
# still exits 0 with the other two, which would otherwise read as a rotated key.
status=0
served=$(ssh-keyscan -T 15 -t ed25519,ecdsa,rsa github.com 2> "$work/keyscan.err") || status=$?
served=$(sed -n 's/^github\.com //p' <<<"$served" | sort)
if [ -z "$served" ] || [ "$status" != 0 ]; then sed 's/^/    /' "$work/keyscan.err"; fi
check "ssh-keyscan read github.com's host keys (exit $status)" "$([ -n "$served" ] && echo true || echo false)"
if [ -n "$served" ]; then
  check "the pinned keys are the keys github.com serves" "$(is "$pinned" "$served")"
  if [ "$pinned" != "$served" ]; then
    echo "  pinned, and not served:"
    comm -23 <(printf '%s\n' "$pinned") <(printf '%s\n' "$served") | sed 's/^/    /'
    echo "  served, and not pinned:"
    comm -13 <(printf '%s\n' "$pinned") <(printf '%s\n' "$served") | sed 's/^/    /'
    if [ "$status" = 0 ]; then
      echo "  ssh-keyscan's own lines:"
      sed 's/^/    /' "$work/keyscan.err"
    fi
  fi
fi

echo
echo "Case: push-tag to github.com gets past the pinned host key and is refused at login"
# The leak guard runs before the push. It is release-push.test.sh's to test; here a stand-in
# engine passes everything, so the guard fetches no gitleaks.
printf '#!/usr/bin/env bash\ncat > /dev/null\n' > "$work/leak-engine"
chmod +x "$work/leak-engine"
ssh-keygen -q -t ed25519 -N '' -C release-push-host-keys -f "$work/deploy"
git init -q -b main "$work/repo"
git -C "$work/repo" -c user.name=check -c user.email=check@example.com commit -q --allow-empty -m check
git -C "$work/repo" tag host-key-check
mkdir "$work/tmp"
status=0
out=$(cd "$work/repo" && env TMPDIR="$work/tmp" GITHUB_REPOSITORY=example/release-push-host-key-check \
  DEPLOY_KEY="$(<"$work/deploy")" RELEASE_PUSH_LEAK_ENGINE="$work/leak-engine" \
  timeout 60 "$release_push" push-tag host-key-check 2>&1) || status=$?
printf '%s\n' "$out" | sed 's/^/    /'
check "push-tag exits non-zero, as no repository trusts the throwaway key (exit $status)" \
  "$([ "$status" != 0 ] && echo true || echo false)"
check "ssh accepted the host key and was refused at login: Permission denied (publickey)" \
  "$(contains "$out" 'Permission denied (publickey)')"
check "no host key was refused" \
  "$(is "$(contains "$out" 'Host key verification failed\|REMOTE HOST IDENTIFICATION HAS CHANGED')" false)"
check "push-tag left nothing in TMPDIR" "$(is "$(find "$work/tmp" -mindepth 1 | wc -l)" 0)"

summary "release-push.sh's pinned host keys are the ones github.com serves, and push-tag gets past them"
