#!/usr/bin/env bash
# Sourced from the repository root by the archive producer and gate.
goose_project=packages/daemon/internal/core/goose
goose_lock=$goose_project/archive.lock

goose_input_paths() {
  jq -er '.inputs.files | if length > 0 then sort | unique[] else error("no archive input files") end' "$goose_lock"
}

goose_input_digest() (
  set -euo pipefail
  local_paths=$(goose_input_paths)
  local_manifest=$(jq -ceS '.inputs' "$goose_lock")
  {
    printf '%s\n' "$local_manifest"
    while IFS= read -r path; do sha256sum -- "$path" || exit; done <<< "$local_paths"
  } | sha256sum | cut -d ' ' -f 1
)

# Lake normally materializes git dependencies. The pinned source tarballs are already
# restored at these paths; only replace how Lake locates them, not what revision is pinned.
goose_package_overrides() {
  jq -e --slurpfile lock "$goose_lock" '
    ($lock[0].inputs.sources) as $sources
    | if ([.packages[].name] | sort) != ($sources | keys) then error("archive sources do not match Lake packages") else . end
    | .packages |= map(
      $sources[.name] as $pin
      | if .type != "git" or .rev != $pin.revision or (.url | rtrimstr(".git")) != ("https://github.com/" + $pin.repository)
        then error("archive source differs from Lake lock: " + .name) else . end
      | .dir = (".lake/packages/" + .name + (if .subDir then "/" + .subDir else "" end))
      | .type = "path" | del(.url, .rev, .inputRev, .subDir)
    )' "$goose_project/lake-manifest.json"
}
