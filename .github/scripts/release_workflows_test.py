from collections import Counter
from functools import lru_cache
import copy
import fnmatch
import hashlib
import io
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import tarfile
import tempfile
import unittest
from unittest.mock import patch

import yaml

from changelog_publication import check_artifacts, publication_inventory


SCRIPTS = Path(__file__).resolve().parent
WORKFLOWS = SCRIPTS.parent / "workflows"
PLAN_WORKFLOW = "dispatch-grant-backfill.yaml"
PUBLISHER_WORKFLOWS = ("worker-image.yaml", "release-envoy-listener.yaml", "release-envoy-infra.yaml")
PLAN_HELPER = "release-plan-publications.sh"
RESERVE_HELPER = "release-reserve-plan.sh"
PRIVATE_NAME_TERM = "fixture-sensitive-term"
FAMILIES = {
    "legion": ("legion-v", "11.2.3", "10.1.2", True, False),
    "legion_envoy": ("legion-envoy-v", "22.3.4", "21.2.3", True, False),
    "pi_envoy": ("pi-envoy-v", "33.4.5", "32.3.4", True, True),
    "pi_legion": ("pi-legion-v", "44.5.6", "43.4.5", True, True),
    "pi_dispatch": ("pi-dispatch-v", "77.8.9", "76.7.8", True, True),
    "claude_envoy": ("claude-envoy-v", "55.6.7", "54.5.6", True, True),
    "envoy_infra": ("envoy-infra-v", "66.7.8", "65.6.7", False, False),
}
IMAGE_DIGEST = "sha256:" + "9" * 64
POSTGRES_INDEX = '{"schemaVersion":2,"manifests":[]}'
POSTGRES_DIGEST = "sha256:" + hashlib.sha256(POSTGRES_INDEX.encode()).hexdigest()
PROVIDER_VERSION = "7.36.0-infra8591.1"
PROVIDER_IDENTITY = "f" * 64
PROVIDER_TAG = f"envoy-infra-aws-v{PROVIDER_VERSION}"
WORKER_IMAGE = "ghcr.io/example/project-worker"
DIST_IMAGE = "ghcr.io/example/project-dist"
LISTENER_IMAGE = "example.invalid/listener"
CLAUDE_GROUPS = ("claude_npm", "codex_npm", "claude_release")
PLUGIN_GROUPS = ("pi_envoy", "pi_legion", "pi_dispatch", *CLAUDE_GROUPS)
LEGION_GROUPS = ("worker_version", "legion_release", "dist")
ENVOY_GROUPS = ("listener", "listener_version")


@lru_cache(maxsize=None)
def load_workflow(name):
    return yaml.safe_load((WORKFLOWS / name).read_text())


@lru_cache(maxsize=None)
def load_version_args():
    return json.loads((WORKFLOWS.parent / "release-version-args.json").read_text())


def release_plan_step(document):
    [step] = [step for step in document["jobs"]["plan_releases"]["steps"] if step.get("id") == "plan"]
    return step


def planned_calls(trace):
    raw = trace.read_bytes().decode().removesuffix("\0")
    if not raw:
        return []
    fields = iter(raw.split("\0"))
    return [[next(fields) for _ in range(int(count))] for count in fields]


def version_args(family):
    result = subprocess.run(
        ["jq", "-er", "--arg", "family", family, "-f", str(SCRIPTS / "release-version-args.jq"),
         str(WORKFLOWS.parent / "release-version-args.json")],
        capture_output=True, check=True,
    )
    return result.stdout.decode().removesuffix("\n").split("\n")


def workflow_on(document):
    return document.get("on", document.get(True, {}))


def truthy(value):
    return value is not None and value is not False and value != "" and value != 0


def string(value):
    if isinstance(value, bool):
        return str(value).lower()
    return "" if value is None else str(value)


TOKENS = re.compile(r"\s*(?:('(?:[^']|'')*')|(&&|\|\||==|!=|!|\(|\)|,|\.)|([0-9]+)|([A-Za-z_][A-Za-z0-9_-]*))")


class Expression:
    def __init__(self, text):
        self.tokens = []
        pos = 0
        while pos < len(text):
            match = TOKENS.match(text, pos)
            if not match:
                raise ValueError(f"Unsupported workflow expression: {text[pos:]}")
            self.tokens.append(next(value for value in match.groups() if value is not None))
            pos = match.end()
        self.pos = 0

    def peek(self):
        return self.tokens[self.pos] if self.pos < len(self.tokens) else ""

    def take(self, expected=None):
        token = self.peek()
        if not token or (expected is not None and token != expected):
            raise ValueError(f"Expected {expected}, found {token!r}")
        self.pos += 1
        return token

    def parse(self, minimum=0):
        token = self.take()
        if token == "!":
            node = ("not", self.parse(4))
        elif token == "(":
            node = self.parse()
            self.take(")")
        elif token.startswith("'"):
            node = ("literal", token[1:-1].replace("''", "'"))
        elif token.isdigit():
            node = ("literal", int(token))
        elif token in ("true", "false"):
            node = ("literal", token == "true")
        elif self.peek() == "(":
            self.take("(")
            args = []
            if self.peek() != ")":
                args.append(self.parse())
                while self.peek() == ",":
                    self.take(",")
                    args.append(self.parse())
            self.take(")")
            node = ("call", token.lower(), args)
        else:
            node = ("context", token)
        while self.peek() == ".":
            self.take(".")
            node = ("property", node, self.take())
        priorities = {"||": 1, "&&": 2, "==": 3, "!=": 3}
        while self.peek() in priorities and priorities[self.peek()] >= minimum:
            op = self.take()
            node = (op, node, self.parse(priorities[op] + 1))
        return node


def evaluate(node, context, successful, cancelled):
    op = node[0]
    if op == "literal":
        return node[1]
    if op == "context":
        return context.get(node[1], "")
    if op == "property":
        obj = evaluate(node[1], context, successful, cancelled)
        return obj.get(node[2], "") if isinstance(obj, dict) else ""
    if op == "not":
        return not truthy(evaluate(node[1], context, successful, cancelled))
    if op in ("&&", "||"):
        left = evaluate(node[1], context, successful, cancelled)
        if truthy(left) == (op == "||"):
            return left
        return evaluate(node[2], context, successful, cancelled)
    if op in ("==", "!="):
        left, right = (evaluate(part, context, successful, cancelled) for part in node[1:])
        if isinstance(left, str) and isinstance(right, str):
            same = left.lower() == right.lower()
        elif isinstance(left, bool) != isinstance(right, bool):
            same = False
        else:
            same = left == right
        return same if op == "==" else not same
    name = node[1]
    if name in ("always", "success", "cancelled"):
        return {"always": True, "success": successful, "cancelled": cancelled}[name]
    args = [evaluate(arg, context, successful, cancelled) for arg in node[2]]
    if name == "fromjson":
        return json.loads(args[0])
    if name == "tojson":
        return json.dumps(args[0])
    if name == "format":
        return re.sub(r"\{(\d+)\}", lambda match: string(args[int(match[1]) + 1]), args[0])
    if name == "contains":
        haystack, needle = args
        if isinstance(haystack, list):
            return any(string(item).lower() == string(needle).lower() for item in haystack)
        return string(needle).lower() in string(haystack).lower()
    if name == "endswith":
        return string(args[0]).lower().endswith(string(args[1]).lower())
    raise ValueError(f"Unsupported workflow function: {name}")


@lru_cache(maxsize=None)
def parsed_expression(text):
    parser = Expression(text)
    node = parser.parse()
    if parser.peek():
        raise ValueError(f"Trailing workflow tokens: {text}")
    return node


def expression_text(value):
    text = string(value).strip()
    return text[3:-2].strip() if text.startswith("${{") and text.endswith("}}") else text


def eval_expr(condition, context, successful=True, cancelled=False):
    text = expression_text(condition)
    explicit_status = bool(re.search(r"\b(always|success|cancelled)\s*\(", text))
    if not explicit_status and not successful:
        return False, False
    return explicit_status, evaluate(parsed_expression(text), context, successful, cancelled)


def read_values(node, context):
    if node[0] == "literal":
        return []
    if node[0] in ("context", "property") or node[:2] in (("call", "fromjson"), ("call", "tojson")):
        try:
            return [evaluate(node, context, True, False)]
        except (TypeError, ValueError):
            return [None]
    children = node[2] if node[0] == "call" else node[1:]
    return [value for child in children for value in read_values(child, context)]


def expression_values(item, context, name=""):
    if isinstance(item, dict):
        return [expression_values(value, context, key) for key, value in item.items()]
    if isinstance(item, list):
        return [expression_values(value, context) for value in item]
    texts = [item] if name == "if" else re.findall(r"\$\{\{(?:(?!\}\}).)*\}\}", item, re.S) if isinstance(item, str) else []
    return [read_values(parsed_expression(expression_text(text)), context) for text in texts]


def rendered(value, context):
    if not isinstance(value, str):
        return value
    if re.fullmatch(r"\$\{\{(?:(?!\}\}).)*\}\}", value.strip(), re.S):
        return eval_expr(value, context)[1]
    return re.sub(r"\$\{\{(?:(?!\}\}).)*\}\}", lambda match: string(eval_expr(match[0], context)[1]), value, flags=re.S)


def packed(name, content):
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz" if name.startswith("package/") else "w") as archive:
        member = tarfile.TarInfo(name)
        data = json.dumps(content).encode()
        member.size = len(data)
        archive.addfile(member, io.BytesIO(data))
    return buffer.getvalue()


def oci_bytes(digest):
    return packed("index.json", {"manifests": [{"digest": digest}]})


def single_platform_oci_archive():
    files = {"oci-layout": b'{"imageLayoutVersion":"1.0.0"}'}

    def blob(media_type, payload):
        data = json.dumps(payload).encode()
        digest = hashlib.sha256(data).hexdigest()
        files[f"blobs/sha256/{digest}"] = data
        return {"mediaType": media_type, "digest": f"sha256:{digest}", "size": len(data)}

    config = blob("application/vnd.oci.image.config.v1+json", {
        "architecture": "amd64", "os": "linux", "rootfs": {"type": "layers", "diff_ids": []},
    })
    manifest_type = "application/vnd.oci.image.manifest.v1+json"
    manifest = blob(manifest_type, {
        "schemaVersion": 2, "mediaType": manifest_type, "config": config, "layers": [],
    })
    files["index.json"] = json.dumps({
        "schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json", "manifests": [manifest],
    }).encode()
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w") as archive:
        for name, data in files.items():
            member = tarfile.TarInfo(f"./{name}")
            member.size = len(data)
            archive.addfile(member, io.BytesIO(data))
    return buffer.getvalue(), manifest["digest"]


def sparse_match(path, patterns, cone):
    if not patterns or (cone and "/" not in path):
        return True
    return any(("/" + path) == root or ("/" + path).startswith(root + "/")
               for root in ("/" + pattern.strip("/") for pattern in patterns))


FIXTURE_PROGRAM = r'''#!/usr/bin/env bash
set -euo pipefail
event() { printf '%s' "$1" >> "$EVENTS"; shift; printf '\t%s' "$@" >> "$EVENTS"; printf '\n' >> "$EVENTS"; }
program=${0##*/}
if [ -n "${DEPLOY_KEY+x}" ] && [ "$program ${1:-}" != 'release-push.sh push-pin' ]; then event exposed "$program"; exit 1; fi
case $program in
  release-plan.sh)
    printf '%s\0' "$#" "$@" >> "$EVENTS.plans"
    if [ "${REAL_PLAN:-false}" = true ] && [ "$1" = pi-envoy-v ]; then
      exec "$REAL_SCRIPTS/release-plan.sh" "$@"
    fi
    while IFS='|' read -r prefix version previous skip superseded resolved unnoted; do
      [ "$prefix" = "$1" ] || continue
      notes=false
      if [ "$skip$unnoted" = falsefalse ]; then
        notes=true
        if [ -n "${FIXTURE_NOTES_DIR:-}" ] && [ -f "$FIXTURE_NOTES_DIR/$prefix.md" ]; then
          cp -- "$FIXTURE_NOTES_DIR/$prefix.md" "$3"
        elif [ "${FIXTURE_MULTILINE_NOTES:-false}" = true ]; then
          case $prefix in
            legion-v) printf '## %s%s\n\nA fixture change.' "$prefix" "$version" > "$3" ;;
            envoy-infra-v) printf '## %s%s\n\nA fixture change.\n\n\n' "$prefix" "$version" > "$3" ;;
            *) printf '## %s%s\n\nA fixture change.\n' "$prefix" "$version" > "$3" ;;
          esac
        else
          printf 'Frozen %s notes: %s\n' "$prefix" "$version" > "$3"
        fi
        cp -- "$3" "$EVENTS.planned.$prefix.md"
      fi
      printf 'skip=%s\nsuperseded=%s\nversion=%s\nprevious=%s\nnotes=%s\n' "$skip" "$superseded" "$version" "$previous" "$notes"
      [ -z "$version" ] || printf 'tag=%s%s\n' "$prefix" "$version"
      case " $* " in *' --npm '*) printf 'resolved_version=%s\n' "$resolved" ;; esac
      exit 0
    done <<< "$FIXTURE_PLANS"
    exit 1 ;;
  release-rollback-target.sh)
    event rollback-target "$1" "$(<.fixture-revision)" "$(<"$2/.fixture-revision")" "${3:-}"
    while IFS='|' read -r prefix version previous rest; do
      [ "$prefix" = "$1" ] || continue
      target=${3#"$1"}
      printf 'version=%s\n' "${target:-$previous}" >> "$GITHUB_OUTPUT"
      exit 0
    done <<< "$FIXTURE_PLANS"
    exit 1 ;;
  release-check-daemon-rollback.sh)
    [ "$(<.fixture-revision)" = "$2" ]
    event daemon-rollback "$1" "$2" "$3"
    [ "$FIXTURE_ROLLBACK_REFUSED" = false ] ;;
  release-create.sh)
    if [ "$1" = --reserve ]; then
      [ "$#" -eq 2 ]
      event reserve "$2"
      while IFS='|' read -r tag status answer; do
        [ "$tag" = "$2" ] || continue
        printf '%b' "$answer"; exit "$status"
      done <<< "$FIXTURE_ANSWERS"
      if [ "${REAL_PLAN:-false}" = true ]; then exec "$REAL_SCRIPTS/release-create.sh" "$@"; fi
      ref="$ORIGIN_GIT/refs/tags/$2"
      if [ -f "$ref" ]; then [ "$(<"$ref")" = "$GITHUB_SHA" ]; else printf '%s\n' "$GITHUB_SHA" > "$ref"; fi
      echo state=reserved; exit 0
    fi
    if [ "${FIXTURE_REAL_NOTES:-false}" = true ]; then
      exec "${0%/*}/real-release/release-create.sh" "$@"
    fi
    if [ "$1" = --notes-digest ]; then
      [[ $3 =~ ^[0-9a-f]{64}$ && ( $4 = true || $4 = false ) ]]
      shift 4
    fi
    [[ $1 != -* && $# -ge 2 ]]
    tag=$1 notes=$2
    shift 2
    before=() after=()
    if [ "${1:-}" = --prepend-notes ]; then before=("$2"); shift 2; fi
    if [ "${1:-}" = --append-notes ]; then after=("$2"); shift 2; fi
    [ "$(<"$ORIGIN_GIT/refs/tags/$tag")" = "$GITHUB_SHA" ]
    for asset in "$@"; do [ -f "$asset" ]; done
    cat -- "${before[@]}" "$notes" "${after[@]}" > "$EVENTS.$tag.md"
    : > "$RELEASES/$tag"
    event assets "$tag" "$@"
    event release "$tag" ;;
  release-publish-npm.sh) event npm "$1" "$2" "$(tar -xOf "$3" package/package.json)" ;;
  release-npm-package-exists.sh) [ "$1" = @sjawhar/pi-dispatch ]; echo true ;;
  release-push.sh)
    case $1 in
      push-pin) event pin-attempt "$2"; [ -n "$DEPLOY_KEY" ]; event pin "$2" ;;
      aws-provider-decision) printf 'action=%s\n' "$FIXTURE_ACTION" ;;
      scan-release) [ -f "$3" ] ;;
      legion-targets) jq -er '.legion[]' "$(dirname "$0")/../go-release-targets.json" ;;
      # The real command, copied beside this stub, so it reads this checkout's target list.
      infra-targets) exec "${0%/*}/release-push-real.sh" "$@" ;;
      gather-assets) exec "$REAL_SCRIPTS/release-push.sh" "$@" ;;
      no-credential) ;;
      fold-orphans) [ "$*" = 'fold-orphans --report' ] ;;
      *) exit 2 ;;
    esac ;;
  release-build-legion.sh)
    [ "$1" = build ]
    event consume legion "$2" "$VERSION" "$PI_ENVOY_VERSION" "$PI_LEGION_VERSION"
    event stamp legion "$2" "${LEGION_CONTRACT_ORDER:-}"
    mkdir -p assets out; echo "$2" > out/target; echo "legion $2" > "assets/legion-${2/\//-}.tar.gz" ;;
  release-smoke-legion.sh)
    event consume legion-smoke "$(<out/target)" "$VERSION" "$PI_ENVOY_VERSION" "$PI_LEGION_VERSION"
    event stamp legion-smoke "$(<out/target)" "${LEGION_CONTRACT_ORDER:-}" ;;
  release-pi-envoy-version.sh | release-pi-legion-version.sh | release-claude-envoy-version.sh | release-claude-envoy-check-packed.sh | release-codex-envoy-check-packed.sh | release-pi-dispatch-manifest.sh)
    event consume "$program" "$VERSION" ;;
  release-build-agent-secrets.sh)
    event consume agent-secrets "$TAG"
    mkdir -p agent-secrets-assets; echo agent-secrets > agent-secrets-assets/agent-secrets-amd64.tar.gz ;;
  release-build-envoy-infra.sh)
    event consume envoy-infra "$VERSION" "$1"
    mkdir -p assets out; echo "$1" > out/target; echo "plugin $1" > "assets/pulumi-resource-envoy-infra-v$VERSION-${1/\//-}.tar.gz"
    echo "cli $1" > "assets/envoy-infra-${1/\//-}.tar.gz" ;;
  release-smoke-envoy-infra.sh) event consume envoy-infra-smoke "$(<out/target)" "$VERSION" ;;
  check-loadtest-image.sh)
    grep -Fxq -- "$1" "$RUNNER_TEMP/loaded-images"
    root=$(cd "$(dirname "$0")/../.." && pwd)
    event judge loadtest "$(<"$root/.fixture-revision")" "$1"
    [ "${FIXTURE_JUDGE_FAILURE:-}" != loadtest ] ;;
  archive.sh)
    [ -d "$1" ]
    event dist-archive "$(git rev-parse HEAD)" "$GITHUB_SHA" "$3"
    fixture=$(mktemp -d "$2/dist-layout.XXXXXXXX")
    printf '{"manifests":[{"digest":"%s"}]}\n' "$FIXTURE_DIGEST" > "$fixture/index.json"
    tar -C "$fixture" -cf "$2/dist.oci.tar" ./index.json
    printf '/opt/legion/bin/legion\n' > "$2/dist-files.txt" ;;
  repo-paths.sh)
    case $1 in
      worker_image) echo ghcr.io/example/project-worker ;;
      dist_image) echo ghcr.io/example/project-dist ;;
      envoy_image) echo example.invalid/listener ;;
      *) exit 2 ;;
    esac ;;
  release-registry-image.sh)
    if [[ $1 == ghcr.io/example/project-dist:* ]]; then
      [[ -n $2 && $3 == "$FIXTURE_DIGEST" && $# -eq 3 ]]
      event dist-check "$1" "$2" "$GITHUB_SHA"
      if grep -Fxq "$(printf 'image\t%s' "$1")" "$EVENTS"; then
        printf 'digest=%s\nsigned=true\n' "$3"
      fi
    elif [[ ${FIXTURE_NATS_ATTESTED:-} == true && $1 == "ghcr.io/cybermonklabs/legion/ci:nats-hub-sha-$GITHUB_SHA" ]]; then
      [ "$2 $3 $4" = "release-envoy-infra.yaml $FIXTURE_DIGEST --allow-unsigned" ]
      event nats-check "$1"
      if grep -Fxq "$(printf 'image\t%s' "$1")" "$EVENTS"; then
        printf 'digest=%s\nsigned=false\n' "$3"
      fi
    fi ;;
  release-publish-index.sh)
    image=$1; shift
    archives=()
    for archive in "$@"; do archives+=("${archive##*/}"); done
    event index-archives "$image" "${archives[@]}"
    event index "$image"
    printf 'digest=%s\nsigned=false\n' "$FIXTURE_DIGEST" ;;
  skopeo)
    if [ "$1 $2" = 'inspect --raw' ]; then
      case $3 in
        oci-archive:*) archive=${3#oci-archive:} ;;
        docker://*) archive=$RUNNER_TEMP/postgres-registry.tar; event inspect "$3" ;;
        *) exit 2 ;;
      esac
      digest=$(tar -xOf "$archive" ./index.json | jq -er '.manifests[0].digest')
      tar -xOf "$archive" "./blobs/sha256/${digest#sha256:}"
      exit
    fi
    if [[ $1 == copy && ${*: -1} == docker://*:nats-hub-sha-* ]]; then
      event nats-push-attempt "${*: -1}" "${@: -2:1}"
    fi
    [ "$1 $2 $3" = 'copy --all --preserve-digests' ]
    if [[ $4 == --dest-oci-accept-uncompressed-layers && $5 == --digestfile &&
      ${7:-} == "oci-archive:$RUNNER_TEMP/nats-hub-oci/nats-hub.oci.tar" && ${8:-} == oci:* ]]; then
      layout=${8#oci:}
      mkdir -p "$layout"
      tar -xf "${7#oci-archive:}" -C "$layout"
      jq -er '.manifests[0].digest' "$layout/index.json" > "$6"
      event nats-stage "$layout" "$(<"$6")"
      exit
    fi
    if [ "$4" = --digestfile ]; then
      tar -xOf "${6#oci-archive:}" --wildcards '*index.json' | jq -er '.manifests[0].digest' > "$5"
    else
      [[ $5 == docker://* ]]
      if [[ $5 == docker://*:postgres-fixture-sha-* ]]; then
        cp "${4#oci-archive:}" "$RUNNER_TEMP/postgres-registry.tar"
      elif [[ $4 == oci:* && $5 == docker://*:nats-hub-sha-* ]]; then
        jq -er '.manifests[0].digest' "${4#oci:}/index.json" > "$EVENTS.pushed"
      elif [[ $4 == oci-archive:* ]]; then
        tar -xOf "${4#oci-archive:}" --wildcards '*index.json' | jq -er '.manifests[0].digest' > "$EVENTS.pushed"
      fi
      event image "${5#docker://}"
    fi ;;
  docker)
    case "$1 $2 $3 $4" in
      'buildx imagetools create --tag')
        if [[ $5 == *:latest ]]; then
          event listener-latest "$5" "$6"
          printf '%s\n' "${6##*@}" > "$EVENTS.latest"
        fi
        event image "$5" ;;
      'image save --output '*)
        grep -Fxq -- "$5" "$RUNNER_TEMP/loaded-images"
        printf receiver > "$4" ;;
      'run --rm '*)
        grep -Fxq -- "$3" "$RUNNER_TEMP/loaded-images"
        event judge receiver "$3" ;;
      'buildx imagetools inspect --raw')
        if [[ $5 == *:latest && ${FIXTURE_LISTENER_LATEST:-} == missing ]]; then
          printf 'ERROR: %s: not found\n' "$5" >&2
          exit 1
        fi
        printf '{"annotations":{"org.opencontainers.image.revision":"%s"}}\n' "$GITHUB_SHA" ;;
      'buildx imagetools inspect --format')
        if [[ ${6:-} == *:latest ]]; then
          cat "$EVENTS.latest"
        elif [[ ${6:-} == *:nats-hub-sha-* && -n ${FIXTURE_NATS_READBACK_DIGEST:-} ]]; then
          printf '%s\n' "$FIXTURE_NATS_READBACK_DIGEST"
        else
          cat "$EVENTS.pushed"
        fi ;;
      *) exit 2 ;;
    esac ;;
  gh)
    case "$1 $2" in
      "api repos/$GITHUB_REPOSITORY/git/refs")
        ref='' sha=''
        shift 2
        while [ "$#" -gt 0 ]; do
          case $1 in
            --method) [ "$2" = POST ]; shift 2 ;;
            -f)
              case $2 in ref=*) ref=${2#ref=} ;; sha=*) sha=${2#sha=} ;; *) exit 2 ;; esac
              shift 2 ;;
            *) exit 2 ;;
          esac
        done
        [[ $ref == refs/tags/* && $sha =~ ^[0-9a-f]{40}$ ]]
        if [ -e "$ORIGIN_GIT/$ref" ]; then echo 'gh: Reference already exists (HTTP 422)' >&2; exit 1; fi
        printf '%s\n' "$sha" > "$ORIGIN_GIT/$ref"
        printf '{"ref":"%s","object":{"type":"commit","sha":"%s"}}\n' "$ref" "$sha" ;;
      "api repos/$GITHUB_REPOSITORY/releases/tags/"*)
        tag=${2##*/}
        if [ ! -f "$RELEASES/$tag" ]; then echo 'gh: Not Found (HTTP 404)' >&2; exit 1; fi
        draft=false prerelease=false
        [ ! -e "$RELEASES/$tag.draft" ] || draft=true
        [ ! -e "$RELEASES/$tag.prerelease" ] || prerelease=true
        case ${4:-} in
          .draft) echo "$draft" ;;
          '.draft == false and .prerelease == false')
            if $draft || $prerelease; then echo false; else echo true; fi ;;
          *)
            if [ "${3:-}" = --jq ]; then
              if $draft || $prerelease; then echo unpublished; else echo public; fi
            else
              printf '{"draft":%s,"prerelease":%s,"assets":[]}\n' "$draft" "$prerelease"
            fi ;;
        esac ;;
      'release create')
        event gh-release-create-attempt "${3:-}"
        tag=$3
        shift 3
        [[ $# -ge 7 && $1 == --repo && $2 == "$GITHUB_REPOSITORY" &&
           $3 == --verify-tag && $4 == --title && $5 == "$tag" &&
           $6 == --notes-file ]] || exit 2
        cp -- "$7" "$EVENTS.$tag.md"
        shift 7
        for asset in "$@"; do [ -f "$asset" ]; done
        if [ "${FIXTURE_CAPTURE_RELEASE_ASSETS:-false}" = true ]; then
          mkdir -- "$EVENTS.$tag.assets"
          cp -- "$@" "$EVENTS.$tag.assets/"
        fi
        : > "$RELEASES/$tag"
        event gh-release-create "$tag"
        event assets "$tag" "$@"
        event release "$tag" ;;
      'api graphql')
        query=''
        shift 2
        while [ "$#" -gt 0 ]; do
          [ "$1" = -f ] || exit 2
          case $2 in
            owner=*) [ "${2#owner=}" = "${GITHUB_REPOSITORY%%/*}" ] ;;
            name=*) [ "${2#name=}" = "${GITHUB_REPOSITORY#*/}" ] ;;
            query=*) query=${2#query=} ;;
            *) exit 2 ;;
          esac
          shift 2
        done
        lookup='(r[0-9]+): release\(tagName: "([^"]+)"\) \{ isDraft isPrerelease \}'
        answer=''
        while [[ $query =~ $lookup ]]; do
          tag=${BASH_REMATCH[2]} release=null
          if [ -f "$RELEASES/$tag" ]; then
            draft=false prerelease=false
            [ ! -e "$RELEASES/$tag.draft" ] || draft=true
            [ ! -e "$RELEASES/$tag.prerelease" ] || prerelease=true
            release="{\"isDraft\":$draft,\"isPrerelease\":$prerelease}"
          fi
          answer+="${answer:+,}\"${BASH_REMATCH[1]}\":$release"
          query=${query#*"${BASH_REMATCH[0]}"}
        done
        [ -n "$answer" ] || exit 2
        printf '{"data":{"repository":{%s}}}\n' "$answer" ;;
      'attestation verify')
        [[ ${FIXTURE_NATS_ATTESTED:-} == true && $3 == "oci://ghcr.io/cybermonklabs/legion/ci@$FIXTURE_DIGEST" ]] ;;
      *) event unanswered "${*//$'\n'/ }"; exit 2 ;;
    esac ;;
  bazel)
    name=${*: -1}
    name=${name#//bazel/images/}
    name=${name%%:*}
    case $1 in
      test | build) ;;
      info) printf '%s/bazel-out\n' "$PWD" ;;
      cquery)
        mkdir -p "bazel-out/$name"
        digest=$FIXTURE_DIGEST
        if [[ $name == postgres ]]; then
          digest=$FIXTURE_POSTGRES_DIGEST
          mkdir -p "bazel-out/$name/blobs/sha256"
          printf '%s' "$FIXTURE_POSTGRES_INDEX" > "bazel-out/$name/blobs/sha256/${digest#sha256:}"
        fi
        printf '{"manifests":[{"digest":"%s"}]}\n' "$digest" > "bazel-out/$name/index.json"
        printf '%s\n' "$name" ;;
      *) exit 2 ;;
    esac ;;
  npm)
    [[ "$*" == 'view --json --prefer-online '* ]]
    echo '"1.0.0"' ;;
  go)
    if [[ $* == *TestIntakeImageInventory* ]]; then
      for path in go.mod go.sum intake_inventory_test.go internal/testimage; do [ -e "$2/$path" ]; done
      [ -s "${*: -1}" ]
      event judge intake "$(<.fixture-revision)"
      [ "${FIXTURE_JUDGE_FAILURE:-}" != intake ]
      exit
    fi
    case "$*" in
      '-C packages/envoy/infra list -deps -f {{with .Module}}{{if .Main}}{{$.Dir}}{{end}}{{end}} ./cmd/...')
        printf '%s/fixture-dependency/%s-%s\n' "$PWD" "$GOOS" "$GOARCH" ;;
      '-C packages/envoy/infra list -m -f {{.GoMod}}') printf '%s/packages/envoy/infra/go.mod\n' "$PWD" ;;
      '-C packages/envoy/infra env GOWORK') printf '%s/go.work\n' "$PWD" ;;
      *) exit 2 ;;
    esac ;;
  build.sh)
    action=$1 name=pulumi-resource-$FIXTURE_PROVIDER_NAME; shift
    if [ "$action" = identity ]; then printf 'version=%s\nidentity=%s\n' "${FIXTURE_PROVIDER_NAME#aws-v}" "$FIXTURE_IDENTITY"; exit 0; fi
    event provider "$action"
    declare -A option=()
    while [ "$#" -gt 0 ]; do option[$1]=$2; shift 2; done
    [ "$action" = prepare ] || [ -s "${option[--source-archive]}" ]
    [ "$action" = verify ] || mkdir -p "${option[--output-dir]}"
    case $action in
      prepare) echo source > "${option[--output-dir]}/$name-source.tar.gz" ;;
      build)
        target=${option[--target]/\//-}; mkdir -p "${option[--work-dir]}/records"
        echo binary > "${option[--output-dir]}/$name-$target.tar.gz"
        printf '{"target":"%s"}\n' "$target" > "${option[--work-dir]}/records/$target.json" ;;
      verify) [ -s "${option[--archive]}" ]; [ "$FIXTURE_SCHEMA" = same ] ;;
      record)
        [ -s "${option[--records]}/linux-amd64.json" ]
        printf '{"identity":"%s"}\n' "$FIXTURE_RECORDED" > "${option[--output-dir]}/$name-build.json" ;;
      *) exit 2 ;;
    esac ;;
  *) exit 2 ;;
esac
'''


class ReleaseFixtures:
    def __init__(self, root):
        self.root = root
        self.root.mkdir()
        self.history = root / "history"
        subprocess.run(["git", "init", "-q", "-b", "main", str(self.history)], check=True)
        self.git("config", "user.name", "Release Fixture")
        self.git("config", "user.email", "fixture@example.invalid")
        self.git("config", "commit.gpgsign", "false")
        self.git("config", "gc.auto", "0")
        source = self.history / "packages/pi-envoy/source"
        source.parent.mkdir(parents=True)
        self.shas = []
        for index in range(8):
            source.write_text(f"source {index}\n")
            self.git("add", ".")
            self.git("commit", "-qm", f"fix: source {index}")
            self.shas.append(self.git("rev-parse", "HEAD"))
        self.seed = root / "seed"
        scripts = self.seed / "repo/.github/scripts"
        provider = self.seed / "repo/packages/envoy/infra/aws-provider"
        for directory in (scripts, provider, self.seed / "bin", self.seed / "temp/codex-envoy-tarball"):
            directory.mkdir(parents=True)
        dist_archive = self.seed / "repo/bazel/images/legion-dist/archive.sh"
        dist_archive.parent.mkdir(parents=True)
        for path in [scripts / f"release-{name}.sh" for name in (
            "plan", "create", "publish-npm", "push", "build-legion", "smoke-legion", "pi-envoy-version",
            "pi-legion-version", "claude-envoy-version", "claude-envoy-check-packed", "codex-envoy-check-packed",
            "build-agent-secrets", "build-envoy-infra", "smoke-envoy-infra", "publish-index", "registry-image", "npm-package-exists", "pi-dispatch-manifest",
            "check-daemon-rollback", "rollback-target",
        )] + [scripts / "repo-paths.sh", scripts / "check-loadtest-image.sh", provider / "build.sh", dist_archive] + [
            self.seed / "bin" / name for name in ("go", "docker", "skopeo", "gh", "npm", "bazel")
        ]:
            path.write_text(FIXTURE_PROGRAM)
            path.chmod(0o755)
        real_release = scripts / "real-release"
        real_release.mkdir()
        shutil.copy(SCRIPTS / "release-create.sh", real_release)
        shutil.copy(scripts / "release-push.sh", real_release)
        shutil.copy(SCRIPTS / "release-push.sh", scripts / "release-push-real.sh")
        for name in (PLAN_HELPER, RESERVE_HELPER, "changelog-families.jq", "check-private-names.sh",
                     "release-current-source.sh", "release-plan-envoy-infra.sh", "release-version-args.jq"):
            shutil.copy(SCRIPTS / name, scripts)
        for name in ("envoy-infra-targets.json", "go-release-targets.json", "release-version-args.json"):
            shutil.copy(SCRIPTS.parent / name, scripts.parent)
        (provider / "pins.json").write_text(json.dumps({"version": PROVIDER_VERSION}))
        (provider.parent / "go.mod").touch()
        (self.seed / "repo/go.work").touch()
        (self.seed / "repo/.omp-pin").write_text("omp@1.2.3\n")
        for path, package, family in (
            ("repo/packages/pi-envoy", "pi-envoy", "pi_envoy"),
            ("repo/packages/pi-legion", "pi-legion", "pi_legion"),
            ("repo/plugins/pi-dispatch", "pi-dispatch", "pi_dispatch"),
            ("repo/packages/claude-envoy", "claude-envoy", "claude_envoy"),
            ("temp/codex-envoy-tarball", "codex-envoy", "claude_envoy"),
        ):
            (self.seed / path).mkdir(parents=True, exist_ok=True)
            (self.seed / path / f"sjawhar-{package}.tgz").write_bytes(
                packed("package/package.json", {"name": f"@sjawhar/{package}", "version": FAMILIES[family][1]}))
        for name in ("legion-envoy-amd64", "merge-bot-check-amd64"):
            (self.seed / f"repo/packages/envoy/{name}.tar.gz").write_text(name)
        (self.seed / "temp/dispatch-grant.json").write_text("{}")
        repo = self.seed / "repo"
        for path in (
            ".bazelversion", ".github/ci-tools.yaml", "bazel/images/postgres/BUILD.bazel", "packages/pi-envoy/source",
            "bazel/images/legion-dist/BUILD.bazel",
            "packages/daemon/go.mod", "packages/daemon/docker/worker.Dockerfile", "packages/envoy/go.mod",
            "packages/envoy/go.sum", "packages/envoy/intake_inventory_test.go", "packages/envoy/internal/testimage/fixture.go",
            "packages/envoy/docker/Dockerfile", "packages/envoy/docker/merge-window.Dockerfile",
            "packages/envoy/docker/merge-proofs.Dockerfile",
            "packages/envoy/docker/intake-receiver.Dockerfile", "packages/envoy/docker/loadtest.Dockerfile",
        ):
            target = repo / path
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text("fixture\n")
        (scripts / "ci-tools.sh").write_text('''ci_tools_fetch() {
  local root directory
  root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
  directory=${2%/*}
  [ -s "$root/.github/ci-tools.yaml" ]
  printf '#!/bin/sh\\nexit 0\\n' > "$directory/crane"
  chmod +x "$directory/crane"
  tar -czf "$2" -C "$directory" crane
  rm -- "$directory/crane"
}
''')
        for workflow in WORKFLOWS.glob("*.yaml"):
            for name in re.findall(r"\./\.github/actions/([a-z0-9-]+)", workflow.read_text()):
                action = repo / ".github/actions" / name
                action.mkdir(parents=True, exist_ok=True)
                (action / "action.yml").write_text("{}\n")
        scan_action = Path(".github/actions/private-names-release-notes/action.yml")
        shutil.copy(SCRIPTS.parents[1] / scan_action, repo / scan_action)
        self.files = tuple(sorted(str(path.relative_to(repo)) for path in repo.rglob("*") if path.is_file()))
        self.jobs = {}
        self.guards = {}

    def git(self, *args):
        return subprocess.check_output(["git", "-C", str(self.history), *args], text=True).strip()

    def checkout(self, target, origin, sha):
        git_dir = target / ".git"
        shutil.copytree(self.history / ".git", git_dir, ignore=shutil.ignore_patterns("objects", "logs", "hooks", "COMMIT_EDITMSG"))
        (git_dir / "objects/info").mkdir(parents=True)
        (git_dir / "objects/info/alternates").write_text(str(self.history / ".git/objects") + "\n")
        (git_dir / "HEAD").write_text(sha + "\n")
        (git_dir / "refs/remotes/origin").mkdir(parents=True, exist_ok=True)
        (git_dir / "refs/remotes/origin/main").write_text((origin / "refs/heads/main").read_text())
        with (git_dir / "config").open("a") as config:
            config.write(f'\n[remote "origin"]\n\turl = {origin}\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n')


class ReleaseWorld:
    def __init__(self, root, fixtures):
        self.root = root.resolve()
        self.root.mkdir(parents=True)
        self.fixtures = fixtures
        self.seed = fixtures.seed
        self.origin = self.root / "origin.git"
        shutil.copytree(fixtures.history / ".git", self.origin, ignore=shutil.ignore_patterns("objects", "logs", "hooks", "index", "COMMIT_EDITMSG"))
        (self.origin / "objects/info").mkdir(parents=True)
        (self.origin / "objects/info/alternates").write_text(str(fixtures.history / ".git/objects") + "\n")
        with (self.origin / "config").open("a") as config:
            config.write("\n[core]\n\tbare = true\n")
        (self.origin / "refs/tags").mkdir(exist_ok=True)
        self.releases = self.root / "releases"
        self.releases.mkdir()
        self.base_sha = fixtures.shas[0]
        self.index = 1
        self.source_sha = fixtures.shas[self.index]
        self.main(self.source_sha)
        self.tag(PROVIDER_TAG, self.base_sha)
        self.set_release(PROVIDER_TAG)
        self.missing = {}

    def state(self):
        return {str(path.relative_to(self.root)): path.read_text()
                for base in (self.origin / "refs", self.releases) for path in base.rglob("*") if path.is_file()}

    def relevant_state(self, text):
        prefixes = tuple(prefix for prefix in (*(row[0] for row in FAMILIES.values()), "envoy-infra-aws-v") if prefix in text)
        return {path: value for path, value in self.state().items()
                if path.endswith("refs/heads/main") or Path(path).name.startswith(prefixes)}

    def replay_state(self, changed, removed):
        for path, value in changed.items():
            target = self.root / path
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text(value)
        for path in removed:
            (self.root / path).unlink(missing_ok=True)

    def main(self, sha):
        (self.origin / "refs/heads/main").write_text(sha + "\n")

    def commit(self, subject="", branch="main"):
        self.index += 1
        sha = self.fixtures.shas[self.index]
        (self.origin / f"refs/heads/{branch}").write_text(sha + "\n")
        return sha

    def tag(self, name, sha):
        path = self.origin / "refs/tags" / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(sha + "\n")

    def delete_tag(self, name):
        (self.origin / "refs/tags" / name).unlink(missing_ok=True)

    def tag_commit(self, name):
        path = self.origin / "refs/tags" / name
        return path.read_text().strip() if path.exists() else None

    def set_release(self, tag, *, draft=False, prerelease=False):
        (self.releases / tag).touch()
        for suffix, enabled in (("draft", draft), ("prerelease", prerelease)):
            path = self.releases / f"{tag}.{suffix}"
            if enabled:
                path.touch()
            else:
                path.unlink(missing_ok=True)


def expected_effects(sha):
    return {
        "pi_envoy": [("npm", "@sjawhar/pi-envoy", "33.4.5"), ("release", "pi-envoy-v33.4.5")],
        "pi_legion": [("npm", "@sjawhar/pi-legion", "44.5.6"), ("release", "pi-legion-v44.5.6")],
        "pi_dispatch": [("npm", "@sjawhar/pi-dispatch", "77.8.9"), ("release", "pi-dispatch-v77.8.9")],
        "claude_npm": [("npm", "@sjawhar/claude-envoy", "55.6.7")],
        "codex_npm": [("npm", "@sjawhar/codex-envoy", "55.6.7")],
        "claude_release": [("release", "claude-envoy-v55.6.7")],
        "worker": [("image", f"{WORKER_IMAGE}:sha-{sha[:12]}")],
        "worker_version": [("image", f"{WORKER_IMAGE}:11.2.3")],
        "legion_release": [("release", "legion-v11.2.3")],
        "dist": [("image", f"{DIST_IMAGE}:11.2.3")],
        "listener": [(kind, f"{LISTENER_IMAGE}{part}{commit}") for part in ("", "-merge-window", "-intake-receiver", "-merge-proofs")
                     for kind, commit in (("index", ""), ("image", f":{sha}"))],
        "listener_version": [("image", f"{LISTENER_IMAGE}:22.3.4"), ("release", "legion-envoy-v22.3.4"), ("pin", "legion-envoy-v22.3.4")],
        "infra": [("release", "envoy-infra-v66.7.8")],
        "nats": [("image", f"ghcr.io/cybermonklabs/legion/ci:nats-hub-sha-{sha}")],
        "postgres": [("image", f"ghcr.io/cybermonklabs/legion/ci:postgres-fixture-sha-{sha}")],
        "provider": [("release", PROVIDER_TAG)],
    }


class WorkflowRun:
    def __init__(self, name, world, workflow_name="release.yaml", *, sha="", skipped=(), deferred=(), superseded=(),
                 unplanned=(), answers=None, failures=(), event="push", ref="refs/heads/main", cancel_after=None,
                 plant=None, action="", schema="same", recorded=PROVIDER_IDENTITY, real_plan=False,
                 on_before_job=None, on_after_job=None, on_before_step=None, versions=None, source_commit="",
                 judge_failure="", unnoted=(), workflow_ref="", inputs=None, real_notes_jobs=(), plan_helper=None,
                 reserve_helper=None, notes=None, real_notes_scan_steps=(), rollback_refused=False, rollback_target=""):
        self.name, self.world = name, world
        self.sha = sha or world.source_sha
        self.failures = set(failures)
        self.plant = plant or {}
        self.event, self.ref, self.cancel_after, self.cancelled = event, ref, cancel_after, False
        self.on_before_job, self.on_after_job = on_before_job or {}, on_after_job or {}
        self.on_before_step = on_before_step or {}
        self.real_notes_jobs = set(real_notes_jobs)
        self.real_notes_scan_steps = set(real_notes_scan_steps)
        self.helpers = {PLAN_HELPER: plan_helper or SCRIPTS / PLAN_HELPER,
                        RESERVE_HELPER: reserve_helper or SCRIPTS / RESERVE_HELPER}
        self.inputs = {"source_commit": source_commit, "request_id": "", "rollback_target": rollback_target} if event == "workflow_dispatch" else {}
        if inputs is not None:
            self.inputs = inputs
        self.root = world.root / f"run-{name}"
        self.root.mkdir()
        self.events, self.planned = self.root / "events", self.root / "events.plans"
        self.events.touch()
        self.planned.touch()
        self.artifacts, self.saved_calls, self.job_results = {}, {}, {}
        self.step_results = {}
        rows = []
        notes_dir = self.root / "fixture-notes"
        self.notes_digests = {}
        if notes:
            notes_dir.mkdir()
            for family, content in notes.items():
                prefix = FAMILIES[family][0]
                (notes_dir / f"{prefix}.md").write_bytes(content)
                self.notes_digests[family] = hashlib.sha256(content).hexdigest()
        for family, (prefix, version, previous, _, has_npm) in FAMILIES.items():
            if family in unplanned:
                continue
            version = (versions or {}).get(family, version)
            is_sup = family in superseded
            is_skip = is_sup or family in skipped
            rows.append("|".join((prefix, "" if is_skip else version, previous, string(is_skip), string(is_sup),
                                  "" if is_sup else previous if is_skip else version if has_npm else "", string(family in unnoted))))
        replies = {FAMILIES[family][0] + FAMILIES[family][1]: (0, "state=deferred") for family in deferred} | (answers or {})
        self.base = {key: value for key, value in os.environ.items()
                     if not re.match(r"(GIT|GH|GITHUB|OMP|PI|JJ|LEGION|SSH|ACTIONS|DEPLOY|PRIVATE_NAME)_", key)} | {
            "PATH": f"{world.seed / 'bin'}:{os.environ['PATH']}", "EVENTS": str(self.events),
            "ORIGIN_GIT": str(world.origin), "RELEASES": str(world.releases), "FIXTURE_PLANS": "\n".join(rows),
            "FIXTURE_ANSWERS": "\n".join(f"{tag}|{status}|{answer}" for tag, (status, answer) in replies.items()),
            "FIXTURE_NOTES_DIR": str(notes_dir) if notes else "",
            "FIXTURE_DIGEST": IMAGE_DIGEST, "FIXTURE_ACTION": action, "FIXTURE_SCHEMA": schema,
            "FIXTURE_POSTGRES_INDEX": POSTGRES_INDEX, "FIXTURE_POSTGRES_DIGEST": POSTGRES_DIGEST,
            "FIXTURE_RECORDED": recorded, "FIXTURE_IDENTITY": PROVIDER_IDENTITY,
            "FIXTURE_PROVIDER_NAME": f"aws-v{PROVIDER_VERSION}", "REAL_PLAN": string(real_plan), "REAL_SCRIPTS": str(SCRIPTS),
            "FIXTURE_ROLLBACK_REFUSED": string(rollback_refused),
            "FIXTURE_JUDGE_FAILURE": judge_failure,
            "GITHUB_SHA": self.sha, "GITHUB_EVENT_NAME": event, "GITHUB_REF": ref,
            "GITHUB_REPOSITORY": "example/project", "GITHUB_SERVER_URL": "https://github.example.invalid",
            "GITHUB_WORKFLOW_REF": workflow_ref or f"example/project/.github/workflows/{workflow_name}@{ref}",
            "GITHUB_WORKFLOW_SHA": self.sha,
            "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
        }
        self.results = self.run_document(workflow_name, self.inputs, "")

    def ledger(self, *kinds):
        rows = [tuple(line.split("\t")) for line in self.events.read_text().splitlines()]
        return [row for row in rows if not kinds or row[0] in kinds]

    def record(self, *row):
        with self.events.open("a") as stream:
            stream.write("\t".join(row) + "\n")

    def context(self, scoped, document, job, results, inputs):
        needs = job.get("needs", [])
        ctx = {"needs": {name: results[name] for name in ([needs] if isinstance(needs, str) else needs)},
               "steps": {}, "inputs": inputs, "env": {}, "runner": {"temp": str(self.root / scoped.replace("/", "__") / "temp")},
               "github": {"event_name": self.event, "ref": self.ref, "sha": self.sha, "token": "fixture-token",
                          "repository": "example/project", "actor": "fixture",
                          "workflow_ref": self.base["GITHUB_WORKFLOW_REF"], "workflow_sha": self.sha},
               "matrix": {"arch": "amd64", "target": "linux/amd64", "name": "linux-amd64"},
               "secrets": {"PRIVATE_NAME_TERMS": PRIVATE_NAME_TERM, "DEPLOY_KEY": "fixture-key"}}
        for key, value in document.get("env", {}).items():
            ctx["env"][key] = rendered(value, ctx)
        return ctx

    @staticmethod
    def ancestors_succeeded(document, results, name):
        needs = document["jobs"][name].get("needs", [])
        return all(results[need]["result"] == "success" and WorkflowRun.ancestors_succeeded(document, results, need)
                   for need in ([needs] if isinstance(needs, str) else needs))

    def met(self, item, ctx, successful):
        successful = successful and not self.cancelled
        status, value = eval_expr(item.get("if", "success()"), ctx, successful, self.cancelled)
        return truthy(value) and (status or successful)

    def run_document(self, workflow, inputs, prefix):
        document = load_workflow(workflow)
        results = {}
        for job_id, job in document["jobs"].items():
            scoped = prefix + job_id
            ctx = self.context(scoped, document, job, results, inputs)
            ctx["workflow_file"] = workflow
            if not self.met(job, ctx, self.ancestors_succeeded(document, results, job_id)):
                result = {"result": "skipped", "outputs": {}}
            elif scoped in self.failures or job_id in self.failures:
                result = {"result": "failure", "outputs": {}}
            else:
                for key, value in job.get("env", {}).items():
                    ctx["env"][key] = rendered(value, ctx)
                if scoped in self.on_before_job:
                    self.on_before_job[scoped](self)
                if "uses" in job:
                    called_name = Path(job["uses"]).name
                    called = load_workflow(called_name)
                    definition = workflow_on(called).get("workflow_call") or {}
                    call_inputs = {key: value.get("default", "") for key, value in (definition.get("inputs") or {}).items()}
                    call_inputs |= {key: rendered(value, ctx) for key, value in (job.get("with") or {}).items()}
                    self.saved_calls[scoped] = (called_name, copy.deepcopy(call_inputs))
                    sub_results = self.run_document(called_name, call_inputs, scoped + "/")
                    outputs = {key: string(rendered(value["value"], {"jobs": sub_results}))
                               for key, value in (definition.get("outputs") or {}).items()}
                    statuses = {value["result"] for value in sub_results.values()}
                    result = {"result": "failure" if "failure" in statuses else "success", "outputs": outputs}
                else:
                    permissions = job.get("permissions", document.get("permissions"))
                    writes = permissions is None or permissions == "write-all" or (
                        isinstance(permissions, dict) and "write" in permissions.values())
                    if self.event == "workflow_dispatch" and writes:
                        self.record("exposed", scoped, "write token")
                    if self.event == "workflow_dispatch" and job.get("cache-mode", document.get("cache-mode")) not in ("read", "none"):
                        self.record("exposed", scoped, "writable cache")
                    kind = "publisher" if writes else "control" if job_id in ("plan_releases", "targets", "image_source", "ref") else "build"
                    matrix = (job.get("strategy") or {}).get("matrix")
                    targets = rendered(matrix["target"], ctx) if isinstance(matrix, dict) and "target" in matrix else [None]
                    outcomes = []
                    for index, target in enumerate(targets):
                        leg = f"{scoped}.{index}" if index else scoped
                        if target:
                            env, ctx = ctx["env"], self.context(leg, document, job, results, inputs)
                            ctx |= {"env": env, "matrix": {"target": target}, "strategy": {"job-index": index},
                                    "workflow_file": workflow}
                        outcomes.append(self.run_steps(leg, job_id, job, ctx, kind))
                        self.step_results[leg] = ctx["steps"]
                    result = {"result": "failure" if "failure" in outcomes else "success",
                              "outputs": {key: string(rendered(value, ctx)) for key, value in (job.get("outputs") or {}).items()}}
                if scoped in self.on_after_job:
                    self.on_after_job[scoped](self)
            results[job_id] = result
            self.job_results[scoped] = result
            if scoped == self.cancel_after or job_id == self.cancel_after:
                self.cancelled = True
        return results

    def rerun_call(self, scoped):
        self.failures.clear()
        name, inputs = self.saved_calls[scoped]
        return self.run_document(name, inputs, scoped + "_rerun/")

    def normalized(self, value):
        text = json.dumps(value, sort_keys=True)
        for path, marker in ((self.root, "<run>"), (self.world.root, "<world>"), (self.world.seed, "<seed>")):
            text = text.replace(str(path), marker)
        return text

    def restore(self, value):
        return json.loads(value.replace("<run>", str(self.root)).replace("<world>", str(self.world.root)).replace("<seed>", str(self.world.seed)))

    def output_files(self, safe):
        paths = [*self.root.glob("events.*.md"), self.root / f"{safe}.summary"]
        if self.base.get("FIXTURE_CAPTURE_RELEASE_ASSETS") == "true":
            paths.extend(self.root.glob("events.*.assets/*"))
        return {str(path.relative_to(self.root)): path.read_bytes() for path in paths if path.is_file()}

    def run_steps(self, scoped, job_id, job, ctx, kind):
        safe = scoped.replace("/", "__")
        base = self.base
        if scoped in self.real_notes_jobs:
            base = base | {"FIXTURE_REAL_NOTES": "true"}
        job_text = json.dumps(job)
        readers = {"FIXTURE_PLANS": ("release-plan",), "FIXTURE_ANSWERS": ("--reserve", RESERVE_HELPER),
                   "FIXTURE_MULTILINE_NOTES": (PLAN_HELPER,), "FIXTURE_NOTES_DIR": (PLAN_HELPER,),
                   "FIXTURE_ACTION": ("aws-provider-decision",), "FIXTURE_SCHEMA": ("build.sh verify",),
                   "FIXTURE_RECORDED": ("build.sh record",),
                   "FIXTURE_JUDGE_FAILURE": ("TestIntakeImageInventory", "check-loadtest-image")}
        fixture_values = {key: value for key, value in base.items() if key.startswith("FIXTURE_")
                          and (key not in readers or any(reader in job_text for reader in readers[key]))}
        visible = {key: value for key, value in ctx.items() if key not in ("needs", "inputs")}
        read = expression_values({key: value for key, value in job.items() if key not in ("if", "env", "outputs")}, ctx)
        downloads = {}
        for step in job["steps"]:
            uses = step.get("uses", "")
            if uses.startswith("actions/download-artifact@") or uses == "./.github/actions/private-names-release-notes":
                options = {key: rendered(value, ctx) for key, value in (step.get("with") or {}).items()}
                pattern = options.get("name", options.get("pattern", options.get("artifact")))
                for name, files in self.artifacts.items():
                    if fnmatch.fnmatchcase(name, pattern):
                        downloads[name] = self.plant.get(name, dict)(files)
        state = self.world.relevant_state(job_text + json.dumps(ctx)) if kind == "publisher" else {}
        stateful_plan = self.base["REAL_PLAN"] == "true" and job_id in ("plan_releases", "reserve_releases")
        helper_inputs = {}
        if job_id in ("plan_releases", "reserve_releases"):
            seeded = self.world.seed / "repo/.github"
            files = self.helpers if job_id == "reserve_releases" else self.helpers | {
                name: seeded / name for name in ("release-version-args.json", "go-release-targets.json", "envoy-infra-targets.json")
            }
            helper_inputs = {name: hashlib.sha256(path.read_bytes()).hexdigest() for name, path in files.items()}
            helper_inputs["workflow_ref"] = base["GITHUB_WORKFLOW_REF"]
            if job_id == "plan_releases":
                helper_inputs["notes"] = self.notes_digests
        step_keys = [step.get("id", step.get("name", f"#{index}")) for index, step in enumerate(job["steps"])]
        targeted_failure = any(f"{name}:{key}" in self.failures for name in (scoped, job_id) for key in step_keys)
        scans = [key for key in step_keys if f"{scoped}:{key}" in self.real_notes_scan_steps]
        step_hook = any(f"{scoped}:{key}" in self.on_before_step for key in step_keys)
        cacheable = not stateful_plan and not targeted_failure and not scans and not step_hook
        cache_key = self.normalized((scoped, job, visible, read, self.cancelled, fixture_values,
                                     helper_inputs, state, self.world.missing, {
            name: {path: hashlib.sha256(data).hexdigest() for path, data in files.items()} for name, files in downloads.items()
        }))
        if cacheable and cache_key in self.world.fixtures.jobs:
            outcome, steps, artifacts, events, planned, outputs, changed, removed = self.world.fixtures.jobs[cache_key]
            ctx["steps"] = self.restore(steps)
            self.artifacts.update(copy.deepcopy(artifacts))
            for row in self.restore(events):
                self.record(*row)
            with self.planned.open("ab") as stream:
                stream.write(self.restore(planned).encode())
            for name, value in outputs.items():
                path = self.root / name
                if path.parent != self.root:
                    path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(value)
            self.world.replay_state(changed, removed)
            return outcome
        previous_artifacts = self.artifacts.copy()
        previous_events = len(self.ledger())
        previous_planned = self.planned.stat().st_size
        previous_outputs = self.output_files(safe)
        previous_state = self.world.state() if kind == "publisher" else {}
        repo, temp = self.root / safe / "repo", Path(ctx["runner"]["temp"])
        repo.mkdir(parents=True)
        temp.mkdir(parents=True)
        if kind == "build":
            shutil.copytree(self.world.seed / "temp", temp, dirs_exist_ok=True)
        failed = False
        for index, step in enumerate(job["steps"]):
            key = step.get("id", step.get("name", f"#{index}"))
            if f"{scoped}:{key}" in self.on_before_step:
                self.on_before_step[f"{scoped}:{key}"](self)
            outcome, outputs = "skipped", {}
            if self.met(step, ctx, not failed):
                done = f"{scoped}:{key}" not in self.failures and f"{job_id}:{key}" not in self.failures
                if done:
                    done, outputs = self.run_step(scoped, job_id, key, step, job, ctx, kind, repo, temp, base)
                outcome = "success" if done else "failure"
                failed |= not done and not truthy(rendered(step.get("continue-on-error", False), ctx))
            ctx["steps"][key] = {"outcome": outcome, "outputs": outputs}
        outcome = "failure" if failed and not truthy(rendered(job.get("continue-on-error", False), ctx)) else "success"
        if cacheable and not failed:
            outputs = {name: value for name, value in self.output_files(safe).items() if previous_outputs.get(name) != value}
            current_state = self.world.state() if kind == "publisher" else {}
            self.world.fixtures.jobs[cache_key] = (
                outcome, self.normalized(ctx["steps"]),
                {name: files for name, files in self.artifacts.items() if previous_artifacts.get(name) != files},
                self.normalized(self.ledger()[previous_events:]),
                self.normalized(self.planned.read_bytes()[previous_planned:].decode()),
                outputs,
                {path: value for path, value in current_state.items() if previous_state.get(path) != value},
                tuple(previous_state.keys() - current_state.keys()),
            )
        return outcome

    @staticmethod
    def revision(path):
        for directory in (path, *path.parents):
            marker = directory / ".fixture-revision"
            if marker.is_file():
                return marker.read_text()
        raise AssertionError(f"No checkout owns {path}")

    def checkout(self, repo, options, ctx, kind):
        revision = options.get("ref") or ctx["github"]["sha"]
        target = repo / options.get("path", ".")
        target.mkdir(parents=True, exist_ok=True)
        if options.get("persist-credentials", True) is not False:
            self.record("exposed", options.get("path", "."), "persisted checkout credential")
        if kind != "build":
            self.world.fixtures.checkout(target, self.world.origin, revision)
        patterns = str(options.get("sparse-checkout", "")).split()
        cone = options.get("sparse-checkout-cone-mode", True)
        for path in self.world.fixtures.files:
            if path not in self.world.missing.get(revision, ()) and sparse_match(path, patterns, cone):
                destination = target / path
                destination.parent.mkdir(parents=True, exist_ok=True)
                source = self.helpers.get(path.removeprefix(".github/scripts/"), self.world.seed / "repo" / path)
                shutil.copy(source, destination)
                if path in (f".github/scripts/{PLAN_HELPER}", f".github/scripts/{RESERVE_HELPER}"):
                    destination.chmod(0o755)
        (target / ".fixture-revision").write_text(revision)
        if kind != "build" and options.get("fetch-depth", 1) == 1:
            (target / ".git/shallow").write_text(revision + "\n")

    def run_step(self, scoped, job_id, key, step, job, ctx, kind, repo, temp, base):
        options = {name: rendered(value, ctx) for name, value in (step.get("with") or {}).items()}
        if job_id == "dist_build" and key == "archive":
            cwd = repo / job["defaults"]["run"]["working-directory"]
            self.world.fixtures.checkout(cwd, self.world.origin, self.revision(cwd))
        action = step.get("uses", "").split("@")[0]
        if action.startswith("./.github/actions/") and not (repo / action / "action.yml").is_file():
            self.record("failure", scoped, key, f"missing local action {action}")
            return False, {}
        if action == "actions/checkout":
            self.record("checkout", job_id, string(options.get("fetch-depth", 1)), string(options.get("filter", "")))
            self.checkout(repo, options, ctx, kind)
        elif action == "actions/upload-artifact":
            path = Path(options["path"])
            if not path.is_absolute():
                path = repo / path
            parent = path if path.is_dir() else path.parent
            files = {str(file.relative_to(parent)): file.read_bytes()
                     for file in parent.glob("**/*" if path.is_dir() else path.name) if file.is_file()}
            if not files:
                raise AssertionError((self.name, scoped, "uploads no file", options))
            self.artifacts[options["name"]] = files
        elif action == "./.github/actions/private-names-release-notes" and f"{scoped}:{key}" in self.real_notes_scan_steps:
            composite = yaml.safe_load((repo / action / "action.yml").read_text())
            inputs = {name: spec.get("default", "") for name, spec in composite["inputs"].items()} | options
            action_ctx = ctx | {"inputs": inputs, "steps": {}, "github": ctx["github"] | {"workspace": str(repo)},
                                "notes_scan": key}
            for index, child in enumerate(composite["runs"]["steps"]):
                child_key = child.get("id", f"#{index}")
                outcome, outputs = "skipped", {}
                if self.met(child, action_ctx, True):
                    succeeded, outputs = self.run_step(scoped, job_id, child_key, child, {},
                                                       action_ctx, kind, repo, temp, base)
                    if not succeeded:
                        return False, {}
                    outcome = "success"
                action_ctx["steps"][child_key] = {"outcome": outcome, "outputs": outputs}
            return True, {}
        elif action in ("actions/download-artifact", "./.github/actions/private-names-release-notes"):
            pattern = options.get("name", options.get("pattern", options.get("artifact")))
            found = [name for name in self.artifacts if fnmatch.fnmatchcase(name, pattern)]
            if action == "actions/download-artifact":
                destination = Path(options.get("path", "."))
                if not destination.is_absolute():
                    destination = repo / destination
                for name in found:
                    artifact_dir = destination if "name" in options or options.get("merge-multiple") or len(found) == 1 else destination / name
                    for relative, content in self.plant.get(name, dict)(self.artifacts[name]).items():
                        target = artifact_dir / relative
                        target.parent.mkdir(parents=True, exist_ok=True)
                        target.write_bytes(content)
            return bool(found), {}
        elif action == "./.github/actions/worker-notice-sources":
            self.record("notices", self.revision(repo), self.revision(repo / options["source-directory"]))
            return True, {"build-contexts": f"worker-notice-sources={temp}/worker-notice-sources"}
        elif action == "actions/attest-build-provenance":
            if options.get("subject-name") == DIST_IMAGE:
                if options.get("subject-digest") != IMAGE_DIGEST:
                    raise AssertionError(("distribution attestation subject", options))
                self.record("dist-signer", ctx["workflow_file"])
            self.record("attest", options.get("subject-name", options.get("subject-path")))
            if "subject-digest" in options:
                self.record("attest-image", options["subject-name"], options["subject-digest"])
        elif action == "actions/setup-go" and "go-version-file" in options:
            version = repo / options["go-version-file"]
            if not version.is_file():
                self.record("failure", scoped, key, f"missing Go version file {version}")
                return False, {}
            self.record("toolchain", job_id, self.revision(version))
        elif action == "docker/build-push-action":
            context, dockerfile = repo / options["context"], repo / options["file"]
            if not context.is_dir() or not dockerfile.is_file():
                self.record("failure", scoped, key, f"missing image source {dockerfile}")
                return False, {}
            revision = self.revision(context)
            build_args, labels = options.get("build-args", "").splitlines(), options.get("labels", "").splitlines()
            tags = options.get("tags", "").splitlines()
            if job_id in ("worker_image", "worker_image_test"):
                self.record("worker-input", revision, options.get("build-contexts", ""), *build_args, *labels)
            elif options.get("target") != "dist-input":
                self.record("image-input", job_id, revision, self.revision(dockerfile), string(options.get("load", False)), *tags, *build_args)
            if options.get("load"):
                with (temp / "loaded-images").open("a") as stream:
                    stream.writelines(tag + "\n" for tag in tags)
            if options.get("outputs"):
                destination = dict(part.split("=", 1) for part in options["outputs"].split(","))["dest"]
                if options.get("target") == "dist-input":
                    self.record("dist-input", revision, self.revision(dockerfile), options["build-contexts"], *build_args)
                    Path(destination).mkdir()
                else:
                    Path(destination).write_bytes(oci_bytes(IMAGE_DIGEST))
        elif key == "contract_order":
            self.record("contract-stamp", job_id)
            return True, {"stamp": "v1:fixture"}
        elif "run" in step and (kind != "build" or re.search(
            r"scripts/(release-(plan|build|smoke|check-daemon-rollback|rollback-target|\w+-\w+-(version|check-packed)|pi-dispatch-manifest\.sh)|repo-paths|check-loadtest-image)"
            r"|aws-provider/(build\.sh|pins\.json)|worker\.oci\.tar|bazel/images/|LOADTEST_DOCKERFILE|TestIntakeImageInventory|\bgh\b", step["run"]
        )) and key != "go":
            values = {name: string(value) for name, value in (ctx["env"] | {
                name: rendered(value, ctx) for name, value in (step.get("env") or {}).items()
            }).items()}
            guard_key = None
            if "release-current-source.sh" in step["run"]:
                state = self.world.relevant_state(step["run"] + json.dumps(values))
                guard_key = self.normalized((step["run"], values, self.sha, self.event, self.ref, state))
                if guard_key in self.world.fixtures.guards:
                    return self.world.fixtures.guards[guard_key]
            output = temp / "github-output"
            environment = temp / "github-env"
            output.write_text("")
            environment.write_text("")
            defaults = (job.get("defaults") or {}).get("run") or {}
            directory = rendered(step.get("working-directory", defaults.get("working-directory", ".")), ctx)
            proc = subprocess.run(["bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", step["run"]],
                                  cwd=repo / directory, capture_output=True, text=True,
                                  env=base | {"GITHUB_WORKSPACE": str(repo), "RUNNER_TEMP": str(temp), "GITHUB_OUTPUT": str(output),
                                              "GITHUB_ENV": str(environment),
                                              "GITHUB_STEP_SUMMARY": str(self.root / f"{scoped.replace('/', '__')}.summary")} | values)
            if "notes_scan" in ctx:
                self.record("notes-scan", scoped, ctx["notes_scan"], str(proc.returncode),
                            repr(proc.stdout), repr(proc.stderr))
            if proc.returncode:
                self.record("failure", scoped, key, repr(proc.stderr))
            ctx["env"].update(line.split("=", 1) for line in environment.read_text().splitlines() if "=" in line)
            if proc.returncode == 0 and ".github/scripts/release-pi-envoy-version.sh" in step["run"]:
                archive = repo / "packages/pi-envoy/sjawhar-pi-envoy.tgz"
                archive.write_bytes(packed("package/package.json", {"name": "@sjawhar/pi-envoy", "version": values["VERSION"]}))
            result = proc.returncode == 0, dict(line.split("=", 1) for line in output.read_text().splitlines() if "=" in line)
            if guard_key is not None and result[0]:
                self.world.fixtures.guards[guard_key] = result
            return result
        return True, {}

    def assert_published(self, *groups):
        if self.ledger("unanswered"):
            raise AssertionError(f"{self.name}: a release asks GitHub for more than tags and releases: {self.ledger('unanswered')}")
        wanted = Counter(effect for group in groups for effect in expected_effects(self.sha)[group])
        seen = Counter(row[:3] if row[0] == "npm" else row for row in self.ledger("npm", "release", "image", "index", "pin"))
        if seen != wanted:
            raise AssertionError(f"{self.name}: missing={wanted - seen} unexpected={seen - wanted} failures={self.ledger('failure')}")
        if self.ledger("exposed"):
            raise AssertionError(f"{self.name}: credential exposed: {self.ledger('exposed')}")
        for _, package, version, manifest in self.ledger("npm"):
            actual = json.loads(manifest)
            if actual != {"name": package, "version": version}:
                raise AssertionError((package, version, actual))


def simulate_queue(config, arrivals):
    active, waiting, cancelled = None, [], []
    for run in arrivals:
        if active is None:
            active = run
        elif truthy(config.get("cancel-in-progress")):
            cancelled.extend([active, *waiting])
            active, waiting = run, []
        elif config.get("queue", "single") == "max":
            waiting.append(run)
        else:
            cancelled.extend(waiting)
            waiting = [run]
    return [active, *waiting], cancelled


def release_runs(arrivals):
    """For each concurrency group of release.yaml, the runs GitHub keeps, the running one first, and
    those it cancels, when every (run id, event[, head commit message]) arrives before the first run
    of its group ends. A push with no message given has a one-line message."""
    config = load_workflow("release.yaml")["concurrency"]
    groups = {}
    for run_id, event, *message in arrivals:
        github = {"event_name": event, "run_id": run_id}
        if event == "push":
            github["event"] = {"head_commit": {"message": message[0] if message else f"fix: change {run_id}"}}
        group = rendered(config["group"], {"github": github})
        groups.setdefault(group, []).append(run_id)
    return {group: simulate_queue(config, runs) for group, runs in groups.items()}


def inner_queues():
    """The concurrency group of planning, of the provider's reservation and of each signer, by the
    workflow or job that holds it; release.yaml's own group, which a whole run holds, is not one."""
    return {
        scope: item["concurrency"]
        for filename in ("release.yaml", "dispatch-grant-backfill.yaml", "worker-image.yaml", "release-envoy-listener.yaml",
                         "release-envoy-infra.yaml", "aws-provider.yaml")
        for scope, item in [(filename, load_workflow(filename)),
                            *((f"{filename}/{name}", job) for name, job in load_workflow(filename)["jobs"].items())]
        if scope != "release.yaml" and str((item.get("concurrency") or {}).get("group", "")).startswith("release-")
    }


def check_test_image_tags(workflows, work):
    (work / "bin").mkdir()
    listener = yaml.safe_load((workflows / "release-envoy-listener.yaml").read_text())
    steps = listener["jobs"]["publish_test_images"]["steps"]
    [source] = [s["run"] for s in steps if s.get("id") == "source"]
    [recipe_step] = [s for s in steps if s.get("id") == "recipes"]
    [publish_step] = [s for s in steps if s.get("name") == "Publish only commit-tagged test images"]
    publish = publish_step["run"]
    repo = "example/project"
    sha = "1f3c11ddba500baf7e6fb54fa53c941ff1936b91"
    old = "a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7"
    current = "b20773220d2e17ffa9ad8a0d576d1c478bf95008"
    digest = "sha256:" + "8" * 64
    postgres_digest = "sha256:" + "6" * 64
    dist_digest = "sha256:" + "7" * 64
    index_digest = "sha256:" + hashlib.sha256(b"fixture index").hexdigest()
    root = work / "test-images"
    inputs = work / "test-image-inputs"
    downloaded = root / "oci"
    archives = {
        "worker": [("worker-oci/worker.oci.tar", "index.json")],
        "ci": [("nats-hub-oci/nats-hub.oci.tar", "./index.json")],
        "postgres-fixture": [("postgres-fixture-oci/postgres-fixture.oci.tar", "./index.json")],
        "dist": [("legion-dist-oci/dist.oci.tar", "./index.json")],
        **{
            image: [(f"{artifact}-{arch}/{archive}-{arch}.oci.tar", "index.json") for arch in ("amd64", "arm64")]
            for image, artifact, archive in (
                ("envoy", "envoy-image-oci", "envoy"),
                ("loadtest", "loadtest-oci", "loadtest"),
                ("envoy-merge-window", "merge-window-image-oci", "envoy-merge-window"),
                ("envoy-intake-receiver", "intake-receiver-image-oci", "envoy-intake-receiver"),
            )
        },
    }
    def index_json(entry_digest):
        return json.dumps({"manifests": [{"digest": entry_digest}]}).encode()

    def write_archive(path, entries):
        with tarfile.open(path, "w") as image_archive:
            for member, data in entries:
                info = tarfile.TarInfo(member)
                info.size = len(data)
                image_archive.addfile(info, io.BytesIO(data))

    for image, entries in archives.items():
        for archive, member in entries:
            path = inputs / archive
            path.parent.mkdir(parents=True)
            entry_digest = {"dist": dist_digest, "postgres-fixture": postgres_digest}.get(image, digest)
            write_archive(path, [(member, index_json(entry_digest))])
    root.mkdir()
    bazel, images, old_images, postgres_tree, blob = [digit * 40 for digit in "12345"]
    old_bazel = "6" * 40
    packages, envoy, docker, old_docker, loadtest = [digit * 40 for digit in "789ab"]
    dist_tree = "fa" * 20
    postgres_only_bazel, postgres_only_images = "af" * 20, "be" * 20
    git_trees = {
        sha: [("bazel", "tree", bazel), ("packages", "tree", packages)],
        old: [("bazel", "tree", old_bazel), ("packages", "tree", "c" * 40)],
        current: [("bazel", "tree", postgres_only_bazel), ("packages", "tree", packages)],
        bazel: [("images", "tree", images)],
        old_bazel: [("images", "tree", old_images)],
        images: [("postgres", "tree", postgres_tree), ("legion-dist", "tree", dist_tree)],
        postgres_only_bazel: [("images", "tree", postgres_only_images)],
        postgres_only_images: [("postgres", "tree", postgres_tree)],
        old_images: [("nats-hub", "tree", "0" * 40)],
        postgres_tree: [("BUILD.bazel", "blob", blob)],
        dist_tree: [("BUILD.bazel", "blob", blob)],
        packages: [("envoy", "tree", envoy)],
        envoy: [("docker", "tree", docker)],
        docker: [("loadtest.Dockerfile", "blob", loadtest)],
        "c" * 40: [("envoy", "tree", "d" * 40)],
        "d" * 40: [("docker", "tree", old_docker)],
        old_docker: [("envoy.Dockerfile", "blob", "e" * 40)],
    }
    curl = work / "bin" / "curl"
    curl.write_text(f"""#!/usr/bin/env python3
import json
import os
import sys

trees = {git_trees!r}
base = os.environ["GITHUB_API_URL"] + "/repos/" + os.environ["GITHUB_REPOSITORY"] + "/git/trees/"
url = sys.argv[-1]
assert url.startswith(base), url
sha = url.removeprefix(base)
if sha not in trees or os.environ.get("UNAVAILABLE_TREE") == sha:
    sys.exit(22)
if os.environ.get("OVERRIDE_TREE") == sha:
    print(os.environ["TREE_RESPONSE"])
    sys.exit(0)
print(json.dumps({{"sha": sha, "truncated": os.environ.get("TRUNCATED_TREE") == sha,
                  "tree": [{{"path": path, "type": kind, "sha": digest}} for path, kind, digest in trees[sha]]}}))
""")
    curl.chmod(0o755)
    for command in ("docker", "skopeo"):
        binary = work / "bin" / command
        binary.write_text("""#!/bin/bash
if [ "${0##*/}" = skopeo ]; then
  if [ "$1 $2" = 'inspect --config' ]; then
    [[ $3 == "oci:$RUNNER_TEMP/checked-images."*/legion-dist-oci/dist/image:verified ]] || exit 94
    printf '{"os":"linux","architecture":"amd64","config":{"Labels":{"org.opencontainers.image.revision":"%s"}}}\\n' "${DIST_CONFIG_SHA:-$DIST_FIXTURE_SHA}"
    exit 0
  fi
  if [ "$1" = inspect ]; then
    [[ $2 = --raw && $3 == "oci:$RUNNER_TEMP/checked-images."*/postgres-fixture-oci/postgres-fixture/image:verified ]] || exit 90
    printf '%s\\n' '{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"platform":{"os":"linux","architecture":"amd64"}},{"platform":{"os":"linux","architecture":"arm64"}}]}'
    exit 0
  fi
  if [ "$1" = --override-os ]; then
    [[ $2 = linux && $3 = --override-arch && $5 = inspect && $6 = --config &&
       $7 == "oci:$RUNNER_TEMP/checked-images."*/postgres-fixture-oci/postgres-fixture/image:verified ]] || exit 92
    arch=$4
    if [[ $arch = "${WRONG_CONFIG_FOR:-}" ]]; then arch=amd64; fi
    printf '{"os":"linux","architecture":"%s"}\\n' "$arch"
    exit 0
  fi
  if [[ ${*: -1} == "oci:$RUNNER_TEMP/checked-images."*/image:verified ]]; then
    [[ "$1 $2 $3" = 'copy --all --preserve-digests' && ! -e $CALLS ]] || exit 91
    source=${*: -2:1}
    [[ $source == "oci-archive:$RUNNER_TEMP/oci/"* && -f ${source#oci-archive:} ]] || exit 96
    case ${source#oci-archive:"$RUNNER_TEMP/oci/"} in
      legion-dist-oci/dist.oci.tar)
        [[ $# = 7 && $4 = --digestfile ]] || exit 95
        copied=${LOCAL_DIST_DIGEST:-$DIST_DIGEST}
        rc=${LOCAL_DIST_COPY_RC:-0}
        ;;
      postgres-fixture-oci/postgres-fixture.oci.tar)
        copied=${LOCAL_FIXTURE_DIGEST:-$POSTGRES_DIGEST}
        rc=${LOCAL_FIXTURE_COPY_RC:-0}
        ;;
      intake-receiver-image-oci-arm64/envoy-intake-receiver-arm64.oci.tar)
        copied=${LOCAL_LAST_DIGEST:-${LOCAL_TEST_IMAGE_DIGEST:-$DIGEST}}
        rc=${LOCAL_LAST_COPY_RC:-0}
        if [[ $rc != 0 ]]; then printf 'The last archive cannot be staged.\\n' >&2; fi
        ;;
      *)
        copied=${LOCAL_TEST_IMAGE_DIGEST:-$DIGEST}
        rc=0
        ;;
    esac
    if [[ $source != */legion-dist-oci/dist.oci.tar ]]; then
      [[ $# = 8 && $4 = --dest-oci-accept-uncompressed-layers && $5 = --digestfile ]] || exit 96
    fi
    if [[ $rc != 0 ]]; then exit "$rc"; fi
    printf '%s %s\\n' "$source" "${*: -1}" >> "$LAYOUTS"
    printf '%s\\n' "$copied" > "${*: -3:1}"
    exit 0
  fi
fi
printf '%s %s\\n' "${0##*/}" "$*" >> "$CALLS"
if [ "${0##*/}" = skopeo ]; then
  source=${*: -2:1}
  [[ $source == oci:*:verified ]] || exit 97
  layout=${source#oci:}
  [[ -d ${layout%/*} ]] || exit 98
fi
if [ "${0##*/}" = docker ]; then
  case "$*" in
    'buildx imagetools create --dry-run '*) printf '%s\\n' 'fixture index' ;;
    *'inspect '*'ghcr.io/example/project-worker:test-'*) printf '%s\\n' "$WORKER_DIGEST" ;;
    *'inspect '*'ghcr.io/example/project/ci:test-'*) printf '%s\\n' "$DIGEST" ;;
    *'inspect '*'ghcr.io/example/project-dist:test-'*) printf '%s\\n' "$DIST_DIGEST" ;;
    *'inspect '*'ghcr.io/example/project/postgres-fixture:test-'*) printf '%s\\n' "$POSTGRES_DIGEST" ;;
    'buildx imagetools inspect '*) printf '%s\\n' "$INDEX_DIGEST" ;;
  esac
fi
""")
        binary.chmod(0o755)
    calls, layouts, summary, output = (root / name for name in ("calls", "layouts", "summary", "output"))
    env = dict(os.environ, PATH=f"{work / 'bin'}:{os.environ['PATH']}", CALLS=str(calls),
               LAYOUTS=str(layouts),
               DIGEST=digest, INDEX_DIGEST=index_digest, WORKER_DIGEST=digest, RUNNER_TEMP=str(root),
               POSTGRES_DIGEST=postgres_digest,
               DIST_DIGEST=dist_digest, DIST_FIXTURE_SHA=sha,
               GITHUB_STEP_SUMMARY=str(summary), GITHUB_OUTPUT=str(output), GITHUB_REPOSITORY=repo,
               GITHUB_API_URL="https://api.example.com", BUILD_URL="https://example.com/build/123")

    def run(script, **overrides):
        return subprocess.run(["bash", "-e", "-o", "pipefail", "-c", script], cwd=root,
                              env=dict(env, **overrides), capture_output=True, text=True)

    for branch, title in (("Main", f"Test images · {sha}"), ("main", "Test images · latest")):
        assert run(source, BUILD_BRANCH=branch, BUILD_TITLE=title).returncode != 0
        assert not output.exists() and not calls.exists()
    run_name = yaml.safe_load((workflows / "release.yaml").read_text())["run-name"]
    for request, target, named in (("request", "", ""), ("", "legion-v1.2.3", "legion-v1.2.3"),
                                   ("request", "legion-v1.2.3", "legion-v1.2.3"), ("", "legion-v1.2.3`", "")):
        output.unlink(missing_ok=True)
        summary.unlink(missing_ok=True)
        title = rendered(run_name, {"github": {"event_name": "workflow_dispatch"}, "inputs": {
            "source_commit": sha, "request_id": request, "rollback_target": target}})
        assert request in title and target in title, title
        result = run(source, BUILD_BRANCH="main", BUILD_TITLE=title)
        assert result.returncode == 0, result
        selected = output.read_text().strip().removeprefix("commit=")
        assert selected == sha, selected
        assert re.findall(r"rollback check ran against `([^`]+)`", summary.read_text()) == [named][:bool(named)], summary.read_text()

    def recipe_requirements(commit, **overrides):
        output.unlink(missing_ok=True)
        calls.unlink(missing_ok=True)
        result = run(recipe_step["run"], RELEASE_SHA=commit, **overrides)
        if result.returncode != 0:
            assert not output.exists() and not calls.exists(), result
            return None
        results = dict(line.split("=", 1) for line in output.read_text().splitlines())
        step_outputs = {"source": {"commit": commit}, recipe_step["id"]: results}
        inputs = {}
        for name, expression in publish_step["env"].items():
            step, key = re.fullmatch(r"\$\{\{\s*steps\.(\w+)\.outputs\.(\w+)\s*\}\}", expression).groups()
            inputs[name] = step_outputs[step][key]
        return inputs

    required = recipe_requirements(selected)
    current_required = recipe_requirements(current)
    old_required = recipe_requirements(old)
    assert required == {"RELEASE_SHA": selected, "POSTGRES_REQUIRED": "true", "LOADTEST_REQUIRED": "true", "DIST_REQUIRED": "true"}
    assert current_required == {"RELEASE_SHA": current, "POSTGRES_REQUIRED": "true", "LOADTEST_REQUIRED": "true", "DIST_REQUIRED": "false"}
    assert old_required == {"RELEASE_SHA": old, "POSTGRES_REQUIRED": "false", "LOADTEST_REQUIRED": "false", "DIST_REQUIRED": "false"}
    assert recipe_requirements("f" * 40) is None
    assert recipe_requirements(selected, TRUNCATED_TREE=images) is None
    assert recipe_requirements(selected, TRUNCATED_TREE=docker) is None
    assert recipe_requirements(selected, UNAVAILABLE_TREE=docker) is None
    valid_postgres = {"path": "postgres", "type": "tree", "sha": postgres_tree}
    for tree, entries in (
        (selected, [{}]),
        (images, [valid_postgres, {}]),
        (images, [valid_postgres, {"path": "other", "type": "invalid", "sha": blob}]),
        (images, [valid_postgres, {"path": "other", "type": "blob", "sha": blob + "\n"}]),
    ):
        response = json.dumps({"sha": tree, "truncated": False, "tree": entries})
        actual = recipe_requirements(selected, OVERRIDE_TREE=tree, TREE_RESPONSE=response)
        assert actual is None, (response, actual)
    valid_dist = {"path": "legion-dist", "type": "tree", "sha": dist_tree}
    response = json.dumps({"sha": images, "truncated": False, "tree": [valid_postgres, valid_dist]})
    assert recipe_requirements(selected, OVERRIDE_TREE=images, TREE_RESPONSE=response) == required
    actual = recipe_requirements(selected, OVERRIDE_TREE=images, TREE_RESPONSE=f"{response}\n{response}")
    assert actual is None, actual

    def run_publisher(**requirements):
        if downloaded.exists():
            shutil.rmtree(downloaded)
        shutil.copytree(inputs, downloaded)
        calls.unlink(missing_ok=True)
        layouts.unlink(missing_ok=True)
        summary.unlink(missing_ok=True)
        result = run(publish, **requirements)
        assert not list(root.glob("checked-images.*")), "staged layouts survived"
        return result

    def assert_published(images, commit=selected, requirements=required):
        result = run_publisher(**requirements)
        assert result.returncode == 0, result.stderr
        log = calls.read_text().splitlines()
        verified_layouts = dict(line.split() for line in layouts.read_text().splitlines())
        expected_archives = {archive for name in images for archive, _ in archives[name]}
        assert verified_layouts.keys() == {f"oci-archive:{downloaded / archive}" for archive in expected_archives}
        remaining = {path.relative_to(downloaded).as_posix() for path in downloaded.rglob("*.oci.tar")}
        assert remaining == {path.relative_to(inputs).as_posix() for path in inputs.rglob("*.oci.tar")} - expected_archives
        copies = [line for line in log if line.startswith("skopeo ")]
        assert len(copies) == sum(len(archives[name]) for name in images), copies
        tags = set()
        for name in images:
            entries = archives[name]
            image = f"ghcr.io/{repo}{'-' if name in ('worker', 'dist') else '/'}{name}"
            tag = f"{image}:test-{commit}"
            archived = {"dist": dist_digest, "postgres-fixture": postgres_digest}.get(name, digest)
            stored = index_digest if len(entries) > 1 else archived
            if len(entries) > 1:
                tags.add(tag)
            for archive, _ in entries:
                dest = f"{image}@{digest}" if len(entries) > 1 else tag
                source_ref = verified_layouts[f"oci-archive:{downloaded / archive}"]
                assert any(line.endswith(f"{source_ref} docker://{dest}") for line in copies), copies
            assert f"`{tag}` → `{image}@{stored}`" in summary.read_text()
        writes = [line.split() for line in log if line.startswith("docker buildx imagetools create --tag ")]
        assert len(writes) == len(tags) and {words[5] for words in writes} == tags, writes

    assert_published(archives)
    assert_published(archives.keys() - {"dist"}, current, current_required)
    assert_published(archives.keys() - {"dist", "loadtest", "postgres-fixture"}, old, old_required)
    amd64, arm64 = [(inputs / archive).parent for archive, _ in archives["loadtest"]]
    for missing in ((amd64, arm64), (amd64,), (arm64,)):
        for artifact in missing:
            artifact.rename(work / artifact.name)
        rejected = run_publisher(**current_required)
        assert rejected.returncode != 0, ("required loadtest archives missing", missing, rejected)
        assert missing[0].name in rejected.stderr and not calls.exists(), rejected
        for artifact in missing:
            (work / artifact.name).rename(artifact)
    postgres = inputs / archives["postgres-fixture"][0][0]

    def assert_no_writes(**overrides):
        rejected = run_publisher(**dict(required, **overrides))
        assert rejected.returncode != 0 and not calls.exists(), rejected
        return rejected

    worker_path, worker_index = archives["worker"][0]
    worker = inputs / worker_path
    first = index_json(digest)
    wrong_digest = "sha256:" + "9" * 64
    second = index_json(wrong_digest)
    ambiguous = f"Expected one {worker_index} member"
    invalid = "Invalid OCI index"
    for entries, message in (
        ([(worker_index, first), (worker_index, second)], ambiguous),
        ([(worker_index, first), (f"./{worker_index}", second)], ambiguous),
        ([(worker_index, first + b"\n" + second)], invalid),
    ):
        write_archive(worker, entries)
        rejected = assert_no_writes(**old_required)
        assert message in rejected.stderr and worker.name in rejected.stderr, rejected

    link = tarfile.TarInfo(worker_index)
    link.type = tarfile.SYMTYPE
    link.linkname = "other.json"
    with tarfile.open(worker, "w") as archive:
        archive.addfile(link)
    rejected = assert_no_writes(**old_required)
    assert invalid in rejected.stderr and worker.name in rejected.stderr, rejected
    write_archive(worker, [(worker_index, first)])

    late_arm64, late_index = archives["envoy-intake-receiver"][-1]
    nats_path, nats_index = archives["ci"][0]
    late = inputs / late_arm64
    conflicting_root = json.dumps({"manifests": json.loads(first)["manifests"],
                                   "Manifests": json.loads(second)["manifests"]}).encode()
    conflicting_digest = json.dumps({"manifests": [{"digest": digest, "Digest": wrong_digest}]}).encode()
    for path, member, index in (
        (worker, worker_index, conflicting_root),
        (inputs / nats_path, nats_index, conflicting_root),
        (late, late_index, conflicting_root),
        (late, late_index, conflicting_digest),
    ):
        write_archive(path, [(member, index)])
        rejected = assert_no_writes(**old_required)
        assert invalid in rejected.stderr and path.name in rejected.stderr, rejected
        write_archive(path, [(member, first)])

    write_archive(late, [(f"{late_index}/decoy", first), (late_index, b"")])
    rejected = assert_no_writes(**old_required)
    assert invalid in rejected.stderr and late.name in rejected.stderr, rejected
    write_archive(late, [(late_index, first)])
    rejected = assert_no_writes(**dict(old_required, LOCAL_LAST_COPY_RC="46"))
    assert "The last archive cannot be staged." in rejected.stderr, rejected

    rejected = assert_no_writes(**dict(old_required, LOCAL_LAST_DIGEST=wrong_digest))
    assert f"{late_arm64} copied digest {wrong_digest}; expected {digest}." in rejected.stderr, rejected
    assert (downloaded / late_arm64).is_file(), "the rejected archive was removed"

    rejected = assert_no_writes(**dict(old_required, LOCAL_TEST_IMAGE_DIGEST=wrong_digest))
    assert f"{worker_path} copied digest {wrong_digest}; expected {digest}." in rejected.stderr, rejected

    assert_no_writes(LOADTEST_REQUIRED="")
    assert_no_writes(LOCAL_FIXTURE_COPY_RC="45")
    assert_no_writes(LOCAL_FIXTURE_DIGEST=digest)
    assert_no_writes(WRONG_CONFIG_FOR="arm64")
    assert_no_writes(DIST_REQUIRED="")
    assert_no_writes(LOCAL_DIST_COPY_RC="44")
    assert_no_writes(LOCAL_DIST_DIGEST=digest)
    assert_no_writes(DIST_CONFIG_SHA=old)
    dist = inputs / archives["dist"][0][0]
    dist.write_bytes(b"not a tar archive")
    assert_no_writes()
    dist.unlink()
    assert dist.name in assert_no_writes().stderr
    postgres.write_bytes(b"not a tar archive")
    assert_no_writes()
    postgres.unlink()
    assert postgres.name in assert_no_writes().stderr
    postgres.parent.rmdir()
    assert postgres.name in assert_no_writes().stderr
    for artifact in (amd64, arm64):
        shutil.rmtree(artifact)
    assert_published(archives.keys() - {"dist", "loadtest", "postgres-fixture"}, old, old_required)
    wrong = run_publisher(**old_required, WORKER_DIGEST=wrong_digest)
    assert wrong.returncode != 0 and f"test-{old} holds digest" in wrong.stderr, wrong


def check_worker_notice_recipes(workflows, work):
    action = yaml.safe_load((workflows.parent / "actions/worker-notice-sources/action.yml").read_text())
    [probe] = [s for s in action["runs"]["steps"] if s.get("id") == "recipe"]
    [stage] = [s for s in action["runs"]["steps"] if s.get("id") == "stage"]
    fixture = work / "worker-source"
    directory = rendered(probe["working-directory"], {"inputs": {"source-directory": str(fixture)}})
    dockerfile = fixture / "packages/daemon/docker/worker.Dockerfile"
    dockerfile.parent.mkdir(parents=True)
    notices_copy = "COPY --from=notices /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES\n"
    for name, recipe, want in (
        ("inline", "FROM scratch AS notices\nRUN assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES\n", "inline"),
        ("staged", "FROM scratch AS notices\nCOPY --from=worker-notice-sources / /in/\n", "staged"),
        ("missing-notices", "", None),
    ):
        dockerfile.write_text(recipe + (notices_copy if want else "FROM scratch\n"))
        output = work / f"worker-recipe-{name}"
        result = subprocess.run(["bash", "-eo", "pipefail", "-c", probe["run"]], cwd=directory,
                                env=dict(os.environ, GITHUB_OUTPUT=str(output)), capture_output=True, text=True)
        if want:
            assert result.returncode == 0 and output.read_text() == f"mode={want}\n", result
            admitted = eval_expr(stage["if"], {"steps": {"recipe": {"outputs": {"mode": want}}}})[1]
            assert admitted == (want == "staged"), stage["if"]
        else:
            assert result.returncode != 0 and not output.exists(), result


def check_worker_notice_bazel(workflows, work):
    actions = workflows.parent / "actions"
    setup_dir = actions / "setup-bazel"
    install = next(s["run"] for s in yaml.safe_load((setup_dir / "action.yml").read_text())["runs"]["steps"]
                   if "BAZELISK_VERIFY_SHA256" in s.get("run", ""))
    notices = yaml.safe_load((actions / "worker-notice-sources/action.yml").read_text())
    setup = next(s for s in notices["runs"]["steps"] if s.get("uses") == "./.github/actions/setup-bazel")
    stage_step = next(s for s in notices["runs"]["steps"] if s.get("id") == "stage")
    stage = stage_step["run"]
    fixture = work / "notice-bazel"
    commands = fixture / "commands"
    commands.mkdir(parents=True)
    fetch = commands / "curl"
    fetch.write_text("""#!/usr/bin/env python3
import os
import pathlib
import sys

url = sys.argv[-1]
with open(os.environ["FETCH_LOG"], "a") as log:
    print(url, file=log)
source = pathlib.Path(os.environ["ASSETS"]) / url.rsplit("/", 1)[-1]
if not source.is_file():
    sys.exit(22)
if "-o" in sys.argv:
    pathlib.Path(sys.argv[sys.argv.index("-o") + 1]).write_bytes(source.read_bytes())
else:
    sys.stdout.buffer.write(source.read_bytes())
""")
    fetch.chmod(0o755)
    assets = fixture / "assets"
    assets.mkdir()
    launcher = assets / "bazelisk"
    launcher.write_text('''#!/usr/bin/env bash
printf 'wrapper\\n' >> "$BUILDS"
exec "$BAZELISK_HOME/downloads/sha256/$BAZELISK_VERIFY_SHA256/bin/bazel" "$@"
''')
    digests = {}
    for version in ("8.9.0", "8.8.0"):
        asset = assets / f"bazel-{version}"
        asset.write_text(f'''#!/usr/bin/env bash
set -euo pipefail
printf '%s %s\\n' '{version}' "$PWD" >> "$BUILDS"
[[ $1 == build && ${{*: -1}} == //bazel/images:worker_notice_sources ]]
prefix=${{2#--symlink_prefix=}}
mkdir -p "${{prefix}}bin/bazel/images"
tar -cf "${{prefix}}bin/bazel/images/worker-notice-sources.tar" notice
''')
        digests[version] = hashlib.sha256(asset.read_bytes()).hexdigest()
    alternate = assets / "bazel-8.8.0-linux-x86_64"
    machine = commands / "uname"
    machine.write_text("#!/bin/sh\nprintf '%s\\n' x86_64\n")
    machine.chmod(0o755)

    def manifest(directory, version, digest, origin, *, extra=None, binary=None):
        rows = [
            {"name": name, "version": pinned, "digest": digest, "max_time": 30,
             "primary_source": "github-release", "primary": f"https://{origin}/{asset}",
             "primary_member": "", "primary_digest": ""}
            for name, pinned, digest, asset in (
                ("bazelisk", "1.31.0", hashlib.sha256(launcher.read_bytes()).hexdigest(), "bazelisk"),
                ("bazel", version, digest, binary or f"bazel-{version}"),
            )
        ]
        rows[-1] = {**(extra or {}), **rows[-1]}
        (directory / ".github/ci-tools.yaml").write_text(yaml.safe_dump({"tools": rows}, sort_keys=False))

    root = fixture / "workflow"
    selected = root / ".release-source"
    trusted_setup = root / ".github/actions/setup-bazel"
    trusted_setup.mkdir(parents=True)
    (root / ".github/scripts").mkdir()
    (selected / ".github/scripts").mkdir(parents=True)
    for name in ("ci-tools.sh", "release-version-args.jq"):
        shutil.copy(workflows.parent / "scripts" / name, root / ".github/scripts")
    shutil.copyfile(workflows.parent / "release-version-args.json", root / ".github/release-version-args.json")
    for helper in ("home-rc.sh", "downloader.cfg"):
        shutil.copyfile(setup_dir / helper, trusted_setup / helper)
    manifest(root, "8.9.0", digests["8.9.0"], "github.com/example/tools")
    (root / ".bazelversion").write_text("8.9.0\n")
    (selected / "notice").write_text("selected notice\n")
    (selected / "yaml.py").write_text("raise RuntimeError('imported selected code')\n")
    rogue = assets / "rogue-bazel"
    rogue.write_text('#!/bin/sh\ntouch "$GITHUB_WORKSPACE/rogue-ran"\nexit 91\n')
    manifest(selected, "8.9.0", hashlib.sha256(rogue.read_bytes()).hexdigest(), "github.com/other", binary=rogue.name)
    plan = selected / ".github/scripts/release-plan.sh"
    plan.write_text('''#!/bin/sh
printf 'CI_TOOLS_MANIFEST=%s/.github/ci-tools.yaml\\n' "$PWD" >> "$GITHUB_ENV"
''')
    plan.chmod(0o755)
    job_env, job_path, fetch_log = (root / filename for filename in ("env", "path", "fetches"))
    env = dict(os.environ, HOME=str(root), RUNNER_TEMP=str(root), GITHUB_ACTION_PATH=str(trusted_setup),
               GITHUB_WORKSPACE=str(root), GITHUB_ENV=str(job_env), GITHUB_PATH=str(job_path),
               WITH_BAZEL_DIFF="false", PATH=f"{commands}:{os.environ['PATH']}", ASSETS=str(assets),
               FETCH_LOG=str(fetch_log), CI_TOOLS_MANIFEST=str(selected / ".github/ci-tools.yaml"),
               CI_TOOLS_AR_GHCR="", CI_TOOLS_AR_NPM="")
    env.pop("PYTHONSAFEPATH", None)
    job = yaml.safe_load((workflows / "release.yaml").read_text())["jobs"]["worker_image_test"]
    for step in job["steps"]:
        if step.get("id") == "worker_notices":
            break
        if step.get("id") == "version":
            subprocess.run(["bash", "-eo", "pipefail", "-c", step["run"]], cwd=selected, check=True,
                           env=dict(env, GITHUB_OUTPUT=str(root / "plan-output")))
    if job_env.exists():
        env.update(line.split("=", 1) for line in job_env.read_text().splitlines())
    install_env = {k: v.replace("${{ github.workspace }}", str(root)) for k, v in setup.get("env", {}).items()}
    subprocess.run(["bash", "-eo", "pipefail", "-c", install], cwd=root, env=dict(env, **install_env), check=True)
    env.update(line.split("=", 1) for line in job_env.read_text().splitlines())
    env["PATH"] = job_path.read_text().strip() + ":" + env["PATH"]
    env["GITHUB_ACTION_PATH"] = str(actions / "worker-notice-sources")
    cache = Path(env["BAZELISK_HOME"])
    assert not (root / "plan-output").exists(), "selected release plan ran before trusted setup"
    assert not any("github.com/other/" in url for url in fetch_log.read_text().splitlines())

    for name, event, version, defect in (
        ("push", "push", "8.9.0", ""),
        ("same", "workflow_dispatch", "8.9.0", ""),
        ("same-pin-other-manifest", "workflow_dispatch", "8.9.0", ""),
        ("different", "workflow_dispatch", "8.8.0", ""),
        ("bad-pin", "workflow_dispatch", "8.8.0", "pin"),
        ("bad-digest-only", "workflow_dispatch", "8.9.0", "digest"),
        ("shadowed-digest", "workflow_dispatch", "8.9.0", "shadow"),
        ("multiline-digest", "workflow_dispatch", "8.9.0", "multiline"),
        ("bad-checksum", "workflow_dispatch", "8.8.0", "checksum"),
        ("bad-binary", "workflow_dispatch", "8.8.0", "binary"),
    ):
        temp = fixture / name
        temp.mkdir()
        (temp / cache.relative_to(root)).symlink_to(cache, target_is_directory=True)
        output, builds = temp / "out", temp / "builds"
        fetch_log.unlink(missing_ok=True)
        (selected / ".bazelversion").write_text(f"{version}\n")
        if name == "same":
            shutil.copyfile(root / ".github/ci-tools.yaml", selected / ".github/ci-tools.yaml")
        else:
            pinned = "8.9.0" if defect == "pin" else version
            digest = "0" * 64 if defect in ("digest", "shadow") or event == "push" else digests[pinned]
            if defect == "multiline":
                digest += "\ntrailing data"
            extra = {"digest_of": f"description\ndigest\t{digests[pinned]}"} if defect == "shadow" else None
            manifest(selected, pinned, digest, "selected.invalid", extra=extra)
        asset = f"bazel-{version}-linux-x86_64"
        checksum = "0" * 64 if defect == "checksum" else digests[version]
        (assets / f"{asset}.sha256").write_text(f"{checksum}  {asset}\n")
        alternate.write_bytes((assets / ("bazel-8.9.0" if defect == "binary" else "bazel-8.8.0")).read_bytes())
        directory = rendered(stage_step["working-directory"], {"inputs": {"source-directory": str(selected)}})
        result = subprocess.run(["bash", "-eo", "pipefail", "-c", stage], cwd=directory,
                                env=dict(env, GITHUB_EVENT_NAME=event, RUNNER_TEMP=str(temp),
                                         GITHUB_OUTPUT=str(output), BUILDS=str(builds)),
                                capture_output=True, text=True)
        fetches = fetch_log.read_text().splitlines() if fetch_log.exists() else []
        release = f"https://releases.bazel.build/{version}/release/{asset}"
        if defect:
            assert result.returncode == 1 and "::error::" in result.stderr, result
            assert not output.exists() and not builds.exists(), result
            expected = [] if defect in ("pin", "multiline") else [release + ".sha256"]
            if defect == "binary":
                expected.append(release)
            assert fetches == expected, fetches
            continue
        assert result.returncode == 0, result.stderr
        assert fetches == ([release + ".sha256", release] if version == "8.8.0" else []), fetches
        expected_build = [f"{version} {selected}"]
        if event == "push":
            expected_build.insert(0, "wrapper")
        assert builds.read_text().splitlines() == expected_build
        outputs = dict(line.split("=", 1) for line in output.read_text().splitlines())
        contexts = rendered(notices["outputs"]["build-contexts"]["value"], {"steps": {"stage": {"outputs": outputs}}})
        context = contexts.partition("worker-notice-sources=")[2]
        assert context and (Path(context) / "notice").read_text() == "selected notice\n"
    assert not (root / "rogue-ran").exists()


def check_listener_smoke_source(workflows, work):
    release = yaml.safe_load((workflows / "release.yaml").read_text())
    job = release["jobs"]["envoy_image_test"]
    [test] = [s for s in job["steps"] if s.get("name") == "Container smoke test (testcontainers)"]
    commands = work / "listener-bin"
    commands.mkdir()
    go = commands / "go"
    go.write_text('#!/bin/sh\nprintf "%s\\n" "$GITHUB_SHA" "$*"\n')
    go.chmod(0o755)
    source = work / "listener-source" / test["working-directory"]
    (source / "scripts").mkdir(parents=True)
    stamp = source / "scripts/nats-server-stamp.sh"
    stamp.write_text("#!/bin/sh\necho -stamp-of-the-selected-tree\n")
    stamp.chmod(0o755)
    selected, event = "7" * 40, "8" * 40
    result = subprocess.run(["bash", "-e", "-c", test["run"]], cwd=source, capture_output=True, text=True, check=True,
                            env=dict(os.environ, RELEASE_SHA=selected, GITHUB_SHA=event,
                                     PATH=f"{commands}:{os.environ['PATH']}"))
    assert result.stdout.splitlines() == [
        selected, "test -stamp-of-the-selected-tree -tags smoke,testhooks -v -timeout 5m ./internal/smoke/"], result


class ReleaseWorkflowTestCase(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls._shared = tempfile.TemporaryDirectory()
        cls.fixtures = ReleaseFixtures(Path(cls._shared.name) / "fixtures")

    @classmethod
    def tearDownClass(cls):
        cls._shared.cleanup()

    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.work = Path(self._tmp.name)

    def tearDown(self):
        self._tmp.cleanup()

    def world(self, name):
        return ReleaseWorld(self.work / name, self.fixtures)

    def assert_infra_notes(self, run, planned):
        notes = (run.root / "events.envoy-infra-v66.7.8.md").read_bytes()
        repo = "https://github.com/example/project"
        before_apply = (
            "## Before you apply\n\n"
            "Run `pulumi preview`: it shows whether the apply replaces the instance of the AWS event store. "
            "A replacement stops every read of the store for some minutes, and so does a rollback that replaces the instance again.\n\n"
            "The notes of the `legion-envoy-v` releases say what else changes for an operator. "
            f"[This search]({repo}/releases?q=legion-envoy) lists the newest ones among those of other packages.\n\n"
        ).encode()
        provider = (
            "## AWS provider\n\n"
            f"Use the [AWS provider version {PROVIDER_VERSION}]({repo}/releases/tag/{PROVIDER_TAG}).\n"
        ).encode()
        self.assertEqual(notes, before_apply + (planned + b"\n" if planned else b"") + provider)

    def assert_publish_steps(self, run, job, *steps):
        self.assertEqual(run.job_results[job]["result"], "success", (job, run.ledger("failure")))
        self.assertEqual({step: run.step_results[job][step]["outcome"] for step in steps},
                         dict.fromkeys(steps, "success"), (job, run.ledger("failure")))


class ReleaseWorkflowsTest(ReleaseWorkflowTestCase):
    def assert_plan_trace(self, calls, inventory):
        expected = [(item["prefix"], item["package"]) for item in inventory.values()]
        self.assertEqual([tuple(call[:2]) for call in calls], expected, "release plan calls")

    def assert_publisher_wiring(self, workflow, inventory):
        try:
            return check_artifacts(workflow, inventory, load_workflow("release.yaml"),
                                   [load_workflow(name) for name in PUBLISHER_WORKFLOWS])
        except ValueError as error:
            self.fail(str(error))

    def edit_plan_helper(self, name, original, replacement):
        script = (SCRIPTS / PLAN_HELPER).read_text()
        self.assertEqual(script.count(original), 1)
        helper = self.work / name
        helper.write_text(script.replace(original, replacement))
        return helper

    def omit_release_family(self, family):
        call = '  file="$notes/$family/release-notes.md"\n'
        return self.edit_plan_helper("omit-family.sh", call,
                                     f'  [ "$family" != {shlex.quote(family)} ] || continue\n' + call)

    def run_plan_step(self, name, step, registry=None, *, helper=None):
        root = self.work / name
        checkout = root / "repo"
        shutil.copytree(self.fixtures.seed / "repo", checkout)
        if helper is not None:
            staged = checkout / ".github/scripts" / PLAN_HELPER
            shutil.copyfile(helper, staged)
            staged.chmod(0o755)
        if registry is not None:
            (checkout / ".github/release-version-args.json").write_text(json.dumps(registry))
        events = root / "events"
        trace = events.with_suffix(".plans")
        trace.touch()
        output = root / "output"
        output.touch()
        plans = "\n".join(f"{prefix}|{version}|{previous}|false|false|{version}|false"
                          for prefix, version, previous, *_ in FAMILIES.values())
        repository = "example/project"
        result = subprocess.run(
            ["bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", step["run"]],
            cwd=checkout, capture_output=True, text=True,
            env=os.environ | {"PATH": f"{self.fixtures.seed / 'bin'}:{os.environ['PATH']}",
                              "GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main",
                              "GITHUB_REPOSITORY": repository,
                              "GITHUB_WORKFLOW_REF": f"{repository}/.github/workflows/release.yaml@refs/heads/main",
                              "GITHUB_WORKSPACE": str(checkout), "GITHUB_OUTPUT": str(output),
                              "CONTRACT_ORDER": "v1:fixture",
                              "RUNNER_TEMP": str(root / "runner"), "EVENTS": str(events), "FIXTURE_PLANS": plans},
        )
        return result, planned_calls(trace), output.read_text()

    def test_executed_plan_follows_inventory_order(self):
        step = release_plan_step(load_workflow(PLAN_WORKFLOW))
        inventory = publication_inventory(load_version_args())
        self.assertGreater(len(inventory), 1)
        omitted = self.omit_release_family(next(iter(inventory)))
        loop = 'while IFS=$\'\\t\' read -r family prefix package artifact; do'
        reversed_helper = self.edit_plan_helper("reverse-families.sh", loop, """reversed=
while IFS= read -r row; do
  reversed=$row${reversed:+$'\\n'$reversed}
done <<< "$families"
families=$reversed
""" + loop)
        for name, mutated in (("omitted", omitted), ("reversed", reversed_helper)):
            with self.subTest(control=name):
                result, calls, outputs = self.run_plan_step(name, step, helper=mutated)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("\nplan=", outputs)
                with self.assertRaisesRegex(AssertionError, "release plan calls"):
                    self.assert_plan_trace(calls, inventory)
        result, calls, outputs = self.run_plan_step("unchanged", step)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assert_plan_trace(calls, inventory)
        self.assertIn("\nplan=", outputs)
        self.assertEqual(json.loads(outputs.split("\nplan=", 1)[1])["families"], list(inventory))

    def test_unreadable_inventory_stops_the_plan_before_any_calls(self):
        step = release_plan_step(load_workflow(PLAN_WORKFLOW))
        for name, setup in (
            ("empty", 'printf "{}\\n" > .github/release-version-args.json\n'),
            ("missing", "rm .github/release-version-args.json\n"),
        ):
            with self.subTest(inventory=name):
                result, calls, outputs = self.run_plan_step(name, {"run": setup + step["run"]})
                self.assertNotEqual(result.returncode, 0, result)
                self.assertEqual((calls, outputs), ([], ""))

    def test_invalid_infra_matrix_stops_the_plan_before_any_calls(self):
        step = release_plan_step(load_workflow(PLAN_WORKFLOW))
        for name, targets in (
            ("empty", []),
            ("duplicate", ["linux/amd64", "linux/amd64"]),
            ("malformed", ["linux/amd64", "linux-arm64"]),
            ("no-smoke-target", ["linux/arm64"]),
        ):
            with self.subTest(targets=name):
                manifest = shlex.quote(json.dumps({"envoy-infra": targets}))
                setup = f"printf '%s\\n' {manifest} > .github/envoy-infra-targets.json\n"
                result, calls, outputs = self.run_plan_step(name, {"run": setup + step["run"]})
                self.assertNotEqual(result.returncode, 0, result)
                self.assertEqual((calls, outputs), ([], ""))

    def test_version_args_keep_argument_boundaries(self):
        patch_path = "tools/widget with spaces/"
        changed_path = "tools/widget\twith\rcontrols/"
        registry = {
            "pi_envoy": {
                "changelog": {"prefix": "pi-envoy-v", "package": "packages/pi-envoy"},
                "notes_artifact": "pi-envoy-notes",
                "npm": ["@example/widget"],
                "patch_paths": [patch_path],
                "paths": [patch_path, changed_path, "--flag-like-path"],
            },
        }
        step = release_plan_step(load_workflow(PLAN_WORKFLOW))
        result, calls, _ = self.run_plan_step("literal-argv", step, registry)
        self.assertEqual(result.returncode, 0, result)
        [planned] = [call for call in calls if call[0] == "pi-envoy-v"]
        self.assertEqual(planned[3:], [
            "--npm", "@example/widget", "--patch-path", patch_path,
            "--", patch_path, changed_path, "--flag-like-path",
        ])

    def test_unusable_prefix_stops_the_plan_before_any_calls(self):
        step = release_plan_step(load_workflow(PLAN_WORKFLOW))
        registry = load_version_args()
        for prefix, message in (
            ("--print-paths", "invalid changelog prefix"),
            (registry["legion"]["changelog"]["prefix"], "duplicate changelog prefix"),
            ("envoy-infra-v", "duplicate changelog prefix"),
        ):
            with self.subTest(prefix=prefix):
                changed = copy.deepcopy(registry)
                changed["pi_envoy"]["changelog"]["prefix"] = prefix
                result, calls, outputs = self.run_plan_step("prefix-" + prefix, step, changed)
                self.assertNotEqual(result.returncode, 0, result)
                self.assertIn(message, result.stderr)
                self.assertEqual((calls, outputs), ([], ""))

    def test_publisher_cache_replays_note_bytes(self):
        world = self.world("note-bytes")
        world.tag("fixture-v1.2.3", world.source_sha)
        document = {"jobs": {"publish": {"steps": [
            {"uses": "actions/checkout@fixture", "with": {
                "persist-credentials": False, "sparse-checkout": ".github/scripts/release-create.sh",
                "sparse-checkout-cone-mode": False,
            }},
            {"run": r"""
                printf 'First line\r\nLiteral <run> marker.\0\n\n' > notes
                cp notes "$GITHUB_STEP_SUMMARY"
                touch asset
                .github/scripts/release-create.sh fixture-v1.2.3 notes asset
            """},
        ]}}}
        with patch(f"{__name__}.load_workflow", return_value=document):
            live = WorkflowRun("original", world, "notes.yaml")
            replay = WorkflowRun("replay", world, "notes.yaml")
        self.assertTrue((live.root / "publish/repo").is_dir())
        self.assertFalse((replay.root / "publish/repo").exists())
        expected = b"First line\r\nLiteral <run> marker.\0\n\n"
        for run in (live, replay):
            self.assertEqual(run.results["publish"]["result"], "success")
            for receipt in ("events.fixture-v1.2.3.md", "publish.summary"):
                with self.subTest(run=run.name, receipt=receipt):
                    self.assertEqual((run.root / receipt).read_bytes(), expected)

    def test_missing_planned_family_stops_reservation_and_publish(self):
        family = next(iter(publication_inventory(load_version_args())))
        run = WorkflowRun("omitted-family", self.world("omitted-family"), plan_helper=self.omit_release_family(family))
        self.assertEqual(run.job_results["plan_and_reserve/plan_releases"]["result"], "success")
        plan = json.loads(run.job_results["plan_and_reserve/plan_releases"]["outputs"]["plan"])
        self.assertIn(family, plan["families"])
        self.assertNotIn(family, plan)
        reserve = run.job_results["plan_and_reserve/reserve_releases"]
        self.assertEqual((reserve["result"], reserve["outputs"]["plan"]), ("failure", ""))
        self.assertEqual(run.results["plan_and_reserve"]["outputs"]["plan"], "")
        self.assertEqual(run.ledger("reserve"), [])
        [failure] = run.ledger("failure")
        self.assertEqual(failure[1:3], ("plan_and_reserve/reserve_releases", "reserve"))
        self.assertIn("invalid reservation family list", failure[3])
        self.assertTrue(all(value["result"] == "skipped" for job, value in run.results.items()
                            if job != "plan_and_reserve"), run.results)
        run.assert_published()

    def test_reservation_cache_reads_changed_reply(self):
        world = self.world("reserve-reply")
        initial_state = world.state()
        family, tag = "legion_envoy", "legion-envoy-v22.3.4"
        options = {"skipped": set(FAMILIES) - {family}, "cancel_after": "plan_and_reserve"}
        first = WorkflowRun("reserved", world, answers={tag: (0, "state=reserved")}, **options)
        repeat = WorkflowRun("reserved-replay", world, answers={tag: (0, "state=reserved")}, **options)
        changed = WorkflowRun("deferred", world, answers={tag: (0, "state=deferred")}, **options)
        planner = "plan_and_reserve/plan_releases"
        reserve = "plan_and_reserve__reserve_releases"
        self.assertTrue((first.root / reserve / "repo/.github/scripts" / RESERVE_HELPER).is_file())
        self.assertFalse((repeat.root / reserve / "repo").exists())
        self.assertTrue((changed.root / reserve / "repo/.github/scripts" / RESERVE_HELPER).is_file())
        for run, expected in ((first, "reserved"), (repeat, "reserved"), (changed, "deferred")):
            self.assertEqual(run.job_results[planner]["outputs"], first.job_results[planner]["outputs"])
            self.assertEqual(run.ledger("reserve"), [("reserve", tag)])
            outputs = run.results["plan_and_reserve"]["outputs"]
            self.assertEqual(outputs[family + "_state"], expected)
            self.assertEqual(json.loads(outputs["plan"])[family]["state"], expected)
            run.assert_published()
        self.assertEqual(world.state(), initial_state)

    def test_publisher_covers_release_inventory(self):
        workflow = load_workflow(PLAN_WORKFLOW)
        inventory = publication_inventory(load_version_args())
        family = next(iter(inventory))
        other = next(name for name in inventory if name != family)
        with self.assertRaisesRegex(AssertionError, "synthetic"):
            self.assert_publisher_wiring(workflow, inventory | {
                "synthetic": {"prefix": "synthetic-v", "package": "tools/synthetic", "notes_artifact": "synthetic-notes"},
            })
        with self.assertRaisesRegex(AssertionError, f"(?s){family}.*plan notes family coverage"):
            self.assert_publisher_wiring(workflow, {key: value for key, value in inventory.items() if key != family})

        for control in ("remove-upload", "wrong-path", "rename-artifact", "remove-state", "crossed-state"):
            with self.subTest(control=control):
                changed = copy.deepcopy(workflow)
                steps = changed["jobs"]["plan_releases"]["steps"]
                [upload] = [step for step in steps
                            if step.get("with", {}).get("path") == "${{ runner.temp }}/release-notes/" + family + "/release-notes.md"]
                if control == "remove-upload":
                    steps.remove(upload)
                elif control == "wrong-path":
                    upload["with"]["path"] = upload["with"]["path"].replace(f"/{family}/", f"/{other}/")
                elif control == "rename-artifact":
                    upload["with"]["name"] = "unused-artifact"
                elif control == "remove-state":
                    del workflow_on(changed)["workflow_call"]["outputs"][f"{family}_state"]
                else:
                    changed["jobs"]["reserve_releases"]["outputs"][f"{family}_state"] = "${{ steps.reserve.outputs." + other + "_state }}"
                with self.assertRaisesRegex(AssertionError, family):
                    self.assert_publisher_wiring(changed, inventory)
        self.assert_publisher_wiring(workflow, inventory)

    def test_frozen_plan_order_and_artifact_isolation(self):
        inventory = publication_inventory(load_version_args())
        notes_artifacts = self.assert_publisher_wiring(load_workflow(PLAN_WORKFLOW), inventory)
        world = self.world("frozen")
        replaced = b'#!/bin/sh\nprintf "replaced\\t%s\\n" "$1" >> "$EVENTS"\n'
        run = WorkflowRun("all-reserved", world, plant={
            name: lambda files: files | {".github/scripts/release-create.sh": replaced}
            for name in ("nats-hub-oci", "postgres-fixture-oci")
        }, real_notes_jobs=("publish/publish", "publish/publish_worker", "envoy_publish/publish", "infra_publish/publish"))
        calls = planned_calls(run.planned)
        self.assert_plan_trace(calls, inventory)
        outputs = run.results["plan_and_reserve"]["outputs"]
        frozen = json.loads(outputs["plan"])
        by_prefix = {item["prefix"]: family for family, item in inventory.items()}
        in_plan_order = [by_prefix[call[0]] for call in calls]
        self.assertEqual(frozen["families"], list(inventory))
        self.assertEqual(run.ledger("reserve"), [("reserve", frozen[family]["tag"]) for family in in_plan_order])
        planned = {}
        for family in in_plan_order:
            prefix, version, *_ = FAMILIES[family]
            self.assertEqual(frozen[family]["tag"], prefix + version, family)
            self.assertEqual((frozen[family]["state"], outputs[f"{family}_state"]), ("reserved", "reserved"), family)
            planned[family] = (run.root / f"events.planned.{prefix}.md").read_bytes()
            self.assertEqual(run.artifacts[notes_artifacts[family]]["release-notes.md"], planned[family], family)
            self.assertEqual(
                {key: frozen[family][key] for key in ("family", "notes_artifact", "notes_sha256", "notes", "tag_prefix", "version")},
                {"family": family, "notes_artifact": notes_artifacts[family], "notes_sha256": hashlib.sha256(planned[family]).hexdigest(),
                 "notes": "true", "tag_prefix": prefix, "version": version},
            )
        self.assertEqual(len(set(planned.values())), len(in_plan_order))
        run.assert_published(*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra", "nats", "postgres")
        self.assertCountEqual(run.ledger("gh-release-create"),
                              [("gh-release-create", frozen[family]["tag"]) for family in in_plan_order])
        self.assert_publish_steps(run, "publish/publish", "pi_envoy_npm", "pi_envoy_release", "pi_legion_npm",
                                  "pi_legion_release", "pi_dispatch_npm", "pi_dispatch_release", "claude_release")
        self.assert_publish_steps(run, "publish/publish_worker", "legion_release")
        self.assert_publish_steps(run, "envoy_publish/publish", "listener_release")
        self.assert_publish_steps(run, "infra_publish/publish", "infra_release")
        image = "ghcr.io/cybermonklabs/legion/ci"
        self.assertEqual(run.ledger("inspect"), [("inspect", f"docker://{image}:postgres-fixture-sha-{run.sha}"),
                                                  ("inspect", f"docker://{image}@{POSTGRES_DIGEST}")])
        self.assertIn(("attest-image", image, IMAGE_DIGEST), run.ledger("attest-image"))
        self.assertIn(("attest-image", image, POSTGRES_DIGEST), run.ledger("attest-image"))
        self.assertEqual(run.ledger("replaced"), [])
        self.assertEqual({job for job, result in run.results.items() if result["result"] == "skipped"},
                         {"worker_image_test", "envoy_image_test", "postgres_fixture_test", "loadtest_image_build"})
        self.assertEqual({job for job, result in run.results.items() if result["result"] == "failure"}, set())
        for job in ("ref", "render", "upload"):
            self.assertEqual(run.job_results[f"plan_and_reserve/{job}"]["result"], "skipped")
        self.assertNotIn("dispatch-grants", run.artifacts)
        self.assertEqual(set(run.results["plan_and_reserve"]["outputs"]),
                         {"plan", "worker_any_reserved", *(f"{family}_state" for family in FAMILIES)})
        self.assertTrue({"legion-envoy-amd64", "legion-envoy-merge-bot-check-amd64"} <= set(run.artifacts))
        self.assertEqual(world.tag_commit(PROVIDER_TAG), world.base_sha)
        self.assertNotEqual(world.base_sha, run.sha)
        inputs = {call[0]: call[3:] for call in calls}
        for workflow_name in ("release.yaml", PLAN_WORKFLOW):
            self.assertEqual([key for key in (load_workflow(workflow_name).get("env") or {}) if key.endswith("_VERSION_ARGS")], [])
        for family, entry in inventory.items():
            if family == "envoy_infra":
                continue
            self.assertEqual(inputs[entry["prefix"]], version_args(family), family)
        self.assertTrue({f"fixture-dependency/{target}/" for target in ("linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64")} <= set(inputs["envoy-infra-v"]))
        targets = json.loads((WORKFLOWS.parent / "go-release-targets.json").read_text())["legion"]
        [assets] = [row[2:] for row in run.ledger("assets") if row[1] == "legion-v11.2.3"]
        self.assertEqual(set(assets), {"assets/SHA256SUMS", *(f"assets/legion-{target.replace('/', '-')}.tar.gz" for target in targets)})
        infra_targets = json.loads((WORKFLOWS.parent / "envoy-infra-targets.json").read_text())["envoy-infra"]
        [infra_assets] = [row[2:] for row in run.ledger("assets") if row[1] == "envoy-infra-v66.7.8"]
        self.assertEqual(set(infra_assets), {"infra-assets/SHA256SUMS", *(
            name for target in infra_targets for name in (
                f"infra-assets/pulumi-resource-envoy-infra-v66.7.8-{target.replace('/', '-')}.tar.gz",
                f"infra-assets/envoy-infra-{target.replace('/', '-')}.tar.gz"))})
        self.assertEqual(len(infra_assets), 1 + 2 * len(infra_targets))
        self.assertEqual(Counter(row[1:] for row in run.ledger("consume")), Counter([
            *(("legion", target, "11.2.3", "33.4.5", "44.5.6") for target in targets), ("legion-smoke", "linux/amd64", "11.2.3", "33.4.5", "44.5.6"),
            ("release-pi-envoy-version.sh", "33.4.5"), ("release-pi-legion-version.sh", "44.5.6"), ("release-pi-dispatch-manifest.sh", "77.8.9"),
            ("release-claude-envoy-version.sh", "55.6.7"), ("release-claude-envoy-check-packed.sh", "55.6.7"),
            ("release-codex-envoy-check-packed.sh", "55.6.7"), ("agent-secrets", "legion-envoy-v22.3.4"),
            *(("envoy-infra", "66.7.8", target) for target in infra_targets), ("envoy-infra-smoke", "linux/amd64", "66.7.8"),
        ]))
        self.assertEqual(json.loads(run.results["plan_and_reserve"]["outputs"]["plan"]).get("contract_order"), "v1:fixture")
        self.assertEqual(run.ledger("contract-stamp"), [("contract-stamp", "plan_releases")])
        checkouts = run.ledger("checkout")
        self.assertEqual({row[2] for row in checkouts if row[1] != "daemon_rollback"}, {"1"}, checkouts)
        self.assertEqual([row[2:] for row in checkouts if row[1] == "daemon_rollback"], [("0", "blob:none")] * 2, checkouts)
        self.assertEqual(Counter(row[1:] for row in run.ledger("stamp")), Counter([
            *(("legion", target, "v1:fixture") for target in targets), ("legion-smoke", "linux/amd64", "v1:fixture"),
        ]))
        [worker] = run.ledger("worker-input")
        self.assertTrue({"PI_ENVOY_VERSION=33.4.5", "PI_LEGION_VERSION=44.5.6", "org.opencontainers.image.version=11.2.3"} <= set(worker))
        self.assertIn("LEGION_CONTRACT_ORDER=v1:fixture", worker)
        [dist] = run.ledger("dist-input")
        self.assertEqual(dist[1:3], (run.sha, run.sha))
        self.assertTrue(dist[3].startswith("worker-notice-sources="))
        self.assertIn(f"LEGION_REVISION={run.sha}", dist)
        self.assertIn("LEGION_CONTRACT_ORDER=v1:fixture", dist)
        self.assertTrue({"PI_ENVOY_VERSION=33.4.5", "PI_LEGION_VERSION=44.5.6"} <= set(dist))
        self.assertEqual(run.ledger("dist-archive"), [("dist-archive", run.sha, run.sha, "11.2.3")])
        rows = run.ledger()
        dist_tag = f"{DIST_IMAGE}:11.2.3"
        [(_, signer)] = run.ledger("dist-signer")
        guide = (SCRIPTS.parents[1] / "docs/kubernetes/worker-image.md").read_text().split("## Distribution image\n", 1)[1]
        [documented_signer] = re.findall(
            r"--cert-identity 'https://github\.com/cybermonklabs/legion/\.github/workflows/([^']+)@refs/heads/main'", guide
        )
        self.assertEqual(signer, documented_signer)
        dist_read = ("dist-check", dist_tag, signer, run.sha)
        reserve_end = max(map(rows.index, run.ledger("reserve")))
        self.assertLess(reserve_end, min(map(rows.index, run.ledger("consume"))))
        order = [max(map(rows.index, run.ledger("npm")))] + [rows.index(row) for row in (
            ("attest", WORKER_IMAGE), *expected_effects(run.sha)["worker"], *expected_effects(run.sha)["worker_version"],
            ("attest", "assets/*.tar.gz"), *expected_effects(run.sha)["legion_release"],
            dist_read, ("attest", DIST_IMAGE), ("image", dist_tag),
        )]
        self.assertEqual(order, sorted(order))
        self.assertEqual(run.ledger("dist-check"), [dist_read, dist_read])
        self.assertIn(dist_read, rows[order[-1] + 1:])
        for family, (prefix, version, *_) in FAMILIES.items():
            if family in ("legion", "envoy_infra"):
                continue
            published = (run.root / f"events.{prefix}{version}.md").read_bytes()
            self.assertEqual(published, planned[family], family)
        self.assert_infra_notes(run, planned["envoy_infra"])
        legion = (run.root / "events.legion-v11.2.3.md").read_bytes()
        worker_section = f"\n## Worker image\n\n`{WORKER_IMAGE}@{IMAGE_DIGEST}`\n".encode()
        self.assertEqual(legion, planned["legion"] + worker_section)
        before = len(run.ledger())
        run.rerun_call("publish")
        retried = run.ledger()[before:]
        self.assertIn(dist_read, retried)
        self.assertNotIn(("attest", DIST_IMAGE), retried)
        self.assertNotIn(("image", dist_tag), retried)

    def test_nats_attestation_does_not_hide_a_missing_source_tag(self):
        def already_attested(run):
            run.base["FIXTURE_NATS_ATTESTED"] = "true"

        run = WorkflowRun("nats-attested", self.world("nats-attested"),
                          on_before_job={"infra_publish/publish": already_attested})
        image = "ghcr.io/cybermonklabs/legion/ci"
        tag = f"{image}:nats-hub-sha-{run.sha}"
        [(_, layout, staged_digest)] = run.ledger("nats-stage")
        self.assertEqual(staged_digest, IMAGE_DIGEST)
        self.assertFalse(Path(layout).parent.exists())
        self.assertEqual(run.ledger("nats-check"), [("nats-check", tag)])
        self.assertEqual(run.ledger("image").count(("image", tag)), 1)
        self.assertNotIn(("attest-image", image, IMAGE_DIGEST), run.ledger("attest-image"))
        run.rerun_call("infra_publish")
        self.assertEqual(run.ledger("nats-check"), [("nats-check", tag), ("nats-check", tag)])
        self.assertEqual(run.ledger("image").count(("image", tag)), 1)
        self.assertNotIn(("attest-image", image, IMAGE_DIGEST), run.ledger("attest-image"))
        self.assertEqual(run.ledger("nats-push-attempt"),
                         [("nats-push-attempt", f"docker://{tag}", f"oci:{layout}")])

    def test_wrong_nats_archive_never_attempts_registry_copy(self):
        archive, digest = single_platform_oci_archive()
        self.assertNotEqual(digest, IMAGE_DIGEST)
        run = WorkflowRun("nats-wrong-archive", self.world("nats-wrong-archive"),
                          plant={"nats-hub-oci": lambda _: {"nats-hub.oci.tar": archive}})
        job = "infra_publish/publish"
        self.assertEqual(run.job_results[job]["result"], "failure")
        self.assertEqual(run.ledger("nats-push-attempt"), [])
        image = "ghcr.io/cybermonklabs/legion/ci"
        self.assertNotIn(("image", f"{image}:nats-hub-sha-{run.sha}"), run.ledger("image"))
        [(_, layout, staged_digest)] = run.ledger("nats-stage")
        self.assertEqual(staged_digest, digest)
        self.assertFalse(Path(layout).parent.exists())
        [(_, _, step, error)] = [row for row in run.ledger("failure") if row[1] == job]
        self.assertEqual(step, "Push the NATS image")
        self.assertIn(f"NATS archive has digest {digest}; expected {IMAGE_DIGEST}.", error)
        self.assertNotIn(("attest-image", image, IMAGE_DIGEST), run.ledger("attest-image"))

    def test_release_refuses_replaced_notes_even_with_an_environment_override(self):
        original = load_workflow
        tag = "pi-envoy-v33.4.5"
        overwrite = r'''
          notes="$RUNNER_TEMP/notes/pi_envoy/release-notes.md"
          cp -- "$RUNNER_TEMP/notes/pi_legion/release-notes.md" "$notes"
        '''
        override = r'''
          digest=$(sha256sum < "$notes")
          printf 'RELEASE_NOTES_SHA256=%s\n' "${digest%% *}" >> "$GITHUB_ENV"
        '''
        for name, command in (("clean", ""), ("overwrite", overwrite), ("overwrite-and-env", overwrite + override)):
            with self.subTest(control=name):
                workflow = copy.deepcopy(original("worker-image.yaml"))
                steps = workflow["jobs"]["publish"]["steps"]
                index = next(i for i, step in enumerate(steps) if step.get("id") == "pi_envoy_release")
                if command:
                    steps.insert(index, {"name": "Replace downloaded notes in the fixture", "run": command})
                if name == "overwrite-and-env":
                    steps.insert(index + 1, {"name": "Observe the inherited environment override", "run": r'''
                      digest=$(sha256sum < "$RUNNER_TEMP/notes/pi_envoy/release-notes.md")
                      test "$RELEASE_NOTES_SHA256" = "${digest%% *}"
                      printf 'fixture-env\t%s\n' "$RELEASE_NOTES_SHA256" >> "$EVENTS"
                    '''})
                with patch(f"{__name__}.load_workflow", side_effect=lambda source: (
                    workflow if source == "worker-image.yaml" else original(source)
                )):
                    run = WorkflowRun(name, self.world(name), skipped=set(FAMILIES) - {"pi_envoy", "pi_legion"},
                                      real_notes_jobs=("publish/publish",))
                published = run.root / f"events.{tag}.md"
                planned = run.artifacts["pi-envoy-notes"]["release-notes.md"]
                substituted = run.artifacts["pi-legion-notes"]["release-notes.md"]
                self.assertNotEqual(planned, substituted)
                if not command:
                    self.assertEqual(published.read_bytes(), planned)
                    self.assertIn(("release", tag), run.ledger("release"))
                    self.assert_publish_steps(run, "publish/publish", "pi_envoy_release", "pi_legion_release")
                    self.assertCountEqual(run.ledger("gh-release-create"), [
                        ("gh-release-create", tag), ("gh-release-create", "pi-legion-v44.5.6"),
                    ])
                    self.assertCountEqual(run.ledger("gh-release-create-attempt"), [
                        ("gh-release-create-attempt", tag), ("gh-release-create-attempt", "pi-legion-v44.5.6"),
                    ])
                    continue
                actual = hashlib.sha256(substituted).hexdigest()
                expected = hashlib.sha256(planned).hexdigest()
                if name == "overwrite-and-env":
                    self.assertEqual(run.ledger("fixture-env"), [("fixture-env", actual)])
                self.assertNotIn(("release", tag), run.ledger("release"),
                                 published.read_bytes() if published.exists() else run.ledger("failure"))
                self.assertFalse(published.exists())
                self.assertEqual(run.job_results["publish/publish"]["result"], "failure")
                steps = run.step_results["publish/publish"]
                self.assertEqual(steps["pi_envoy_release"]["outcome"], "failure")
                self.assertEqual(steps["pi_legion_release"]["outcome"], "success")
                self.assertEqual(run.ledger("gh-release-create"), [("gh-release-create", "pi-legion-v44.5.6")])
                self.assertEqual(run.ledger("gh-release-create-attempt"), [("gh-release-create-attempt", "pi-legion-v44.5.6")])
                failures = run.ledger("failure")
                self.assertEqual(len(failures), 1, failures)
                self.assertEqual(failures[0][1:3], ("publish/publish", "pi_envoy_release"))
                for text in ("pi_envoy", expected, actual):
                    self.assertIn(text, failures[0][3])

    def test_stopped_batches_publish_nothing(self):
        tag = "pi-envoy-v33.4.5"
        for name, options in (
            ("plan-failed", dict(unplanned=["claude_envoy"])),
            ("reserve-refused", dict(answers={tag: (1, "")})),
            ("reserve-failed-after-state", dict(answers={tag: (1, "state=reserved\\n")})),
            ("reserve-silent", dict(answers={tag: (0, "")})),
            ("reserve-unknown", dict(answers={tag: (0, "state=skipped\\n")})),
            ("reserve-repeated", dict(answers={tag: (0, "state=reserved\\nstate=reserved\\n")})),
            ("cancelled-before-reservation", dict(cancel_after="plan_and_reserve/plan_releases")),
            ("cancelled-after-reservation", dict(cancel_after="plan_and_reserve")),
            ("wrong-ref", dict(ref="refs/heads/MAIN")),
            ("other-workflow", dict(on_before_job={"plan_and_reserve": lambda run: run.base.update(
                GITHUB_WORKFLOW_REF="example/project/.github/workflows/ci.yaml@refs/heads/main")})),
        ):
            with self.subTest(name=name):
                run = WorkflowRun(name, self.world(name), **options)
                run.assert_published()
                self.assertEqual(run.ledger("consume", "worker-input"), [])
                self.assertNotIn("postgres-fixture-oci", run.artifacts)
                if name.startswith("reserve-"):
                    self.assertIn(("reserve", tag), run.ledger("reserve"))
                    reserve = run.job_results["plan_and_reserve/reserve_releases"]
                    self.assertEqual((reserve["result"], reserve["outputs"]["plan"]), ("failure", ""))
                    self.assertEqual(reserve["outputs"]["pi_envoy_state"], "")
        world = self.world("targets-unread")
        world.missing = {world.source_sha: (".github/go-release-targets.json",)}
        run = WorkflowRun("targets-unread", world)
        run.assert_published()
        self.assertEqual(run.ledger("reserve", "consume", "worker-input"), [])

    def test_only_the_newest_push_waits_and_a_manual_run_shares_no_group(self):
        self.assertEqual(release_runs([
            ("100", "push"), ("101", "push"), ("102", "workflow_dispatch"), ("103", "push"),
            ("104", "workflow_dispatch"), ("105", "push"),
        ]), {
            "release-packages-main": (["100", "105"], ["101", "103"]),
            "release-packages-102": (["102"], []),
            "release-packages-104": (["104"], []),
        })

    def test_an_urgent_push_starts_beside_the_push_under_way_and_only_the_newest_urgent_one_waits(self):
        urgent = "fix(daemon): repair production (#7)\n\nTrain-Run: 41\nTrain-Member: #7 " + "a" * 40 + "\nRelease-Lane: urgent"
        self.assertEqual(release_runs([
            ("100", "push"), ("101", "push", urgent), ("102", "push"),
            ("103", "push", "fix: a (#8)\r\n\r\nTrain-Member: #8 " + "b" * 40 + "\r\nRelease-Lane: urgent\r\n"),
            ("104", "workflow_dispatch"), ("105", "push", "docs: name Release-Lane: urgent in a sentence (#9)"),
            ("106", "push", "docs: copy a description (#12)\n\n```\nRelease-Lane: urgent\n```"),
            ("107", "push", "fix: b (#10)\n\nrelease-lane: URGENT"),
            ("108", "push", "fix: c (#11)\n\nRelease-Lane: urgent\nCo-authored-by: A <a@example.invalid>"),
        ]), {
            "release-packages-main": (["100", "108"], ["102", "105", "106"]),
            "release-packages-main-urgent": (["101", "107"], ["103"]),
            "release-packages-104": (["104"], []),
        })

    def test_a_release_finishes_while_pushes_arrive_and_the_next_one_carries_them_all(self):
        world = self.world("arrivals")
        world.tag("pi-envoy-v1.0.0", world.base_sha)
        world.set_release("pi-envoy-v1.0.0")
        skip = [family for family in FAMILIES if family != "pi_envoy"]
        stages = ("plan_and_reserve/plan_releases", "plan_and_reserve/reserve_releases", "publish")
        shas = self.fixtures.shas
        waiting = [shas[1]]
        for version, previous, arrivals, released in (
            ("1.0.1", "1.0.0", 3, shas[1:2]),
            ("1.0.2", "1.0.1", 3, shas[2:5]),
            ("1.0.3", "1.0.2", 0, shas[5:8]),
        ):
            source, pushed = waiting[0], []
            run = WorkflowRun(version, world, sha=source, real_plan=True, skipped=skip, real_notes_jobs=("publish/publish",),
                              on_before_job={stage: lambda _run: pushed.append(world.commit()) for stage in stages[:arrivals]})
            self.assertEqual(run.ledger("unanswered"), [], version)
            self.assertEqual(run.ledger("release"), [("release", f"pi-envoy-v{version}")], run.ledger("failure"))
            plan = json.loads(run.results["plan_and_reserve"]["outputs"]["plan"])["pi_envoy"]
            self.assertEqual(plan["previous"], previous)
            self.assertEqual((plan["notes"], plan["notes_sha256"]), ("false", hashlib.sha256(b"").hexdigest()))
            self.assertEqual(run.artifacts["pi-envoy-notes"], {"release-notes.md": b""})
            self.assertEqual((run.root / f"events.pi-envoy-v{version}.md").read_bytes(), b"")
            before, after = (world.tag_commit(f"pi-envoy-v{name}") for name in (previous, version))
            self.assertEqual(self.fixtures.git("rev-list", "--reverse", f"{before}..{after}").split(), released, version)
            (running, *waiting), _ = release_runs([(sha, "push") for sha in (source, *pushed)])["release-packages-main"]
            self.assertEqual(running, source, version)
        self.assertEqual(waiting, [])


class ReleaseWorkflowReservationTest(ReleaseWorkflowTestCase):
    def test_locks_hold_only_reservation_and_shared_pointer_writes(self):
        # Planning and reservation share one queue. Each signer queues its own versioned writes
        # (npm latest, Listener latest, the release pin, the exact-tag guard before a release) in a
        # queue of its own, and pushes content-addressed images outside those queues.
        queued = {"cancel-in-progress": False, "queue": "max"}
        self.assertEqual(inner_queues(), {
            "release.yaml/plan_and_reserve": {"group": "release-production", **queued},
            "aws-provider.yaml/reserve": {"group": "release-production", **queued},
            "worker-image.yaml/publish": {"group": "release-publish-worker", **queued},
            "worker-image.yaml/publish_worker": {"group": "release-publish-legion", **queued},
            "release-envoy-listener.yaml/publish": {"group": "release-publish-listener", **queued},
            "release-envoy-infra.yaml/publish": {"group": "release-publish-infra", **queued},
        })
        placed = {
            "worker-image.yaml": {
                "Publish Pi Envoy to npm": "publish", "Publish Pi Legion to npm": "publish",
                "Publish the Pi Envoy release": "publish", "Publish the Pi Legion release": "publish",
                "Publish Pi Dispatch to npm": "publish", "Publish the Pi Dispatch release": "publish",
                "Publish Claude Envoy to npm": "publish", "Publish Codex Envoy to npm": "publish",
                "Publish the Claude and Codex Envoy release": "publish",
                "Publish the attested worker commit tag": "publish_worker",
                "Tag the verified worker image with the Legion version": "publish_worker", "Publish Legion": "publish_worker",
            },
            "release-envoy-listener.yaml": {
                "Publish the Listener index": "publish_indexes", "Publish the merge-window index": "publish_indexes",
                "Publish the intake-receiver index": "publish_indexes", "Tag the attested commit indexes": "publish_indexes",
                "Tag the verified Listener image": "publish",
                "Publish the Listener archives and Dispatch grant": "publish", "Advance the latest Listener image": "publish",
                "Advance the previous-release test pin": "publish",
            },
        }
        for filename, steps in placed.items():
            jobs = load_workflow(filename)["jobs"]
            found = {step["name"]: name for name, job in jobs.items() for step in job.get("steps", []) if step.get("name") in steps}
            self.assertEqual(found, steps, filename)
        self.assertEqual(load_workflow("worker-image.yaml")["jobs"]["publish_worker"]["needs"], "publish")
        listener = load_workflow("release-envoy-listener.yaml")["jobs"]["publish"]
        self.assertEqual(listener["needs"], "publish_indexes")
        self.assertIn("needs.publish_indexes.outputs.digest != ''", listener["if"])
        worker = load_workflow("worker-image.yaml")["jobs"]["publish_worker"]["steps"]
        order = [step.get("id") for step in worker]
        self.assertLess(order.index("worker"), order.index("legion_source"))
        self.assertLess(order.index("legion_source"), order.index("worker_version"))
        for step in worker[order.index("worker_version"):]:
            if step.get("id") in ("worker_version", "legion_attest") or step.get("name") == "Publish Legion":
                self.assertIn("steps.legion_source.outputs.current == 'true'", step["if"], step)

    def test_backfill_dispatch_is_separate_from_each_release_run(self):
        config = load_workflow("dispatch-grant-backfill.yaml")["concurrency"]
        self.assertEqual(set(config), {"group", "cancel-in-progress"})
        self.assertIs(config["cancel-in-progress"], False)
        event_groups = [
            rendered(config["group"], {"github": {"event_name": event, "run_id": run_id}})
            for event, run_id in (("workflow_dispatch", 1), ("push", 2), ("workflow_dispatch", 3), ("push", 4))
        ]
        self.assertEqual(event_groups, ["dispatch-grant-backfill", "dispatch-grant-backfill-release-2",
                                        "dispatch-grant-backfill", "dispatch-grant-backfill-release-4"])
        self.assertEqual(simulate_queue(config, ["active", "older", "newer"]), (["active", "newer"], ["older"]))

    def test_direct_backfill_checks_main_with_exact_case_and_cannot_reserve_tags(self):
        dispatch_inputs = workflow_on(load_workflow("dispatch-grant-backfill.yaml"))["workflow_dispatch"]["inputs"]
        self.assertEqual({name: (spec["type"], spec["required"], spec.get("default"))
                          for name, spec in dispatch_inputs.items()},
                         {"first": ("string", True, None), "request_id": ("string", False, "")})
        for name, ref, caller, render_result in (
            ("direct-main", "refs/heads/main", "dispatch-grant-backfill.yaml", "failure"),
            ("wrong-case", "refs/heads/MAIN", "dispatch-grant-backfill.yaml", "skipped"),
            ("wrong-caller", "refs/heads/main", "other.yaml", "skipped"),
        ):
            with self.subTest(name=name):
                run = WorkflowRun(name, self.world(name), "dispatch-grant-backfill.yaml",
                                  event="workflow_dispatch", ref=ref, failures=["render"],
                                  workflow_ref=f"example/project/.github/workflows/{caller}@{ref}")
                self.assertEqual(run.results["ref"]["outputs"]["main"], "true" if name == "direct-main" else "false")
                self.assertEqual(run.results["render"]["result"], render_result)
                for job in ("upload", "plan_releases", "reserve_releases"):
                    self.assertEqual(run.results[job]["result"], "skipped")
                self.assertEqual(run.ledger("reserve"), [])
                self.assertFalse(any(row[-1] == "write token" for row in run.ledger("exposed")))

    def test_a_release_made_public_after_the_locked_worker_job_stops_the_worker_and_legion(self):
        world = self.world("worker-after-lock")
        newer = world.commit()
        def cover(_run):
            prefix, version, *_ = FAMILIES["legion"]
            tag = prefix + version.rsplit(".", 1)[0] + ".99"
            world.tag(tag, newer)
            world.set_release(tag)
        run = WorkflowRun("worker-after-lock", world, on_before_job={"publish/publish_worker": cover})
        run.assert_published(*PLUGIN_GROUPS, *ENVOY_GROUPS, "infra", "nats", "postgres")
        self.assertEqual(run.job_results["publish/publish_worker"]["result"], "success")

    def test_a_release_made_public_after_the_listener_indexes_stops_the_listener_version(self):
        world = self.world("listener-after-indexes")
        newer = world.commit()
        def cover(_run):
            prefix, version, *_ = FAMILIES["legion_envoy"]
            tag = prefix + version.rsplit(".", 1)[0] + ".99"
            world.tag(tag, newer)
            world.set_release(tag)
        run = WorkflowRun("listener-after-indexes", world, on_before_job={"envoy_publish/publish": cover})
        run.assert_published(*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, "listener", "infra", "nats", "postgres")
        self.assertEqual(run.job_results["envoy_publish/publish_indexes"]["result"], "success")
        self.assertEqual(run.job_results["envoy_publish/publish"]["result"], "success")

    def test_exact_tag_failure_and_guard_failure_precede_all_dependent_writes(self):
        for kind in ("missing", "moved", "guard-failed"):
            with self.subTest(kind=kind):
                world = self.world(kind)
                def tamper(_run):
                    for family in FAMILIES:
                        tag = FAMILIES[family][0] + FAMILIES[family][1]
                        if kind == "missing":
                            world.delete_tag(tag)
                        elif kind == "moved":
                            world.tag(tag, world.base_sha)
                run = WorkflowRun(kind, world, on_before_job={"envoy_publish": tamper},
                                  failures=["publish/publish:source"] if kind == "guard-failed" else [])
                if kind == "guard-failed":
                    run.assert_published(*ENVOY_GROUPS, "infra", "nats", "postgres")
                else:
                    run.assert_published("nats", "postgres")
                    self.assertEqual(run.job_results["publish/publish"]["result"], "failure")
                    self.assertEqual(run.job_results["publish/publish_worker"]["result"], "skipped")
                    self.assertEqual(run.job_results["envoy_publish/publish_indexes"]["result"], "failure")
                    self.assertEqual(run.job_results["envoy_publish/publish"]["result"], "skipped")
                    self.assertEqual(run.job_results["infra_publish/publish"]["result"], "failure")
                self.assertNotIn(("attest", WORKER_IMAGE), run.ledger("attest"))

    def test_atomic_queue_distinct_versions_newer_finishes_first_and_failed_reservation_recovery(self):
        arrivals = ["active", "wait-1", "wait-2", "wait-3"]
        queues = inner_queues()
        for scope, config in queues.items():
            self.assertEqual(simulate_queue(config, arrivals), (arrivals, []), scope)
            for control in ({"group": config["group"]}, config | {"queue": "single"}):
                self.assertEqual(simulate_queue(control, arrivals), (["active", "wait-3"], ["wait-1", "wait-2"]), scope)
        shared = queues["release.yaml/plan_and_reserve"]
        self.assertEqual(shared, queues["aws-provider.yaml/reserve"])
        entries = ["release:plan", "aws:reserve", "release:next-plan"]
        self.assertEqual(simulate_queue(shared, entries), (entries, []))
        world = self.world("race")
        world.tag("pi-envoy-v1.0.0", world.base_sha)
        world.set_release("pi-envoy-v1.0.0")
        skip = [family for family in FAMILIES if family != "pi_envoy"]
        failed = WorkflowRun("failed-build", world, real_plan=True, skipped=skip, failures=["pi_envoy_build"])
        self.assertEqual(world.tag_commit("pi-envoy-v1.0.1"), failed.sha)
        self.assertEqual(failed.ledger("npm", "release"), [])
        old_sha, new_sha = world.commit(), world.commit()
        finished = {}
        def newer_first(_older):
            finished["newer"] = WorkflowRun("newer", world, sha=new_sha, real_plan=True, skipped=skip)
        older = WorkflowRun("older", world, sha=old_sha, real_plan=True, skipped=skip, on_before_job={"publish": newer_first})
        self.assertEqual(world.tag_commit("pi-envoy-v1.0.2"), old_sha)
        self.assertEqual(world.tag_commit("pi-envoy-v1.0.3"), new_sha)
        self.assertIn(("release", "pi-envoy-v1.0.3"), finished["newer"].ledger("release"))
        self.assertEqual(older.ledger("npm", "release"), [])
        before = len(older.ledger("npm", "release"))
        older.rerun_call("publish")
        self.assertEqual(older.ledger("npm", "release")[before:], [])
        split_world = self.world("split")
        split_world.tag("pi-envoy-v1.0.0", split_world.base_sha)
        split_world.set_release("pi-envoy-v1.0.0")
        other = split_world.commit()
        split = WorkflowRun("collision", split_world, real_plan=True, skipped=skip,
                            on_before_job={"plan_and_reserve/reserve_releases": lambda _run: split_world.tag("pi-envoy-v1.0.1", other)})
        self.assertEqual(split.results["plan_and_reserve"]["result"], "failure")
        self.assertEqual(split.ledger("npm", "release"), [])

    def test_an_urgent_build_beside_a_normal_one_publishes_versions_in_commit_order(self):
        skip = [family for family in FAMILIES if family != "pi_envoy"]
        for order in ("normal-first", "urgent-first"):
            with self.subTest(order=order):
                world = self.world("lanes-" + order)
                world.tag("pi-envoy-v1.0.0", world.base_sha)
                world.set_release("pi-envoy-v1.0.0")
                normal_sha, urgent_sha = world.commit(), world.commit()
                runs = {}

                def urgent_beside(_normal, order=order, runs=runs, world=world, urgent_sha=urgent_sha):
                    failures = ["publish/publish:source"] if order == "normal-first" else []
                    runs["urgent"] = WorkflowRun("urgent-" + order, world, sha=urgent_sha, real_plan=True,
                                                 skipped=skip, failures=failures)

                normal = WorkflowRun("normal-" + order, world, sha=normal_sha, real_plan=True, skipped=skip,
                                     on_after_job={"plan_and_reserve": urgent_beside})
                urgent = runs["urgent"]
                self.assertEqual(world.tag_commit("pi-envoy-v1.0.1"), normal_sha)
                self.assertEqual(world.tag_commit("pi-envoy-v1.0.2"), urgent_sha)
                if order == "normal-first":
                    self.assertEqual(normal.ledger("release"), [("release", "pi-envoy-v1.0.1")], normal.ledger("failure"))
                    self.assertEqual(urgent.ledger("release"), [])
                    urgent.rerun_call("publish")
                    self.assertEqual(urgent.ledger("release"), [("release", "pi-envoy-v1.0.2")], urgent.ledger("failure"))
                else:
                    self.assertEqual(urgent.ledger("release"), [("release", "pi-envoy-v1.0.2")], urgent.ledger("failure"))
                    self.assertEqual(normal.ledger("npm", "release"), [])

    def test_two_lanes_publish_legion_in_commit_order_at_every_point_the_queue_allows(self):
        queue = load_workflow("worker-image.yaml")["jobs"]["publish_worker"].get("concurrency") or {}
        one_at_a_time = (queue.get("queue") == "max" and queue.get("cancel-in-progress") is False
                         and "${{" not in str(queue.get("group", "")))
        points = ["before", "after"] + ([] if one_at_a_time else ["between-guard-and-release"])
        skip = [family for family in FAMILIES if family != "legion"]
        for point in points:
            with self.subTest(point=point):
                world = self.world("legion-" + point)
                older_sha, newer_sha = world.commit(), world.commit()
                newer = WorkflowRun("newer-" + point, world, sha=newer_sha, skipped=skip,
                                    versions={"legion": "11.2.2"}, failures=["publish/publish_worker"])
                self.assertEqual(newer.ledger("release"), [])

                def newer_publishes(_older, newer=newer):
                    newer.rerun_call("publish")

                hooks = {
                    "before": {"on_before_job": {"publish/publish_worker": newer_publishes}},
                    "after": {"on_after_job": {"publish/publish_worker": newer_publishes}},
                    "between-guard-and-release": {"on_before_step": {"publish/publish_worker:legion_release": newer_publishes}},
                }[point]
                older = WorkflowRun("older-" + point, world, sha=older_sha, skipped=skip, **hooks)
                self.assertEqual(world.tag_commit("legion-v11.2.2"), newer_sha)
                self.assertEqual(world.tag_commit("legion-v11.2.3"), older_sha)
                public = sorted((tuple(int(part) for part in tag.removeprefix("legion-v").split(".")), world.tag_commit(tag))
                                for _, tag in newer.ledger("release") + older.ledger("release"))
                order = [self.fixtures.shas.index(sha) for _, sha in public]
                self.assertEqual(order, sorted(order), f"{point}: a higher Legion version is public at an older commit: {public}")
                first = {"before": [("release", "legion-v11.2.2")], "after": [("release", "legion-v11.2.3")]}.get(point)
                if first:
                    self.assertEqual(newer.ledger("release") + older.ledger("release"), first,
                                     newer.ledger("failure") + older.ledger("failure"))

    def test_aws_provider_build_finish_refusal_schema_cancellation_and_identity(self):
        stages = ["prepare", "build", "verify", "record"]
        for name, options, reserved, reached, groups in (
            ("build", dict(action="build"), True, 4, ("provider",)),
            ("finish", dict(action="finish"), False, 4, ("provider",)),
            ("none", dict(action="none"), False, 0, ()),
            ("decision", dict(action="build", failures=["targets:release"]), False, 0, ()),
            ("refused", dict(action="build", answers={PROVIDER_TAG: (1, "")}), True, 0, ()),
            ("deferred", dict(action="build", answers={PROVIDER_TAG: (0, "state=deferred\\n")}), True, 0, ()),
            ("silent", dict(action="build", answers={PROVIDER_TAG: (0, "")}), True, 0, ()),
            ("build-failed", dict(action="finish", failures=["build"]), False, 1, ()),
            ("schema", dict(action="build", schema="changed"), True, 3, ()),
            ("finish-schema", dict(action="finish", schema="changed"), False, 3, ()),
            ("cancelled", dict(action="finish", cancel_after="verify"), False, 3, ()),
            ("identity", dict(action="build", recorded="0" * 64), True, 4, ()),
        ):
            with self.subTest(name=name):
                world = self.world("provider-" + name)
                world.delete_tag(PROVIDER_TAG)
                if options.get("action") == "finish":
                    world.tag(PROVIDER_TAG, world.source_sha)
                run = WorkflowRun(name, world, "aws-provider.yaml", **options)
                run.assert_published(*groups)
                if "publish/publish_postgres" in run.job_results:
                    _, inputs = run.saved_calls["publish"]
                    self.assertEqual((inputs["release_plan"], inputs["infra_version"]), ("{}", ""))
                    self.assertEqual(run.job_results["publish/publish_postgres"]["result"], "skipped")
                self.assertEqual(run.ledger("reserve"), [("reserve", PROVIDER_TAG)] * reserved)
                self.assertEqual([stage for _, stage in run.ledger("provider")], stages[:reached])
        for kind in ("missing", "moved"):
            world = self.world("provider-tag-" + kind)
            world.delete_tag(PROVIDER_TAG)
            def tamper(_run):
                if kind == "missing":
                    world.delete_tag(PROVIDER_TAG)
                else:
                    world.tag(PROVIDER_TAG, world.base_sha)
            run = WorkflowRun(kind, world, "aws-provider.yaml", action="build", on_before_job={"publish": tamper})
            run.assert_published()
            self.assertEqual(run.job_results["publish/publish"]["result"], "failure")

    def test_pi_dispatch_first_version_publishes_nothing_until_npm_has_the_package(self):
        steps = load_workflow("worker-image.yaml")["jobs"]["publish"]["steps"]
        selected = [step for step in steps if step.get("id") in
                    ("pi_dispatch_exists", "pi_dispatch_npm", "pi_dispatch_release")]
        self.assertEqual([step["id"] for step in selected], ["pi_dispatch_exists", "pi_dispatch_npm", "pi_dispatch_release"])
        workspace = self.work / "workspace"
        scripts = workspace / ".github/scripts"
        scripts.mkdir(parents=True)
        shutil.copy(SCRIPTS / "release-npm-package-exists.sh", scripts)
        calls, bin_dir = self.work / "calls", self.work / "bin"
        bin_dir.mkdir()
        for name in ("release-publish-npm.sh", "release-create.sh"):
            (scripts / name).write_text(f'#!/usr/bin/env bash\nprintf \'%s\\n\' "{name} $*" >> "$CALLS"\n')
            (scripts / name).chmod(0o755)
        (bin_dir / "npm").write_text("""#!/usr/bin/env bash
printf '%s\\n' "$*" >> "$CALLS"
[ "$*" = 'view --json --prefer-online @sjawhar/pi-dispatch name' ] || exit 2
case $STATE in
  missing) echo '{"error":{"code":"E404"}}'; exit 1 ;;
  published) echo '"@sjawhar/pi-dispatch"' ;;
  *) echo '{"error":{"code":"E503"}}'; exit 1 ;;
esac
""")
        (bin_dir / "npm").chmod(0o755)
        temp = self.work / "temp"
        tarball = temp / "packages/pi-dispatch-tarball/sjawhar-pi-dispatch-1.2.3.tgz"
        tarball.parent.mkdir(parents=True)
        tarball.write_text("packed")
        notes = temp / "notes/pi_dispatch/release-notes.md"
        notes.parent.mkdir(parents=True)
        notes.touch()
        digest = hashlib.sha256(b"").hexdigest()
        plan = json.dumps({"pi_dispatch": {
            "family": "pi_dispatch", "tag": "pi-dispatch-v1.2.3", "notes": "false", "notes_sha256": digest,
        }})
        builds = json.dumps({"plan_and_reserve": {"outputs": {"plan": plan}}})
        output = self.work / "output"
        view = "view --json --prefer-online @sjawhar/pi-dispatch name"
        for state in ("missing", "published", "offline"):
            with self.subTest(state=state):
                calls.write_text("")
                base = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", GITHUB_WORKSPACE=str(workspace),
                            RUNNER_TEMP=str(temp), PI_DISPATCH="1.2.3", STATE=state, CALLS=str(calls),
                            GITHUB_OUTPUT=str(output))
                ctx = {"inputs": {"builds": builds}, "github": {"token": "fixture-token"}, "runner": {"temp": str(temp)},
                       "steps": {"source": {"outcome": "success", "outputs": {"pi_dispatch": "true"}},
                                 **{step: {"outcome": "success"} for step in ("npm", "pi_dispatch_names", "download_pi_dispatch_notes")}}}
                results = {}
                successful = True
                for step in selected:
                    explicit, admitted = eval_expr(step["if"], ctx, successful)
                    if not truthy(admitted) or not (explicit or successful):
                        ctx["steps"][step["id"]] = {"outcome": "skipped", "outputs": {}}
                        continue
                    env = base | {key: string(rendered(value, ctx)) for key, value in (step.get("env") or {}).items()}
                    output.write_text("")
                    result = subprocess.run(["bash", "-e", "-o", "pipefail", "-c", step["run"]], cwd=workspace, env=env,
                                            capture_output=True, text=True)
                    results[step["id"]] = result
                    ctx["steps"][step["id"]] = {
                        "outcome": "success" if result.returncode == 0 else "failure",
                        "outputs": dict(line.split("=", 1) for line in output.read_text().splitlines()),
                    }
                    successful &= result.returncode == 0
                result = results["pi_dispatch_exists"]
                written = calls.read_text().splitlines()
                if state == "missing":
                    self.assertEqual((result.returncode, written), (0, [view]), result)
                    self.assertIn("::notice::", result.stdout)
                    self.assertIn("published by hand", result.stdout)
                    self.assertIn("1.2.3", result.stdout)
                    self.assertEqual(ctx["steps"]["pi_dispatch_exists"]["outputs"], {})
                elif state == "published":
                    self.assertEqual([proc.returncode for proc in results.values()], [0, 0, 0], results)
                    self.assertEqual(ctx["steps"]["pi_dispatch_exists"]["outputs"], {"eligible": "true"})
                    self.assertEqual(written, [view, f"release-publish-npm.sh @sjawhar/pi-dispatch 1.2.3 {tarball}",
                                               f"release-create.sh --notes-digest pi_dispatch {digest} false pi-dispatch-v1.2.3 {notes} {tarball}"])
                else:
                    self.assertNotEqual(result.returncode, 0, result)
                    self.assertEqual(written, [view])
                    self.assertIn("whether it exists is unknown", result.stderr)
                if state != "published":
                    self.assertEqual([ctx["steps"][step]["outcome"] for step in ("pi_dispatch_npm", "pi_dispatch_release")],
                                     ["skipped", "skipped"])


if __name__ == "__main__":
    unittest.main()
