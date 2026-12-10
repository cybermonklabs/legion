#!/usr/bin/env bash
# Native image targets build labelled local candidates; none publishes.
# The browser build-only workflow also uses probe on its loaded export.
# ci_images.recipe_sha256 includes this helper in the browser recipe.
set -euo pipefail
cd "$(dirname "$0")/../.."

platform=linux/amd64
case "$#:${1:-}:${3:-}" in
  2:--file:) mode=build; dockerfile=$2 ;;
  4:--file:--platform) mode=build; dockerfile=$2; platform=$4 ;;
  1:probe:) mode=probe ;;
  *) echo 'usage: browser-image.sh (--file <Dockerfile> [--platform <platform>] | probe)' >&2; exit 2 ;;
esac
candidate_kind=browser
if [ "$mode" = build ]; then
  case "$dockerfile" in
    .github/docker/browser.Dockerfile) ;;
    .github/pgvector-textsearch/pgvector-textsearch.Dockerfile) candidate_kind=pgvector-textsearch ;;
    *) echo "browser-image.sh: unregistered Dockerfile: $dockerfile" >&2; exit 2 ;;
  esac
fi

# One key from the Bazel test's own directory names its local candidate and its builder, so
# concurrent targets share neither. A probe of a given BROWSER_CANDIDATE needs no key.
if [ "$mode" = build ] || [ -z "${BROWSER_CANDIDATE:-}" ]; then
  candidate_key=$(printf '%s' "${TEST_TMPDIR:?Bazel supplies TEST_TMPDIR}" | sha256sum | cut -d' ' -f1)
fi
if [ -z "${BROWSER_CANDIDATE:-}" ]; then
  BROWSER_CANDIDATE=$candidate_kind-candidate:$candidate_key
fi
if [ "$mode" = build ]; then
  if [ "$candidate_kind" = browser ]; then
    # Docker contexts must contain real files, not the symlinks of Bazel's runfiles tree.
    "${BROWSER_INPUTS:?the target declares browser-inputs}" stage \
      --lock .github/docker/browser-packages.lock.json --ci-tools .github/ci-tools.yaml \
      --debs-dir "${BROWSER_DEB_ARCHIVES_ROOT:?the target declares the archive directory}" \
      --pgdg-key "${BROWSER_PGDG_KEY:?the target declares the PGDG key}" \
      --out "$TEST_TMPDIR/browser-inputs"
  else
    "${BROWSER_INPUTS:?the target declares browser-inputs}" stage \
      --lock ".github/pgvector-textsearch/packages-${platform#linux/}.lock.json" \
      --ci-tools .github/ci-tools.yaml \
      --debs-dir "${BROWSER_DEB_ARCHIVES_ROOT:?the target declares the archive directory}" \
      --pgdg-key "${BROWSER_PGDG_KEY:?the target declares the PGDG key}" \
      --out "$TEST_TMPDIR/pgvector-textsearch-inputs"
  fi
  build=$(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3 - "$dockerfile" "$platform" <<'PY'
import sys
from pathlib import Path

import yaml

from ci_images import built_image, recipe_sha256

image = built_image(sys.argv[1])
if sys.argv[2] not in image.platforms:
    raise SystemExit(f"browser-image.sh: {sys.argv[1]} does not build for {sys.argv[2]}")
steps = yaml.safe_load(Path(image.workflow).read_text())["jobs"]["build"]["steps"]
setups = [step for step in steps if str(step.get("uses", "")).startswith("docker/setup-buildx-action@")]
if len(setups) != 1:
    raise SystemExit("browser-image.sh: the build workflow must declare one Buildx setup")
images = [line.removeprefix("image=") for line in setups[0]["with"]["driver-opts"].splitlines()
          if line.startswith("image=")]
if len(images) != 1:
    raise SystemExit("browser-image.sh: the build workflow must declare one BuildKit image")
print(recipe_sha256(sys.argv[1], image.workflow), images[0], image.label)
PY
)
  read -r source_hash buildkit_image source_label <<<"$build"
  # A fresh docker-container builder uses main's exact BuildKit pin and retains no layer cache.
  builder=$candidate_kind-candidate-${candidate_key:0:20}
  docker buildx create --name "$builder" --driver docker-container \
    --driver-opt provenance-add-gha=false --driver-opt "image=$buildkit_image"
  trap 'docker buildx rm "$builder" >/dev/null 2>&1 || true' EXIT
  contexts=()
  if [ "$candidate_kind" = browser ]; then
    contexts+=(--build-context "browser_inputs=$TEST_TMPDIR/browser-inputs")
  else
    contexts+=(--build-context "pgvector_textsearch_inputs=$TEST_TMPDIR/pgvector-textsearch-inputs")
  fi
  # Match the registered platform, label, provenance and Docker exporter. Never push.
  BUILDX_METADATA_PROVENANCE=disabled DOCKER_BUILD_SUMMARY=false docker buildx build \
    --builder "$builder" --file "$dockerfile" --platform "$platform" --provenance=false \
    --label "$source_label=$source_hash" "${contexts[@]}" \
    --output "type=docker,name=$BROWSER_CANDIDATE" "$(dirname "$dockerfile")"
  # PostgreSQL's Dockerfile performs its complete startup/preload/version/CREATE check.
  # It is not a browser image, so the loaded-browser probe below does not apply.
  if [ "$candidate_kind" = pgvector-textsearch ]; then
    exit 0
  fi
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
