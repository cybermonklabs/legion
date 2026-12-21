#!/usr/bin/env bash
# The gate on .github/ci-tools.yaml: it holds every row to its shape, to the pin that decides
# which version a job installs, and it refuses any other address for a tool asset in CI's reach.
# A tool this repository installs from a GitHub release asset has a second source, because an
# hour of 504s on those assets otherwise holds every merge (dispatch://INFRA-1873), and that
# manifest is the one place a row's version, its pinned digest and both of its addresses are
# written.
#
# IT READS THE TREE ALONE AND MAKES NO NETWORK READ, so it is a Bazel test,
# //.github/scripts:check_ci_tools, beside `.github/scripts/check-ci-images.sh tree`. Its data is
# every file under .github/ and the pins outside it that a row answers to
# (families/tree_checks.bzl), so a test leg of ci.yaml runs it on every change to one of them.
# It has no mode that reads the package.
# .github/scripts/mirror-ci-tools.sh already reads the package on every run of the ci-images job of
# .github/workflows/image-publish.yaml, and it is the only judge of a copy's state.
# A second reader with a rule of its own is how one row could be allowed and refused inside one
# job: a cold row — one whose asset did not answer and whose blob is absent — is green to the
# filler, and nothing else may redden it during the outage the copy exists to survive.
#
# THE RULES. Each fails naming the file, the line and the remedy.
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
#      breaks the install that reads the primary, which for the rows that name one is
#      .github/actions/install-uv in each test-x86_64 leg of ci.yaml whose tests read
#      LEGION_TEST_UV for uv, .github/actions/install-jj in every test leg of ci.yaml for the two
#      jj rows, on every pull request, and bazel/ci_tools.bzl's ci_tools_archive for the two
#      watchman rows, in every test that runs the watchman tool; a stale member on the second side
#      is read only where that source is, which is the `tool-fallback` job
#      (.github/workflows/tool-fallback.yaml), a job of about five minutes
#      (129885098900 ran 14:15:38Z to 14:20:22Z, 284 s) that runs on a schedule. This gate says it
#      at once, in a second.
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
#      The `jj` row's `version` is the part of `packages/daemon/docker/worker.Dockerfile#ARG JJ_TOOL` after the `@`, and its
#      `primary_digest` is that file's `ARG JJ_SHA256`: the image's tools stage holds the release
#      tarball to that ARG, and .github/actions/install-jj and bazel/ci_tools.bzl hold the same
#      tarball to this row's `primary_digest` before they take `primary_member` out of it.
#      The `uv` row's `version` is that file's `ARG UV_VERSION` and its `primary_digest` is that
#      file's `ARG UV_SHA256`, the same pair the jj row answers to, and for the same reason:
#      the image's own toolchain stage builds uv from those two ARGs, so the row and the image
#      install one tool and check one archive.
#      The `gh` row's `version` is the part of that file's `ARG GH_TOOL` after the `@` and its
#      `primary_digest` is that file's `ARG GH_SHA256`, for the same reason: the image's tools
#      stage installs gh from those two ARGs, and bazel/ci_tools.bzl holds the same tarball to
#      this row's `primary_digest` before it takes `primary_member` out of it. Those ARGs are read
#      only where a gh row exists, and then a Dockerfile that gives either of them no value is
#      refused too.
#      The `watchman` row answers to that file the same way: its `version` is the part of
#      `packages/daemon/docker/worker.Dockerfile#ARG WATCHMAN_TOOL` after the `@`, and its `primary_digest` is that file's
#      `ARG WATCHMAN_SHA256`, the digest of the release zip the image's tools stage takes the
#      binary out of, and bazel/ci_tools.bzl holds the same zip to this row's `primary_digest`
#      before it takes `primary_member` out. Both ARGs are read only where a watchman row exists,
#      and a watchman row beside a Dockerfile that gives either of them no value is refused.
#      The `pulumi-docker` row's `version` is `packages/envoy/infra/internal/pulumitest/pulumitest.go#const DockerPluginVersion`, the constant the live programs
#      pin the plugin at.
#      The `helm` row's `version` is the version of the last
#      `HELM=helm.sh/helm/v<major>/cmd/helm@v<version>` line of
#      packages/envoy/loadtest/cluster/render-nats.sh, without its leading `v`. The render runs
#      an installed helm only where that helm answers this version, and otherwise fetches this
#      row with .github/scripts/fetch-ci-tool.sh, as .github/actions/install-helm installs it, and
#      refuses it at another version, so a row at another version breaks both. That file is read
#      only where a helm row exists, and then a file that is missing, is not readable as text, or
#      holds no such line is refused too.
#      The `promtool` row's `version` is the value of the last `PROMTOOL_VERSION=` line of
#      packages/envoy/alerts/test-rules.sh, and its `digest` is the value of that file's last
#      `PROMTOOL_SHA256=` line. Bazel fetches this row's promtool for the alert rules' test
#      (MODULE.bazel's promtool_linux_amd64), which the script refuses at another version than its
#      own, and off Bazel the script runs an installed promtool only where it answers that version,
#      else fetches the release archive and holds it to the script's digest, so a row and a script
#      that disagree fail the test in CI and check another release everywhere else. That file is
#      read only where a promtool row exists, and then a file that is missing, is not readable as
#      text, or holds no such line for either is refused too.
#      The `bazel` row's `version` is the content of .bazelversion, which is read where a bazel
#      row exists or the file does. .github/actions/setup-bazel refuses a mismatch before it
#      installs the row's binary in bazelisk's cache. After setup, BAZELISK_VERIFY_SHA256 holds
#      any download to that row's digest, so another version's download fails rather than runs.
#      A .bazelversion with no bazel row, or a bazel row with no readable, nonempty .bazelversion,
#      is refused too. The `bazel-aarch64` row answers to it through the -aarch64 clause below.
#      The `bazelisk` row's `version` is the worker image's `ARG BAZELISK_VERSION` and its
#      `digest` is that image's `ARG BAZELISK_SHA256`; the `bazel` row's `version` is that image's
#      `ARG BAZEL_VERSION` and its `digest` is that file's `ARG BAZEL_SHA256`. The image's bazel
#      stage installs the two release binaries those ARGs name, as .github/actions/setup-bazel
#      installs these rows on a runner, so the row and the image install one tool and check one
#      binary.
#      The lean rows answer to packages/envoy/internal/cipher/proxyrules/lean/lean-toolchain,
#      which bazel/ci_tools.bzl's ci_tools_archive, their one reader, holds them to when it
#      fetches them, not this gate.
#      The Quint rows pin the evaluator and Apalache releases that Quint looks for.
#      Every other row is its own pin, but for the -aarch64 rows below.
#      A row whose name ends in `-aarch64` is the arm64 build of the row named without that
#      suffix, and carries that row's `version`, so it answers to that row's pin: the jobs on
#      ubuntu-24.04-arm install the one and the jobs on ubuntu-24.04 the other, and they are one
#      release of one tool. Such a row with no row of its base name is refused too, since it then
#      answers to no pin at all. The bun rows are left to the .bun-version clause above, which
#      holds all three of them, aarch64 one included, to one pin.
#      Each refusal names both values and both files, and the uv, pulumi-docker, helm and promtool
#      ones name which of the two to move.
#
#   3. No file under .github/ fetches a tool asset no row of this manifest names and no
#      no_second_source entry of it declines.
#      Every file under .github/ but this manifest — which declares addresses and fetches
#      nothing — is read as text, and a GitHub release-asset URL is refused whatever repository
#      it names, unless one of these holds, tested in this order. WHICH addresses are read as
#      one release asset, and which are deliberately not read at all, is stated once beside the
#      patterns themselves — ASSET_URL and API_ASSET_URL below — each with the measurement that
#      earned it. It is not restated here: this header carried its own copy of that list for one
#      round, the patterns grew, and the two then said different things about the same code.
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
#      .github/scripts/check-ci-images.sh reads a reference of that shape as an image a CI job
#      pulls, and a tool blob's digest names no image manifest, so a pull of it fails, and that
#      gate's package mode refuses it as a digest the package does not hold: a refusal for the
#      wrong reason.
#      Every reference this repository writes to a tool blob is the full
#      https://ghcr.io/v2/…/blobs/sha256:… URL .github/scripts/ci-tools.sh builds, and this rule
#      keeps it so.
#      The sweep reads every file under .github/ and skips .github/ci-images.yaml, whose own rows
#      are images and not tools. It is the same pass rule 3 makes.
#
# Run from anywhere: .github/scripts/check-ci-tools.sh
# CI runs it as the Bazel test //.github/scripts:check_ci_tools, beside the tree mode of
# .github/scripts/check-ci-images.sh; its tests are //.github/scripts:check_ci_tools_test.
set -euo pipefail

cd "$(dirname "$0")/../.."

PYTHONDONTWRITEBYTECODE=1 python3 <<'PY'
import os
import re
import subprocess
import sys
import urllib.parse
from pathlib import Path
from typing import NamedTuple

import yaml


class LineLoader(yaml.SafeLoader):
    """SafeLoader that records each mapping's line, so a problem names where to edit."""


class Mapping(dict):
    """A YAML mapping that remembers where it was written. The lines are attributes, not keys: a
    document is never searched for a key the loader invented."""

    line: int
    lines: dict[str, int]


def _mapping_with_line(loader, node):
    mapping = Mapping(loader.construct_mapping(node, deep=False))
    mapping.line = node.start_mark.line + 1
    mapping.lines = {
        key.value: key.start_mark.line + 1 for key, _ in node.value if hasattr(key, "value")
    }
    return mapping


LineLoader.add_constructor(yaml.resolver.BaseResolver.DEFAULT_MAPPING_TAG, _mapping_with_line)


def line_of(value: object) -> int:
    return getattr(value, "line", 0)


def key_line(mapping: object, name: str) -> int:
    return getattr(mapping, "lines", {}).get(name, line_of(mapping))


# ---------------------------------------------------------------- data
CI_TOOLS = Path(".github/ci-tools.yaml")
MODEL_TOOLS = Path(".github/actions/install-model-tools")
CI_IMAGES = Path(".github/ci-images.yaml")
BUN_PIN = Path(".bun-version")
# The Bazel bazelisk runs: .github/actions/setup-bazel places the bazel row's binary where
# bazelisk looks for the version this file names.
BAZEL_PIN = Path(".bazelversion")
WORKER_DOCKERFILE = Path("packages/daemon/docker/worker.Dockerfile")
# The file the docker provider plugin's version is pinned in: the live programs read this
# constant, so the row that fetches the plugin carries what it holds.
PULUMITEST = Path("packages/envoy/infra/internal/pulumitest/pulumitest.go")
# The file helm's version is pinned in: the load test's NATS render runs an installed helm only
# where it answers the version this file's HELM= line names, so the row that installs helm
# carries that version.
RENDER_NATS = Path("packages/envoy/loadtest/cluster/render-nats.sh")
# The file promtool's version and digest are pinned in: the alert rules' checks refuse a promtool
# that answers another version than its PROMTOOL_VERSION= line names, and off Bazel fetch the
# archive and hold it to its PROMTOOL_SHA256= line, so the row Bazel fetches promtool from carries
# both.
TEST_RULES = Path("packages/envoy/alerts/test-rules.sh")
GITHUB = Path(".github")
# Rule 3's npm half reads these two directories and nothing else; its release-asset half and
# its download-host half read every file under .github/, and so does rule 4.
REACHED_DIRECTORIES = (Path(".github/actions"), Path(".github/workflows"))
HELPER = ".github/scripts/ci-tools.sh"
REPO_PATHS = Path(".github/scripts/repo-paths.sh")

# Every row carries these, whichever words its two sides are written in.
COMMON_FIELDS = (
    "name",
    "version",
    "digest",
    "digest_of",
    "primary_source",
    "primary",
    "primary_digest",
    "primary_digest_of",
    "primary_member",
    "second_source",
    "max_time",
)
# The two more fields each word of a second source carries, which is the one table of those
# fields: the helper reads a `github-release`, `pypi`, `pulumi-releases` or `helm-releases`
# second source at the row's own `second_url`, a `ghcr-mirror` one in the package `registry:`
# names, and an `npm` one in the package the row names. Its order is the helper's, so the words a
# refusal lists here and the words it lists there are one list in one order. The places of this
# tree that decide a source word are listed at ci_tools__source_fetch in
# .github/scripts/ci-tools.sh, this table among them, and this gate keeps no count of its own.
SECOND_FIELDS = {
    "github-release": ("second_url", "second_member"),
    "ghcr-mirror": ("mirror_from", "mirror_member"),
    "npm": ("npm_package", "npm_member"),
    "pypi": ("second_url", "second_member"),
    "pulumi-releases": ("second_url", "second_member"),
    "helm-releases": ("second_url", "second_member"),
}
# A field whose value may be empty: `primary` on a row whose bytes a third party fetches,
# `mirror_member` on a row that pushes an archive whole, `second_member` on a row whose second
# source serves the pinned bytes themselves, and the three `primary_*` fields on a row whose
# primary serves exactly what the row pins, which is every row but uv, jj and watchman.
MAY_BE_EMPTY = {
    "primary",
    "mirror_member",
    "second_member",
    "primary_digest",
    "primary_digest_of",
    "primary_member",
}
# The words a row writes a source as, which are the words the helper's own lines and refusals
# say. A primary is written in the four of them that are an origin of the bytes: a copy this
# repository fills and the npm package Bun publishes beside its own release are neither, so the
# helper reads them on the second side alone and refuses either as a primary.
SECOND_SOURCES = tuple(SECOND_FIELDS)
PRIMARY_SOURCES = ("github-release", "pypi", "pulumi-releases", "helm-releases")
# The words whose source is read at an address the row writes out, minus the one that is a
# GitHub release: the hosts of those addresses are the download hosts rule 3 keeps, and
# `github-release` is left to the release-asset half that already owns github.com.
URL_SOURCES = ("pypi", "pulumi-releases", "helm-releases")
DIGEST = re.compile(r"[0-9a-f]{64}")
# The four fields a row writes a member in, one per side of each shape: the member taken out of
# the primary's archive, and the one taken out of the second source's, whichever word that
# source is written in.
MEMBER_FIELDS = ("primary_member", "mirror_member", "npm_member", "second_member")
# A version as this gate reads one inside a member: a dotted run of digits, 1.2, 0.13.5 or
# 2026.8.12. What that shape can and cannot see is stated with rule 1 in the header.
VERSION_TOKEN = re.compile(r"\d+(?:\.\d+)+")
# The suffix of a row that is the arm64 build of the row named without it (rule 2).
ARM64_SUFFIX = "-aarch64"


def one_of(words: tuple[str, ...]) -> str:
    """`a, b and c`: a list of words a refusal ends on, in the order the helper reads them."""
    return " and ".join(filter(None, (", ".join(words[:-1]), words[-1])))


# The npm registry, which is CI_TOOLS_NPM_BASE's default in the helper: this gate compares a URL
# in the tree with the URL a job reads when no seam is set.
NPM_BASE = "https://registry.npmjs.org"

# A `no_second_source` entry: the one way a URL with no second source anywhere is allowed.
NO_SECOND_SOURCE = "no_second_source"
ENTRY_FIELDS = ("url", "digest", "pinned_in", "why")
# The repository the bun rows cover although no row of them writes its URL: `oven-sh/setup-bun`
# fetches that release asset, so every bun row's `primary` is empty and its second source is
# npm. A row contributes the repository of the URLs it writes, and these rows write none, so
# without this the covered-repository rule below would read Bun as covered by nothing and let an
# entry decline an asset that has npm behind it.
BUN_REPOSITORY = "oven-sh/bun"
# What a rule 3 refusal ends with, per kind of address and per reason it is refused. None of
# them depends on the URL found, so each is written once here rather than rebuilt at every
# match. The two built remedies differ in their last clause alone: an entry declines one GitHub
# release-asset address, so advising an entry for a built npm URL is advice the entry shape rule
# then refuses.
ASSET_REMEDY = (
    f"Add a row naming its second source and fetch it with {HELPER}, or, where those bytes are "
    f"published nowhere but there, a {NO_SECOND_SOURCE} entry carrying {', '.join(ENTRY_FIELDS)}."
)
ASSET_BUILT_REMEDY = (
    f"Read the address from the row with {HELPER} instead, or, where those bytes have no second "
    f"source, write this URL's text verbatim as a {NO_SECOND_SOURCE} entry's url."
)
NPM_REMEDY = f"Add the row, or fetch it with {HELPER}."
NPM_BUILT_REMEDY = (
    f"Read the address from the row with {HELPER} instead. No {NO_SECOND_SOURCE} entry can "
    f"decline this address: an entry takes a GitHub release-asset URL and nothing else."
)
DOWNLOAD_REMEDY = (
    f"Read the address from the row with {HELPER}, or add a row naming this address and its "
    f"second source."
)
# A built address on a download host stands where a built npm one does: an entry declines a
# GitHub release-asset URL and nothing else, so it can decline neither.
DOWNLOAD_BUILT_REMEDY = NPM_BUILT_REMEDY
# The middle clause of an unnamed-address refusal, per kind: what the rule is for, said before
# the remedy. A release asset and an npm package read the same one, because the class is the
# same; a download host is a service a row already reads a tool from, and its clause names the
# row's address that put that host in the set, which is the one part of it the match decides.
ASSET_REASON = (
    "A tool CI installs from a release asset has a second source, and a fetch nothing names "
    "has none."
)
DOWNLOAD_REASON = (
    "That host is named by {named_by}, and a tool CI installs from a service a row names is "
    "fetched at the row's own address, so a fetch nothing names has no second source."
)
# A reason that is one of these, or shorter than this, says nothing a reader could act on. The
# bound is stated in the refusal, so the writer is told what the gate wants rather than guessing.
REASON_PLACEHOLDERS = {"todo", "tbd", "n/a", "na", "none", "-", "--", "unknown", "?", "fixme"}
REASON_MINIMUM = 40
# A file whose name holds this feeds URLs to a gate as fixtures; rule 3 reads none of them.
TEST_FILE = ".test."


class Found(NamedTuple):
    """One address rule 3 read in a file: where it starts, the URL as written, what it names,
    the repository it names where it names one, and the three fragments its refusal is built
    from — the reason the rule gives, the remedy where no row names the address, and the remedy
    where the job builds it. The offset comes first because the refusals are sorted back into
    the order a reader meets them in the file."""

    offset: int
    url: str
    what: str
    repository: str | None
    reason: str
    remedy: str
    built_remedy: str


ARG_JJ_TOOL = re.compile(r"^ARG\s+JJ_TOOL=(\S+)\s*$")
ARG_JJ_SHA256 = re.compile(r"^ARG\s+JJ_SHA256=(\S+)\s*$")
ARG_WATCHMAN_TOOL = re.compile(r"^ARG\s+WATCHMAN_TOOL=(\S+)\s*$")
ARG_WATCHMAN_SHA256 = re.compile(r"^ARG\s+WATCHMAN_SHA256=(\S+)\s*$")
ARG_UV_VERSION = re.compile(r"^ARG\s+UV_VERSION=(\S+)\s*$")
ARG_UV_SHA256 = re.compile(r"^ARG\s+UV_SHA256=(\S+)\s*$")
ARG_GH_TOOL = re.compile(r"^ARG\s+GH_TOOL=(\S+)\s*$")
ARG_GH_SHA256 = re.compile(r"^ARG\s+GH_SHA256=(\S+)\s*$")
ARG_BAZELISK_VERSION = re.compile(r"^ARG\s+BAZELISK_VERSION=(\S+)\s*$")
ARG_BAZELISK_SHA256 = re.compile(r"^ARG\s+BAZELISK_SHA256=(\S+)\s*$")
ARG_BAZEL_VERSION = re.compile(r"^ARG\s+BAZEL_VERSION=(\S+)\s*$")
ARG_BAZEL_SHA256 = re.compile(r"^ARG\s+BAZEL_SHA256=(\S+)\s*$")
# Any `ARG <name>=<value>` line, for the line of a Dockerfile that holds a declined URL's digest.
ARG_LINE = re.compile(r"^ARG\s+(\w+)=(\S+)\s*$")
# The Go constant the live programs pin the docker provider plugin at, read as the Dockerfile's
# ARGs are: one line, one value, and the last one the file declares.
DOCKER_PLUGIN_VERSION = re.compile(r'^const\s+DockerPluginVersion\s*=\s*"([^"]*)"\s*$')
# The helm command and version render-nats.sh runs, read the same way: the value of the last
# `HELM=` line, the command's package path and its `@v<version>`, whichever major version that
# path names.
HELM_MODULE = re.compile(r"""^HELM=["']?(helm\.sh/helm/v\d+/cmd/helm@v[^\s"']+)["']?\s*$""")
# The promtool version and archive digest test-rules.sh pins, read the same way: the value of the
# last `PROMTOOL_VERSION=` line, and of the last `PROMTOOL_SHA256=` line.
PROMTOOL_VERSION = re.compile(r"""^PROMTOOL_VERSION=["']?([^\s"']+)["']?\s*$""")
PROMTOOL_SHA256 = re.compile(r"""^PROMTOOL_SHA256=["']?([^\s"']+)["']?\s*$""")
# A URL ends at whitespace or at a quote of any of the three kinds a YAML or a shell line uses.
# GitHub serves one release asset at many addresses, and a rule that compares text reaches only
# the ones it spells out. Every form below was measured against github.com on 2026-11-09 with
# `curl -sS -I`, and each answered with the asset or a redirect to it.
#
# THE HOST IS READ WITHOUT REGARD TO CASE, because a URL's host is case-insensitive:
# `https://GitHub.com/…` answered 302 with the asset. A trailing dot (`github.com.`, 301 to the
# canonical form) and an explicit port (`github.com:443`, 302; `http://github.com:80`, 301) are
# the same host written two other ways, so both are read too, as is the `www.` prefix.
#
# THE SCHEME IS OPTIONAL AND READ WITHOUT REGARD TO CASE, AND USERINFO IS READ: a scheme is
# case-insensitive, so `HTTPS://…` is the same address; `curl` and `wget` are given a bare
# `github.com/…` and supply the scheme themselves; and `https://user@github.com/…` carries a
# credential this server ignores. Each of the three fetches the asset, so each is one spelling
# of one install.
#
# WHICH IS WHY THE START OF A MATCH IS GUARDED. An optional scheme would otherwise read any
# host whose text ENDS in github.com: `https://notgithub.com/<o>/<r>/releases/download/…` is a
# third party's address and no row of this manifest has anything to say about it. So a match
# begins at the scheme, or at a position no host character precedes — no letter, digit, `_`,
# `.`, `-`, `/` or `@`.
# `https://evil.example/github.com/<o>/<r>/releases/download/…` is NOT read either, by the `/`
# in that class, and that is a decision rather than a leftover: those bytes come from
# evil.example, the class this rule closes is the release assets github.com serves, and reading
# that address would name a repository of a host that has none. A third party that lays
# GitHub's path under its own host is a rule about hosts, which this is not.
#
# AN ACTIONS EXPRESSION IS READ AS A PIECE OF PATH, because `${{ inputs.repo }}` holds spaces
# and a job writes it where <owner>/<repo> stands, so no element class can match it. Such a URL
# holds a `$` and is refused as an address the job builds, which is the refusal that sends its
# writer to the row; what the expression stands for cannot be known here.
#
# THE PATH IS COMPARED AS TEXT. github.com reads `releases`, `download` and the tag with case:
# `/RELEASES/download/`, `/releases/DOWNLOAD/` and an upper-case tag each answered 404, so a rule
# that read the whole address without regard to case would refuse an address GitHub does not
# answer. The owner and the repository are the exception, which github.com reads in any case;
# they are compared casefolded wherever two repositories are compared, below. Two paths are
# read: the tag's own, and the `latest` permalink GitHub documents.
#
# AND THE API SERVES THE SAME BYTES at /repos/<owner>/<repo>/releases/assets/<id>, which answered
# 302 to the asset under `Accept: application/octet-stream`, so that address is read as well.
# Its host carries the owner one path element later than github.com's does, so it is a pattern
# of its own rather than another branch of the first.
#
# WHAT IS NOT READ, and why each one is out rather than in. The list is of the spellings that
# were measured, not of every spelling: a text comparison cannot hold every way a server or a
# client normalises an address, and this gate guards against an install somebody forgot to name,
# not one written to slip past it. Four spellings of the same path are invisible to these
# patterns because of the patterns' own shape: an extra slash before the owner or after it
# leaves a path element empty, which PATH_ELEMENT cannot match; an extra slash after `releases`
# puts `/download` where `download` must stand; and a `/.` segment takes the owner's place, so
# `/releases/download/` then falls in the wrong element. `%64ownload` for `download`,
# `https:/` or `https:///` for `https://`, and a `user@` before a host written with no scheme
# are out for the same reason, and each fetches the asset. The suite drives the four.
# An extra slash after `download` is NOT one of them: the trailing `[^\s"'`]*` swallows it, so
# the rule reads that URL and refuses it, and the suite drives it.
# github.com answered 302 with the asset to each of the four, read between two readings of the
# canonical address and counted only where both answered 302 — a release asset answering 504 in
# an outage and one answering 504 because GitHub does not serve that shape look alike, and that
# control is what tells them apart. Whether it serves the after-`download` shape is not stated
# here, because it decides nothing: that shape is read whatever the server answers, and a
# reading of the world cannot settle a question about the text.
# Closing the four would mean normalising a path — percent-encoding and dot segments included —
# which is not a class a text comparison can close. Nor is any other host that can serve the
# bytes, the `release-assets.githubusercontent.com` address these redirects land on among them.
URL_START = r"(?:(?i:https?)://(?:[^/\s\"'`@]*@)?|(?<![\w.\-/@]))"
GITHUB_HOST = r"(?i:(?:www\.)?github\.com)\.?(?::(?:80|443))?"
# One element of a path: anything up to the next `/`, or an Actions expression, which is one
# element's worth of path however many spaces and slashes it holds.
PATH_ELEMENT = r"(?:\$\{\{[^{}]*\}\}|[^/\s\"'`])+"
# <owner>/<repo>, read as one group: every rule that uses it compares the pair. One expression
# standing for the pair is the second branch — a job writing `${{ inputs.repo }}` there writes
# the owner and the repository in one piece of path.
REPOSITORY = "(?P<repository>" + PATH_ELEMENT + "/" + PATH_ELEMENT + r"|\$\{\{[^{}]*\}\})"
ASSET_URL = re.compile(
    URL_START + GITHUB_HOST + "/" + REPOSITORY
    + r"/releases/(?:download|latest/download)/[^\s\"'`]*"
)
API_ASSET_URL = re.compile(
    URL_START + r"(?i:api\.github\.com)\.?(?::(?:80|443))?"
    + "/repos/" + REPOSITORY + r"/releases/assets/[0-9]+"
)
ASSET_PATTERNS = (ASSET_URL, API_ASSET_URL)
NPM_URL = re.compile(r"(?:https://)?registry\.npmjs\.org/(?P<rest>[^\s\"'`]+)")

problems: list[str] = []


def asset_at(url: str) -> re.Match[str] | None:
    """The release-asset address this text begins with, read by either pattern, or None."""
    for pattern in ASSET_PATTERNS:
        match = pattern.match(url)
        if match:
            return match
    return None


def asset_whole(url: str) -> re.Match[str] | None:
    """The same, where the whole text is one address and nothing more."""
    for pattern in ASSET_PATTERNS:
        match = pattern.fullmatch(url)
        if match:
            return match
    return None


def one_line(value: object) -> str:
    """A value quoted into a message cannot carry newlines: a block scalar in a workflow would
    otherwise reach the Actions log as its own `::stop-commands::` line."""
    return " ".join(str(value).split())


def fatal(message: str) -> None:
    """Nothing downstream can be judged without the rows, so stop here."""
    print(f"::error file={CI_TOOLS}::{message}", file=sys.stderr)
    raise SystemExit(1)


def read_text(path: Path) -> str | None:
    """A file's text, or None where it is not a file or is not decodable as UTF-8. A pin file a
    rule reads may be missing, and that is refused in words of its own rather than as a crash."""
    if not path.is_file():
        return None
    try:
        return path.read_bytes().decode("utf-8")
    except UnicodeDecodeError:
        return None


def line_at(text: str, offset: int) -> int:
    return text.count("\n", 0, offset) + 1


def verdict(summary: str) -> None:
    """Prints the problems this run found, and its own summary line."""
    for problem in problems:
        print(problem, file=sys.stderr)
    if problems:
        print(
            f"::error::{len(problems)} problem(s) between {CI_TOOLS} and the tools CI installs",
            file=sys.stderr,
        )
        raise SystemExit(1)
    print(summary)
    raise SystemExit(0)


# ---------------------------------------------------------------- the rows
if not CI_TOOLS.is_file():
    fatal(
        f"{CI_TOOLS} is missing: it is the one place that says which version of a tool a job "
        f"installs, which digest both of its sources are checked against, and where its second "
        f"source is"
    )
try:
    document = yaml.load(CI_TOOLS.read_text(), Loader=LineLoader)
except yaml.YAMLError as error:
    fatal(f"{CI_TOOLS} is not valid YAML: {one_line(error)}")
if not isinstance(document, dict):
    fatal(f"{CI_TOOLS} is not a mapping of `registry:` and `tools:`")
registry = document.get("registry")
if not isinstance(registry, str) or not registry.strip():
    fatal(
        f"{CI_TOOLS}:{key_line(document, 'registry')}: this file names no registry:, and every "
        f"ghcr-mirror row's copy lives in that package"
    )
registry = registry.strip()
rows = document.get("tools")
if not isinstance(rows, list) or not rows:
    fatal(f"{CI_TOOLS}:{key_line(document, 'tools')}: tools is empty, so nothing is checked")

# ------------------------------------------------- the declines, read for their shape alone
# The rest of an entry's rules need the rows' repositories and the text of every file rule 3
# reads, so they are applied in rule 3's own section below. Shape is read here, because an entry
# the gate cannot read at all allows nothing and is refused once rather than rule by rule.
# Each entry is kept with the <owner>/<repo> its url names, read by the pattern that matched it
# here: the section below needs that pair and the url has been read once already.
declines: list[tuple[Mapping, str]] = []
entries = document.get(NO_SECOND_SOURCE)
if entries is None:
    entries = []
if not isinstance(entries, list):
    fatal(
        f"{CI_TOOLS}:{key_line(document, NO_SECOND_SOURCE)}: {NO_SECOND_SOURCE} is not a list of "
        f"entries, each carrying {', '.join(ENTRY_FIELDS)}"
    )
declared_urls: dict[str, int] = {}
for entry in entries:
    line = line_of(entry) or key_line(document, NO_SECOND_SOURCE)
    if not isinstance(entry, dict):
        problems.append(
            f"{CI_TOOLS}:{line}: this {NO_SECOND_SOURCE} entry is not a mapping of "
            f"{', '.join(ENTRY_FIELDS)}"
        )
        continue
    missing = [field for field in ENTRY_FIELDS if not str(entry.get(field) or "").strip()]
    if missing:
        problems.append(
            f"{CI_TOOLS}:{line}: this {NO_SECOND_SOURCE} entry carries no "
            f"{', '.join(missing)}, and an entry carries {', '.join(ENTRY_FIELDS)}: the URL it "
            f"declines, the digest its bytes are pinned at, the file that pins them, and why "
            f"there is no second source."
        )
        continue
    url = str(entry["url"]).strip()
    url_match = asset_whole(url)
    if not url_match:
        problems.append(
            f"{CI_TOOLS}:{key_line(entry, 'url')}: this {NO_SECOND_SOURCE} entry's url is "
            f"{one_line(url)}, which is not a GitHub release-asset address. An entry declines "
            f"one such URL, written exactly as the file that fetches it writes it."
        )
        continue
    earlier = declared_urls.get(url)
    if earlier is not None:
        problems.append(
            f"{CI_TOOLS}:{key_line(entry, 'url')}: this URL is also declined by the "
            f"{NO_SECOND_SOURCE} entry on line {earlier}, and two entries for one URL carry two "
            f"reasons a reader must choose between. Keep one."
        )
        continue
    declared_urls[url] = key_line(entry, "url")
    declines.append((entry, url_match.group("repository")))

# ---------------------------------------------------------------- rule 1: shape
readable: list[Mapping] = []  # the rows the rules below can read
names: dict[str, int] = {}
for row in rows:
    line = line_of(row) or key_line(document, "tools")
    if not isinstance(row, dict):
        problems.append(
            f"{CI_TOOLS}:{line}: this row is not a mapping of {', '.join(COMMON_FIELDS)}"
        )
        continue
    name = row.get("name")
    if not isinstance(name, str) or not name.strip():
        problems.append(
            f"{CI_TOOLS}:{key_line(row, 'name')}: this row has no name, and a row's name is what "
            f"a call site, every log line and every refusal says"
        )
        continue
    name = name.strip()
    earlier = names.get(name)
    if earlier is not None:
        problems.append(
            f"{CI_TOOLS}:{line}: {name} is also the name of the row on line {earlier}, and a call "
            f"site naming it would read one of the two. Give one of them another name."
        )
        continue
    names[name] = line

    second = row.get("second_source")
    if second not in SECOND_SOURCES:
        problems.append(
            f"{CI_TOOLS}:{key_line(row, 'second_source')}: the {name} row's second_source is "
            f"{one_line(second)}, and {HELPER} serves {one_of(SECOND_SOURCES)}."
        )
        continue
    primary_source = row.get("primary_source")
    if primary_source not in PRIMARY_SOURCES:
        problems.append(
            f"{CI_TOOLS}:{key_line(row, 'primary_source')}: the {name} row's primary_source is "
            f"{one_line(primary_source)}, and {HELPER} reads {one_of(PRIMARY_SOURCES)} as a "
            f"primary. A copy this repository fills and a package upstream publishes beside its "
            f"own release are no origin of the bytes, so ghcr-mirror and npm are written on the "
            f"second side alone."
        )
        continue
    wanted = COMMON_FIELDS + SECOND_FIELDS[second]
    missing = [field for field in wanted if field not in row]
    if missing:
        problems.append(
            f"{CI_TOOLS}:{line}: the {name} row carries no {', '.join(missing)}, and a "
            f"{second} row carries {', '.join(wanted)}."
        )
        continue
    empty = [
        field
        for field in wanted
        if field not in MAY_BE_EMPTY and not str(row.get(field) or "").strip()
    ]
    if empty:
        problems.append(
            f"{CI_TOOLS}:{line}: the {name} row leaves {', '.join(empty)} empty, and a reader of "
            f"this row cannot install the tool without it."
        )
        continue

    digest = str(row["digest"]).strip()
    if not DIGEST.fullmatch(digest):
        problems.append(
            f"{CI_TOOLS}:{key_line(row, 'digest')}: the {name} row's digest is "
            f"{one_line(digest)}, which is not 64 lower-case hex characters. Write it bare, with "
            f"no sha256: prefix: the one literal goes into a sha256sum line and into a ghcr blob "
            f"URL alike."
        )
        continue

    primary_digest = str(row.get("primary_digest") or "").strip()
    primary_digest_of = str(row.get("primary_digest_of") or "").strip()
    primary_member = str(row.get("primary_member") or "").strip()
    if primary_digest and not DIGEST.fullmatch(primary_digest):
        problems.append(
            f"{CI_TOOLS}:{key_line(row, 'primary_digest')}: the {name} row's primary_digest is "
            f"{one_line(primary_digest)}, which is not 64 lower-case hex characters. Write it "
            f"bare, with no sha256: prefix, as this row's digest is written: the one literal is "
            f"what the bytes the primary serves are held to."
        )
        continue
    if primary_member and not primary_digest:
        problems.append(
            f"{CI_TOOLS}:{key_line(row, 'primary_member')}: the {name} row takes "
            f"{one_line(primary_member)} out of the primary's archive and carries no "
            f"primary_digest, so nothing holds the archive that member came out of. A row whose "
            f"digest is of a member carries the digest of the bytes the primary serves beside it."
        )
        continue
    if primary_digest and not primary_digest_of:
        problems.append(
            f"{CI_TOOLS}:{key_line(row, 'primary_digest')}: the {name} row carries a "
            f"primary_digest and no primary_digest_of, so nothing says which bytes that digest "
            f"is of. A digest that does not say what it is of is how an archive comes to be "
            f"checked against a binary and called equal."
        )
        continue

    version = str(row["version"]).strip()
    for field in ("primary", "mirror_from", "second_url"):
        url = str(row.get(field) or "").strip()
        if url and version not in url:
            problems.append(
                f"{CI_TOOLS}:{key_line(row, field)}: the {name} row's {field} is {one_line(url)} "
                f"and this row's version is {version}, which that URL does not hold. A row whose "
                f"version and URL disagree installs one version and pins another."
            )
    # And a member that holds a version holds this row's. The rule above moves every URL of a
    # row with its version; a member is the path inside what one of those URLs served, so a
    # member left behind names a path the new archive does not hold.
    # A version the row's own version holds is this row's: the jj row's version carries a
    # suffix its member would not, so the tokens of the version are what a member is read
    # against.
    own = {version, *VERSION_TOKEN.findall(version)}
    for field in MEMBER_FIELDS:
        member = str(row.get(field) or "").strip()
        other = next((held for held in VERSION_TOKEN.findall(member) if held not in own), None)
        if other is None:
            continue
        problems.append(
            f"{CI_TOOLS}:{key_line(row, field)}: the {name} row's {field} is {one_line(member)}, "
            f"which holds the version {other}, and this row's version is {version}. A member is "
            f"the path inside what this row's address served, so a member at another version is "
            f"a path that archive does not hold: move this member to {version}, or the row to "
            f"the version its member holds."
        )
    readable.append(row)

# ---------------------------------------------------------------- rule 2: the pins
bun_pin = ""
if BUN_PIN.is_file():
    bun_pin = BUN_PIN.read_text().strip()
else:
    problems.append(
        f"{BUN_PIN}:1: this file is missing, and every bun row of {CI_TOOLS} carries the version "
        f"it pins"
    )
worker_text = read_text(WORKER_DOCKERFILE)
if worker_text is None:
    problems.append(
        f"{WORKER_DOCKERFILE}:1: this file is missing or is not readable as text, and the jj, "
        f"uv, bazelisk and bazel rows of {CI_TOOLS} carry the versions its ARG JJ_TOOL, "
        f"ARG UV_VERSION, ARG BAZELISK_VERSION and ARG BAZEL_VERSION pin"
    )
pulumitest_text = read_text(PULUMITEST)
if pulumitest_text is None:
    problems.append(
        f"{PULUMITEST}:1: this file is missing or is not readable as text, and the "
        f"pulumi-docker row of {CI_TOOLS} carries the version its const DockerPluginVersion pins"
    )


def last_arg(pattern: re.Pattern[str], text: str) -> str:
    """The value the last line of <text> matching <pattern> captures: the last
    `ARG <name>=<value>` the Dockerfile declares, the last `const DockerPluginVersion` the Go
    file does, the last `HELM=` line render-nats.sh does, or the last `PROMTOOL_VERSION=` or
    `PROMTOOL_SHA256=` line test-rules.sh does. A later bare `ARG <name>`
    re-declares the build argument in another stage and carries no value, so it is no match of
    these patterns."""
    found = ""
    for line in text.splitlines():
        match = pattern.match(line)
        if match:
            found = match.group(1)
    return found


def is_dockerfile(path: Path) -> bool:
    """Whether <path> is named as Docker names a build file: `<x>.Dockerfile`, `Dockerfile.<x>` or
    plain `Dockerfile`, the three forms this repository's Dockerfiles take."""
    name = path.name
    return name == "Dockerfile" or name.startswith("Dockerfile.") or name.endswith(".Dockerfile")


jj_tool = jj_sha256 = uv_version = uv_sha256 = ""
bazelisk_version = bazelisk_sha256 = bazel_version = bazel_sha256 = ""
if worker_text is not None:
    jj_tool = last_arg(ARG_JJ_TOOL, worker_text)
    jj_sha256 = last_arg(ARG_JJ_SHA256, worker_text)
    uv_version = last_arg(ARG_UV_VERSION, worker_text)
    uv_sha256 = last_arg(ARG_UV_SHA256, worker_text)
    bazelisk_version = last_arg(ARG_BAZELISK_VERSION, worker_text)
    bazelisk_sha256 = last_arg(ARG_BAZELISK_SHA256, worker_text)
    bazel_version = last_arg(ARG_BAZEL_VERSION, worker_text)
    bazel_sha256 = last_arg(ARG_BAZEL_SHA256, worker_text)
    for declared, name in (
        (jj_tool, "ARG JJ_TOOL"),
        (uv_version, "ARG UV_VERSION"),
        (uv_sha256, "ARG UV_SHA256"),
        (bazelisk_version, "ARG BAZELISK_VERSION"),
        (bazelisk_sha256, "ARG BAZELISK_SHA256"),
        (bazel_version, "ARG BAZEL_VERSION"),
        (bazel_sha256, "ARG BAZEL_SHA256"),
    ):
        if not declared:
            problems.append(
                f"{WORKER_DOCKERFILE}:1: this file declares no {name}=<value>, and a row of "
                f"{CI_TOOLS} carries what it pins"
            )

# The Go constant is read the way those ARGs are: the last line of the file that declares it.
docker_plugin_version = ""
if pulumitest_text is not None:
    docker_plugin_version = last_arg(DOCKER_PLUGIN_VERSION, pulumitest_text)
    if not docker_plugin_version:
        problems.append(
            f'{PULUMITEST}:1: this file declares no const DockerPluginVersion = "<version>", '
            f"and the pulumi-docker row of {CI_TOOLS} carries what it pins"
        )

# The rows by name, which the -aarch64 clause below reads the base row of. A name two rows share
# is refused by rule 1, and the first of them is the one kept here.
rows_by_name: dict[str, dict] = {}
for row in readable:
    rows_by_name.setdefault(str(row["name"]).strip(), row)

if MODEL_TOOLS.is_dir() or any(
    name.removesuffix("-aarch64") in {"quint", "quint-evaluator", "apalache"} for name in rows_by_name
):
    pairing = subprocess.run(
        ["bash", "-c", 'source "$1" && ci_tools_check_quint_pairing "$2"', "ci-tools", HELPER, str(CI_TOOLS)],
        capture_output=True, text=True,
    )
    if pairing.returncode:
        problems.append(f"{CI_TOOLS}:1: cannot check the Quint release pairing: {pairing.stderr.strip()}")
    else:
        for entry in pairing.stdout.splitlines():
            name, field, message = entry.split("\t", 2)
            line = key_line(rows_by_name.get(name), field) or key_line(document, "tools")
            problems.append(f"{CI_TOOLS}:{line}: {message}")

# render-nats.sh is read only where a helm row exists: a tree that holds no helm row holds no
# version that file decides, so nothing here depends on it.
helm_module = helm_version = ""
if "helm" in rows_by_name:
    render_nats_text = read_text(RENDER_NATS)
    if render_nats_text is None:
        problems.append(
            f"{RENDER_NATS}:1: this file is missing or is not readable as text, and the helm row "
            f"of {CI_TOOLS} carries the version its HELM= line pins"
        )
    else:
        helm_module = last_arg(HELM_MODULE, render_nats_text)
        helm_version = helm_module.rpartition("@v")[2]
        if not helm_module:
            problems.append(
                f"{RENDER_NATS}:1: this file declares no "
                f"HELM=helm.sh/helm/v<major>/cmd/helm@v<version> line, and the helm row of "
                f"{CI_TOOLS} carries what it pins"
            )

# test-rules.sh is read only where a promtool row exists, for the reason render-nats.sh is.
promtool_version = promtool_sha256 = ""
if "promtool" in rows_by_name:
    test_rules_text = read_text(TEST_RULES)
    if test_rules_text is None:
        problems.append(
            f"{TEST_RULES}:1: this file is missing or is not readable as text, and the promtool "
            f"row of {CI_TOOLS} carries the version and digest its PROMTOOL_VERSION= and "
            f"PROMTOOL_SHA256= lines pin"
        )
    else:
        promtool_version = last_arg(PROMTOOL_VERSION, test_rules_text)
        promtool_sha256 = last_arg(PROMTOOL_SHA256, test_rules_text)
        for declared, line in (
            (promtool_version, "PROMTOOL_VERSION=<version>"),
            (promtool_sha256, "PROMTOOL_SHA256=<sha256>"),
        ):
            if not declared:
                problems.append(
                    f"{TEST_RULES}:1: this file declares no {line} line, and the promtool row of "
                    f"{CI_TOOLS} carries what it pins"
                )

# .bazelversion is read where a bazel row exists or the file does: setup-bazel needs both pins
# and refuses a mismatch before installing anything.
bazel_pin = ""
if "bazel" in rows_by_name or BAZEL_PIN.exists():
    bazel_text = read_text(BAZEL_PIN)
    if bazel_text is None:
        problems.append(
            f"{BAZEL_PIN}:1: this file is missing or is not readable as text, and the bazel row "
            f"of {CI_TOOLS} carries the version it pins"
        )
    elif not bazel_text.strip():
        problems.append(
            f"{BAZEL_PIN}:1: this file pins no Bazel version, and the bazel row of {CI_TOOLS} "
            f"carries the version it pins"
        )
    elif "bazel" not in rows_by_name:
        problems.append(
            f"{BAZEL_PIN}:1: this file pins Bazel {one_line(bazel_text)} and {CI_TOOLS} holds no "
            f"bazel row, so .github/actions/setup-bazel cannot install it: add the bazel row "
            f"and its bazel-aarch64 row at that version"
        )
    else:
        bazel_pin = bazel_text.strip()

# The gh ARGs are read only where a gh row exists: a tree that holds no gh row holds no version
# they decide, so nothing here depends on them.
gh_tool = gh_sha256 = ""
if "gh" in rows_by_name and worker_text is not None:
    gh_tool = last_arg(ARG_GH_TOOL, worker_text)
    gh_sha256 = last_arg(ARG_GH_SHA256, worker_text)
    for declared, name in ((gh_tool, "ARG GH_TOOL"), (gh_sha256, "ARG GH_SHA256")):
        if not declared:
            problems.append(
                f"{WORKER_DOCKERFILE}:1: this file declares no {name}=<value>, and the gh row of "
                f"{CI_TOOLS} carries what it pins"
            )

# The watchman ARGs are read only where a watchman row exists, as render-nats.sh is read only
# where a helm row does: a tree that holds no watchman row holds nothing those ARGs decide.
watchman_tool = watchman_sha256 = ""
if "watchman" in rows_by_name and worker_text is not None:
    watchman_tool = last_arg(ARG_WATCHMAN_TOOL, worker_text)
    watchman_sha256 = last_arg(ARG_WATCHMAN_SHA256, worker_text)
    for declared, name in ((watchman_tool, "ARG WATCHMAN_TOOL"), (watchman_sha256, "ARG WATCHMAN_SHA256")):
        if not declared:
            problems.append(
                f"{WORKER_DOCKERFILE}:1: this file declares no {name}=<value>, and the watchman row "
                f"of {CI_TOOLS} carries what it pins"
            )

for row in readable:
    name = str(row["name"]).strip()
    version = str(row["version"]).strip()
    digest = str(row["digest"]).strip()
    if name.startswith("bun-") and bun_pin and version != bun_pin:
        problems.append(
            f"{CI_TOOLS}:{key_line(row, 'version')}: the {name} row's version is {version} and "
            f"{BUN_PIN} pins {bun_pin}. Every job installs the version that file pins, so this "
            f"row pins the digest of a Bun no job runs. Raising Bun takes two commits, unlike "
            f"raising any other tool here: the new oven/bun row of {CI_IMAGES} first, then "
            f"{BUN_PIN}, the ARG BUN_VERSION default of {WORKER_DOCKERFILE} and every FROM on "
            f"the row it leaves, and the three bun-* rows of this file move in that second "
            f"commit, with {BUN_PIN}. No call site moves, because a call site names a row "
            f"rather than a version; that is also why a second row of this tool would have no "
            f"name one could use."
        )
    if name == "jj" and jj_tool:
        wanted = jj_tool.rpartition("@")[2]
        if version != wanted:
            problems.append(
                f"{CI_TOOLS}:{key_line(row, 'version')}: the jj row's version is {version} and "
                f"{WORKER_DOCKERFILE} pins ARG JJ_TOOL={jj_tool}, whose version is {wanted}. "
                f".github/actions/install-jj installs this row and the worker image installs the "
                f"ARG's, and they are one tool."
            )
    if name == "jj" and jj_sha256:
        primary_digest = str(row.get("primary_digest") or "").strip()
        if primary_digest != jj_sha256:
            problems.append(
                f"{CI_TOOLS}:{key_line(row, 'primary_digest')}: the jj row's primary_digest is "
                f"{one_line(primary_digest) or 'empty'} and {WORKER_DOCKERFILE} pins "
                f"ARG JJ_SHA256={jj_sha256}. Both are the digest of the release tarball the jj "
                f"binary is taken out of, so one of the two admits bytes the other refuses: move "
                f"this row's primary_digest to the ARG's value, or the ARG to the row's."
            )
    if name == "watchman" and watchman_tool:
        wanted = watchman_tool.rpartition("@")[2]
        if version != wanted:
            problems.append(
                f"{CI_TOOLS}:{key_line(row, 'version')}: the watchman row's version is {version} "
                f"and {WORKER_DOCKERFILE} pins ARG WATCHMAN_TOOL={watchman_tool}, whose version is "
                f"{wanted}. Tests run this row's watchman and the worker image installs the ARG's, "
                f"and they are one tool: move this row and the watchman-aarch64 row to the ARG's "
                f"version, or the ARG to the row's."
            )
    if name == "watchman" and watchman_sha256:
        primary_digest = str(row.get("primary_digest") or "").strip()
        if primary_digest != watchman_sha256:
            problems.append(
                f"{CI_TOOLS}:{key_line(row, 'primary_digest')}: the watchman row's primary_digest "
                f"is {one_line(primary_digest) or 'empty'} and {WORKER_DOCKERFILE} pins "
                f"ARG WATCHMAN_SHA256={watchman_sha256}. Both are the digest of the release zip the "
                f"watchman binary is taken out of, so one of the two admits bytes the other "
                f"refuses: move this row's primary_digest to the ARG's value, or the ARG to the "
                f"row's."
            )
    if name == "uv" and uv_version and version != uv_version:
        problems.append(
            f"{CI_TOOLS}:{key_line(row, 'version')}: the uv row's version is {version} and "
            f"{WORKER_DOCKERFILE} pins ARG UV_VERSION={uv_version}. The image's own toolchain "
            f"stage builds uv from that ARG and .github/actions/install-uv installs this row, "
            f"and they are one tool: move this row to the ARG's version, or the ARG to the "
            f"row's."
        )
    if name == "uv" and uv_sha256:
        primary_digest = str(row.get("primary_digest") or "").strip()
        if primary_digest != uv_sha256:
            problems.append(
                f"{CI_TOOLS}:{key_line(row, 'primary_digest')}: the uv row's primary_digest is "
                f"{one_line(primary_digest) or 'empty'} and {WORKER_DOCKERFILE} pins "
                f"ARG UV_SHA256={uv_sha256}. Both are the digest of the tarball that release "
                f"serves, so one of the two admits bytes the other refuses: move this row's "
                f"primary_digest to the ARG's value, or the ARG to the row's."
            )
    if name == "gh" and gh_tool:
        wanted = gh_tool.rpartition("@")[2]
        if version != wanted:
            problems.append(
                f"{CI_TOOLS}:{key_line(row, 'version')}: the gh row's version is {version} and "
                f"{WORKER_DOCKERFILE} pins ARG GH_TOOL={gh_tool}, whose version is {wanted}. "
                f"The worker image installs the ARG's gh and the tests that run gh as a declared "
                f"tool install this row's, and they are one tool: move this row to the ARG's "
                f"version, or the ARG to the row's."
            )
    if name == "gh" and gh_sha256:
        primary_digest = str(row.get("primary_digest") or "").strip()
        if primary_digest != gh_sha256:
            problems.append(
                f"{CI_TOOLS}:{key_line(row, 'primary_digest')}: the gh row's primary_digest is "
                f"{one_line(primary_digest) or 'empty'} and {WORKER_DOCKERFILE} pins "
                f"ARG GH_SHA256={gh_sha256}. Both are the digest of the release tarball the gh "
                f"binary is taken out of, so one of the two admits bytes the other refuses: move "
                f"this row's primary_digest to the ARG's value, or the ARG to the row's."
            )
    if name == "pulumi-docker" and docker_plugin_version and version != docker_plugin_version:
        problems.append(
            f"{CI_TOOLS}:{key_line(row, 'version')}: the pulumi-docker row's version is "
            f"{version} and {PULUMITEST} pins "
            f'const DockerPluginVersion = "{docker_plugin_version}". The envoy-infra live tests '
            f"install the plugin this row names at the version that constant holds: move this "
            f"row to the constant's version, or the constant to the row's."
        )
    if name == "helm" and helm_version and version != helm_version:
        problems.append(
            f"{CI_TOOLS}:{key_line(row, 'version')}: the helm row's version is {version} and "
            f"{RENDER_NATS} pins HELM={helm_module}, whose version is {helm_version}. The render "
            f"runs an installed helm only where it answers v{helm_version}, and fetches this row "
            f"with .github/scripts/fetch-ci-tool.sh otherwise, which refuses a row of another "
            f"version, as .github/actions/install-helm installs this row's: move this row to the "
            f"HELM= line's version, or that line to the row's."
        )
    if name == "promtool" and promtool_version and version != promtool_version:
        problems.append(
            f"{CI_TOOLS}:{key_line(row, 'version')}: the promtool row's version is {version} and "
            f"{TEST_RULES} pins PROMTOOL_VERSION={promtool_version}. The script refuses a promtool "
            f"that does not answer {promtool_version}, and Bazel gives the alert rules' test this "
            f"row's (MODULE.bazel's promtool_linux_amd64), so that test fails in CI: move this row "
            f"to the script's version, or that line to the row's."
        )
    if name == "promtool" and promtool_sha256 and digest != promtool_sha256:
        problems.append(
            f"{CI_TOOLS}:{key_line(row, 'digest')}: the promtool row's digest is {digest} and "
            f"{TEST_RULES} pins PROMTOOL_SHA256={promtool_sha256}. Both check the same release "
            f"archive, so one of the two admits bytes the other refuses: move this row's digest to "
            f"the script's, or that line to the row's."
        )
    if name == "bazel" and bazel_pin and version != bazel_pin:
        problems.append(
            f"{CI_TOOLS}:{key_line(row, 'version')}: the bazel row's version is {version} and "
            f"{BAZEL_PIN} pins {bazel_pin}. .github/actions/setup-bazel refuses that mismatch "
            f"before installing anything: move this row and the bazel-aarch64 row to {bazel_pin}, "
            f"or the file to the row's version."
        )
    for tool, arg_version, arg_sha256, version_arg, sha256_arg in (
        ("bazelisk", bazelisk_version, bazelisk_sha256, "BAZELISK_VERSION", "BAZELISK_SHA256"),
        ("bazel", bazel_version, bazel_sha256, "BAZEL_VERSION", "BAZEL_SHA256"),
    ):
        if name != tool:
            continue
        if arg_version and version != arg_version:
            problems.append(
                f"{CI_TOOLS}:{key_line(row, 'version')}: the {tool} row's version is {version} and "
                f"{WORKER_DOCKERFILE} pins ARG {version_arg}={arg_version}. The image's bazel stage "
                f"installs the ARG's release and .github/actions/setup-bazel this row's, and they "
                f"are one tool: move this row to the ARG's version, or the ARG to the row's."
            )
        if arg_sha256 and digest != arg_sha256:
            problems.append(
                f"{CI_TOOLS}:{key_line(row, 'digest')}: the {tool} row's digest is {digest} and "
                f"{WORKER_DOCKERFILE} pins ARG {sha256_arg}={arg_sha256}. Both check the same "
                f"release binary, so one of the two admits bytes the other refuses: move this "
                f"row's digest to the ARG's value, or the ARG to the row's."
            )
    if name.endswith(ARM64_SUFFIX) and not name.startswith("bun-"):
        base_name = name[: -len(ARM64_SUFFIX)]
        base = rows_by_name.get(base_name)
        if base is None:
            problems.append(
                f"{CI_TOOLS}:{key_line(row, 'name')}: the {name} row is the arm64 build of a "
                f"{base_name} row this file does not hold. An -aarch64 row carries the version of "
                f"the row of its base name, which is what holds it to a pin, so this one answers to "
                f"none: add the {base_name} row beside it, or name this row after the tool it is."
            )
        elif version != str(base["version"]).strip():
            problems.append(
                f"{CI_TOOLS}:{key_line(row, 'version')}: the {name} row's version is {version} and "
                f"the {base_name} row's is {str(base['version']).strip()}. The jobs on "
                f"ubuntu-24.04-arm install this row and the jobs on ubuntu-24.04 that one, and "
                f"they are one release of one tool: move the two rows together."
            )

# ---------------------------------------------------------------- rule 3: the addresses
# This repository's own release assets are bytes it publishes and installs nowhere, and
# .github/scripts/repo-paths.sh is the one place its own addresses are derived. GITHUB_REPOSITORY
# is taken out of that call's environment on purpose: this gate reads the tree alone, so the name
# it compares against is the one the tree carries (repo-paths.sh's own default), not the one the
# runner was handed. A fork's run carries its own GITHUB_REPOSITORY, and reading it here would
# turn a deliberately pinned cybermonklabs/legion URL into a refusal on every fork.
environment = {key: value for key, value in os.environ.items() if key != "GITHUB_REPOSITORY"}
try:
    own_url = subprocess.run(
        ["bash", str(REPO_PATHS), "plugin_download_url"],
        capture_output=True,
        text=True,
        check=True,
        env=environment,
    ).stdout.strip()
except (OSError, subprocess.CalledProcessError) as error:
    fatal(
        f"{REPO_PATHS} did not answer plugin_download_url ({one_line(error)}), and this gate "
        f"allows a release-asset URL of this repository's own by reading that answer. Without "
        f"it every rule below would judge this repository's own published address as a fetch."
    )
own_match = asset_at(own_url)
if not own_match:
    fatal(
        f"{REPO_PATHS} answered plugin_download_url with {one_line(own_url)}, which is not a "
        f"GitHub release-asset address, so this gate cannot read this repository's own name out "
        f"of it."
    )
OWN_REPOSITORY = own_match.group("repository").casefold()

# The one address of each row a file under .github/ may name, the repositories the rows cover,
# the npm scopes they cover, and the download hosts they name.
# A REPOSITORY IS KEYED CASEFOLDED, and so is the comparison against this repository's own
# name, because github.com reads an owner and a repository without regard to case: measured on
# 2026-11-09, the owner in another case, the repository in another case and both at once each
# answered 302 with the asset, between two readings of the canonical address that answered 302.
# What a row writes in `allowed` stays the exact text it writes: the manifest names one address
# per row, and a file that fetches a different spelling of it fetches something this manifest
# does not say is pinned.
row_repositories: dict[str, str] = {}
covered_scopes: set[str] = set()
allowed: set[str] = set()
# A download host, keyed lower-case as a host is read, and the row's address that put it in
# this set, which the refusal names. A side written in a URL word that is not `github-release`
# is read for its host: github.com and the package `registry:` names are left to the rules that
# already own them.
download_hosts: dict[str, str] = {}
for row in readable:
    name = str(row["name"]).strip()
    version = str(row["version"]).strip()
    for field, side in (
        ("primary", "primary_source"),
        ("mirror_from", ""),
        ("second_url", "second_source"),
    ):
        url = str(row.get(field) or "").strip()
        if not url:
            continue
        allowed.add(url)
        match = asset_at(url)
        if match:
            row_repositories.setdefault(
                match.group("repository").casefold(), f"the {name} row's {field}"
            )
        if side and str(row.get(side) or "").strip() in URL_SOURCES:
            host = urllib.parse.urlsplit(url).hostname
            if host:
                download_hosts.setdefault(host.lower(), f"the {name} row's {field}")
    if name.startswith("bun-"):
        row_repositories.setdefault(BUN_REPOSITORY.casefold(), f"the {name} row")
    package = str(row.get("npm_package") or "").strip()
    if package:
        scope = package.partition("/")[0]
        if scope.startswith("@"):
            covered_scopes.add(scope)
        # npm serves a scoped package's tarball under the package name without its scope, which
        # is the URL .github/scripts/ci-tools.sh builds for this row.
        derived = f"{NPM_BASE}/{package}/-/{package.rpartition('/')[2]}-{version}.tgz"
        allowed.add(derived)
# One pattern over every download host a row names, built here because the set is the rows'.
# It is read under the same start guard the release-asset patterns are, so a host whose text
# merely ends in one of these, and one of these laid under another host's path, are no match.
# The host is a group of its own, the trailing dot a URL may write inside it, so the match
# names the host and no reader of it parses the address a second time to find out which.
DOWNLOAD_URL = (
    re.compile(
        URL_START
        + r"(?P<host>(?i:"
        + "|".join(re.escape(host) for host in sorted(download_hosts))
        + r")\.?)(?::(?:80|443))?/[^\s\"'`]*"
    )
    if download_hosts
    else None
)
for entry, _ in declines:
    allowed.add(str(entry["url"]).strip())

# ------------------------------------------------- one pass: rule 3 and rule 4 over .github/
# Rule 4: a tool blob is read at the full https://<base>/v2/<path>/blobs/sha256:<digest> URL the
# helper builds. Written as a registry reference instead, check-ci-images.sh would read it as an
# image a job pulls, and a blob's digest names no image manifest.
short_references = {f"{registry}@sha256:{str(row['digest']).strip()}": str(row["name"]).strip()
                    for row in readable}
# Rule 4's sweep already reads every file under .github/, so rule 3 rides it rather than opening
# the tree twice. An entry's first rule — some file writes its url — is decided inside this pass:
# deciding it afterwards would mean holding the text of every file rule 3 reads until then.
# Rule 4 sweeps the manifest like any other file; rule 3 is the half that passes over it, since
# a row's own URL is not an install.
written: set[str] = set()
# The files the entries name as their pin. The pass keeps the text of any of them it reads, so
# an entry's digest rule does not open .github/workflows/ci.yaml a second time; a file outside
# .github/ is read where it is used.
pinned_paths = {Path(str(entry["pinned_in"]).strip()) for entry, _ in declines}
pin_texts: dict[Path, str] = {}
named = 0
read_files = 0
swept = 0
# A file neither rule could read. Named in the summary, because a sweep that passes over a file
# in silence claims a reach it did not have, and a reader of the line cannot tell a file that
# was read from one that was skipped.
unreadable: list[Path] = []
for file in sorted(GITHUB.rglob("*")):
    if not file.is_file():
        continue
    text = read_text(file)
    if text is None:
        unreadable.append(file)
        continue

    if file != CI_IMAGES:
        swept += 1
        for reference, name in short_references.items():
            offset = text.find(reference)
            if offset < 0:
                continue
            problems.append(
                f"{file}:{line_at(text, offset)}: this file names the {name} row's blob as "
                f"{reference}, a registry reference. .github/scripts/check-ci-images.sh reads a "
                f"reference of this shape as an image a CI job pulls, and a tool blob's digest "
                f"names no image manifest. A tool blob is read at the full "
                f"blobs/sha256: URL {HELPER} builds from the row."
            )

    # The manifest declares addresses and fetches nothing, so rule 3 does not read it: a row's
    # own URL is not an install, and an entry the shape check already refused would otherwise be
    # reported a second time as a file that fetches.
    if TEST_FILE in file.name or file == CI_TOOLS:
        continue
    read_files += 1
    # Inside the pass, so no file's text outlives it: see `written` above.
    written.update(url for url in declared_urls if url in text)
    if file in pinned_paths:
        pin_texts[file] = text

    found: list[Found] = []
    for pattern in ASSET_PATTERNS:
        for match in pattern.finditer(text):
            repository = match.group("repository")
            found.append(
                Found(
                    offset=match.start(),
                    url=match.group(0).rstrip(",);"),
                    what=f"a release asset of {repository}",
                    repository=repository,
                    reason=ASSET_REASON,
                    remedy=ASSET_REMEDY,
                    built_remedy=ASSET_BUILT_REMEDY,
                )
            )
    # Rule 3's npm half claims every *.yml and *.yaml under REACHED_DIRECTORIES and nothing
    # else, for the measured reason the header gives.
    if file.name.endswith((".yml", ".yaml")) and any(
        directory in file.parents for directory in REACHED_DIRECTORIES
    ):
        for match in NPM_URL.finditer(text):
            scope = match.group("rest").partition("/")[0]
            if scope not in covered_scopes:
                continue
            found.append(
                Found(
                    offset=match.start(),
                    url=match.group(0).rstrip(",);"),
                    what=f"an npm package under {scope}",
                    repository=None,
                    reason=ASSET_REASON,
                    remedy=NPM_REMEDY,
                    built_remedy=NPM_BUILT_REMEDY,
                )
            )
    # The download-host half reads this whole pass, as the release-asset half does: a fetch
    # under .github/scripts/ is the install this half exists to close.
    for match in DOWNLOAD_URL.finditer(text) if DOWNLOAD_URL else ():
        # The pattern is built from the keys of download_hosts, so what it matched is one
        # of them, read lower-case as a host is and without the trailing dot a URL may
        # write.
        host = match.group("host").lower()
        found.append(
            Found(
                offset=match.start(),
                url=match.group(0).rstrip(",);"),
                what=f"a download from {host}",
                repository=None,
                reason=DOWNLOAD_REASON.format(named_by=download_hosts[host.rstrip(".")]),
                remedy=DOWNLOAD_REMEDY,
                built_remedy=DOWNLOAD_BUILT_REMEDY,
            )
        )

    # Two address patterns, the npm one and the download-host one each sweep the file, so the
    # refusals are put back into the order a reader meets them in that file.
    found.sort()
    for offset, url, what, repository, reason, remedy, built_remedy in found:
        line = line_at(text, offset)
        if repository is not None and repository.casefold() == OWN_REPOSITORY:
            # This repository publishes those bytes; nothing here fetches them.
            continue
        if url in allowed:
            named += 1
            continue
        if "$" in url:
            problems.append(
                f"{file}:{line}: this file builds the address of {what} ({one_line(url)}). A "
                f"row of {CI_TOOLS} is the one place a tool asset's address is written, and a "
                f"built URL cannot be compared with a row. {built_remedy}"
            )
            continue
        problems.append(
            f"{file}:{line}: this file fetches {what} at {one_line(url)}, and no row of "
            f"{CI_TOOLS} names that URL. {reason} {remedy}"
        )

# ------------------------------------------- the rules a no_second_source entry is held to
for entry, repository in declines:
    url = str(entry["url"]).strip()

    if url not in written:
        problems.append(
            f"{CI_TOOLS}:{key_line(entry, 'url')}: no file under {GITHUB} writes "
            f"{one_line(url)}, so this entry declines a second source for an install that is no "
            f"longer here. Delete the entry, or correct its url to the text the file that "
            f"fetches those bytes writes."
        )

    digest = str(entry["digest"]).strip()
    pinned_in = Path(str(entry["pinned_in"]).strip())
    pin_text = pin_texts.get(pinned_in)
    if pin_text is None and pinned_in.is_file():
        pin_text = read_text(pinned_in)
    if not DIGEST.fullmatch(digest):
        problems.append(
            f"{CI_TOOLS}:{key_line(entry, 'digest')}: this entry's digest is {one_line(digest)}, "
            f"which is not 64 lower-case hex characters. Write it bare, exactly as the file that "
            f"pins those bytes writes it."
        )
    elif pinned_in == CI_TOOLS or TEST_FILE in pinned_in.name:
        # Before the rule below reads that file, because it would find the digest there: the
        # entry's own `digest:` line is in the manifest, and a fixture's digests are the ones a
        # test feeds to a gate.
        problems.append(
            f"{CI_TOOLS}:{key_line(entry, 'pinned_in')}: this entry names {pinned_in} as the file "
            f"that pins these bytes, and that file fetches nothing and checks nothing, so it "
            f"cannot be what pins them. Name the file whose install of these bytes checks the "
            f"digest — the workflow, action or Dockerfile a job runs."
        )
    elif pin_text is None:
        problems.append(
            f"{CI_TOOLS}:{key_line(entry, 'pinned_in')}: this entry names {pinned_in} as the file "
            f"that pins these bytes, and that file is missing or is not readable as text. A URL "
            f"with one source is pinned by a digest some file checks, or nothing holds it to "
            f"anything."
        )
    elif digest not in pin_text:
        problems.append(
            f"{CI_TOOLS}:{key_line(entry, 'digest')}: this entry's digest {digest} does not occur "
            f"in {pinned_in}, the file it names as the pin, so nothing checks the bytes this "
            f"entry declines a second source for. One source never means no checksum."
        )
    elif not str(entry.get("pinned_as") or "").strip() and is_dockerfile(pinned_in):
        holders = [
            (number, match[1])
            for number, line in enumerate(pin_text.splitlines(), 1)
            if (match := ARG_LINE.match(line)) and match[2] == digest
        ]
        where = (
            f"{pinned_in}:{holders[-1][0]} holds it as ARG {holders[-1][1]}: add "
            f"`pinned_as: ARG {holders[-1][1]}` to this entry."
            if holders
            else f"No ARG line of {pinned_in} holds {digest}: declare the digest the install "
            f"checks as an ARG of that file, and name it in `pinned_as`."
        )
        problems.append(
            f"{CI_TOOLS}:{key_line(entry, 'pinned_in')}: this entry names {pinned_in}, a "
            f"Dockerfile, as the file that pins these bytes, and carries no `pinned_as: ARG "
            f"<NAME>`. A Dockerfile checks a digest it holds as a build argument, and without that "
            f"argument's name this gate can only find the digest somewhere in the file, which a "
            f"comment that kept it after the ARG moved also satisfies. {where}"
        )
    elif str(entry.get("pinned_as") or "").strip():
        pinned_as = str(entry["pinned_as"]).strip()
        arg = re.fullmatch(r"ARG\s+(\w+)", pinned_as)
        value = last_arg(re.compile(rf"^ARG\s+{arg[1]}=(\S+)\s*$"), pin_text) if arg else ""
        if not arg:
            problems.append(
                f"{CI_TOOLS}:{key_line(entry, 'pinned_as')}: this entry's pinned_as is "
                f"{one_line(pinned_as)}, and the one form it takes is `ARG <NAME>`, the build "
                f"argument of {pinned_in} whose value is this entry's digest."
            )
        elif value != digest:
            problems.append(
                f"{CI_TOOLS}:{key_line(entry, 'digest')}: this entry's digest is {digest} and "
                f"{pinned_in} pins {pinned_as}={value or '(no such ARG)'}. The install checks the "
                f"bytes against that ARG, so one of the two admits bytes the other refuses: move "
                f"this digest to the ARG's value, or the ARG to this digest."
            )

    covered_by = row_repositories.get(repository.casefold())
    if covered_by:
        problems.append(
            f"{CI_TOOLS}:{key_line(entry, 'url')}: {covered_by} already covers {repository}, so "
            f"this tool has a second source and its call site reads it with {HELPER}. An entry "
            f"declines a URL nothing else serves; delete this one and fetch the bytes from the "
            f"row."
        )

    why = one_line(entry["why"])
    if why.strip(" .").lower() in REASON_PLACEHOLDERS or len(why) < REASON_MINIMUM:
        problems.append(
            f"{CI_TOOLS}:{key_line(entry, 'why')}: this entry's why is {why}, which "
            f"says nothing a reader could act on. Write at least {REASON_MINIMUM} characters "
            f"naming which second source was looked for, why there is none today, and what "
            f"building one would take. Whether that reason is true is the reviewer's judgement "
            f"and not this gate's, which is why it has to be readable."
        )

# The middle clause counts installs, not addresses: this manifest is not among the files rule 3
# reads, so a row's own URL and an entry's own url are no part of it. A count that included them
# would rise when the manifest grew and say nothing about what CI fetches.
# A file neither rule could read is named at the end, and the clause is absent where there is
# none: a reader is told which files the counts above left out rather than told a number of
# them, since what a reader of this line does next is open them.
unread = ""
if unreadable:
    unread = (
        f"; {len(unreadable)} file(s) under {GITHUB} are not valid UTF-8, so neither rule read "
        f"them: {', '.join(str(file) for file in unreadable)}"
    )
verdict(
    f"{CI_TOOLS} holds {len(readable)} row(s), each agreeing with the pin that installs it, and "
    f"{len(declines)} {NO_SECOND_SOURCE} entr{'y' if len(declines) == 1 else 'ies'}; "
    f"{named} tool URL(s) fetched by the {read_files} file(s) under {GITHUB} that rule 3 "
    f"reads, this manifest not among them, name one of those; "
    f"of {swept} file(s) under {GITHUB} swept, none names a tool blob by a registry reference"
    f"{unread}"
)
PY
