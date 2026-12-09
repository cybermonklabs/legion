#!/usr/bin/env bash
# Install the validated TOOL_ROWS selected by row.sh, keeping each archive's pinned layout.
set -euo pipefail
# shellcheck source=.github/scripts/ci-tools.sh
. "$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh"
if [ -z "${CONFIG:-}" ] || [ ! -f "$CONFIG/mise.toml" ] || [ ! -f "$CONFIG/mise.lock" ]; then
  echo "::error::install-mise: config must name the caller-staged directory containing mise.toml and mise.lock" >&2
  exit 1
fi
scratch=${RUNNER_TEMP:-${TMPDIR:-/tmp}}
for row in $TOOL_ROWS; do
  # The tool spec comes from the canonical row; the caller staged that row's
  # source-specific URL and archive digest in the disposable config and lock.
  # Warm the row cache in this shell for the field/pin reads and any fallback fetch.
  ci_tools_field "$row" primary > /dev/null
  address=$(ci_tools_field "$row" primary)
  pin=$(ci_tools_github_pin "$row")
  spec="aqua:${pin#github:}"
  repo=${pin#github:}
  repo=${repo%@*}
  primary=$(ci_tools_source_name "$row" primary)
  # `mise where` recognizes linked fallback installs too, so a repeated request
  # keeps the verified installation instead of asking mise to download it again.
  if mise -C "$CONFIG" where "$spec" > /dev/null 2>&1; then
    echo "install-mise: $row: mise already holds $spec, so this step installs nothing for it"
    continue
  fi
  # The tool's first install is this step's own, so its exit and its words are this
  # command's and no other step's: mise fetches the lock's url, or takes a tarball it
  # verified before from its download cache, and holds it to the lock's checksum.
  # Its output distinguishes the checksum, extraction and local-write failures below.
  words="$scratch/install-mise-$row.log"
  status=0
  MISE_COLOR=0 mise -C "$CONFIG" install --locked "$spec" 2>&1 | tee "$words" || status=$?
  if [ "$status" -eq 0 ]; then
    echo "install-mise: $row: mise installed $spec, held to mise.lock's checksum, from $primary or from mise's download cache of a tarball it verified before"
    rm -f -- "$words"
    continue
  fi
  # mise can leave an incomplete install directory after a local failure. Its
  # existence makes `mise where` succeed, so remove it before classifying the failure.
  MISE_LOCKED=1 mise -C "$CONFIG" uninstall "$spec"
  # mise exits 1 for transport, checksum, extraction and local filesystem failures.
  # At mise 2026.8.12, its own output distinguishes these failure classes.
  # A received-byte or local failure stops here without reading another source.
  if grep -q 'Checksum mismatch' "$words"; then
    rm -f -- "$words"
    echo "::error::install-mise: $row: mise refused the bytes $primary served for $spec, which are not the tarball mise.lock pins (its words above), so this step reads no copy" >&2
    exit 1
  fi
  # An archive mise downloaded and could not extract (`failed to extract tar: … invalid
  # gzip header`, captured with an archive whose checksum matched the lock). The bytes
  # arrived, and the copy is the same tarball, so another source cannot mend it; the
  # sentence below quotes mise rather than name a cause of its own: the last line that
  # names the failure, which is mise's ERROR line and the one that carries its reason.
  if said=$(grep -F 'failed to extract' "$words" | tail -n 1); then
    rm -f -- "$words"
    echo "::error::install-mise: $row: mise could not extract the archive it downloaded for $spec, in its words: $said; this step reads no copy" >&2
    exit 1
  fi
  # Directory-creation failures carry the operation marker `failed create_dir_all`.
  # Other supported local failures require mise's whole install-error line for this spec.
  # A filesystem word alone does not classify transport errors or remote prose.
  # All other failures continue to the row's sources below.
  if said=$(grep -F 'failed create_dir_all' "$words" | tail -n 1) ||
    said=$(grep -Fx \
      -e "mise ERROR Failed to install $spec: Permission denied (os error 13)" \
      -e "mise ERROR Failed to install $spec: File too large (os error 27)" \
      -e "mise ERROR Failed to install $spec: No space left on device (os error 28)" \
      -e "mise ERROR Failed to install $spec: Read-only file system (os error 30)" \
      -- "$words" | tail -n 1); then
    rm -f -- "$words"
    echo "::error::install-mise: $row: mise stopped on a local filesystem error while it installed $spec, in its words: $said; this step reads no copy" >&2
    exit 1
  fi
  rm -f -- "$words"
  # Conftest, ORAS and jv place their executables at the archive root.
  # Keep the explicit layout map: santhosh-tekuri/jsonschema releases jv, not jsonschema.
  case "$repo" in
    open-policy-agent/conftest) binary=conftest ;;
    oras-project/oras) binary=oras ;;
    santhosh-tekuri/jsonschema) binary=jv ;;
    *)
      echo "::error::install-mise: $row: this step holds no archive layout for $repo, so it cannot tell where that tarball keeps its executable, and reads none of the row's sources" >&2
      exit 1
      ;;
  esac
  # Any other failure, a refused connection or a 504 among them, goes to the row:
  # ci_tools_fetch decides by .github/scripts/ci-tools.sh's one rule. curl's exit 23, a
  # digest mismatch and damage the bytes raise each stop here and read no copy; every
  # other failure of the primary reads the second source, held to the row's digest,
  # which is the lock's checksum. The verified tarball is unpacked into a directory of
  # its own with the binary at its top, and `mise link` registers it as the spec's
  # install.
  echo "install-mise: $row: mise did not install $spec (exit $status), so this step reads the row's sources"
  dir=$(mktemp -d "$scratch/install-mise-$row.XXXXXX")
  archive="$dir/${address##*/}"
  ci_tools_fetch "$row" "$archive"
  install_dir="$dir/install"
  mkdir "$install_dir"
  case "$archive" in
    *.tar.gz) tar -xzf "$archive" -C "$install_dir" ;;
    *.tar.xz) tar -xJf "$archive" -C "$install_dir" ;;
    *)
      echo "::error::install-mise: $row: ${archive##*/} is neither a .tar.gz nor a .tar.xz, and this step unpacks those two alone" >&2
      exit 1
      ;;
  esac
  rm -f -- "$archive"
  if [ ! -x "$install_dir/$binary" ]; then
    echo "::error::install-mise: $row: the verified tarball holds no executable $binary at the expected install root after stripping 0 directory components, so mise would find no binary to run" >&2
    exit 1
  fi
  # `mise link` also runs mise's lock update for the spec, and that update asks
  # api.github.com for the tool's releases where its aqua package needs the release list
  # to lock, as jv's does. This step sends that host to a closed port, and an install that
  # falls back from GitHub's release assets must need no other request of GitHub to finish.
  # The caller staged the lock from the canonical row. Keep it unchanged when
  # registering the verified fallback installation.
  MISE_LOCKED=1 mise -C "$CONFIG" link --force "$spec" "$install_dir"
  echo "install-mise: $row: $spec is now the verified tarball unpacked at $install_dir"
done
