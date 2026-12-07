#!/usr/bin/env bash
# The gate on .github/ci-tools.yaml: it holds every row to its shape, to the pin that decides
# which version a job installs, and it refuses any other address for a tool asset in CI's reach.
# A tool this repository installs from a GitHub release asset has a second source, because an
# hour of 504s on those assets otherwise holds every merge (dispatch://INFRA-1873), and that
# manifest is the one place a row's version, its pinned digest and both of its addresses are
# written.
#
# IT READS THE TREE ALONE AND MAKES NO NETWORK READ, so the lint job runs it on every non-draft
# run, through `mise run ci:lint`.
# It has no mode that reads the package.
# .github/scripts/mirror-ci-tools.sh already reads the package on every run of the ci-images job,
# and it is the only judge of a copy's state.
# A second reader with a rule of its own is how one row could be allowed and refused inside one
# job: a cold row — one whose asset did not answer and whose blob is absent — is green to the
# filler, and nothing else may redden it during the outage the copy exists to survive.
#
# THE RULES, and where each one is written. The shape one row or entry decides alone — the
# fields of rule 1, their source words, which may be empty, and the digest formats of rule 1 and
# of an entry — is .github/ci-tools.schema.json, which jv holds the manifest to. Every rule that
# relates two fields, two rows or two files is rules/conftest/ci-tools/ci_tools.rego, which
# Conftest holds the tree to. A policy refusal names the file, the line and the remedy; a schema
# refusal names the node of the manifest's view (below) and the keyword that failed, and each
# node of that view carries its line.
#
#   1. Shape.
#      Every row carries `name`, `version`, `digest`, `digest_of`, `primary_source`, `primary`,
#      `primary_digest`, `primary_digest_of`, `primary_member`, `second_source` and `max_time`,
#      and two more the word in its `second_source` decides: `mirror_from` and `mirror_member`
#      for `ghcr-mirror`, `npm_package` and `npm_member` for `npm`, and `second_url` and
#      `second_member` for `github-release`, `pypi`, `pulumi-releases` and `helm-releases`,
#      which are the words whose source serves this row's bytes at an address of its own.
#      `digest` is 64 lower-case hex characters, written bare, because that one literal goes into
#      a `sha256sum` line and into a ghcr blob URL alike.
#      Two rows never share a name, and `second_source` is one of the six words
#      .github/scripts/ci-tools.sh names a source by in every line and every refusal:
#      `github-release`, `ghcr-mirror`, `npm`, `pypi`, `pulumi-releases` or `helm-releases`.
#      `primary_source` is one of the four a primary may be written in — `github-release`,
#      `pypi`, `pulumi-releases` or `helm-releases` — because a copy this repository fills and
#      the npm package Bun publishes beside its own release are no origin of the bytes, and that
#      refusal names the side the word was written on, as the helper's does.
#      A row's `primary`, where it is not empty, holds the row's `version`, and so do its
#      `mirror_from` and its `second_url`: a row whose version and URL disagree installs one
#      version and pins another, and no URL of this manifest escapes that rule.
#      A member field that holds a version-shaped token holds the row's own version and no
#      other, in all four of the fields a row can write one in: `primary_member`,
#      `mirror_member`, `npm_member` and `second_member`. A member left behind at the old
#      version while the row and its URLs move names a path the new archive does not hold, so
#      that install fetches the right bytes and then fails to find the tool inside them. Where
#      that is found depends on the side the member is written on. A stale `primary_member`
#      breaks the install that reads the primary, which for the one row that names one, uv, is
#      .github/actions/install-uv in the `daemon-go` job (.github/workflows/ci-job-daemon-go.yaml),
#      on every pull request that selects it; a stale member on the second side is read only
#      where that source is, which is the `tool-fallback` job
#      (.github/workflows/ci-job-tool-fallback.yaml), a job of about five minutes (129885098900
#      ran 14:15:38Z to 14:20:22Z, 284 s). This gate says it in lint, in a second.
#      A version-shaped token is a dotted run of digits — 1.2, 0.13.5, 2026.8.12 — so a member
#      that holds none is left alone, which is what keeps `./jj`, `package/bin/bun` and
#      `uv-x86_64-unknown-linux-gnu/uv` right, and an empty member is left alone too.
#      This rule compares text, as every rule of this gate does, and that cuts both ways. A
#      member that writes its version in some other shape — a date as 20260812, a tag with no
#      dots — holds no token this rule can see, and it is the one rule here that can refuse a
#      member that is right: a dotted run of digits that is not a version at all, as in a path
#      like lib/python3.11/site-packages/x. No row writes such a member today.
#      `primary_digest`, where it is set, is 64 lower-case bare hex too. A row that sets
#      `primary_member` sets `primary_digest`, and a row that sets `primary_digest` sets
#      `primary_digest_of`: a digest that does not say what it is of is how an archive comes to
#      be checked against a binary and called equal.
#
#   2. Each row agrees with the pin that decides which version a job installs.
#      Every `bun-*` row's `version` is the content of .bun-version.
#      The `mise` row's `version` is `packages/daemon/docker/worker.Dockerfile#ARG MISE_VERSION` without its leading `v`, and its `digest` is that
#      file's `ARG MISE_SHA256`, so the copy this repository fills and the mise the worker image
#      builds with are one set of bytes.
#      The `jj` row's `version` is the part of that file's `ARG JJ_TOOL` after the `@`.
#      The `uv` row's `version` is that file's `ARG UV_VERSION` and its `primary_digest` is that
#      file's `ARG UV_SHA256`, the same pair the mise row answers to and for the same reason:
#      the image's own toolchain stage builds uv from those two ARGs, so the row and the image
#      install one tool and check one archive.
#      The `pulumi-docker` row's `version` is `packages/envoy/infra/internal/pulumitest/pulumitest.go#const DockerPluginVersion`, the constant the live programs
#      pin the plugin at.
#      The `helm` row's `version` is the version of the last
#      `HELM=helm.sh/helm/v<major>/cmd/helm@v<version>` line of
#      packages/envoy/loadtest/cluster/render-nats.sh, without its leading `v`. The render runs
#      an installed helm only where that helm answers this version, and
#      .github/actions/install-helm installs this row's, so a row at another version installs a
#      helm the render passes over for the one it builds with `go run`. That file is read only
#      where a helm row exists, and then a file that is missing, is not readable as text, or
#      holds no such line is refused too.
#      The crane, changie, gotestsum, elan, pulumi-cli and temurin-jre rows are their own pins.
#      The Quint rows pin the evaluator and Apalache releases that Quint looks for, which
#      `.github/scripts/ci-tools.sh#ci_tools_check_quint_pairing`, the model installer's own
#      check, judges: this gate runs it where .github/actions/install-model-tools is a
#      directory or a Quint, evaluator or Apalache row exists, and refuses each record it prints,
#      a record that is not one, and a run that fails; what it prints on stderr when it passes is
#      no refusal.
#      A row whose name ends in `-aarch64` is the arm64 build of the row named without that
#      suffix, and carries that row's `version`, so it answers to that row's pin: the jobs on
#      ubuntu-24.04-arm install the one and the jobs on ubuntu-24.04 the other, and they are one
#      release of one tool. Such a row with no row of its base name is refused too, since it then
#      answers to no pin at all. The bun rows are left to the .bun-version clause above, which
#      holds all three of them, aarch64 one included, to one pin.
#      Each refusal names both values and both files, and the uv, pulumi-docker and helm ones
#      name which of the two to move.
#
#   3. No file under .github/ fetches a tool asset no row of this manifest names and no
#      no_second_source entry of it declines.
#      Every file under .github/ but this manifest — which declares addresses and fetches
#      nothing — is read as text, and a GitHub release-asset URL is refused whatever repository
#      it names, unless one of these holds, tested in this order. WHICH addresses are read as
#      one release asset, and which are deliberately not read at all, is stated once beside the
#      patterns themselves — asset_body and api_body in rules/conftest/ci-tools/ci_tools.rego —
#      each with the measurement that earned it. It is not restated here: this header carried its
#      own copy of that list for one round, the patterns grew, and the two then said different
#      things about the same code.
#        a. its <owner>/<repo> is this repository's own, which .github/scripts/repo-paths.sh
#           derives. This repository publishes those bytes and installs none of them.
#        b. the file's own name holds `.test.`: its URLs are fixtures a test feeds to a gate,
#           and the gate that reads them is the code under test. A real install could hide
#           there, and the alternative is the hand-kept exemption list this rule exists to
#           remove.
#        c. the URL text is exactly a row's `primary`, a row's `mirror_from`, a row's
#           `second_url`, or the npm tarball URL a row derives.
#        d. the URL text is exactly the `url` of a `no_second_source` entry.
#      A URL none of those allows and whose text holds a `$` is refused as a built address
#      rather than as an unnamed one: a row's URL is the one place a tool asset's address is
#      written, and an address a job assembles cannot be compared with a row. It is tested after
#      a to d, so an entry may decline a URL a job builds by writing that URL's text verbatim.
#      A registry.npmjs.org URL under a scope a row's `npm_package` names is refused the same
#      way, but in a reach of its own, which this rule claims and no more: every *.yml and
#      *.yaml under .github/actions/ and .github/workflows/, AND NOTHING ELSE — no file under
#      .github/scripts/, no file of any other suffix, and not this manifest. So an npm fetch
#      written in a shell script under .github/scripts/ is invisible to this gate.
#      The narrower reach is deliberate: the class this rule closes is GitHub release assets,
#      and this repository writes the npm registry's address outside those two directories for
#      reasons that fetch nothing (`.github/scripts/check-bun-version.sh#registry.npmjs.org/@oven/bun` is a string it detects).
#
#      A URL ON A DOWNLOAD HOST A ROW NAMES is refused unless its text is exactly a row's
#      `primary`, `mirror_from` or `second_url`, in the release-asset half's reach and not the
#      npm half's: every file under .github/ but this manifest and the files whose name holds
#      `.test.`, which is the same pass rule 4 makes.
#      THE TWO HALVES DIFFER IN REACH ON PURPOSE, so a reader does not read one as a slip of
#      the other. The npm half is narrow for the measured reason stated just above, that this
#      repository writes the registry's address outside those two directories for reasons that
#      fetch nothing. No such reason holds here, and a fetch under .github/scripts/ is exactly
#      what this half is for: the install the Pulumi CLI went in by was a `curl` in an action,
#      and the same `curl` in a shell script would have been as easy to write and as invisible.
#      Those hosts are derived from the rows themselves — the hosts of the addresses whose side
#      is written in a URL word that is not `github-release`, which today is get.pulumi.com,
#      from the pulumi rows, files.pythonhosted.org, from the uv row, and get.helm.sh, from the
#      helm row — so a service this manifest reads a tool from is a service no file may fetch
#      from behind the manifest's back. That is the hole the Pulumi CLI went through: one
#      source, no row, and no rule here that could see a get.pulumi.com address at all.
#      github.com and the package `registry:` names are left out of that set and to the rules
#      that already own them: a blanket host rule over ghcr.io would refuse every image
#      reference in the tree.
#      This half compares text, with the honesty the release-asset half is read with: a URL a
#      job assembles at run time is refused as a built address rather than matched, and an
#      address written at another host — a vendor's second domain, a redirect's destination —
#      is invisible to it. What it closes is the install that writes a row's service and no
#      row.
#      Prose is text like any other, so a sentence that writes one of these hosts WITH a path
#      is refused as a fetch. That is why this header and .github/scripts/ci-tools.sh name
#      those hosts with no path after them: the one place a whole address of such a service is
#      written is a row.
#
#      A `no_second_source` entry records a URL that has no second source anywhere, and allows
#      that one URL. It carries `url`, `digest`, `pinned_in` and `why`, and the gate holds it to
#      the rules below, each refused in its own words:
#        * its `url` occurs verbatim in some file under .github/ that this rule reads, the
#          manifest itself not counted, so an entry whose install was deleted is refused and the
#          list prunes itself;
#        * its `pinned_in` is neither this manifest nor a file whose name holds `.test.`: the
#          entry's own `digest:` line is in the manifest and a fixture's digests are fed to a
#          gate, so either would satisfy the rule below while nothing a job runs checked the
#          bytes;
#        * its `digest` is 64 lower-case bare hex, the file `pinned_in` names can be read as
#          text, and that digest occurs in it, each refused in its own words, so one source
#          never means no checksum;
#        * where its `pinned_in` is a Dockerfile (a file named `<x>.Dockerfile`, `Dockerfile.<x>`
#          or plain `Dockerfile`), it carries `pinned_as: ARG <NAME>`, and its `digest` is the value
#          of the last `ARG <NAME>=` line of that file, exactly. A Dockerfile checks a digest it
#          holds as a build argument, and an occurrence alone is met by a comment that kept an
#          old digest after the ARG moved; an entry with no `pinned_as` is refused naming the
#          `ARG` line of that file that holds its digest, or saying none does;
#        * no row already covers its repository, compared without regard to case because
#          github.com reads an owner and a repository that way, so a decline never bypasses a
#          tool that has a second source;
#        * `why` is a sentence rather than a placeholder.
#      Whether that reason is TRUE is the reviewer's judgement and no gate's: the rules above
#      are the whole of what a program can check here.
#
#   4. No short reference to a tool blob.
#      A `<the manifest's registry>@sha256:<d>` under .github/ whose <d> is a row's digest is
#      refused.
#      Rule 6 of .github/scripts/check-ci-images.sh refuses such a reference whose digest no row
#      of .github/ci-images.yaml holds, so a tool blob written that way would fail that gate for
#      the wrong reason, or pass it if that gate ever loosened.
#      Every reference this repository writes to a tool blob is the full
#      https://ghcr.io/v2/…/blobs/sha256:… URL .github/scripts/ci-tools.sh builds, and this rule
#      keeps it so.
#      The sweep reads every file under .github/ and skips .github/ci-images.yaml, whose own rows
#      are images and not tools. It is the same pass rule 3 makes.
#
# HOW IT RUNS. Three commands run first, each with its status and both outputs kept: find's
# listing of every file under .github/ (the reach the sweep is held to, untracked files
# included), $REPO_PATHS plugin_download_url with GITHUB_REPOSITORY taken out of its
# environment (rule 3's own repository is the one the tree carries, not the one a fork's runner
# was handed), and the Quint pairing. Then .github/scripts/ci-tools-input.py, which holds no
# rule, reads the manifest with PyYAML and every file the rules read into one JSON document; jv
# validates that document's view of the manifest against the schema; and
# `conftest test --combine --parser json` evaluates the policy over the whole document. Both run
# whatever the other found. The script fails where the collector cannot write its document,
# where jv refuses or cannot run, where Conftest refuses or cannot run, and where the policy gave
# no summary line: a policy that is missing, empty or in another namespace judges nothing, and
# that is no pass. A required input that is missing or unreadable — a pin file, find's listing,
# an answer of the two scripts, or a file under .github/ that cannot be opened — is the policy's
# refusal, named as above; a file under .github/ that opens and is not UTF-8 is named in the
# summary instead, as one neither rule read.
# On a tree no rule refuses it prints the policy's summary line on stdout, with the counts of rows,
# entries, named URLs and files read; otherwise each refusal, then the count of the policy's.
# jv and Conftest are mise.toml's pins, installed before this runs (`mise install --locked`, or
# .github/actions/install-mise with tools: locked): this script installs nothing.
#
# Run from anywhere: .github/scripts/check-ci-tools.sh
# The check:ci-tools task (`mise run check:ci-tools`) runs the policy's own tests and then this;
# check:fast and ci:lint list that task, so CI runs it once, in the lint job. Its tests run in
# ci.yaml's test job.
set -euo pipefail

cd "$(dirname "$0")/../.."

CI_TOOLS=.github/ci-tools.yaml
HELPER=.github/scripts/ci-tools.sh
REPO_PATHS=.github/scripts/repo-paths.sh
COLLECTOR=.github/scripts/ci-tools-input.py
SCHEMA=.github/ci-tools.schema.json
POLICY=rules/conftest/ci-tools

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# run <name> <command…>: runs the command and keeps its status and both outputs as the three
# files the collector reads, whatever it answered.
run() {
  local name=$1 status=0
  shift
  "$@" > "$work/$name.stdout" 2> "$work/$name.stderr" || status=$?
  printf '%s\n' "$status" > "$work/$name.status"
}

run inventory find .github -xtype f -print0
run repo-paths env -u GITHUB_REPOSITORY bash "$REPO_PATHS" plugin_download_url
run pairing bash -c 'source "$1" && ci_tools_check_quint_pairing "$2"' ci-tools "$HELPER" "$CI_TOOLS"

failed=0
if ! PYTHONDONTWRITEBYTECODE=1 python3 "$COLLECTOR" "$work" > "$work/ci-tools.json"; then
  echo "::error file=$COLLECTOR::$COLLECTOR could not write its document, so no rule judged this tree" >&2
  failed=1
fi

if ! jq -e '.manifest | objects' "$work/ci-tools.json" > "$work/manifest.json" 2> "$work/jq.stderr"; then
  echo "::error file=$COLLECTOR::the collected document holds no view of $CI_TOOLS for $SCHEMA to validate: $(<"$work/jq.stderr")" >&2
  failed=1
fi
if ! jv "$SCHEMA" "$work/manifest.json" > "$work/jv.out" 2>&1; then
  echo "::error file=$SCHEMA::$SCHEMA refuses the view of $CI_TOOLS that $COLLECTOR read, or cannot read it. Each location is a JSON pointer into that view: fields are a mapping's keys, items a list's entries counted from 0, and each node carries its line." >&2
  cat "$work/jv.out" >&2
  failed=1
fi

# Conftest's JSON report, whose failures are the policy's refusals and whose one warning is the
# summary line of a tree it refuses nothing in. A builtin that errors is a failure of the run,
# never a rule that quietly matched nothing.
policy_status=0
conftest test --no-color --show-builtin-errors --combine --parser json --policy "$POLICY" \
  --output json "$work/ci-tools.json" > "$work/verdict.json" || policy_status=$?
problems=0
summaries=0
if jq -e 'type == "array"' "$work/verdict.json" > /dev/null 2>&1; then
  jq -r '.[].failures[]?.msg' "$work/verdict.json" >&2
  problems=$(jq '[.[].failures[]?] | length' "$work/verdict.json")
  summaries=$(jq '[.[].warnings[]?] | length' "$work/verdict.json")
fi
if [ "$problems" -gt 0 ]; then
  echo "::error::$problems problem(s) between $CI_TOOLS and the tools CI installs" >&2
  failed=1
elif [ "$policy_status" -ne 0 ]; then
  echo "::error file=$POLICY::conftest exited $policy_status evaluating $POLICY, so the policy judged nothing" >&2
  failed=1
elif [ "$summaries" -ne 1 ]; then
  echo "::error file=$POLICY::conftest passed the document and $POLICY gave $summaries summary line(s) rather than one, so it judged nothing: its rules are package main's deny and warn" >&2
  failed=1
fi

if [ "$failed" -ne 0 ]; then
  exit 1
fi
jq -r '.[].warnings[].msg' "$work/verdict.json"
