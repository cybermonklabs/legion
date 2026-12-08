#!/usr/bin/env bash
# The README's preparation and `mise run check:fast` in a fresh checkout of H, as a contributor
# runs them, on a fresh runner (the `readme` job on ubuntu-24.04-arm and the two macOS jobs):
#
#   readme.sh <job name> [--bash32]
#
# The commands are read out of README.md at H (its "Development" fenced block that runs
# `mise run check:fast`), never copied, and run as that block writes them. The contributor's shell
# carries none of the Actions variables: GITHUB_ACTIONS and CI unset (so check:golangci-boundaries
# reads an unset DISPATCH_MODULES_MODE as `check`, as before a push), and none of the three names
# jdx/mise-action exports (MISE_YES, MISE_TRUSTED_CONFIG_PATHS, MISE_LOG_LEVEL), so a trust prompt
# or a question would stop the run here as it would stop a contributor. Standard input is empty.
#
# --bash32 adds the macOS cases: the ShellCheck and collector harnesses and
# `mise run check:census ::: check:shellcheck` with macOS's own /bin/bash (3.2) first on PATH.
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/proof-pr7766/lib.sh
. "$here/lib.sh"

proof_init "${1:?the job name}"
H=${PROOF_H:?}
[ "$(git rev-parse HEAD)" = "$H" ] || { echo "::error::the checkout is not H"; exit 1; }
record H "$H"
record "uname -sm" "$(uname -sm)"
record "mise --version" "$(mise --version)"
record "go version" "$(go version)"
record "bun --version" "$(bun --version)"

contributor() {
  env -u GITHUB_ACTIONS -u CI -u MISE_YES -u MISE_TRUSTED_CONFIG_PATHS -u MISE_LOG_LEVEL -u DISPATCH_MODULES_MODE \
    -u MISE_AFFECTED_BASE -u MISE_TASK_CACHE -u MISE_TASK_RUN_AUTO_INSTALL -u GIT_NO_LAZY_FETCH "$@"
}

block=$PROOF_OUT/readme-preparation.sh
awk '
  /^```sh$/ { inside = 1; text = ""; next }
  /^```$/ && inside { inside = 0; if (text ~ /mise run check:fast/ && text ~ /mise install --locked/) { printf "%s", text; found++ } next }
  inside { text = text $0 "\n" }
  END { if (found != 1) exit 3 }
' README.md >"$block"
echo "README.md's preparation block at H:"
cat "$block"

case_begin readme-preparation t-docs "README's preparation commands, then mise run check:fast, in a fresh checkout"
observe -- contributor bash --noprofile --norc -eo pipefail -x "$block"
expect_exit 0
# Each command of the block, as bash's trace printed it when it ran it (its comment dropped).
while IFS= read -r command; do
  [ -n "$command" ] || continue
  expect_line "+ $command"
done <<EOF
$(sed -e 's/[[:space:]]*#.*$//' -e 's/[[:space:]]*$//' "$block")
EOF
for task in $CHECK_TASKS; do expect_task_ran "$task"; done
expect_regex '^\[check:census\] [0-9]+ tests?, [0-9]+ passed, 0 warnings, 0 failures, 0 exceptions'
expect_regex '^\[check:tool-pins\] [0-9]+ tests?, [0-9]+ passed, 0 warnings, 0 failures, 0 exceptions'
expect_regex '^\[check:shellcheck\] check-shellcheck: ShellCheck reads [0-9]+ file\(s\): the whole shell class, since MISE_AFFECTED_BASE names no base$'
expect_regex '^\[check:shellcheck\] check-shellcheck: ShellCheck read [0-9]+ file\(s\), and the highest status it exited with is 0$'
expect_line '[check:biome] check-biome-tree: Biome skipped no file for its size'
expect_regex '^\[check:golangci-boundaries\] golangci-lint: .*, version v?2\.15\.0$'
expect_regex '^\[check:golangci-boundaries\] 0 issues\.$'
expect_regex '^\[check:guide-line-breaks\] +0 fail$'
expect_absent 'ERROR [0-9]+ task\(s\) failed|ERROR task failed'
expect_absent 'are not trusted|mise trust'
case_end

case_begin readme-versions c-pins "after the README's mise install --locked, each tool prints its pinned version and mise.lock is unchanged"
observe -- contributor bash -c '
  mise x aqua:golangci/golangci-lint@2.15.0 -- golangci-lint version &&
  mise x aqua:koalaman/shellcheck@0.11.0 -- shellcheck --version &&
  mise x aqua:rhysd/actionlint@1.7.12 -- actionlint -version &&
  mise x aqua:open-policy-agent/conftest@0.71.1 -- conftest --version &&
  git status --porcelain -- mise.lock'
expect_exit 0
expect_regex 'golangci-lint has version 2\.15\.0 '
expect_line 'version: 0.11.0'
expect_regex '^v?1\.7\.12'
expect_regex '^Conftest: 0\.71\.1'
expect_absent 'mise\.lock$'
case_end

if [ "${2:-}" = --bash32 ]; then
  shim=$PROOF_OUT/bash32
  mkdir -p "$shim"
  ln -sf /bin/bash "$shim/bash"
  case_begin bash32-is-first t-prove "/bin/bash, the bash 3.2 a contributor's macOS has, is the first bash on PATH"
  observe -- env PATH="$shim:$PATH" bash -c 'command -v bash; bash --version'
  expect_exit 0
  expect_regex '^GNU bash, version 3\.2\.'
  case_end
  case_begin bash32-census-harness c-census "census-input.test.sh passes under /bin/bash 3.2"
  observe -- contributor env PATH="$shim:$PATH" bash .github/scripts/census-input.test.sh
  expect_exit 0
  expect_line 'PASS: census-input.sh'
  case_end
  case_begin bash32-shellcheck-harness c-shellcheck "check-shellcheck.test.sh passes under /bin/bash 3.2"
  observe -- contributor env PATH="$shim:$PATH" bash .github/scripts/check-shellcheck.test.sh
  expect_exit 0
  expect_line 'PASS: check-shellcheck.sh'
  case_end
  case_begin bash32-tasks t-tasks "mise run check:census ::: check:shellcheck passes with /bin/bash 3.2 first on PATH"
  observe -- contributor env PATH="$shim:$PATH" mise run check:census ::: check:shellcheck
  expect_exit 0
  expect_task_ran check:census
  expect_task_ran check:shellcheck
  expect_regex '^\[check:census\] [0-9]+ tests?, [0-9]+ passed, 0 warnings, 0 failures, 0 exceptions'
  expect_regex '^\[check:shellcheck\] check-shellcheck: ShellCheck read [0-9]+ file\(s\), and the highest status it exited with is 0$'
  case_end
fi

proof_finish
