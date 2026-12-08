#!/usr/bin/env bash
# Read and record one real composite/script install, immediately after that step runs.
# Both tool-fallback workflows pass <caller> <steps.id.outcome> <expected source> [<object/row>].
# The optional object is install-docker-plugin's tarball output; for install-mise:rows an optional
# row restricts the reading to the one row the cold bootstrap installed, not tools already held.
# Rows come from the rig's manifest-derived inventory for this machine and caller. This script
# knows the installed paths and version commands the callers document; record in ci-tools-proof.sh
# alone checks the outcome, installed object, mode, source evidence and the existing record shape.
# A refused install writes no success record. The workflows' report/nowhere controls judge those
# refusals; matrix-report refuses a tuple without a successful real install.
# Run from the repository root. No download or installation is done here.
set -euo pipefail

[ "$#" -ge 3 ] && [ "$#" -le 4 ] || { echo 'usage: tool-fallback-installed-versions.sh <caller> <outcome> <source> [<object/row>]' >&2; exit 2; }
caller=$1 outcome=$2 expected=$3 object=${4:-}
proof=.github/scripts/ci-tools-proof.sh
machine=$(uname -m)
suffix=""
[ "$machine" != aarch64 ] || suffix=-aarch64
args=(--outcome "$outcome" --expect-source "$expected")

# add <row> <installed path> [record options...], keeping all rows of one install in one reading.
add() { local row=$1 file=$2; shift 2; args+=(--row "$row" --caller "$caller" --installed "$file" "$@"); }
case $caller in
  .github/actions/install-crane)
    answer=$(crane version)
    add "crane$suffix" "$(command -v crane)" --answers "$answer" ;;
  .github/actions/install-changie)
    answer=$(changie --version)
    add "changie$suffix" "$(command -v changie)" --answers "$answer" ;;
  .github/actions/install-gotestsum)
    answer=$(gotestsum --version)
    add "gotestsum$suffix" "$(command -v gotestsum)" --answers "$answer" ;;
  .github/actions/install-jj)
    # The nested install-mise installed mise in this step; its tuple has its own caller.
    args+=(--row "mise$suffix" --caller .github/actions/install-mise --installed "$(command -v mise)" --executable)
    [ "$(command -v jj)" = "$HOME/.local/bin/jj" ] || { echo 'jj resolves to a shim or another install' >&2; exit 1; }
    add "jj$suffix" "$HOME/.local/bin/jj" --mode 755 --executable ;;
  .github/actions/setup-bun)
    row=bun-linux-aarch64
    if [ "$machine" = x86_64 ]; then
      row=bun-linux-x64-baseline
      if grep -q avx2 /proc/cpuinfo 2>/dev/null; then row=bun-linux-x64; fi
    fi
    "$proof" installed-bun "$row"
    add "$row" "$(command -v bun)" --mode 755 --executable ;;
  .github/actions/install-elan)
    answer=$(elan --version)
    add "elan$suffix" "$(command -v elan)" --answers "$answer" ;;
  .github/actions/install-uv) add uv "$LEGION_TEST_UV" --mode 755 --executable ;;
  .github/actions/install-helm)
    answer=$(helm version --short)
    add helm "$(command -v helm)" --answers "$answer" ;;
  .github/actions/install-pulumi)
    answer=$(pulumi version)
    add pulumi-cli "$(command -v pulumi)" --answers "$answer" ;;
  .github/actions/install-docker-plugin)
    [ -n "$object" ] || { echo 'install-docker-plugin needs its tarball output' >&2; exit 2; }
    add pulumi-docker "$object" ;;
  .github/actions/install-mise:rows)
    inventory=$("$proof" inventory)
    rows=$(awk -v arch="arch=$machine" -v caller="caller=$caller" '$2 == arch && $3 == caller {sub(/^row=/,"",$1); print $1}' <<<"$inventory")
    [ -n "$rows" ] || { echo 'no mise rows in the real inventory' >&2; exit 1; }
    for row in $rows; do
      [ -z "$object" ] || [ "$row" = "$object" ] || continue
      spec=$("$proof" mise-spec "$row")
      binary=${row%-aarch64}
      # Installed-only, offline lookup handles native and linked layouts without resolving releases.
      MISE_OFFLINE=1 mise where "$spec" > /dev/null
      file=$(MISE_OFFLINE=1 mise which --tool "$spec" "$binary")
      [ -f "$file" ] && [ -x "$file" ] || { echo "no installed executable for $row at $file" >&2; exit 1; }
      case $binary in
        golangci-lint) answer=$("$file" version) ;;
        shellcheck) answer=$("$file" --version | sed -n 's/^version: //p') ;;
        actionlint) answer=$("$file" -version | sed -n 1p) ;;
        conftest) answer=$("$file" --version | sed -n 's/^Conftest: //p') ;;
        oras) answer=$("$file" version | sed -n 's/^Version: *//p') ;;
        jv)
          smoke=$(mktemp -d "$RUNNER_TEMP/jv-smoke.XXXXXX")
          printf '{"required":["name"]}\n' > "$smoke/schema.json"
          printf '{"name":"jv"}\n' > "$smoke/allowed.json"
          printf '{}\n' > "$smoke/refused.json"
          "$file" "$smoke/schema.json" "$smoke/allowed.json"
          if "$file" "$smoke/schema.json" "$smoke/refused.json"; then
            rm -rf -- "$smoke"; echo 'jv accepted the deliberately invalid instance' >&2; exit 1
          fi
          rm -rf -- "$smoke"
          add "$row" "$file" --member "$("$proof" payload-path "$row")" jv --executable
          continue ;;
        *) echo "no installed version reading for $row" >&2; exit 1 ;;
      esac
      add "$row" "$file" --answers "$answer"
    done ;;
  .github/actions/install-omp)
    pin=$(<.omp-pin)
    answer=$("$LEGION_TEST_OMP" --version)
    add no_second_source:omp "$LEGION_TEST_OMP" --answers "$answer" --pinned "${pin##*@}" ;;
  .github/scripts/release-push.sh)
    archives=("$RUNNER_TEMP"/release-push-gitleaks-*.tar.gz)
    [ "${#archives[@]}" -eq 1 ] || { echo 'expected one verified gitleaks cache archive' >&2; exit 1; }
    add no_second_source:gitleaks "${archives[0]}" ;;
  *) echo "no installed reading for $caller" >&2; exit 2 ;;
esac
"$proof" record "${args[@]}"
