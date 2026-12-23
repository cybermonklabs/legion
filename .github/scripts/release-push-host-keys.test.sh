#!/usr/bin/env bash
set -euo pipefail
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
release_push="$script_dir/release-push.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

mkdir -p "$work/bin"
cat > "$work/bin/leak-engine" <<'ENGINE'
#!/usr/bin/env bash
config=''
while [ $# -gt 0 ]; do
  case $1 in
    --config) config=$2; shift 2 ;;
    *) shift ;;
  esac
done
cat > /dev/null
grep -q '^title = ' "$config" 2> /dev/null || exit 1
exit 0
ENGINE
chmod +x "$work/bin/leak-engine"
export RELEASE_PUSH_LEAK_ENGINE="$work/bin/leak-engine"

ssh-keygen -q -t ed25519 -N '' -C release-push-test -f "$work/deploy"

pt="$work/pt"
git init -q -b main "$pt/a"
git -C "$pt/a" config user.name "release test"
git -C "$pt/a" config user.email "release-test@example.com"
git -C "$pt/a" commit -q --allow-empty -m seed
git -C "$pt/a" tag pkg-v1.0.1

echo
echo "Case: push-tag holds GitHub's host keys and refuses any other"
if timeout 10 bash -c '</dev/tcp/github.com/22' 2>/dev/null; then
  github_push() {
    local script=$1
    shift
    rm -rf "$pt/tmp" && mkdir "$pt/tmp"
    set +e
    out=$(cd "$pt/a" && env TMPDIR="$pt/tmp" GITHUB_REPOSITORY=sjawhar/release-push-test-nonexistent \
      DEPLOY_KEY="$(<"$work/deploy")" "$@" "$script" push-tag pkg-v1.0.1 2>&1)
    rc=$?
    set -e
    left=$(find "$pt/tmp" -mindepth 1 | wc -l)
  }
  github_push "$release_push"
  check "the pinned keys: GitHub's host key is accepted and the throwaway key refused" \
    "$([ "$rc" != 0 ] && contains "$out" 'Permission denied (publickey)' || echo false)"
  check "the pinned keys: nothing is left in TMPDIR" "$(is "$left" 0)"
  mkdir -p "$pt/swapped/.github/scripts"
  cp "$script_dir/../private-names.toml" "$pt/swapped/.github/private-names.toml"
  ssh-keygen -q -t ed25519 -N '' -f "$pt/swapped/other"
  python3 - "$release_push" "$pt/swapped/.github/scripts/release-push.sh" "$(cut -d' ' -f2 "$pt/swapped/other.pub")" <<'PY'
import re
import sys

source, target, other = sys.argv[1:]
text = open(source).read()
pinned = re.findall(r"(?m)^github\.com \S+ \S+$", text)
assert len(pinned) == 3, pinned
text = re.sub(r"(?m)^github\.com ssh-ed25519 \S+$", "github.com ssh-ed25519 " + other, text)
text = re.sub(r"(?m)^github\.com (ecdsa-sha2-nistp256|ssh-rsa) \S+\n", "", text)
open(target, "w").write(text)
PY
  chmod +x "$pt/swapped/.github/scripts/release-push.sh"
  github_push "$pt/swapped/.github/scripts/release-push.sh"
  check "a swapped host key: exits non-zero, the host key refused before any login" \
    "$([ "$rc" != 0 ] && contains "$out" 'REMOTE HOST IDENTIFICATION HAS CHANGED\|Host key verification failed' || echo false)"
  check "a swapped host key: no login was tried" "$(is "$(contains "$out" 'Permission denied (publickey)')" false)"
  check "a swapped host key: nothing is left in TMPDIR" "$(is "$left" 0)"
else
  echo "  SKIP: the host-key cases (github.com:22 is unreachable)"
fi

echo
echo "Case: push-tag's pinned host keys are the ones GitHub publishes"
if command -v gh >/dev/null && published=$(gh api meta --jq '.ssh_keys[]' 2>/dev/null) && [ -n "$published" ]; then
  pinned=$(sed -n 's/^github\.com //p' "$release_push" | sort)
  check "the pinned keys equal gh api meta's ssh_keys" "$(is "$pinned" "$(sort <<<"$published")")"
else
  echo "  SKIP: the published-keys comparison (gh api meta failed: no gh, no sign-in or no network)"
fi

summary "release-push.sh push-tag's host keys"
