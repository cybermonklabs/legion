#!/usr/bin/env bash
# //:browser_image builds a labelled local candidate and probes that loaded image.
# The build-only workflow uses the same probe after its Docker/optional OCI export.
# Both paths push nothing. ci_images.recipe_sha256 includes this helper's bytes.
set -euo pipefail
cd "$(dirname "$0")/../.."

case "$#:${1:-}" in
  2:--file) mode=build; dockerfile=$2 ;;
  1:probe) mode=probe ;;
  *) echo 'usage: browser-image.sh (--file <Dockerfile> | probe)' >&2; exit 2 ;;
esac

# One key from the Bazel test's own directory names its local candidate and its builder, so
# concurrent targets share neither. A probe of a given BROWSER_CANDIDATE needs no key.
if [ "$mode" = build ] || [ -z "${BROWSER_CANDIDATE:-}" ]; then
  candidate_key=$(printf '%s' "${TEST_TMPDIR:?Bazel supplies TEST_TMPDIR}" | sha256sum | cut -d' ' -f1)
fi
if [ -z "${BROWSER_CANDIDATE:-}" ]; then
  BROWSER_CANDIDATE=browser-candidate:$candidate_key
fi
if [ "$mode" = build ]; then
  # Docker contexts must contain real files, not the symlinks of Bazel's runfiles tree.
  "${BROWSER_INPUTS:?the target declares browser-inputs}" stage \
    --lock .github/docker/browser-packages.lock.json --ci-tools .github/ci-tools.yaml \
    --debs-dir "${BROWSER_DEB_ARCHIVES_ROOT:?the target declares the archive directory}" \
    --pgdg-key "${BROWSER_PGDG_KEY:?the target declares the PGDG key}" \
    --out "$TEST_TMPDIR/browser-inputs"
  build=$(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3 - "$dockerfile" <<'PY'
import sys
from pathlib import Path

import yaml

from ci_images import BUILD_WORKFLOW, recipe_sha256

steps = yaml.safe_load(Path(BUILD_WORKFLOW).read_text())["jobs"]["build"]["steps"]
setups = [step for step in steps if str(step.get("uses", "")).startswith("docker/setup-buildx-action@")]
if len(setups) != 1:
    raise SystemExit("browser-image.sh: the build workflow must declare one Buildx setup")
images = [line.removeprefix("image=") for line in setups[0]["with"]["driver-opts"].splitlines()
          if line.startswith("image=")]
if len(images) != 1:
    raise SystemExit("browser-image.sh: the build workflow must declare one BuildKit image")
print(recipe_sha256(sys.argv[1], BUILD_WORKFLOW), images[0])
PY
)
  read -r source_hash buildkit_image <<<"$build"
  # A fresh docker-container builder uses main's exact BuildKit pin and retains no layer cache.
  builder=browser-candidate-${candidate_key:0:20}
  docker buildx create --name "$builder" --driver docker-container \
    --driver-opt provenance-add-gha=false --driver-opt "image=$buildkit_image"
  trap 'docker buildx rm "$builder" >/dev/null 2>&1 || true' EXIT
  # Match main's platform, label, provenance and Docker exporter. No push or OCI archive.
  BUILDX_METADATA_PROVENANCE=disabled DOCKER_BUILD_SUMMARY=false docker buildx build \
    --builder "$builder" --file "$dockerfile" --platform linux/amd64 --provenance=false \
    --label "legion.browser-image.source-sha256=$source_hash" \
    --build-context "browser_inputs=$TEST_TMPDIR/browser-inputs" \
    --output "type=docker,name=$BROWSER_CANDIDATE" "$(dirname "$dockerfile")"
fi

# Same UID and runtime options as dispatch-browser-target.sh. This checks installed browser
# directories, not browser launches. PostgreSQL must start and actually load pgvector.
docker run --rm --user 1001 --ipc=host --init "$BROWSER_CANDIDATE" bash -euo pipefail -c '
  data=$(mktemp -d)
  initdb --pgdata="$data/pg" --auth=trust --username=postgres
  pg_ctl --pgdata="$data/pg" --log="$data/pg.log" --options="-k $data" --wait start
  psql --host="$data" --username=postgres --dbname=postgres --set=ON_ERROR_STOP=1 \
    --command="CREATE EXTENSION vector" \
    --command="SELECT extname, extversion FROM pg_extension ORDER BY extname"
  pg_ctl --pgdata="$data/pg" --wait stop
  weed version
  for browser in chromium firefox webkit; do
    set -- /ms-playwright/"$browser"-*
    [ -d "$1" ] || { echo "::error::the image holds no /ms-playwright/$browser-* directory"; exit 1; }
    echo "$browser: $*"
  done
'
