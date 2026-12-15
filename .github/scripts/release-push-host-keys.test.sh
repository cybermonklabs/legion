#!/usr/bin/env bash
# Live checks of GitHub for `release-push.sh push-tag`, which pushes over SSH and accepts only the
# host keys release-push.sh pins for github.com (github_known_hosts):
# - the keys GitHub publishes now, the ssh_keys of `GET https://api.github.com/meta`, read with no
#   token, are the pinned keys;
# - push-tag, run as it is, to github.com:22 with a throwaway key that no repository trusts, gets
#   past the host key and is refused at login (`Permission denied (publickey)`).
# They read GitHub, so their Bazel target is tagged requires-network, which makes it external: its
# result is never served from a cache. Neither needs a sign-in, so a run from a fork makes both. A
# check that cannot reach GitHub fails; none prints SKIP.
#
# When GitHub rotates a host key, these fail before a release does. Without them the first sign
# would be push-tag failing in release.yaml after "pi-envoy: Publish to npm", which leaves an npm
# version with no tag and no GitHub release. Change github_known_hosts to the keys GitHub
# publishes.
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

echo "Case: the host keys release-push.sh pins are the ones GitHub publishes"
pinned=$(sed -n 's/^github\.com //p' "$release_push" | sort)
check "release-push.sh pins github.com host keys" "$([ -n "$pinned" ] && echo true || echo false)"
status=0
curl -fsS --max-time 30 -o "$work/meta.json" https://api.github.com/meta || status=$?
check "GET https://api.github.com/meta answered (curl exit $status)" "$(is "$status" 0)"
if [ "$status" = 0 ]; then
  published=$(python3 -c 'import json, sys; print("\n".join(json.load(open(sys.argv[1]))["ssh_keys"]))' \
    "$work/meta.json" | sort) || published=''
  check "the pinned keys are the ssh_keys GitHub publishes" \
    "$([ -n "$published" ] && is "$pinned" "$published" || echo false)"
  if [ "$pinned" != "$published" ]; then
    echo "  pinned, and not published:"
    comm -23 <(printf '%s\n' "$pinned") <(printf '%s\n' "$published") | sed 's/^/    /'
    echo "  published, and not pinned:"
    comm -13 <(printf '%s\n' "$pinned") <(printf '%s\n' "$published") | sed 's/^/    /'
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

summary "release-push.sh's pinned host keys are the ones GitHub publishes and presents"
