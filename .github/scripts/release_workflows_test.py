from collections import Counter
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

import yaml


SCRIPTS = Path(__file__).resolve().parent
WORKFLOWS = SCRIPTS.parent / "workflows"
FAMILIES = {
    "legion": ("legion-v", "11.2.3", "10.1.2", "LEGION_VERSION_ARGS", False),
    "legion_envoy": ("legion-envoy-v", "22.3.4", "21.2.3", "LEGION_ENVOY_VERSION_ARGS", False),
    "pi_envoy": ("pi-envoy-v", "33.4.5", "32.3.4", "PI_ENVOY_VERSION_ARGS", True),
    "pi_legion": ("pi-legion-v", "44.5.6", "43.4.5", "PI_LEGION_VERSION_ARGS", True),
    "claude_envoy": ("claude-envoy-v", "55.6.7", "54.5.6", "CLAUDE_ENVOY_VERSION_ARGS", True),
    "envoy_infra": ("envoy-infra-v", "66.7.8", "65.6.7", None, False),
}
IMAGE_DIGEST = "sha256:" + "9" * 64
PROVIDER_VERSION = "7.36.0-infra8591.1"
PROVIDER_IDENTITY = "f" * 64
PROVIDER_TAG = f"envoy-infra-aws-v{PROVIDER_VERSION}"
WORKER_IMAGE = "ghcr.io/example/project-worker"
LISTENER_IMAGE = "example.invalid/listener"
CLAUDE_GROUPS = ("claude_npm", "codex_npm", "claude_release")
PLUGIN_GROUPS = ("pi_envoy", "pi_legion", *CLAUDE_GROUPS)
LEGION_GROUPS = ("worker_version", "legion_release")
ENVOY_GROUPS = ("listener", "listener_version")


def load_workflow(name):
    return yaml.safe_load((WORKFLOWS / name).read_text())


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
    raise ValueError(f"Unsupported workflow function: {name}")


def eval_expr(condition, context, successful=True, cancelled=False):
    text = str(condition).strip()
    if text.startswith("${{") and text.endswith("}}"):
        text = text[3:-2].strip()
    parser = Expression(text)
    node = parser.parse()
    if parser.peek():
        raise ValueError(f"Trailing workflow tokens: {text}")
    return bool(re.search(r"\b(always|success|cancelled)\s*\(", text)), evaluate(node, context, successful, cancelled)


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


FIXTURE_PROGRAM = r'''#!/usr/bin/env bash
set -euo pipefail
event() { printf '%s' "$1" >> "$EVENTS"; shift; printf '\t%s' "$@" >> "$EVENTS"; printf '\n' >> "$EVENTS"; }
program=${0##*/}
if [ -n "${DEPLOY_KEY+x}" ] && [ "$program ${1:-}" != 'release-push.sh push-pin' ]; then event exposed "$program"; exit 1; fi
case $program in
  release-plan.sh)
    printf '%q ' "$@" >> "$EVENTS.plans"; printf '\n' >> "$EVENTS.plans"
    if [ "${REAL_PLAN:-false}" = true ] && [ "$1" = pi-envoy-v ]; then
      exec "$REAL_SCRIPTS/release-plan.sh" "$@"
    fi
    while IFS='|' read -r prefix version previous skip superseded resolved; do
      [ "$prefix" = "$1" ] || continue
      notes=false
      if [ "$skip" = false ]; then notes=true; printf 'Frozen %s notes: %s\n' "$prefix" "$version" > "$3"; fi
      printf 'skip=%s\nsuperseded=%s\nversion=%s\nprevious=%s\nnotes=%s\n' "$skip" "$superseded" "$version" "$previous" "$notes"
      [ -z "$version" ] || printf 'tag=%s%s\n' "$prefix" "$version"
      case " $* " in *' --npm '*) printf 'resolved_version=%s\n' "$resolved" ;; esac
      exit 0
    done <<< "$FIXTURE_PLANS"
    exit 1 ;;
  release-create.sh)
    if [ "$1" = --reserve ]; then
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
    [[ $1 != -* && $# -gt 2 ]]
    for asset in "${@:3}"; do [ -f "$asset" ]; done
    printf '%s\n' "$(<"$2")" > "$EVENTS.$1.md"
    : > "$RELEASES/$1"
    event release "$1" ;;
  release-publish-npm.sh) event npm "$1" "$2" "$3" ;;
  release-push.sh)
    case $1 in
      push-pin) [ -n "$DEPLOY_KEY" ]; event pin "$2" ;;
      aws-provider-decision) printf 'action=%s\n' "$FIXTURE_ACTION" ;;
      no-credential) ;;
      *) exit 2 ;;
    esac ;;
  release-build-legion.sh)
    event consume legion "$VERSION" "$PI_ENVOY_VERSION" "$PI_LEGION_VERSION"
    mkdir -p assets; echo legion > assets/legion-linux-amd64.tar.gz ;;
  release-smoke-legion.sh) event consume legion-smoke "$VERSION" "$PI_ENVOY_VERSION" "$PI_LEGION_VERSION" ;;
  release-pi-envoy-version.sh | release-pi-legion-version.sh | release-claude-envoy-version.sh | release-claude-envoy-check-packed.sh | release-codex-envoy-check-packed.sh)
    event consume "$program" "$VERSION" ;;
  release-build-agent-secrets.sh)
    event consume agent-secrets "$TAG"
    mkdir -p agent-secrets-assets; echo agent-secrets > agent-secrets-assets/agent-secrets-amd64.tar.gz ;;
  release-build-envoy-infra.sh)
    event consume envoy-infra "$VERSION"
    mkdir -p assets; echo infra > assets/envoy-infra-linux-amd64.tar.gz ;;
  repo-paths.sh)
    case $1 in worker_image) echo ghcr.io/example/project-worker ;; envoy_image) echo example.invalid/listener ;; *) exit 2 ;; esac ;;
  release-registry-image.sh) ;;
  release-publish-index.sh) event index "$1"; printf 'digest=%s\nsigned=false\n' "$FIXTURE_DIGEST" ;;
  skopeo)
    [ "$1 $2 $3" = 'copy --all --preserve-digests' ]
    if [ "$4" = --digestfile ]; then
      tar -xOf "${6#oci-archive:}" index.json | jq -er '.manifests[0].digest' > "$5"
    else
      [[ $5 == docker://* ]]
      if [[ $4 == oci-archive:* ]]; then tar -xOf "${4#oci-archive:}" index.json | jq -er '.manifests[0].digest' > "$EVENTS.pushed"; fi
      event image "${5#docker://}"
    fi ;;
  docker)
    case "$1 $2 $3 $4" in
      'buildx imagetools create --tag') event image "$5" ;;
      'buildx imagetools inspect --raw') printf '{"annotations":{"org.opencontainers.image.revision":"%s"}}\n' "$GITHUB_SHA" ;;
      'buildx imagetools inspect --format') cat "$EVENTS.pushed" ;;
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
        if [ "${4:-}" = .draft ]; then echo "$draft"; elif [ "${3:-}" = --jq ]; then
          if $draft || $prerelease; then echo unpublished; else echo public; fi
        else printf '{"draft":%s,"prerelease":%s,"assets":[]}\n' "$draft" "$prerelease"; fi ;;
      'attestation verify') exit 1 ;;
      *) exit 2 ;;
    esac ;;
  npm)
    [[ "$*" == 'view --json --prefer-online '* ]]
    echo '"1.0.0"' ;;
  go)
    case " $* " in
      *' -deps '*) printf '%s/fixture-dependency/%s-%s\n' "$PWD" "$GOOS" "$GOARCH" ;;
      *' -m '*) printf '%s/packages/envoy/infra/go.mod\n' "$PWD" ;;
      *' env GOWORK '*) printf '%s/go.work\n' "$PWD" ;;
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
        for path in [scripts / f"release-{name}.sh" for name in (
            "plan", "create", "publish-npm", "push", "build-legion", "smoke-legion", "pi-envoy-version",
            "pi-legion-version", "claude-envoy-version", "claude-envoy-check-packed", "codex-envoy-check-packed",
            "build-agent-secrets", "build-envoy-infra", "publish-index", "registry-image",
        )] + [scripts / "repo-paths.sh", provider / "build.sh"] + [self.seed / "bin" / name for name in ("go", "docker", "skopeo", "gh", "npm")]:
            path.write_text(FIXTURE_PROGRAM)
            path.chmod(0o755)
        for name in ("release-current-source.sh", "release-plan-envoy-infra.sh"):
            shutil.copy(SCRIPTS / name, scripts)
        shutil.copy(SCRIPTS.parent / "envoy-infra-targets.json", scripts.parent)
        (provider / "pins.json").write_text(json.dumps({"version": PROVIDER_VERSION}))
        (provider.parent / "go.mod").touch()
        (self.seed / "repo/go.work").touch()
        (self.seed / "repo/.omp-pin").write_text("omp@1.2.3\n")
        for path, package, family in (
            ("repo/packages/pi-envoy", "pi-envoy", "pi_envoy"),
            ("repo/packages/pi-legion", "pi-legion", "pi_legion"),
            ("repo/packages/claude-envoy", "claude-envoy", "claude_envoy"),
            ("temp/codex-envoy-tarball", "codex-envoy", "claude_envoy"),
        ):
            (self.seed / path).mkdir(exist_ok=True)
            (self.seed / path / f"sjawhar-{package}.tgz").write_bytes(
                packed("package/package.json", {"name": f"@sjawhar/{package}", "version": FAMILIES[family][1]}))
        for name in ("legion-envoy-amd64", "merge-bot-check-amd64"):
            (self.seed / f"repo/packages/envoy/{name}.tar.gz").write_text(name)
        (self.seed / "temp/dispatch-grant.json").write_text("{}")
        for name in ("worker", "envoy-amd64", "envoy-merge-window-amd64", "envoy-intake-receiver-amd64", "loadtest-amd64", "nats-hub"):
            (self.seed / f"temp/{name}.oci.tar").write_bytes(oci_bytes(IMAGE_DIGEST))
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
        "claude_npm": [("npm", "@sjawhar/claude-envoy", "55.6.7")],
        "codex_npm": [("npm", "@sjawhar/codex-envoy", "55.6.7")],
        "claude_release": [("release", "claude-envoy-v55.6.7")],
        "worker": [("image", f"{WORKER_IMAGE}:sha-{sha[:12]}")],
        "worker_version": [("image", f"{WORKER_IMAGE}:11.2.3")],
        "legion_release": [("release", "legion-v11.2.3")],
        "listener": [(kind, f"{LISTENER_IMAGE}{part}{commit}") for part in ("", "-merge-window", "-intake-receiver")
                     for kind, commit in (("index", ""), ("image", f":{sha}"))],
        "listener_version": [("image", f"{LISTENER_IMAGE}:22.3.4"), ("release", "legion-envoy-v22.3.4"), ("pin", "legion-envoy-v22.3.4")],
        "infra": [("release", "envoy-infra-v66.7.8")],
        "nats": [("image", f"ghcr.io/cybermonklabs/legion/ci:nats-hub-sha-{sha}")],
        "provider": [("release", PROVIDER_TAG)],
    }


class WorkflowRun:
    def __init__(self, name, world, workflow_name="release.yaml", *, sha="", skipped=(), deferred=(), superseded=(),
                 unplanned=(), answers=None, failures=(), event="push", ref="refs/heads/main", cancel_after=None,
                 plant=None, action="", schema="same", recorded=PROVIDER_IDENTITY, real_plan=False,
                 on_before_job=None, on_after_job=None):
        self.name, self.world = name, world
        self.sha = sha or world.source_sha
        self.failures = set(failures)
        self.plant = plant or {}
        self.event, self.ref, self.cancel_after, self.cancelled = event, ref, cancel_after, False
        self.on_before_job, self.on_after_job = on_before_job or {}, on_after_job or {}
        self.root = world.root / f"run-{name}"
        self.root.mkdir()
        self.events, self.planned = self.root / "events", self.root / "events.plans"
        self.events.touch()
        self.planned.touch()
        self.artifacts, self.saved_calls, self.job_results = {}, {}, {}
        rows = []
        for family, (prefix, version, previous, _, has_npm) in FAMILIES.items():
            if family in unplanned:
                continue
            is_sup = family in superseded
            is_skip = is_sup or family in skipped
            rows.append("|".join((prefix, "" if is_skip else version, previous, string(is_skip), string(is_sup),
                                  "" if is_sup else previous if is_skip else version if has_npm else "")))
        replies = {FAMILIES[family][0] + FAMILIES[family][1]: (0, "state=deferred") for family in deferred} | (answers or {})
        self.base = {key: value for key, value in os.environ.items()
                     if not re.match(r"(GIT|GH|GITHUB|OMP|PI|JJ|LEGION|SSH|ACTIONS|DEPLOY)_", key)} | {
            "PATH": f"{world.seed / 'bin'}:{os.environ['PATH']}", "EVENTS": str(self.events),
            "ORIGIN_GIT": str(world.origin), "RELEASES": str(world.releases), "FIXTURE_PLANS": "\n".join(rows),
            "FIXTURE_ANSWERS": "\n".join(f"{tag}|{status}|{answer}" for tag, (status, answer) in replies.items()),
            "FIXTURE_DIGEST": IMAGE_DIGEST, "FIXTURE_ACTION": action, "FIXTURE_SCHEMA": schema,
            "FIXTURE_RECORDED": recorded, "FIXTURE_IDENTITY": PROVIDER_IDENTITY,
            "FIXTURE_PROVIDER_NAME": f"aws-v{PROVIDER_VERSION}", "REAL_PLAN": string(real_plan), "REAL_SCRIPTS": str(SCRIPTS),
            "GITHUB_SHA": self.sha, "GITHUB_EVENT_NAME": event, "GITHUB_REF": ref,
            "GITHUB_REPOSITORY": "example/project", "GITHUB_SERVER_URL": "https://github.example.invalid",
            "GITHUB_WORKFLOW_REF": f"example/project/.github/workflows/{workflow_name}@refs/heads/main",
            "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
        }
        self.results = self.run_document(load_workflow(workflow_name), {}, "")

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
                          "repository": "example/project", "actor": "fixture", "run_id": "100"},
               "matrix": {"arch": "amd64", "target": "linux/amd64", "name": "linux-amd64"},
               "secrets": {"PRIVATE_NAME_TERMS": "fixture-term", "DEPLOY_KEY": "fixture-key"}}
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

    def run_document(self, document, inputs, prefix):
        results = {}
        for job_id, job in document["jobs"].items():
            scoped = prefix + job_id
            ctx = self.context(scoped, document, job, results, inputs)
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
                    sub_results = self.run_document(called, call_inputs, scoped + "/")
                    outputs = {key: string(rendered(value["value"], {"jobs": sub_results}))
                               for key, value in (definition.get("outputs") or {}).items()}
                    statuses = {value["result"] for value in sub_results.values()}
                    result = {"result": "failure" if "failure" in statuses else "success", "outputs": outputs}
                else:
                    kind = "publisher" if any(value == "write" for value in (job.get("permissions") or {}).values()) else "control" if job_id in ("plan_releases", "targets") else "build"
                    result = {"result": self.run_steps(scoped, job_id, job, ctx, kind),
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
        return self.run_document(load_workflow(name), inputs, scoped + "_rerun/")

    def normalized(self, value):
        text = json.dumps(value, sort_keys=True)
        for path, marker in ((self.root, "<run>"), (self.world.root, "<world>"), (self.world.seed, "<seed>")):
            text = text.replace(str(path), marker)
        return text

    def restore(self, value):
        return json.loads(value.replace("<run>", str(self.root)).replace("<world>", str(self.world.root)).replace("<seed>", str(self.world.seed)))

    def run_steps(self, scoped, job_id, job, ctx, kind):
        safe = scoped.replace("/", "__")
        fixture_keys = ("FIXTURE_PLANS",) if job_id == "plan_releases" else ("FIXTURE_ACTION", "FIXTURE_SCHEMA", "FIXTURE_RECORDED", "FIXTURE_IDENTITY", "FIXTURE_PROVIDER_NAME", "FIXTURE_DIGEST")
        fixture_values = {key: self.base[key] for key in fixture_keys}
        downloads = {}
        for step in job["steps"]:
            if step.get("uses", "").startswith("actions/download-artifact@"):
                options = {key: rendered(value, ctx) for key, value in step["with"].items()}
                pattern = options.get("name", options.get("pattern"))
                downloads |= {name: files for name, files in self.artifacts.items() if fnmatch.fnmatchcase(name, pattern)}
        cacheable = kind != "publisher" and self.base["REAL_PLAN"] != "true" and not self.plant and not any(
            failure.startswith((scoped + ":", job_id + ":")) for failure in self.failures
        )
        cache_key = self.normalized((job_id, job, ctx, fixture_values, {
            name: {path: hashlib.sha256(data).hexdigest() for path, data in files.items()} for name, files in downloads.items()
        }))
        if cacheable and cache_key in self.world.fixtures.jobs:
            outcome, steps, artifacts, events, planned = self.world.fixtures.jobs[cache_key]
            ctx["steps"] = self.restore(steps)
            self.artifacts.update(copy.deepcopy(artifacts))
            for row in self.restore(events):
                self.record(*row)
            with self.planned.open("a") as stream:
                stream.write(self.restore(planned))
            return outcome
        previous_artifacts = self.artifacts.copy()
        previous_events = len(self.ledger())
        previous_planned = len(self.planned.read_text())
        repo, temp = self.root / safe / "repo", Path(ctx["runner"]["temp"])
        repo.mkdir(parents=True)
        temp.mkdir(parents=True)
        self.world.fixtures.checkout(repo, self.world.origin, self.sha)
        for entry in (self.world.seed / "repo").iterdir():
            if kind != "publisher" or entry.name == ".github":
                if entry.is_dir():
                    shutil.copytree(entry, repo / entry.name, dirs_exist_ok=True)
                else:
                    shutil.copy2(entry, repo / entry.name)
        if kind == "build":
            shutil.copytree(self.world.seed / "temp", temp, dirs_exist_ok=True)
        if self.base["REAL_PLAN"] == "true":
            for path in ("packages/pi-envoy/source",):
                destination = repo / path
                destination.parent.mkdir(parents=True, exist_ok=True)
                destination.write_text("fixture\n")
        failed = False
        for index, step in enumerate(job["steps"]):
            key = step.get("id", step.get("name", f"#{index}"))
            outcome, outputs = "skipped", {}
            if self.met(step, ctx, not failed):
                done = f"{scoped}:{key}" not in self.failures and f"{job_id}:{key}" not in self.failures
                if done:
                    done, outputs = self.run_step(scoped, job_id, key, step, ctx, kind, repo, temp)
                outcome = "success" if done else "failure"
                failed |= not done
            ctx["steps"][key] = {"outcome": outcome, "outputs": outputs}
        outcome = "failure" if failed else "success"
        if cacheable and not failed:
            self.world.fixtures.jobs[cache_key] = (
                outcome, self.normalized(ctx["steps"]),
                {name: files for name, files in self.artifacts.items() if previous_artifacts.get(name) != files},
                self.normalized(self.ledger()[previous_events:]), self.normalized(self.planned.read_text()[previous_planned:]),
            )
        return outcome

    def run_step(self, scoped, job_id, key, step, ctx, kind, repo, temp):
        options = {name: rendered(value, ctx) for name, value in (step.get("with") or {}).items()}
        action = step.get("uses", "").split("@")[0]
        if action == "actions/checkout":
            shallow = repo / ".git/shallow"
            if options.get("fetch-depth", 1) == 1:
                shallow.write_text(self.sha + "\n")
            else:
                shallow.unlink(missing_ok=True)
        elif action == "actions/upload-artifact":
            path = Path(options["path"])
            if not path.is_absolute():
                path = repo / path
            parent = path if path.is_dir() else path.parent
            files = {str(file.relative_to(parent)): file.read_bytes() for file in parent.glob("**/*" if path.is_dir() else path.name) if file.is_file()}
            if not files:
                raise AssertionError((self.name, scoped, "uploads no file", options))
            self.artifacts[options["name"]] = files
        elif action in ("actions/download-artifact", "./.github/actions/private-names-release-notes"):
            pattern = options.get("name", options.get("pattern", options.get("artifact")))
            found = [name for name in self.artifacts if fnmatch.fnmatchcase(name, pattern)]
            if action == "actions/download-artifact":
                dest = Path(options.get("path", "."))
                if not dest.is_absolute():
                    dest = repo / dest
                for name in found:
                    for relative, content in self.plant.get(name, dict)(self.artifacts[name]).items():
                        target = dest / relative
                        target.parent.mkdir(parents=True, exist_ok=True)
                        target.write_bytes(content)
            return bool(found), {}
        elif action == "actions/attest-build-provenance":
            self.record("attest", options.get("subject-name", options.get("subject-path")))
        elif action == "docker/build-push-action" and job_id == "worker_image":
            self.record("worker-input", *options["build-args"].splitlines(), *options["labels"].splitlines())
        elif key == "archive" and job_id == "nats_hub_build":
            return True, {"digest": IMAGE_DIGEST}
        elif key == "contract_order":
            return True, {"stamp": "v1:fixture"}
        elif "run" in step and (kind != "build" or re.search(
            r"scripts/(release-(plan|build|smoke|\w+-\w+-(version|check-packed))|repo-paths)|aws-provider/(build\.sh|pins\.json)|worker\.oci\.tar", step["run"]
        )) and key != "go":
            values = {name: string(value) for name, value in (ctx["env"] | {name: rendered(value, ctx) for name, value in (step.get("env") or {}).items()}).items()}
            guard_key = None
            if "release-current-source.sh" in step["run"]:
                refs = {str(path.relative_to(self.world.origin)): path.read_text() for path in (self.world.origin / "refs").rglob("*") if path.is_file()}
                guard_key = self.normalized((step["run"], values, self.sha, self.event, self.ref, refs,
                                             sorted(path.name for path in self.world.releases.iterdir())))
                if guard_key in self.world.fixtures.guards:
                    return self.world.fixtures.guards[guard_key]
            output = temp / "github-output"
            output.write_text("")
            proc = subprocess.run(["bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", step["run"]],
                                  cwd=repo, capture_output=True, text=True,
                                  env=self.base | {"GITHUB_WORKSPACE": str(repo), "RUNNER_TEMP": str(temp), "GITHUB_OUTPUT": str(output),
                                                   "GITHUB_STEP_SUMMARY": str(self.root / f"{scoped.replace('/', '__')}.summary")} | values)
            if proc.returncode:
                self.record("failure", scoped, key, repr(proc.stderr))
            if proc.returncode == 0 and ".github/scripts/release-pi-envoy-version.sh" in step["run"]:
                (repo / "packages/pi-envoy/sjawhar-pi-envoy.tgz").write_bytes(
                    packed("package/package.json", {"name": "@sjawhar/pi-envoy", "version": values["VERSION"]}))
            result = proc.returncode == 0, dict(line.split("=", 1) for line in output.read_text().splitlines() if "=" in line)
            if guard_key is not None and result[0]:
                self.world.fixtures.guards[guard_key] = result
            return result
        return True, {}

    def assert_published(self, *groups):
        wanted = Counter(effect for group in groups for effect in expected_effects(self.sha)[group])
        seen = Counter(row[:3] if row[0] == "npm" else row for row in self.ledger("npm", "release", "image", "index", "pin"))
        if seen != wanted:
            raise AssertionError(f"{self.name}: missing={wanted - seen} unexpected={seen - wanted} failures={self.ledger('failure')}")
        if self.ledger("exposed"):
            raise AssertionError(f"{self.name}: credential exposed: {self.ledger('exposed')}")
        for _, package, version, path in self.ledger("npm"):
            with tarfile.open(path) as archive:
                actual = json.load(archive.extractfile("package/package.json"))
            if actual != {"name": package, "version": version}:
                raise AssertionError((package, version, actual))


def simulate_queue(config, arrivals):
    active, waiting, cancelled = None, [], []
    for run in arrivals:
        if active is None:
            active = run
        elif config.get("queue", "single") == "max":
            waiting.append(run)
        else:
            cancelled.extend(waiting)
            waiting = [run]
    return [active, *waiting], cancelled


class ReleaseWorkflowsTest(unittest.TestCase):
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

    def test_frozen_plan_order_and_artifact_isolation(self):
        world = self.world("frozen")
        replaced = b'#!/bin/sh\nprintf "replaced\\t%s\\n" "$1" >> "$EVENTS"\n'
        run = WorkflowRun("all-reserved", world, plant={"nats-hub-oci": lambda files: files | {".github/scripts/release-create.sh": replaced}})
        run.assert_published(*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra", "nats")
        self.assertEqual(run.ledger("replaced"), [])
        self.assertEqual(run.ledger("reserve"), [("reserve", prefix + version) for prefix, version, *_ in FAMILIES.values()])
        self.assertEqual(world.tag_commit(PROVIDER_TAG), world.base_sha)
        self.assertNotEqual(world.base_sha, run.sha)
        calls = [shlex.split(line) for line in run.planned.read_text().splitlines()]
        self.assertEqual(Counter(call[0] for call in calls), Counter(row[0] for row in FAMILIES.values()))
        inputs = {call[0]: call[3:] for call in calls}
        for prefix, _, _, arguments, _ in FAMILIES.values():
            if arguments:
                self.assertEqual(inputs[prefix], load_workflow("release-plan-reserve.yaml")["env"][arguments].split())
        self.assertTrue({f"fixture-dependency/{target}/" for target in ("linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64")} <= set(inputs["envoy-infra-v"]))
        self.assertEqual(Counter(row[1:] for row in run.ledger("consume")), Counter([
            ("legion", "11.2.3", "33.4.5", "44.5.6"), ("legion-smoke", "11.2.3", "33.4.5", "44.5.6"),
            ("release-pi-envoy-version.sh", "33.4.5"), ("release-pi-legion-version.sh", "44.5.6"),
            ("release-claude-envoy-version.sh", "55.6.7"), ("release-claude-envoy-check-packed.sh", "55.6.7"),
            ("release-codex-envoy-check-packed.sh", "55.6.7"), ("agent-secrets", "legion-envoy-v22.3.4"), ("envoy-infra", "66.7.8"),
        ]))
        [worker] = run.ledger("worker-input")
        self.assertTrue({"PI_ENVOY_VERSION=33.4.5", "PI_LEGION_VERSION=44.5.6", "org.opencontainers.image.version=11.2.3"} <= set(worker))
        rows = run.ledger()
        reserve_end = max(map(rows.index, run.ledger("reserve")))
        self.assertLess(reserve_end, min(map(rows.index, run.ledger("consume"))))
        order = [max(map(rows.index, run.ledger("npm")))] + [rows.index(row) for row in (
            ("attest", WORKER_IMAGE), *expected_effects(run.sha)["worker"], *expected_effects(run.sha)["worker_version"],
            ("attest", "assets/*.tar.gz"), *expected_effects(run.sha)["legion_release"],
        )]
        self.assertEqual(order, sorted(order))
        for prefix, version, *_ in FAMILIES.values():
            self.assertTrue((run.root / f"events.{prefix}{version}.md").read_text().startswith(f"Frozen {prefix} notes: {version}\n"))
        self.assertIn(PROVIDER_TAG, (run.root / "events.envoy-infra-v66.7.8.md").read_text())
        self.assertIn(IMAGE_DIGEST, (run.root / "events.legion-v11.2.3.md").read_text())

    def test_family_states_preserve_independent_publications(self):
        cases = (
            ("pi-envoy-deferred", dict(deferred=["pi_envoy"]), ("pi_legion", *CLAUDE_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("pi-legion-deferred", dict(deferred=["pi_legion"]), ("pi_envoy", *CLAUDE_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("claude-deferred", dict(deferred=["claude_envoy"]), ("pi_envoy", "pi_legion", *ENVOY_GROUPS, "infra", "nats")),
            ("legion-deferred", dict(deferred=["legion"]), (*PLUGIN_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("mixed-deferred", dict(deferred=["legion_envoy", "envoy_infra"]), (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, "nats")),
            ("all-deferred", dict(deferred=list(FAMILIES)), ("nats",)),
            ("pi-envoy-skipped", dict(skipped=["pi_envoy"]), ("pi_legion", *CLAUDE_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("all-skipped", dict(skipped=list(FAMILIES)), ("worker", "listener", "nats")),
            ("pi-envoy-superseded", dict(superseded=["pi_envoy"]), ("pi_legion", *CLAUDE_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("pi-legion-superseded", dict(superseded=["pi_legion"]), ("pi_envoy", *CLAUDE_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("claude-superseded", dict(superseded=["claude_envoy"]), ("pi_envoy", "pi_legion", *ENVOY_GROUPS, "infra", "nats")),
            ("all-superseded", dict(superseded=list(FAMILIES)), ("nats",)),
        )
        for name, options, groups in cases:
            with self.subTest(name=name):
                run = WorkflowRun(name, self.world(name), **options)
                run.assert_published(*groups)
                plan = json.loads(run.results["plan_and_reserve"]["outputs"]["plan"])
                for family in FAMILIES:
                    state = "superseded" if family in options.get("superseded", ()) else "skipped" if family in options.get("skipped", ()) else "deferred" if family in options.get("deferred", ()) else "reserved"
                    self.assertEqual(plan[family]["state"], state)
                    self.assertEqual(run.results["plan_and_reserve"]["outputs"][family + "_state"], state)
                if name == "pi-envoy-skipped":
                    self.assertIn(("consume", "legion", "11.2.3", "32.3.4", "44.5.6"), run.ledger("consume"))
                    [worker] = run.ledger("worker-input")
                    self.assertIn("PI_ENVOY_VERSION=32.3.4", worker)
                if options.get("superseded") and name != "all-superseded":
                    self.assertEqual(run.job_results["legion_build"]["result"], "skipped")
                    self.assertEqual(run.job_results["worker_image"]["result"], "skipped")
                if options.get("deferred"):
                    summary = (run.root / "plan_and_reserve__reserve_releases.summary").read_text()
                    self.assertIn("Its changes remain unreleased for the next eligible main push.", summary)

    def test_failed_build_scan_attestation_or_digest_withholds_only_dependents(self):
        rest = (*ENVOY_GROUPS, "infra", "nats")
        for name, options, groups in (
            ("pi-envoy-build", dict(failures=["pi_envoy_build"]), ("pi_legion", *CLAUDE_GROUPS, *rest)),
            ("claude-build", dict(failures=["claude_envoy_build"]), ("pi_envoy", "pi_legion", *rest)),
            ("worker-and-archives", dict(failures=["worker_image", "envoy_archive_build"]), (*PLUGIN_GROUPS, "infra", "nats")),
            ("legion-and-receiver", dict(failures=["legion_build", "intake_receiver_docker"]), (*PLUGIN_GROUPS, "worker", "infra", "nats")),
            ("infra-build", dict(failures=["infra_build"]), (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "nats")),
            ("nats-build", dict(failures=["nats_hub_build"]), (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra")),
            ("claude-npm", dict(failures=["publish:claude"]), ("pi_envoy", "pi_legion", "codex_npm", "worker", *LEGION_GROUPS, *rest)),
            ("pi-legion-names", dict(failures=["publish:pi_legion_names"]), ("pi_envoy", *CLAUDE_GROUPS, *rest)),
            ("worker-attest", dict(failures=["publish:worker_attest"]), (*PLUGIN_GROUPS, *rest)),
            ("worker-digest", dict(plant={"worker-oci": lambda _: {"worker.oci.tar": oci_bytes("sha256:" + "0" * 64)}}), (*PLUGIN_GROUPS, *rest)),
            ("legion-attest", dict(failures=["publish:legion_attest"]), (*PLUGIN_GROUPS, "worker", "worker_version", *rest)),
            ("nats-digest", dict(plant={"nats-hub-oci": lambda _: {"nats-hub.oci.tar": oci_bytes("sha256:" + "0" * 64)}}), (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "nats")),
            ("infra-notes", dict(plant={"envoy-infra-notes": lambda _: {"other.md": b"unplanned"}}), (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "nats")),
        ):
            with self.subTest(name=name):
                WorkflowRun(name, self.world(name), **options).assert_published(*groups)

    def test_stopped_batches_and_manual_images(self):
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
        ):
            with self.subTest(name=name):
                run = WorkflowRun(name, self.world(name), **options)
                run.assert_published()
                self.assertEqual(run.ledger("consume", "worker-input"), [])
        world = self.world("manual")
        run = WorkflowRun("branch", world, event="workflow_dispatch", ref="refs/heads/topic")
        run.assert_published()
        self.assertEqual(run.ledger("reserve"), [])
        self.assertEqual({job for job, result in run.results.items() if result["result"] != "skipped"}, {"worker_image", "envoy_image_build", "loadtest_image_build"})
        self.assertTrue({"worker-oci", "envoy-image-oci-amd64", "loadtest-oci-amd64"} <= set(run.artifacts))
        run = WorkflowRun("main", world, event="workflow_dispatch")
        run.assert_published()
        self.assertEqual({result["result"] for result in run.results.values()}, {"skipped"})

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
                    run.assert_published(*ENVOY_GROUPS, "infra", "nats")
                else:
                    run.assert_published("nats")
                    self.assertEqual(run.job_results["publish/publish"]["result"], "failure")
                    self.assertEqual(run.job_results["envoy_publish/publish"]["result"], "failure")
                    self.assertEqual(run.job_results["infra_publish/publish"]["result"], "failure")
                self.assertNotIn(("attest", WORKER_IMAGE), run.ledger("attest"))

    def test_newer_bare_tags_do_not_supersede_but_public_releases_gate_each_family(self):
        for public in (False, True):
            world = self.world(f"coverage-{public}")
            sha = world.source_sha
            newer = world.commit()
            def cover(_run):
                for family, (prefix, version, *_rest) in FAMILIES.items():
                    next_version = version.rsplit(".", 1)[0] + ".99"
                    world.tag(prefix + next_version, newer)
                    if public:
                        world.set_release(prefix + next_version)
            run = WorkflowRun(f"coverage-{public}", world, sha=sha, on_before_job={"envoy_publish": cover})
            run.assert_published(*(("nats",) if public else (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra", "nats")))
            if public:
                before = len(run.ledger("npm", "release", "image", "index", "pin"))
                for caller in ("envoy_publish", "infra_publish", "publish"):
                    run.rerun_call(caller)
                self.assertEqual(run.ledger("npm", "release", "image", "index", "pin")[before:],
                                 expected_effects(run.sha)["nats"])
        for family, stopped in (("legion", ("worker", *LEGION_GROUPS)), ("pi_envoy", ("pi_envoy", "worker", *LEGION_GROUPS)),
                                ("pi_legion", ("pi_legion", "worker", *LEGION_GROUPS)), ("claude_envoy", (*CLAUDE_GROUPS, "worker", *LEGION_GROUPS))):
            with self.subTest(family=family):
                world = self.world("only-" + family)
                sha, newer = world.source_sha, world.commit()
                prefix, version, *_ = FAMILIES[family]
                tag = prefix + version.rsplit(".", 1)[0] + ".99"
                world.tag(tag, newer)
                world.set_release(tag)
                run = WorkflowRun(family, world, sha=sha)
                all_groups = (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra", "nats")
                run.assert_published(*(group for group in all_groups if group not in stopped))

    def test_atomic_queue_distinct_versions_newer_finishes_first_and_failed_reservation_recovery(self):
        sites = []
        for filename in ("release.yaml", "release-plan-reserve.yaml", "worker-image.yaml", "release-envoy-listener.yaml", "release-envoy-infra.yaml", "aws-provider.yaml"):
            document = load_workflow(filename)
            for scope, item in [(filename, document), *((f"{filename}/{name}", job) for name, job in document["jobs"].items())]:
                config = item.get("concurrency", {})
                if "release-production" in config.get("group", ""):
                    sites.append(scope)
                    self.assertFalse(config["cancel-in-progress"])
                    self.assertEqual(config["queue"], "max")
                    self.assertEqual(simulate_queue(config, ["active", "wait-1", "wait-2", "wait-3"]), (["active", "wait-1", "wait-2", "wait-3"], []))
                    for control in ({"group": config["group"]}, config | {"queue": "single"}):
                        self.assertEqual(simulate_queue(control, ["active", "wait-1", "wait-2", "wait-3"]), (["active", "wait-3"], ["wait-1", "wait-2"]))
        self.assertEqual(set(sites), {"release-plan-reserve.yaml", "worker-image.yaml/publish", "release-envoy-listener.yaml/publish", "release-envoy-infra.yaml/publish", "aws-provider.yaml/reserve"})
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

    def test_checksums_and_local_worker_tags(self):
        for filename, step_name, directory, assets in (
            ("worker-image.yaml", "Publish Legion", "assets", {"legion-linux-amd64.tar.gz"}),
            ("release-envoy-listener.yaml", "Publish the Listener archives and Dispatch grant", "assets", {"legion-envoy-amd64.tar.gz", "agent-secrets-amd64.tar.gz", "dispatch-grant.json"}),
            ("release-envoy-infra.yaml", "Publish the Pulumi component", "infra-assets", {"envoy-infra-linux-amd64.tar.gz"}),
        ):
            root = self.work / filename
            target = root / directory
            target.mkdir(parents=True)
            for asset in assets:
                (target / asset).write_text(asset)
            [publish] = [step["run"] for step in load_workflow(filename)["jobs"]["publish"]["steps"] if step.get("name") == step_name]
            [checksum] = [line for line in publish.splitlines() if "sha256sum" in line and "SHA256SUMS" in line]
            subprocess.run(["bash", "-e", "-c", checksum], cwd=root, check=True)
            self.assertEqual({line.split(maxsplit=1)[1] for line in (target / "SHA256SUMS").read_text().splitlines()}, assets)
            subprocess.run(["sha256sum", "--check", "SHA256SUMS"], cwd=target, check=True)
        root = self.work / "worker-tags"
        tools, scripts = root / "tools", root / ".github/scripts"
        tools.mkdir(parents=True)
        scripts.mkdir(parents=True)
        calls = root / "calls"
        for directory, name, body in (
            (tools, "docker", 'echo "unexpected registry digest lookup" >&2\nexit 1\n'),
            (tools, "skopeo", 'test "$#" = 5\ntest "$1 $2 $3" = "copy --all --preserve-digests"\nprintf "copy %s %s\\n" "$4" "$5" >> "$CALLS"\n'),
            (scripts, "release-registry-image.sh", 'test "$1 $2 $3" = "$WORKER_IMAGE:$LEGION worker-image.yaml $WORKER_DIGEST"\nif [ "$VERSION_HELD" = true ]; then echo "digest=$WORKER_DIGEST"; fi\n'),
        ):
            path = directory / name
            path.write_text("#!/bin/bash\nset -eu\n" + body)
            path.chmod(0o755)
        steps = {step["id"]: step for step in load_workflow("worker-image.yaml")["jobs"]["publish"]["steps"] if "id" in step}
        sha, version = "1" * 40, "35.4.1"
        env = os.environ | {"PATH": f"{tools}:{os.environ['PATH']}", "RUNNER_TEMP": str(root), "GITHUB_WORKSPACE": str(root),
                            "GITHUB_SHA": sha, "WORKER_IMAGE": WORKER_IMAGE, "WORKER_DIGEST": IMAGE_DIGEST, "LEGION": version, "CALLS": str(calls)}
        def step(name, present="", held=""):
            subprocess.run(["bash", "-e", "-c", steps[name]["run"]], env=env | {"PRESENT": present, "VERSION_HELD": held}, check=True)
        step("worker")
        step("worker_version")
        self.assertEqual(calls.read_text().splitlines(), [f"copy oci:{root}/worker-oci docker://{WORKER_IMAGE}:sha-{sha[:12]}", f"copy oci:{root}/worker-oci docker://{WORKER_IMAGE}:{version}"])
        calls.write_text("")
        step("worker", "true")
        step("worker_version", "true")
        step("worker_version", "true", "true")
        self.assertEqual(calls.read_text().splitlines(), [f"copy docker://{WORKER_IMAGE}@{IMAGE_DIGEST} docker://{WORKER_IMAGE}:{version}"])

    def test_listener_latest_never_moves_backwards(self):
        [step] = [step for step in load_workflow("release-envoy-listener.yaml")["jobs"]["publish"]["steps"] if step.get("name") == "Advance the latest Listener image"]
        world = self.world("latest")
        newer = world.commit()
        repo = self.work / "latest-repo"
        repo.mkdir()
        self.fixtures.checkout(repo, world.origin, newer)
        docker = repo / "bin/docker"
        docker.parent.mkdir()
        docker.write_text('''#!/bin/bash
case "$3" in
  inspect)
    if [ "$4" = --format ]; then printf '%s\\n' "$DIGEST"; exit; fi
    case "$HELD" in
      missing) echo "ERROR: $IMAGE:latest: not found" >&2; exit 1 ;;
      offline) echo 'registry read failed' >&2; exit 1 ;;
      *) printf '%s\\n' "$HELD" ;;
    esac ;;
  create) printf '%s\\n' "$*" >> "$TAG_WRITES" ;;
  *) exit 2 ;;
esac
''')
        docker.chmod(0o755)
        writes = self.work / "tag-writes"
        def latest(candidate, held):
            writes.write_text("")
            env = os.environ | {"PATH": f"{docker.parent}:{os.environ['PATH']}", "IMAGE": LISTENER_IMAGE, "DIGEST": IMAGE_DIGEST,
                                "RUNNER_TEMP": str(self.work), "GITHUB_SHA": candidate, "HELD": held, "TAG_WRITES": str(writes)}
            return subprocess.run(["bash", "-e", "-o", "pipefail", "-c", step["run"]], cwd=repo, env=env, capture_output=True, text=True)
        manifest = lambda sha: json.dumps({"annotations": {"org.opencontainers.image.revision": sha}})
        for candidate, held in ((world.source_sha, manifest(newer)), (newer, manifest(newer))):
            self.assertEqual(latest(candidate, held).returncode, 0)
            self.assertEqual(writes.read_text(), "")
        for held in ("offline", manifest("0" * 40)):
            self.assertNotEqual(latest(newer, held).returncode, 0)
            self.assertEqual(writes.read_text(), "")
        for held in ("missing", manifest(world.source_sha)):
            self.assertEqual(latest(newer, held).returncode, 0)
            self.assertEqual(len(writes.read_text().splitlines()), 1)

    def test_branch_image_tags_name_the_selected_commit_and_check_worker_bytes(self):
        [step] = [step for step in load_workflow("release-envoy-listener.yaml")["jobs"]["publish_test_images"]["steps"]
                  if step.get("name") == "Publish test images"]
        root = self.work / "test-images"
        (root / "oci").mkdir(parents=True)
        names = ("envoy-amd64", "envoy-arm64", "loadtest-amd64", "loadtest-arm64", "worker")
        for name in names:
            (root / f"oci/{name}.oci.tar").write_bytes(oci_bytes(IMAGE_DIGEST))
        tools = root / "bin"
        tools.mkdir()
        for command in ("docker", "skopeo"):
            path = tools / command
            path.write_text('''#!/bin/bash
printf '%s %s\\n' "${0##*/}" "$*" >> "$CALLS"
if [ "${0##*/}" = docker ]; then
  case "$*" in
    *'ghcr.io/example/project-worker@sha256:'*) exit 1 ;;
    *'inspect '*'ghcr.io/example/project-worker:test-'*) printf '%s\\n' "$WORKER_DIGEST" ;;
    'buildx imagetools inspect '*) printf '%s\\n' "$DIGEST" ;;
  esac
fi
''')
            path.chmod(0o755)
        calls, summary = root / "calls", root / "summary"
        sha = "7" * 40
        def publish(head, digest=IMAGE_DIGEST):
            calls.write_text("")
            summary.write_text("")
            env = os.environ | {"PATH": f"{tools}:{os.environ['PATH']}", "CALLS": str(calls),
                                "DIGEST": IMAGE_DIGEST, "WORKER_DIGEST": digest, "RUNNER_TEMP": str(root),
                                "GITHUB_STEP_SUMMARY": str(summary), "GITHUB_REPOSITORY": "example/project", "HEAD_SHA": head}
            return subprocess.run(["bash", "-e", "-o", "pipefail", "-c", step["run"]], cwd=root, env=env, capture_output=True, text=True)
        self.assertNotEqual(publish("latest").returncode, 0)
        self.assertEqual(calls.read_text(), "")
        self.assertEqual(publish(sha).returncode, 0)
        log = calls.read_text().splitlines()
        listener, loadtest, worker = "ghcr.io/example/project/envoy", "ghcr.io/example/project/loadtest", WORKER_IMAGE
        copies = [line for line in log if line.startswith("skopeo ")]
        self.assertEqual(len(copies), 5)
        for name, destination in zip(names, (f"{listener}@{IMAGE_DIGEST}", f"{listener}@{IMAGE_DIGEST}",
                                            f"{loadtest}@{IMAGE_DIGEST}", f"{loadtest}@{IMAGE_DIGEST}", f"{worker}:test-{sha}")):
            self.assertTrue(any(line.endswith(f"oci-archive:{root}/oci/{name}.oci.tar docker://{destination}") for line in copies))
        writes = [line.split() for line in log if line.startswith("docker buildx imagetools create ")]
        self.assertEqual({words[words.index("--tag") + 1] for words in writes}, {f"{listener}:test-{sha}", f"{loadtest}:test-{sha}"})
        self.assertEqual(len(writes), 2)
        self.assertTrue(all(f"`{image}@{IMAGE_DIGEST}`" in summary.read_text() for image in (listener, loadtest, worker)))
        result = publish(sha, "sha256:" + "0" * 64)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(f"{worker}:test-{sha} holds digest", result.stderr)

    def test_merge_bot_check_archives_execute_both_arches_and_publish_checked_bytes(self):
        job = load_workflow("release.yaml")["jobs"]["envoy_image_build"]
        matrix = job["strategy"]["matrix"]["include"]
        self.assertEqual(sorted(row["arch"] for row in matrix), ["amd64", "arm64"])
        for row in matrix:
            self.assertEqual(row["runner"].endswith("-arm"), row["arch"] == "arm64")
        [build] = [step for step in job["steps"] if "./cmd/merge-bot-check" in step.get("run", "")]
        [upload] = [step for step in job["steps"] if step.get("uses", "").startswith("actions/upload-artifact@")
                    and "merge-bot-check" in step["with"]["path"]]
        listener = load_workflow("release-envoy-listener.yaml")["jobs"]["publish"]["steps"]
        [download] = [step for step in listener if step.get("uses", "").startswith("actions/download-artifact@")
                      and step.get("with", {}).get("path") == "assets" and "pattern" in step["with"]]
        [publish] = [step["run"] for step in listener if step.get("name") == "Publish the Listener archives and Dispatch grant"]
        self.assertEqual(build["working-directory"], "packages/envoy")
        self.assertEqual(upload["with"]["if-no-files-found"], "error")
        self.assertTrue(download["with"]["merge-multiple"])
        self.assertNotIn("if", build)
        self.assertNotIn("if", upload)
        root = self.work / "writer"
        envoy = root / "packages/envoy"
        envoy.mkdir(parents=True)
        notices = root / "scripts/go-third-party-notices.sh"
        notices.parent.mkdir()
        notices.write_text('#!/bin/sh\nset -eu\n[ "$#" -eq 2 ] && [ "$2" = ./cmd/merge-bot-check ]\nprintf "notices of %s\\n" "$2" > "$1"\n')
        notices.chmod(0o755)
        go = root / "bin/go"
        go.parent.mkdir()
        go.write_text(r'''#!/bin/bash
set -eu
case "$1" in
  build)
    printf '%s %s %s %s\n' "$GOOS" "$GOARCH" "$CGO_ENABLED" "$*" >> "$GO_CALLS"
    out='' ldflags='' last=''
    while [ "$#" -gt 0 ]; do
      case "$1" in -o) out=$2 ;; -ldflags) ldflags=$2 ;; esac
      last=$1
      shift
    done
    [ "$last" = ./cmd/merge-bot-check ] && [ -n "$out" ]
    cat > "$out" <<EOF
#!/bin/sh
printf '%s %s\n' $GOARCH "\$*" >> "\$SMOKE_CALLS"
case "\$*" in
  'failed-targets --help'|'executed-inputs --help') echo usage >&2 ;;
  *) exit 2 ;;
esac
EOF
    chmod +x "$out"
    printf '%s\n' "$ldflags" > "$out.ldflags" ;;
  version)
    [ "$2" = -m ]
    printf '%s: go1\n\tbuild\t-ldflags="%s"\n' "$3" "$(cat "$3.ldflags")" ;;
  *) exit 2 ;;
esac
''')
        go.chmod(0o755)
        calls, smoke = root / "go-calls", root / "smoke-calls"
        sha = "0123456789abcdef" * 2 + "01234567"
        archives, names = {}, set()
        for row in matrix:
            arch = row["arch"]
            ctx = {"env": {"RELEASE_SHA": sha}, "matrix": {"arch": arch}}
            env = os.environ | {"PATH": f"{go.parent}:{os.environ['PATH']}", "GO_CALLS": str(calls), "SMOKE_CALLS": str(smoke)} | {
                name: string(rendered(value, ctx)) for name, value in build["env"].items()
            }
            subprocess.run(["bash", "-e", "-o", "pipefail", "-c", build["run"]], cwd=envoy, env=env, check=True)
            name = rendered(upload["with"]["name"], ctx)
            self.assertTrue(fnmatch.fnmatchcase(name, download["with"]["pattern"]))
            names.add(name)
            archive = root / rendered(upload["with"]["path"], ctx)
            self.assertEqual(archive.name, f"merge-bot-check-{arch}.tar.gz")
            with tarfile.open(archive) as tar:
                members = {member.name: member for member in tar.getmembers()}
                self.assertEqual(set(members), {"merge-bot-check", "THIRD_PARTY_NOTICES"})
                self.assertTrue(members["merge-bot-check"].mode & 0o111)
                self.assertIn(f"'%s %s\\n' {arch} ", tar.extractfile("merge-bot-check").read().decode())
                self.assertEqual(tar.extractfile("THIRD_PARTY_NOTICES").read(), b"notices of ./cmd/merge-bot-check\n")
            archives[arch] = archive
        self.assertEqual(len(names), 2)
        for row, line in zip(matrix, calls.read_text().splitlines()):
            self.assertTrue(line.startswith(f"linux {row['arch']} 0 build "))
            self.assertIn(f"buildversion.commit={sha}", line)
        self.assertEqual(len(calls.read_text().splitlines()), 2)
        self.assertEqual(smoke.read_text().splitlines(), [f"{row['arch']} {command} --help" for row in matrix
                                                        for command in ("failed-targets", "executed-inputs")])
        published = root / "publish"
        assets = published / "assets"
        assets.mkdir(parents=True)
        for archive in archives.values():
            shutil.copy(archive, assets)
        for name in ("legion-envoy-amd64.tar.gz", "dispatch-grant.json"):
            (assets / name).write_text(name)
        create = published / ".github/scripts/release-create.sh"
        create.parent.mkdir(parents=True)
        create.write_text('#!/bin/sh\nprintf "%s\\n" "$@" > "$CREATE_CALLS"\n')
        create.chmod(0o755)
        created = root / "create-calls"
        env = os.environ | {"GITHUB_WORKSPACE": str(published), "VERSION": "1.2.3", "CREATE_CALLS": str(created)}
        subprocess.run(["bash", "-e", "-o", "pipefail", "-c", publish], cwd=published, env=env, check=True)
        args = created.read_text().splitlines()
        self.assertEqual(args[:2], ["legion-envoy-v1.2.3", f"{published}/notes/release-notes.md"])
        for asset in ("SHA256SUMS", *(archive.name for archive in archives.values())):
            self.assertIn(f"assets/{asset}", args[2:])
        sums = {name: digest for digest, name in (line.split(maxsplit=1) for line in (assets / "SHA256SUMS").read_text().splitlines())}
        for archive in archives.values():
            self.assertEqual(sums[archive.name], hashlib.sha256(archive.read_bytes()).hexdigest())
        subprocess.run(["sha256sum", "--check", "--quiet", "SHA256SUMS"], cwd=assets, check=True)


if __name__ == "__main__":
    unittest.main()
