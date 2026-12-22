#!/usr/bin/env bash
# Tests for .github/workflows/release-envoy-infra.yaml's nats-hub publish: whether a main run from
# a tested tree pushes the image index nats_hub_build built (this package's :index) and attests its
# digest, or leaves both alone.
#
# agent-infra's legion-pins check pins a nats-hub digest only where
#   gh attestation verify oci://ghcr.io/cybermonklabs/legion/ci@<digest> --repo cybermonklabs/legion \
#     --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/release-envoy-infra.yaml@refs/heads/main \
#     --source-ref refs/heads/main --deny-self-hosted-runners
# passes. A run may leave a digest alone only where that attestation exists: a registry that holds
# the digest without one (a run whose push landed and whose attest step then failed, or another
# writer to the package that pushed the same reproducible bytes first) must get the push, which
# is idempotent for the same bytes, and the attestation, else no pin of that digest ever passes.
#
# Each case runs the workflow's own text, read with PyYAML, through run-jobs.py (written below):
# ref, whose steps hold the run to the release commit release.yaml's gate admitted, then
# nats_hub_build's outputs, then nats_hub_publish with its needs. Each step runs as written, but
# for nats_hub_build's archive step, which runs Bazel: the case gives its digest output, and the
# artifact that job uploads is the case's archive. A job whose need did not succeed is skipped,
# as GitHub skips one. Every step of
# nats_hub_publish whose `if:` holds runs in order: a `run:` step as written, under `bash -e`
# with stand-in skopeo and gh first on PATH, and the three actions the job takes as the runner
# describes below. An `if:` must be one expression, written whole or as one `${{ }}`, that is a
# conjunction, `&&` outside quotes and parentheses, of `<context> == '<text>'`,
# `<context> != '<text>'`, `success()` and `always()` terms, compared as GitHub compares strings,
# ignoring case. Any other construct, a top-level `||` among them, makes the runner exit 3, naming
# it, rather than guess. The workflow is one release.yaml calls: the case gives the run's ref,
# GITHUB_WORKFLOW_REF (the caller's workflow) and the release_sha input.
#
# The stand-in skopeo keeps the registry of one image: `copy --all --preserve-digests
# oci-archive:<file> docker://<image>:<tag>` stores the file as the index manifest under its
# sha256 and points the tag at it, and `inspect --raw docker://<image>(:<tag>|@<digest>)` prints
# that manifest, or fails as skopeo does where the registry lacks it.
#
# The stand-in gh holds the case's attestations, one line each:
# `<repository>|<subject digest>|<initiator>|<signer identity>|<source ref>|<source digest>|<runner>`.
# It decides `gh attestation verify oci://<image>@<digest>` from the flags it is given, as cli/cli
# v2.106.0 does (pkg/cmd/attestation): it refuses to run without GH_TOKEN; it
# reads the attestations of --repo, or of --owner's repositories; it fails where the registry does
# not hold the digest, since gh reads the image's digest from it; it skips an attestation no user
# made; and it refuses a signer other than --cert-identity's (with no identity flag, any workflow
# of the repository it read, as gh defaults), a runner that is not GitHub-hosted under
# --deny-self-hosted-runners, and a source ref or source digest other than --source-ref's or
# --source-digest's. VERIFY_FAULT makes it fail with that error instead.
#
# The attest action, where it runs, records the attestation GitHub would make: this workflow's
# file at the run's ref as the signer, from a GitHub-hosted runner, at the run's commit.
# ATTEST_FAULT makes it fail instead, attesting nothing.
#
# NO CASE REACHES THE NETWORK: every case is the stand-ins and the workflow's own steps.
#
# Run from anywhere: bazel/images/nats-hub/nats-hub-publish.test.sh
# CI runs it as //bazel/images/nats-hub:nats_hub_publish_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
workflow="$here/../../../.github/workflows/release-envoy-infra.yaml"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

PASS=0
FAIL=0
# check <description> <true|false>: one case, counted and reported.
check() {
  if [ "$2" = true ]; then
    echo "  PASS: $1"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $1"
    FAIL=$((FAIL + 1))
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
# contains <text> <regex>: true/false for check. A here-string, not a pipe: under pipefail a grep
# -q that exits at its first match can leave the writer of a pipe with SIGPIPE, a spurious miss.
contains() { grep -q -- "$2" <<<"$1" && echo true || echo false; }

# has_line <text> <line>: true/false for check; whether one line of the text is exactly <line>.
has_line() { grep -qxF -- "$2" <<<"$1" && echo true || echo false; }

repo=cybermonklabs/legion
image=ghcr.io/cybermonklabs/legion/ci
sha=4f1c2b7d9e0a3c5b6d8e7f9a1b2c3d4e5f6a7b8c
# The commit of an earlier main run, which attested the digest when it pushed it.
earlier_sha=a0cbcf0fde5ac203a00f6d768b640f6591987774
signer="https://github.com/$repo/.github/workflows/release-envoy-infra.yaml"
# The workflow that calls release-envoy-infra.yaml once its gate admits a tested main commit.
caller="$repo/.github/workflows/release.yaml@refs/heads/main"
# The index manifest the case's archive carries, and its digest.
manifest='{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}'
digest="sha256:$(printf '%s' "$manifest" | sha256sum | cut -d' ' -f1)"

# attestation <signer identity> [<source ref>] [<runner>] [<initiator>] [<repository>]: one
# attestation of the case's digest, made at earlier_sha in a run started on <source ref>
# (refs/heads/main by default).
attestation() {
  printf '%s|%s|%s|%s|%s|%s|%s\n' "${5:-$repo}" "$digest" "${4:-user}" "$1" \
    "${2:-refs/heads/main}" "$earlier_sha" "${3:-github-hosted}"
}
main_attested=$(attestation "$signer@refs/heads/main")

mkdir -p "$work/bin"
cat > "$work/bin/skopeo" <<'SH'
#!/usr/bin/env bash
# The registry of STAND_IN_IMAGE under $STAND_IN_STATE/registry (the test's header says how).
{ printf 'skopeo'; printf ' %s' "$@"; printf '\n'; } >> "$STAND_IN_STATE/calls"
registry="$STAND_IN_STATE/registry"
if [ "$#" -eq 3 ] && [ "$1 $2" = "inspect --raw" ] && [[ $3 == "docker://$STAND_IN_IMAGE"[:@]* ]]; then
  reference=${3#"docker://$STAND_IN_IMAGE"}
  digest=""
  case $reference in
    @*) digest=${reference#@} ;;
    :*) [ ! -f "$registry/tags/${reference#:}" ] || digest=$(<"$registry/tags/${reference#:}") ;;
  esac
  if [ -n "$digest" ] && [ -f "$registry/manifests/$digest" ]; then
    cat "$registry/manifests/$digest"
    exit 0
  fi
  echo "time=\"2026-12-22T00:00:00Z\" level=fatal msg=\"Error parsing image name \\\"$3\\\": reading manifest ${reference:1} in $STAND_IN_IMAGE: manifest unknown\"" >&2
  exit 1
fi
if [ "$#" -eq 5 ] && [ "$1 $2 $3" = "copy --all --preserve-digests" ] && [[ $4 == oci-archive:* ]] &&
  [[ $5 == "docker://$STAND_IN_IMAGE:"* ]]; then
  archive=${4#oci-archive:}
  if [ ! -f "$archive" ]; then
    echo "time=\"2026-12-22T00:00:00Z\" level=fatal msg=\"initializing source $4: open $archive: no such file or directory\"" >&2
    exit 1
  fi
  digest="sha256:$(sha256sum < "$archive" | cut -d' ' -f1)"
  cp "$archive" "$registry/manifests/$digest"
  printf '%s' "$digest" > "$registry/tags/${5#"docker://$STAND_IN_IMAGE:"}"
  exit 0
fi
echo "stand-in skopeo: unexpected call: $*" >&2
exit 2
SH
cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
# `gh attestation verify oci://STAND_IN_IMAGE@<digest>` over $STAND_IN_STATE/attestations (the
# test's header says how).
{ printf 'gh'; printf ' [%s]' "$@"; printf '\n'; } >> "$STAND_IN_STATE/calls"
refuse() { printf 'Error: %s\n' "$1" >&2; exit 1; }
if [ -z "${GH_TOKEN:-}${GITHUB_TOKEN:-}" ]; then
  echo 'gh: To use GitHub CLI in a GitHub Actions workflow, set the GH_TOKEN environment variable.' >&2
  exit 4
fi
if [ "$#" -ge 3 ] && [ "$1 $2" = "attestation verify" ] && [[ $3 == "oci://$STAND_IN_IMAGE@sha256:"* ]]; then
  subject=$3
  digest=${3#"oci://$STAND_IN_IMAGE@"}
  shift 3
  repo="" owner="" identity="" source_ref="" source_digest="" hosted_only=false
  while [ "$#" -gt 0 ]; do
    case $1 in
      --repo) repo=$2; shift 2 ;;
      --owner) owner=$2; shift 2 ;;
      --cert-identity) identity=$2; shift 2 ;;
      --source-ref) source_ref=$2; shift 2 ;;
      --source-digest) source_digest=$2; shift 2 ;;
      --deny-self-hosted-runners) hosted_only=true; shift ;;
      *) echo "stand-in gh: unexpected flag $1" >&2; exit 2 ;;
    esac
  done
  [ -n "$repo$owner" ] || refuse "one of --owner or --repo must be set"
  [ -z "${VERIFY_FAULT:-}" ] || refuse "$VERIFY_FAULT"
  [ -f "$STAND_IN_STATE/registry/manifests/$digest" ] ||
    refuse "failed to fetch OCI image from $subject: GET https://ghcr.io/v2/${STAND_IN_IMAGE#ghcr.io/}/manifests/$digest: MANIFEST_UNKNOWN: manifest unknown"
  read_from=${repo:-$owner}
  users=0 signed=0 last=""
  while IFS='|' read -r holder subject_digest initiator san ref commit runner || [ -n "$holder" ]; do
    [ "$subject_digest" = "$digest" ] || continue
    if [ -n "$repo" ]; then
      [ "$holder" = "$repo" ] || continue
    else
      [[ $holder == "$owner/"* ]] || continue
    fi
    [ "$initiator" = user ] || continue
    users=$((users + 1))
    if [ -n "$identity" ]; then
      [ "$san" = "$identity" ] || continue
    else
      [[ $san == "https://github.com/$read_from/"* ]] || continue
    fi
    if $hosted_only && [ "$runner" != github-hosted ]; then continue; fi
    signed=$((signed + 1))
    if [ -n "$source_digest" ] && [ "$commit" != "$source_digest" ]; then
      last="expected SourceRepositoryDigest to be $source_digest, got $commit"
      continue
    fi
    if [ -n "$source_ref" ] && [ "$ref" != "$source_ref" ]; then
      last="expected SourceRepositoryRef to be $source_ref, got $ref"
      continue
    fi
    echo "The following policy criteria will be enforced: ..."
    echo "✓ Verification succeeded!"
    exit 0
  done < "$STAND_IN_STATE/attestations"
  [ "$users" -gt 0 ] ||
    refuse "HTTP 404: Not Found (https://api.github.com/repos/$read_from/attestations/$digest?per_page=30&predicate_type=https%3A%2F%2Fslsa.dev%2Fprovenance%2Fv1)"
  [ "$signed" -gt 0 ] || refuse 'verifying with issuer "sigstore.dev"'
  refuse "$last"
fi
echo "stand-in gh: unexpected call: $*" >&2
exit 2
SH
chmod +x "$work/bin/skopeo" "$work/bin/gh"

cat > "$work/run-jobs.py" <<'PY'
"""run-jobs.py <workflow> <state>: one run of the workflow's nats-hub publish (the harness's
header says how). It prints each job's outputs and each step's decision and output, and exits 0
when nats_hub_publish skipped or succeeded, 1 when it failed and 3 on a construct it cannot read."""

import os
import re
import shutil
import subprocess
import sys

import yaml


def split_top(text):
    """text's operands and operators where no parenthesis and no single-quoted literal is open."""
    parts, ops, depth, quoted, start, i = [], [], 0, False, 0, 0
    while i < len(text):
        c = text[i]
        if c == "'":
            quoted = not quoted
        elif not quoted and c == "(":
            depth += 1
        elif not quoted and c == ")":
            depth -= 1
        elif not quoted and depth == 0 and text[i:i + 2] in ("&&", "||"):
            parts.append(text[start:i].strip())
            ops.append(text[i:i + 2])
            start = i = i + 2
            continue
        i += 1
    if quoted or depth:
        raise ValueError("an unclosed quote or parenthesis")
    return parts + [text[start:].strip()], ops


def enclosed(text):
    """Whether text is one parenthesised group: the ( it starts with closes at its last character."""
    if not (text.startswith("(") and text.endswith(")")):
        return False
    depth, quoted = 0, False
    for i, c in enumerate(text):
        if c == "'":
            quoted = not quoted
        elif not quoted and c == "(":
            depth += 1
        elif not quoted and c == ")":
            depth -= 1
            if depth == 0 and i != len(text) - 1:
                return False
    return True


def top_level_conjuncts(raw):
    """The top-level && operands of an if:, as GitHub reads the raw string: one expression written
    whole, or exactly one ${{ }} with no text outside it. ValueError for any other text, or for a
    top-level ||, which this runner does not evaluate."""
    if "${{" in raw:
        if not (raw.startswith("${{") and raw.endswith("}}") and raw.count("${{") == 1):
            raise ValueError("template text that is not exactly one ${{ }} expression")
        raw = raw[3:-2]
    elif "}}" in raw:
        raise ValueError("a }} outside a ${{ }} expression")
    text = " ".join(raw.split())
    while enclosed(text):
        text = text[1:-1].strip()
    parts, ops = split_top(text)
    if "||" in ops:
        raise ValueError("a top-level ||")
    return parts


workflow_path, state = sys.argv[1], sys.argv[2]
given = os.environ
workflow = yaml.safe_load(open(workflow_path, encoding="utf-8"))
jobs = workflow["jobs"]
run_ref, sha, repository = given["RUN_REF"], given["RUN_SHA"], given["RUN_REPOSITORY"]
workflow_ref, release_sha = given["RUN_WORKFLOW_REF"], given["RUN_RELEASE_SHA"]
runner_temp = os.path.join(state, "runner-temp")
workspace = os.path.join(state, "workspace")
STEP_KEYS = {"name", "id", "if", "env", "run", "uses", "with"}


class Unreadable(Exception):
    """A construct this runner does not read: the case fails rather than guess."""


def record(line):
    with open(os.path.join(state, "calls"), "a", encoding="utf-8") as calls:
        calls.write(line + "\n")


def context(needs, steps, env):
    return {
        "github": {
            "sha": sha,
            "ref": run_ref,
            "repository": repository,
            "server_url": "https://github.com",
            "actor": "release-actor",
        },
        "inputs": {"release_sha": release_sha},
        "needs": needs,
        "steps": steps,
        "env": {**WORKFLOW_ENV, **env},
        "secrets": {"GITHUB_TOKEN": "stand-in-token"},
        "runner": {"temp": runner_temp},
    }


PATH = re.compile(r"[A-Za-z_][A-Za-z0-9_-]*(?:\.[A-Za-z_][A-Za-z0-9_-]*)+")


def lookup(ctx, path):
    """A context property, as GitHub reads one: names ignore case, and a missing one is ''."""
    if not PATH.fullmatch(path) or path.split(".")[0].lower() not in ctx:
        raise Unreadable(f"the expression {path!r}")
    value = ctx
    for part in path.split("."):
        if not isinstance(value, dict):
            return ""
        value = next((v for k, v in value.items() if k.lower() == part.lower()), None)
        if value is None:
            return ""
    if isinstance(value, dict):
        raise Unreadable(f"the expression {path!r}, which names an object")
    return str(value)


TEMPLATE = re.compile(r"\$\{\{(.*?)\}\}", re.S)


def substitute(ctx, value):
    return TEMPLATE.sub(lambda match: lookup(ctx, match[1].strip()), str(value))


def resolved(ctx, env):
    return {key: substitute(ctx, value) for key, value in (env or {}).items()}


TERM = re.compile(r"([A-Za-z_][A-Za-z0-9_.-]*)\s*(==|!=)\s*'([^']*)'")


def holds(ctx, cond):
    if cond is None:
        return True
    if isinstance(cond, bool):
        return cond
    try:
        conjuncts = top_level_conjuncts(str(cond))
    except ValueError as error:
        raise Unreadable(f"the if: {cond!r}: {error}") from None
    result = True
    for term in conjuncts:
        if term in ("success()", "always()"):
            continue
        match = TERM.fullmatch(term)
        if not match:
            raise Unreadable(f"the if: term {term!r}")
        equal = lookup(ctx, match[1]).lower() == match[3].lower()
        if equal != (match[2] == "=="):
            result = False
    return result


# The workflow-level env, which every job and step sees under its own.
WORKFLOW_ENV = {}
WORKFLOW_ENV = resolved(context({}, {}, {}), workflow.get("env"))


def read_outputs(path):
    outputs, lines = {}, open(path, encoding="utf-8").read().split("\n")
    i = 0
    while i < len(lines):
        name, sep, value = lines[i].partition("=")
        if "<<" in name:
            name, _, delimiter = lines[i].partition("<<")
            end = lines.index(delimiter, i + 1)
            outputs[name] = "\n".join(lines[i + 1 : end])
            i = end
        elif sep:
            outputs[name] = value
        i += 1
    return outputs


def run_step(ctx, step, label):
    """A run: step under bash -e, with the variables the runner sets and the step's env."""
    output = os.path.join(state, "github-output")
    open(output, "w", encoding="utf-8").close()
    env = {
        "PATH": given["PATH"],
        "HOME": os.path.join(state, "home"),
        "STAND_IN_STATE": state,
        "STAND_IN_IMAGE": given["STAND_IN_IMAGE"],
        "VERIFY_FAULT": given.get("VERIFY_FAULT", ""),
        "GITHUB_OUTPUT": output,
        "GITHUB_REF": run_ref,
        "GITHUB_WORKFLOW_REF": workflow_ref,
        "GITHUB_SHA": sha,
        "GITHUB_REPOSITORY": repository,
        "GITHUB_SERVER_URL": "https://github.com",
        "RUNNER_TEMP": runner_temp,
    }
    env.update(ctx["env"])
    env.update(resolved(ctx, step.get("env")))
    result = subprocess.run(
        ["bash", "-e", "-c", substitute(ctx, step["run"])],
        cwd=workspace,
        env=env,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
        check=False,
    )
    for line in result.stdout.splitlines():
        print(f"    | {line}")
    return result.returncode, read_outputs(output)


def run_action(ctx, step):
    action = step["uses"].split("@", 1)[0]
    inputs = resolved(ctx, step.get("with"))
    if action == "actions/download-artifact":
        os.makedirs(inputs["path"], exist_ok=True)
        source = os.path.join(state, "artifacts", inputs["name"])
        for name in os.listdir(source):
            shutil.copy(os.path.join(source, name), inputs["path"])
        record(f"download-artifact name={inputs['name']}")
        return 0
    if action == "docker/login-action":
        record(f"login-action registry={inputs['registry']}")
        return 0
    if action == "actions/attest-build-provenance":
        name, subject = inputs.get("subject-name", ""), inputs.get("subject-digest", "")
        record(f"attest-build-provenance subject-name={name} subject-digest={subject}")
        if given.get("ATTEST_FAULT"):
            print(f"    | Error: {given['ATTEST_FAULT']}")
            return 1
        # A called workflow's certificate names that workflow, not its caller, as the signer.
        identity = f"https://github.com/{repository}/.github/workflows/{os.path.basename(workflow_path)}@{run_ref}"
        with open(os.path.join(state, "attestations"), "a", encoding="utf-8") as attestations:
            attestations.write("|".join([repository, subject, "user", identity, run_ref, sha, "github-hosted"]) + "\n")
        return 0
    raise Unreadable(f"the step uses: {step['uses']}")


def label_of(step):
    unread = set(step) - STEP_KEYS
    if unread:
        raise Unreadable(f"the step keys {sorted(unread)}")
    return step.get("name") or step.get("uses") or step.get("id")


STEP_OUTPUT = re.compile(r"\$\{\{\s*steps\.([A-Za-z0-9_-]+)\.outputs\.[A-Za-z0-9_-]+\s*\}\}")


def needs_of(name, results):
    """The job's needs, each one run already; Unreadable for one that was not."""
    needs = jobs[name].get("needs", [])
    needs = [needs] if isinstance(needs, str) else needs
    unknown = [n for n in needs if n not in results]
    if unknown:
        raise Unreadable(f"{name}'s needs {unknown}")
    return needs


def run_checks(name, results):
    """A job of run: steps alone and no outputs, as ref is: success where every step exits 0."""
    job = jobs[name]
    if "if" in job or job.get("outputs") or any("run" not in step or "if" in step for step in job["steps"]):
        raise Unreadable(f"{name}, which is not a job of unconditional run: steps with no outputs")
    if any(results[n][0] != "success" for n in needs_of(name, results)):
        print(f"{name}: skipped")
        return "skipped", {}
    ctx = context({}, {}, resolved(context({}, {}, {}), job.get("env")))
    for step in job["steps"]:
        label = label_of(step)
        rc, _ = run_step(ctx, step, label)
        if rc != 0:
            print(f"{name}: failed at {label}")
            return "failure", {}
    print(f"{name}: succeeded")
    return "success", {}


def job_outputs(name, given_steps, results):
    """The outputs of a job with no if:, running each step they name that the case does not give;
    skipped where one of its needs did not succeed."""
    job = jobs[name]
    if "if" in job:
        raise Unreadable(f"{name}'s if:, which a job whose outputs the case reads lacks")
    if any(results[n][0] != "success" for n in needs_of(name, results)):
        print(f"{name}: skipped")
        return "skipped", {}
    ctx = context({}, dict(given_steps), {})
    for output, expression in (job.get("outputs") or {}).items():
        match = STEP_OUTPUT.fullmatch(str(expression))
        if not match:
            raise Unreadable(f"{name}'s output {output}: {expression!r}")
        if match[1] in ctx["steps"]:
            continue
        step = next((s for s in job["steps"] if s.get("id") == match[1]), None)
        if step is None or "run" not in step or "if" in step:
            raise Unreadable(f"{name}'s step {match[1]}, which is not an unconditional run: step")
        label = label_of(step)
        print(f"  {name}: {label}: runs")
        rc, outputs = run_step(ctx, step, label)
        if rc != 0:
            print(f"{name}: failed at {label}")
            return "failure", {}
        ctx["steps"][match[1]] = {"outputs": outputs}
    outputs = {output: substitute(ctx, expression) for output, expression in (job.get("outputs") or {}).items()}
    for output, value in sorted(outputs.items()):
        print(f"{name}: {output}={value}")
    return "success", outputs


def run_publish(results):
    job = jobs["nats_hub_publish"]
    names = needs_of("nats_hub_publish", results)
    needs = {n: {"result": results[n][0], "outputs": results[n][1]} for n in names}
    ctx = context(needs, {}, {})
    cond = job.get("if")
    passed = all(need["result"] == "success" for need in needs.values())
    if not holds(ctx, cond) or (not passed and "always()" not in str(cond)):
        print("nats_hub_publish: skipped")
        return 0
    ctx["env"] = {**WORKFLOW_ENV, **resolved(ctx, job.get("env"))}
    print("nats_hub_publish: runs")
    for step in job["steps"]:
        label = label_of(step)
        if not holds(ctx, step.get("if")):
            print(f"  {label}: skipped")
            if step.get("id"):
                ctx["steps"][step["id"]] = {"outputs": {}, "outcome": "skipped", "conclusion": "skipped"}
            continue
        print(f"  {label}: runs")
        if "run" in step:
            rc, outputs = run_step(ctx, step, label)
        elif "uses" in step:
            rc, outputs = run_action(ctx, step), {}
        else:
            raise Unreadable(f"the step {label!r}, which neither runs nor uses")
        if rc != 0:
            print(f"nats_hub_publish: failed at {label}")
            return 1
        if step.get("id"):
            ctx["steps"][step["id"]] = {"outputs": outputs, "outcome": "success", "conclusion": "success"}
    print("nats_hub_publish: succeeded")
    return 0


try:
    results = {}
    results["ref"] = run_checks("ref", results)
    results["nats_hub_build"] = job_outputs(
        "nats_hub_build", {"archive": {"outputs": {"digest": given["RUN_DIGEST"]}}}, results
    )
    sys.exit(run_publish(results))
except Unreadable as error:
    print(f"run-jobs.py cannot read {error}")
    sys.exit(3)
PY

# new_state <registry: held|empty> <attestations>: a registry holding the case's digest (under a
# tag another writer pushed) or nothing, the case's attestations of it, and the archive
# nats_hub_build uploads.
new_state() {
  rm -rf "$work/state"
  mkdir -p "$work/state/registry/manifests" "$work/state/registry/tags" "$work/state/artifacts/nats-hub-oci" \
    "$work/state/runner-temp" "$work/state/workspace" "$work/state/home"
  printf '%s' "$manifest" > "$work/state/artifacts/nats-hub-oci/nats-hub.oci.tar"
  if [ "$1" = held ]; then
    printf '%s' "$manifest" > "$work/state/registry/manifests/$digest"
    printf '%s' "$digest" > "$work/state/registry/tags/another-writer"
  fi
  printf '%s' "$2" > "$work/state/attestations"
}

# run_once [<ref>] [<caller>] [<release sha>]: one run of the workflow at <ref> (refs/heads/main by
# default), called from <caller> (release.yaml on main by default) with release_sha <release sha>
# (this commit by default), over the state the runs before it left, with
# $verify_fault and $attest_fault as the faults. Leaves rc, out (the runner's transcript, every
# step's output in it) and calls (each stand-in call and action, in order).
verify_fault=""
attest_fault=""
run_once() {
  : > "$work/state/calls"
  set +e
  out=$(PATH="$work/bin:$PATH" PYTHONDONTWRITEBYTECODE=1 \
    STAND_IN_STATE="$work/state" STAND_IN_IMAGE="$image" VERIFY_FAULT="$verify_fault" ATTEST_FAULT="$attest_fault" \
    RUN_REF="${1:-refs/heads/main}" RUN_WORKFLOW_REF="${2:-$caller}" RUN_RELEASE_SHA="${3:-$sha}" \
    RUN_SHA="$sha" RUN_REPOSITORY="$repo" RUN_DIGEST="$digest" \
    python3 "$work/run-jobs.py" "$workflow" "$work/state" 2>&1)
  rc=$?
  set -e
  calls=$(<"$work/state/calls")
}

# pushed, attested: true/false for check; whether the run pushed the archive to this commit's tag,
# and whether its attest step ran over the case's digest.
pushed() { contains "$calls" "^skopeo copy --all --preserve-digests oci-archive:[^ ]* docker://$image:nats-hub-sha-$sha\$"; }
attested() { has_line "$calls" "attest-build-provenance subject-name=$image subject-digest=$digest"; }
# outcome: the run's exit status, whether it pushed and whether it attested, for is.
outcome() { echo "$rc|$(pushed)|$(attested)"; }
# report <description> <expected outcome>: one check, with the run's transcript after a failure.
report() {
  check "$1" "$(is "$(outcome)" "$2")"
  [ "$(outcome)" = "$2" ] || printf '    transcript:\n%s\n    calls:\n%s\n' "$out" "$calls"
}

echo "Case 1: the registry holds the digest and no attestation of it verifies"
new_state held ""
run_once
report "another writer's copy of the same bytes: the run pushes this commit's tag and attests the digest" "0|true|true"
check "  and the registry's copy at that tag is the digest" "$(is "$(cat "$work/state/registry/tags/nats-hub-sha-$sha" 2>/dev/null)" "$digest")"

echo
echo "Case 2: a run's push landed and its attest step failed"
new_state empty ""
attest_fault="failed to persist attestation: 503 Service Unavailable"
run_once
report "that run pushed, then its attest step failed, failing the run" "1|true|true"
attest_fault=""
run_once
report "the next run over the same digest pushes again and attests it" "0|true|true"
run_once
report "and the run after that, whose digest carries the attestation that run made, pushes and attests nothing" "0|false|false"

echo
echo "Case 3: the registry holds the digest and this workflow's main attestation of it verifies"
new_state held "$main_attested"
run_once
report "the run pushes nothing and attests nothing" "0|false|false"
for flag in "[--repo] [$repo]" "[--cert-identity] [$signer@refs/heads/main]" "[--source-ref] [refs/heads/main]" \
  "[--deny-self-hosted-runners]"; do
  check "  having asked gh over that digest with legion-pins' $flag" \
    "$([[ $calls == *"gh [attestation] [verify] [oci://$image@$digest]"*"$flag"* ]] && echo true || echo false)"
done

echo
echo "Case 4: the registry does not hold the digest"
new_state empty ""
run_once
report "the run pushes this commit's tag and attests the digest" "0|true|true"
check "  and the registry's copy at that tag is the digest" "$(is "$(cat "$work/state/registry/tags/nats-hub-sha-$sha" 2>/dev/null)" "$digest")"

echo
echo "Case 5: the registry holds the digest with attestations legion-pins refuses"
while IFS='~' read -r why record; do
  new_state held "$record"
  run_once
  report "$why: the run pushes and attests" "0|true|true"
done <<EOF
another workflow of the repository signed it, which only --cert-identity refuses~$(attestation "https://github.com/$repo/.github/workflows/ci-image-build.yaml@refs/heads/main")
a dispatch of this workflow from a branch signed it~$(attestation "$signer@refs/heads/feature" refs/heads/feature)
its source ref is a branch, which only --source-ref refuses~$(attestation "$signer@refs/heads/main" refs/heads/feature)
a self-hosted runner made it, which only --deny-self-hosted-runners refuses~$(attestation "$signer@refs/heads/main" refs/heads/main self-hosted)
no user made it~$(attestation "$signer@refs/heads/main" refs/heads/main github-hosted github)
another repository's run of this workflow made it~$(attestation "https://github.com/example/legion/.github/workflows/release-envoy-infra.yaml@refs/heads/main" refs/heads/main github-hosted user example/legion)
EOF

echo
echo "Case 6: an attestation verifies, but the registry no longer holds the digest"
new_state empty "$main_attested"
run_once
report "the run pushes and attests" "0|true|true"

echo
echo "Case 7: gh's read of the attestations fails"
for verify_fault in \
  "HTTP 503: Service Unavailable (https://api.github.com/repos/$repo/attestations/$digest?per_page=30&predicate_type=https%3A%2F%2Fslsa.dev%2Fprovenance%2Fv1)" \
  "failed to choose verifier based on provided bundle issuer: public good verifier is not available (initialization may have failed)"; do
  new_state held "$main_attested"
  run_once
  report "'${verify_fault:0:40}…': the run pushes and attests, which costs one more attestation at worst" "0|true|true"
done
verify_fault=""

echo
echo "Case 8: a run ref refuses: another ref, another caller, or another commit than the gate admitted"
other_sha=0123456789abcdef0123456789abcdef01234567
for run in "refs/heads/feature $caller $sha" "refs/heads/Main $caller $sha" \
  "refs/heads/main $repo/.github/workflows/release-envoy-infra.yaml@refs/heads/main $sha" \
  "refs/heads/main $repo/.github/workflows/release.yaml@refs/heads/feature $sha" \
  "refs/heads/main $caller $other_sha"; do
  read -r ref by release <<<"$run"
  new_state held ""
  run_once "$ref" "$by" "$release"
  report "$ref, called by ${by#"$repo/"}, release_sha ${release:0:8}: ref fails, and the run pushes nothing and attests nothing" "0|false|false"
  check "  and asks gh nothing" "$(is "$(contains "$calls" '^gh ')" false)"
done

echo
echo "Case 9: the runner refuses an if: it cannot read"
python3 - "$workflow" "$work/doctored.yaml" <<'PY'
import sys

import yaml

workflow = yaml.safe_load(open(sys.argv[1], encoding="utf-8"))
workflow["jobs"]["nats_hub_publish"]["if"] = "needs.ref.outputs.main == 'true' || true"
yaml.safe_dump(workflow, open(sys.argv[2], "w", encoding="utf-8"))
PY
new_state held ""
real_workflow=$workflow
workflow="$work/doctored.yaml"
run_once
workflow=$real_workflow
check "a job if: with a top-level ||: exit 3, naming it, and no step runs" \
  "$(is "$rc|$(contains "$out" "^run-jobs.py cannot read the if: .*top-level ||")|$(contains "$calls" '^skopeo copy\|^attest')" "3|true|false")"

echo
echo "Case 10: release.yaml's gated call runs one release at a time and grants the publish its scopes"
# release.yaml's workflow concurrency holds every gated main release in one group, never cancelled,
# so this called workflow carries none of its own. A called workflow's job holds no scope its caller
# does not grant, so the infra job must grant each write scope nats_hub_publish declares.
caller_file="$(dirname "$workflow")/release.yaml"
gate=$(python3 - "$workflow" "$caller_file" <<'PY'
import sys

import yaml

called = yaml.safe_load(open(sys.argv[1], encoding="utf-8"))
caller = yaml.safe_load(open(sys.argv[2], encoding="utf-8"))
calls = [name for name, job in caller["jobs"].items() if job.get("uses") == "./.github/workflows/release-envoy-infra.yaml"]
print("calls:", calls)
print("own concurrency:", called.get("concurrency"), sorted(n for n, j in called["jobs"].items() if "concurrency" in j))
print("caller cancels:", (caller.get("concurrency") or {}).get("cancel-in-progress"))
wanted = {k for k, v in called["jobs"]["nats_hub_publish"]["permissions"].items() if v == "write"}
granted = set()
if calls:
    granted = {k for k, v in (caller["jobs"][calls[0]].get("permissions") or {}).items() if v == "write"}
print("publish scopes not granted:", sorted(wanted - granted))
PY
)
want="calls: ['infra']"$'\n''own concurrency: None []'$'\n''caller cancels: False'$'\n''publish scopes not granted: []'
check "one job of release.yaml calls the workflow, which has no concurrency of its own, under release.yaml's, never cancelled, granting every scope nats_hub_publish holds" \
  "$(is "$gate" "$want")"
[ "$gate" = "$want" ] || printf '%s\n' "$gate"

echo
echo "---"
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ] || exit 1
echo "PASS: release-envoy-infra.yaml: the nats-hub publish leaves a digest alone only where legion-pins' attestation of it verifies"
