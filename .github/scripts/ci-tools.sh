#!/usr/bin/env bash
# The one fetch helper for every tool .github/ci-tools.yaml names: it decides the order of the
# sources, verifies the pinned digest, and writes the log line, so no call site repeats any of it
# and no two call sites can disagree about what a refusal means.
#
# A release-asset outage can hold every merge when tool installs have no alternate source.
# The two sources are not equal in rank and the two failures are not alike:
#
#   A transport failure of the primary is a reason to try the second source. Nothing is known
#   about the bytes, because there are none: a 504, a reset, a timeout. That is an outage, and the
#   second source answers it.
#
#   A digest mismatch is never a reason to try another source. The bytes arrived and they are not
#   the pinned ones, which is a supply-chain signal, not an outage. This file stops there, with
#   the source that served those bytes named, and reads nothing else.
#
#   A failure of THIS RUN is never a reason to try another source either. A fetch can prove
#   two: a local write error, which curl answers with exit 23 where it could not write the file
#   it was handed, and a file this run could not make or move — a temporary file mktemp would
#   not make, a destination ci_tools_extract cannot open, the write of a member that failed,
#   and the staging file beside a destination, the move into it or its final move. No second
#   address cures a file this runner will not let a fetch write, so a fetch that meets one
#   refuses there and then and names no service.
#
# WHAT A REFUSAL OF THIS FILE CLAIMS: IT PROVES THE CAUSE IT CAN PROVE AND CLAIMS NOTHING ABOUT
# THE REST. One rule for the file, written here because a reader of any function below meets
# it here, and three causes a function below can prove:
#
#   A LOCAL WRITE FAULT OF THIS RUN, which curl's own exit 23 proves, and a failed mktemp, open,
#   write or move of this run's own file proves the same way: the sentence names this run
#   and that file and says nothing whatever of any source or of the bytes one serves. The shape
#   a runner meets is a destination that opens and fills part way through the write, which is
#   ENOSPC: curl spends whatever of the ladder it retries it on and answers with that same 23.
#   Each such fault stops the fetch where it is met, and a source fetch that meets one answers
#   its caller with that same 23, so no caller reads it as a source that did not serve.
#   A MEMBER THE ARCHIVE DOES NOT HOLD, which unzip answers with exit 11, the code its manual
#   gives for no matching file: the archive read, and it holds no member of that name, which is
#   a row naming a path that archive has not got and a mistake in this repository.
#   BYTES THAT ARE NOT THE PINNED ONES, which the digest check proves: the sentence names the
#   source that served them and both digests.
#
# EVERY OTHER FAILURE IS REFUSED WITHOUT A CAUSE. The sentence says what was seen — the row, the
# address, the member, the exit the command gave and the words it printed — and names no reason
# for it: a 504 and a reset say the bytes did not arrive and say nothing of why, `tar -xO`
# answers an absent member, a damaged stream and a full disk with one exit 2, and unzip answers
# a member whose CRC no longer matches with exit 2 after it wrote that member's bytes. Where a
# source served the bytes and what came of them was then refused, the sentence says that source
# served them and what failed, and never that no source served the bytes.
#
# Every exit names the source that served the bytes — `github-release`, `ghcr-mirror`, `npm`,
# `pypi`, `pulumi-releases` or `helm-releases` — except a local write fault, which names no
# source as what failed, because no source is what failed. A failure leaves no file at the
# destination, and a file there before the call is left as it was, so a call site that checks
# the exit status never runs a half-written or unverified file, and one that does not check it
# finds nothing new to run. A caller that must not run an older file it left there removes it
# before the call, as .github/actions/setup-bun does.
# The bytes reach the destination by one rename inside the destination's own directory: the
# verified bytes are moved to a staging file there, which is held to the digest again and moved
# over the destination. RUNNER_TEMP, where every fetch writes first, may be another filesystem
# than the destination's, and a move across two filesystems is a copy that a reader can find half
# done, so that copy is made at the staging name, which no reader opens.
# Those six words are the whole vocabulary of a source, and a row writes one of them on each of
# its two sides, in `primary_source` and in `second_source`, so a line, a refusal and the
# manifest say one word for one source. A call site takes the word from the row with
# ci_tools_source_name below and writes none of its own: a row that moved to another source
# while an action held the old word would name a service that served no byte of what it
# installed.
# ci_tools__source_fetch below is this file's one list of those words, and it is read for both
# sides, so no word is printed for a row and then refused when the bytes are fetched. It is not
# the tree's only list, and the others are named there, at the case itself, so this file keeps
# no count of its own. What each word reads here is the row's own fields for the side the word
# is written on:
#
#   github-release          `primary` or `second_url`, through the CI_TOOLS_GITHUB_BASE seam.
#                           It is most rows' primary, and it is a second source as well: Pulumi
#                           publishes the CLI tarball as a release asset and serves those same
#                           bytes from get.pulumi.com.
#   pypi, pulumi-releases,  the same two URL fields, through the CI_TOOLS_URL_BASE seam. Three
#   helm-releases           words for the one fetch ci_tools__fetch_url makes, because the word
#                           is the service a line and a refusal name, and PyPI, get.pulumi.com
#                           and get.helm.sh are three services: PyPI serves uv's wheel,
#                           get.pulumi.com serves the docker provider plugin's tarball and the
#                           CLI's, and get.helm.sh serves helm's.
#   ghcr-mirror             the row's blob in the package `registry:` names.
#   npm                     the row's `npm_package` and `npm_member`.
#
# `ghcr-mirror` and `npm` are second sources and no row's primary — a copy this repository fills
# is no origin of the bytes, and npm is where Bun publishes a second copy of a binary GitHub
# serves first — so a row whose `primary_source` names one is refused by the same sentence that
# refuses a word this file has never heard of, with the side it was written on named.
#
# Two more words a line may say and no row may hold: `cache` and `existing-install`.
# .github/actions/setup-bun writes both itself, where it installed nothing and read what
# oven-sh/setup-bun left at ~/.bun/bin/bun: `cache` where that action restored Bun from this
# repository's Actions cache instead of downloading the release asset, and `existing-install`
# where a Bun of the pinned version was already at that path when the action started and that
# action kept it, which it reports as a cache hit too. Neither names a store an install can
# fetch a tool from — the one holds bytes a row already pins, the other is the runner's own
# filesystem — so neither is a property of a row, no `second_source:` may name either, and
# nothing in this file prints them.
# A third, `verified-cache`, is the word .github/actions/install-model-tools/prepare-conftest.sh
# hands ci_tools_verify, which prints it, where that script's private cache already held the
# Conftest archive and the row's digest has just checked those bytes again. It too names no
# store an install can fetch a tool from, so no row or `second_source:` may name it.
#
# THIS FILE IS SOURCED, NEVER EXECUTED. It defines functions, declares the empty cache those
# functions keep a read manifest row in and the retry ladder every fetch is made under, reads
# nothing and fetches nothing at load, and it is not executable (0644). It carries no
# `set -euo pipefail`, because that would change the shell of the caller that sourced it; each
# function is written to be safe on its own, under a caller that has errexit, nounset and
# pipefail on, as a GitHub `run:` step does, and under one that has none of them.
#
#   source "$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh"
#   ci_tools_fetch crane "$RUNNER_TEMP/go-containerregistry_Linux_x86_64.tar.gz"
#
# THE PUBLIC FUNCTIONS, AND THE ONE PUBLIC VALUE.
#
#   ci_tools_field <row> <field>          one field of that row of the manifest, a row of
#                                         `tools:` or of `pins:`, and the manifest's own
#                                         `registry` under that name. A field the manifest
#                                         leaves null reads as an empty string.
#   ci_tools_digest <row>                 that row's pinned digest.
#   ci_tools_github_pin <row>             that row's tool as github:<owner>/<repo>@<version>,
#                                         the pin mise's github backend and the worker image's
#                                         build name it by.
#   ci_tools_source_name <row>
#                   <primary|second>      the one word that source is named by, for a call site
#                                         that must write no source word of its own.
#   ci_tools_rows [<second source>]       every row's name, in the manifest's own order, and
#                                         only the rows whose second source is that word where
#                                         the argument is given.
#   ci_tools_oras_row                     this machine's ORAS row, `oras` on x86_64 and
#                                         `oras-aarch64` on aarch64, printed; nothing and a
#                                         non-zero status on any other machine, so the caller
#                                         says what it cannot do there.
#   ci_tools_github_url <url>             that URL with the CI_TOOLS_GITHUB_BASE seam in place
#                                         of its https://github.com prefix.
#   ci_tools_curl <file> <max_time>
#                 <url> [argument…]       release and second-source bytes under the retry ladder,
#                                         following redirects. The copier uses the same fetch.
#                                         Registry token and credentialed requests follow no
#                                         redirect; a separate, credential-free store request
#                                         follows a validated redirect. Every registry and store
#                                         curl invocation ignores user curl configuration.
#   ci_tools_extract <archive> <member>
#                    <destination> <url>  that member of that archive at <destination>, read by
#                                         the suffix of the address it came from rather than by
#                                         its own path: a `.whl` or a `.zip` with `unzip -p` and
#                                         anything else with `tar -xO`, which reads gzip and xz
#                                         alike. The npm fetch, both member fields below and
#                                         .github/scripts/mirror-ci-tools.sh read theirs with
#                                         it. tools/citoolsproof stages a row's primary archive
#                                         with ci_tools_fetch_primary and reads the pinned
#                                         member out of it with a Go reader of its own
#                                         (payload.go's BuildPayloadTree).
#   ci_tools_blob_url <row>               that row's blob in the package `registry:` names: the
#                                         address a ghcr-mirror row's second source is read
#                                         from, and the one .github/scripts/mirror-ci-tools.sh
#                                         reads back after ORAS pushes the blob.
#   ci_tools_registry                     the package `registry:` names, printed, for the one
#                                         line a run writes about which package it read.
#   ci_tools_registry_url                 the registry API address of that package,
#                                         <CI_TOOLS_GHCR_BASE>/v2/<its path>. The one builder
#                                         of that address is ci_tools__registry_url, through
#                                         ci_tools__ghcr: this function and ci_tools_blob_url
#                                         both use it, and every URL
#                                         .github/scripts/mirror-ci-tools.sh reads and the
#                                         reference its ORAS push names are built from those two.
#   ci_tools_registry_head <token>
#                  <headers> <url> [arg…] the HTTP status of one HEAD of the package with <token>
#                                         as its bearer, the answer's headers in <headers>. The
#                                         bearer goes with the first request alone, and a
#                                         redirect to an https store is followed with none.
#                                         .github/scripts/mirror-ci-tools.sh and the x86_64
#                                         tool fallback proof read the package with it.
#   ci_tools_token_of <file>              the non-empty string `.token` of exactly one JSON
#                                         object. It is the one reader of such an answer, and
#                                         ci_tools__ghcr_token, the token request behind
#                                         ci_tools_ghcr_token below, reads every token with it.
#   ci_tools_ghcr_token [<max_time>]      the anonymous `pull` token for the package `registry:`
#                                         names, which every read of a copy carries: an
#                                         install's, the tool-fallback job's and
#                                         .github/scripts/mirror-ci-tools.sh's. An empty
#                                         argument takes the default bound. Registry pulls carry
#                                         this anonymous bearer only to the initial registry
#                                         request, never to a redirected store. The copier
#                                         passes ORAS no user name, password, standard input
#                                         or `--registry-config`, so ORAS reads the job's
#                                         existing Docker login itself.
#   ci_tools_verify <row> <file> <source> holds <file> to that digest and writes the line that
#                                         names <source>. It is what an action calls to hold an
#                                         installed binary to its row, so it leaves the file where
#                                         it is, whichever way it answers.
#   ci_tools_conftest_verdict <report>
#     <namespace> <status> <variable>     whether a Conftest `test --output json` report of
#                                         that namespace and Conftest's exit status are a pass
#                                         or a domain denial, with the report's count of
#                                         failures in <variable>. .github/scripts/check-ci-tools.sh
#                                         and .github/actions/install-model-tools/install.sh
#                                         gate on it.
#   ci_tools_fetch <row> <dest>           the primary first, then the second source — and no
#                                         second source after a local write fault of this run,
#                                         which no other address cures. Where the row names a
#                                         `primary_member`, what reaches <dest> is that member
#                                         of the primary's archive.
#   ci_tools_fetch_primary <row> <dest>   the primary alone, and the archive rather than the
#                                         member: the bytes that URL serves, held to the row's
#                                         `primary_digest` where it names one and to its own
#                                         `digest` where it does not. It reads no second source.
#                                         tools/citoolsproof stages a row's primary bytes with it,
#                                         which for a row whose `digest` is of a member is not the
#                                         file ci_tools_fetch leaves.
#   ci_tools_fetch_fallback <row> <dest>  the second source alone, for a row whose primary bytes a
#                                         third party fetches: setup-bun fetches Bun's zip and
#                                         mise fetches jj's tarball, so there is no primary here
#                                         to try.
#   ci_tools_write_error                  23, curl's CURLE_WRITE_ERROR: the status every fetch
#                                         above answers a local write fault of this run with. A
#                                         caller of ci_tools_curl reads it to tell that fault
#                                         from a source that did not answer, as
#                                         .github/scripts/mirror-ci-tools.sh does.
#
# THE FIELDS OF A ROW THOSE FETCHES READ, beyond the `digest` and the `max_time` every row
# carries:
#
#   primary_source     the word the row's primary is read with, which is the word every line and
#                      every refusal of it says. Every row carries it, a row whose primary bytes
#                      a third party fetches included, since that row's action says this word
#                      about the bytes it installed.
#   primary            the URL that source serves the primary's bytes at, and "" where a third
#                      party fetches them, which sends ci_tools_fetch straight to the second
#                      source.
#   second_source      the word the row's second source is read with.
#   second_url         where that source serves this row's bytes, written whole, because a
#                      service has no one prefix every row of it begins with the way a release
#                      asset has https://github.com.
#   second_member      the member to take out of what `second_url` served, and "" to keep the
#                      whole file. A `.whl` or a `.zip` is read with `unzip -p` and anything
#                      else with `tar -xO`, as the npm fetch reads its tarball.
#   primary_digest     the sha256 of the bytes the PRIMARY URL serves, for the row whose own
#                      `digest` is of something inside them: uv's `digest` is of the binary,
#                      which PyPI's wheel and GitHub's tarball each hold, so the archive GitHub
#                      serves has a digest of its own and this is it. A mismatch on it is the
#                      supply-chain signal a mismatch on `digest` is, and the second source is
#                      not read after one. "" where the primary serves exactly the bytes the row
#                      pins, which is every other row.
#   primary_digest_of  the prose saying what `primary_digest` is of, which the refusal of a
#                      mismatch on it says. "" where unused.
#   primary_member     the member to take out of the primary's archive, by the suffix rule
#                      above, before the row's own `digest` is checked, so the digest answers
#                      for the member and the archive reaches no destination. "" where unused.
#
# THE FIVE SEAMS, each read with a default. A CI job sets CI_TOOLS_MANIFEST alone, and to another
# file than the default's only in ci.yaml's changes job, which hands
# .github/scripts/mirror-ci-tools.sh, a script that sources this file, the registry probe's
# manifest on a run dispatched with `registry-probe`. No job sets the other four:
#
#   CI_TOOLS_MANIFEST      the manifest. Default: the ci-tools.yaml beside this file's directory,
#                          resolved from ${BASH_SOURCE[0]}, so a composite action that sources
#                          this file by any path finds the manifest without naming it.
#   CI_TOOLS_GITHUB_BASE   default https://github.com. The URL a `github-release` side of a row
#                          writes — its `primary`, its `second_url` — and a row's `mirror_from`
#                          where that is a release asset begin with that string, and this file
#                          replaces exactly that prefix. A `mirror_from` at another host, which
#                          the helm row's is, does not begin with it and is fetched as written.
#   CI_TOOLS_GHCR_BASE     default https://ghcr.io, read by ci_tools__ghcr alone, so every
#                          address of the package is built the one way.
#                          .github/scripts/mirror-ci-tools.sh refuses a base that carries a path
#                          before it pushes anything, since ORAS addresses a registry at the root
#                          of its host.
#   CI_TOOLS_NPM_BASE      default https://registry.npmjs.org.
#   CI_TOOLS_URL_BASE      default empty, which fetches the URL a `pypi`, `pulumi-releases` or
#                          `helm-releases` side of a row writes exactly as the row wrote it.
#                          Set, it replaces that URL's scheme and host and keeps its path, so a
#                          row written at files.pythonhosted.org whose path is /packages/u/uv.whl
#                          is fetched under CI_TOOLS_URL_BASE=http://127.0.0.1:9/url at
#                          http://127.0.0.1:9/url/packages/u/uv.whl. The host is named here
#                          without a path after it because rule 3 of
#                          .github/scripts/check-ci-tools.sh reads every file under .github/
#                          as text and refuses a whole address on a host a row names, this
#                          file included. It replaces a scheme and a
#                          host rather than one literal prefix, because every row of such a
#                          source writes an address of its own. Read by ci_tools__seamed_url
#                          alone, so every such URL is fetched the one way.
#
# THE TEST-ONLY SWITCH, beside those seams and not one of them: CI_TOOLS_REDIRECT_HTTP. Set to 1,
# it lets the request after a registry's redirect read a store at an http address as well as an
# https one (ci_tools__store_address and ci_tools__store_proto below); unset or set to anything
# else, that request reads an https store alone. .github/scripts/ci-tools.test.sh and
# .github/scripts/mirror-ci-tools.test.sh set it for their http stand-ins, and no workflow and no
# action sets it.
#
# .github/scripts/ci-tools.test.sh serves all four sources from a local HTTP origin through
# those five seams and that switch, so every case runs this file's own code and no case reaches
# the network.

ci_tools__error() {
  printf '::error::ci-tools: %s\n' "$*" >&2
}

# curl's CURLE_WRITE_ERROR: the exit it answers with where it could not write the file it was
# given, which is the one cause of a transfer this file can prove. A runner with no room left is
# the live shape of it — .github/workflows/ci.yaml samples disk space around the envoy-infra
# live tests because runners fill up — and a fetch that meets it reads no second source, since
# no other address serves a file this runner will not let it write.
# ci_tools__curl_report below writes the one sentence for it and hands this number back, and
# every other local write fault of a fetch answers with this same number, a temporary file this
# run could not make and a member it could not write among them, so ci_tools_fetch,
# ci_tools__second_source and ci_tools_fetch_primary read it to refuse whatever made it. It is
# public because .github/scripts/mirror-ci-tools.sh fetches an asset with ci_tools_curl and tells
# this fault from an asset that did not answer by this same number.
ci_tools_write_error=23

# What a source fetch below answers where the source served bytes and what had to come out of
# them did not: the member its archive was asked for. The bytes arrived, so the caller reads no
# other source after it, and the refusal says that source served the bytes and what then failed,
# never that no source served them. A source fetch hands back no exit of curl's but the write
# error: ci_tools__curl_report answers every other one with 1, so a transfer that failed and
# bytes that were refused cannot be read for each other.
ci_tools__served_refused=2

# ci_tools__manifest: the manifest this call reads.
ci_tools__manifest() {
  if [ -n "${CI_TOOLS_MANIFEST:-}" ]; then
    printf '%s\n' "$CI_TOOLS_MANIFEST"
    return 0
  fi
  local here
  here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd) || return 1
  printf '%s\n' "$here/../ci-tools.yaml"
}

# The rows this process has already read, keyed by the manifest's path and the row's name, and
# the fields of the row the last read answered with.
# It is the memory of one process and not a file: a cache on disk would be one more thing that
# can be stale, and that objection stands.
declare -gA ci_tools__row_cache=()
ci_tools__row_fields=''

# ci_tools__row <row>: every field of that row as `<field><TAB><value>` lines in
# ci_tools__row_fields, with the manifest's own `registry` among them, since a ghcr row's second
# source is a blob in that package.
# A successful read is kept for the rest of this process: the file is small, but a full PyYAML
# parse costs about 95 ms and one job makes a hundred of these calls.
# Only a successful read is kept, so a refusal is produced and printed every time it is asked
# for, and the manifest's own path is part of the key, so a caller that moves the
# CI_TOOLS_MANIFEST seam reads the file it named.
# It answers in a variable and not on stdout because a command substitution is a process of its
# own: the row a reader read inside one is a row the shell that asked for it never learns.
ci_tools__row() {
  local row=$1 manifest key
  manifest=$(ci_tools__manifest) || return 1
  key="$manifest"$'\t'"$row"
  if [ -n "${ci_tools__row_cache[$key]+held}" ]; then
    ci_tools__row_fields=${ci_tools__row_cache[$key]}
    return 0
  fi
  # A field the manifest leaves null reads as an empty string, which is the reading the tool
  # manifest check's policy (rules/conftest/ci-tools) already has of `primary:` with no value and
  # the reading every caller here is written for. Python's own `None` would reach a caller as the
  # word None: an install would fetch the URL `None` through the whole retry ladder before it read
  # the second source, and the filler would ask tar for the member `None`.
  ci_tools__row_fields=$(CI_TOOLS_ROW="$row" CI_TOOLS_FILE="$manifest" PYTHONDONTWRITEBYTECODE=1 python3 - <<'PY'
import os
import sys

import yaml

path = os.environ["CI_TOOLS_FILE"]
want = os.environ["CI_TOOLS_ROW"]
try:
    with open(path) as handle:
        document = yaml.safe_load(handle) or {}
except OSError as error:
    sys.stderr.write(f"::error::ci-tools: {want}: this run cannot read {path} ({error})\n")
    raise SystemExit(1)
# A row of `pins:` is read here too, so ci_tools_field answers a field of it. Such a row pins a
# tool no install fetches through this helper and carries no source, so a fetch of one is refused
# by the first field it lacks.
rows = {row.get("name"): row for row in (document.get("tools") or []) + (document.get("pins") or [])}
row = rows.get(want)
if row is None:
    held = ", ".join(sorted(name for name in rows if name)) or "no row at all"
    sys.stderr.write(
        f"::error::ci-tools: {want}: {path} holds no row of that name (it holds: {held})\n"
    )
    raise SystemExit(1)
registry = document.get("registry") or ""
print(f"registry\t{registry}")
for field, value in row.items():
    print(f"{field}\t{'' if value is None else value}")
PY
  ) || return 1
  ci_tools__row_cache[$key]=$ci_tools__row_fields
  return 0
}

# ci_tools__read <variable> <row> <field>: that field of that row into <variable>, which is how
# every reader inside this file asks for one. No command substitution stands between the caller
# and the cache above, so the second field of a row this process already read costs nothing.
ci_tools__read() {
  local __variable=$1 __row=$2 __field=$3 __key __value __held=''
  ci_tools__row "$__row" || return 1
  while IFS=$'\t' read -r __key __value; do
    if [ "$__key" = "$__field" ]; then
      printf -v "$__variable" '%s' "$__value"
      return 0
    fi
    __held="$__held${__held:+, }$__key"
  done <<<"$ci_tools__row_fields"
  ci_tools__error "$__row: this row of the manifest carries no field '$__field' (it carries: $__held)"
  return 1
}

ci_tools_field() {
  if [ "$#" -ne 2 ]; then
    ci_tools__error "ci_tools_field takes a row and a field, and this call gave $#"
    return 1
  fi
  local value
  ci_tools__read value "$1" "$2" || return 1
  printf '%s\n' "$value"
}

# ci_tools_github_pin <row>: that row's tool as mise's github backend and the worker image's build
# name it, github:<owner>/<repo>@<version>: the repository of the first of the row's `primary`,
# `mirror_from` and `url`, in that order, that is a GitHub release-asset address, at the row's
# version. That address's tag must be `v` and the version. tools/bazelci/pins's githubTool reads
# the worker image's JJ_TOOL, GH_STACK_TOOL and OMP_TOOL by this same rule.
ci_tools_github_pin() {
  if [ "$#" -ne 1 ]; then
    ci_tools__error "ci_tools_github_pin takes a row, and this call gave $#"
    return 1
  fi
  local row=$1 key value field version
  local -A address=()
  ci_tools__row "$row" || return 1
  while IFS=$'\t' read -r key value; do
    case $key in primary | mirror_from | url) address[$key]=$value ;; esac
  done <<<"$ci_tools__row_fields"
  ci_tools__read version "$row" version || return 1
  if [ -z "$version" ]; then
    ci_tools__error "$row: this row carries no version, so it has no github:<owner>/<repo>@<version> pin"
    return 1
  fi
  for field in primary mirror_from url; do
    [[ ${address[$field]:-} =~ ^https://github\.com/([A-Za-z0-9._-]+/[A-Za-z0-9._-]+)/releases/download/([^/]+)/[^/]+$ ]] || continue
    if [ "${BASH_REMATCH[2]}" != "v$version" ]; then
      ci_tools__error "$row: this row's $field names the tag ${BASH_REMATCH[2]}, and the row's version is $version, whose tag is v$version"
      return 1
    fi
    printf 'github:%s@%s\n' "${BASH_REMATCH[1]}" "$version"
    return 0
  done
  ci_tools__error "$row: this row names no GitHub release asset in its primary, mirror_from or url, so it has no github:<owner>/<repo>@<version> pin"
  return 1
}

# ci_tools_source_name <row> <primary|second>: the one word that source of that row is named by,
# which is the word its log line and its refusal say.
# It is what .github/actions/install-jj and .github/actions/setup-bun read their two source words
# from, so no action holds a source word of its own and a row that moves to another second source
# moves every sentence about it with one edit.
#
# `second` is the row's own `second_source` and `primary` is its own `primary_source`, and a
# word ci_tools__source_fetch below reads no source of that side with is refused rather than
# printed: that one case decides which words each side of a row is written in, so a word this
# file would name and then refuse to fetch cannot exist. Adding a source is an edit in each of
# the places ci_tools__source_fetch below names, which that one comment lists.
#
# Neither side is a constant. Most rows' primary is a GitHub release asset, the pulumi CLI's
# is get.pulumi.com and helm's is get.helm.sh, and a third party fetches the primary bytes of jj
# (mise) and of Bun (oven-sh/setup-bun), which is why those rows carry an empty `primary` and a
# `primary_source` all the same: the word is what their action says about bytes it did not fetch
# here. The row is read either way, so a call site that names no row of the manifest is refused
# here rather than answered with a word about a tool this file knows nothing of.
ci_tools_source_name() {
  if [ "$#" -ne 2 ]; then
    ci_tools__error "ci_tools_source_name takes a row and primary or second, and this call gave $#"
    return 1
  fi
  local row=$1 which=$2 word fetch
  case "$which" in
    primary) ci_tools__read word "$row" primary_source || return 1 ;;
    second) ci_tools__read word "$row" second_source || return 1 ;;
    *)
      # The row first, so a call that names no row of the manifest is refused by its own name.
      ci_tools__row "$row" || return 1
      ci_tools__error "ci_tools_source_name reads the primary or the second source of a row, and this call asked for '$which'"
      return 1
      ;;
  esac
  ci_tools__source_fetch "$row" "$which" "$word" fetch || return 1
  printf '%s\n' "$word"
}

ci_tools_digest() {
  if [ "$#" -ne 1 ]; then
    ci_tools__error "ci_tools_digest takes a row, and this call gave $#"
    return 1
  fi
  ci_tools_field "$1" digest
}

# ci_tools_rows [<second source>]: every row's name, in the manifest's own order, and only the
# rows whose `second_source` is that word where the argument is given. One reader of the
# manifest's row list, so a job's step names neither the file nor its shape.
# shellcheck disable=SC2120 # Sourced API: tool-fallback-package-blobs.sh passes the optional filter.
ci_tools_rows() {
  if [ "$#" -gt 1 ]; then
    ci_tools__error "ci_tools_rows takes an optional second source, and this call gave $#"
    return 1
  fi
  local manifest names
  manifest=$(ci_tools__manifest) || return 1
  names=$(CI_TOOLS_SECOND="${1:-}" CI_TOOLS_FILE="$manifest" PYTHONDONTWRITEBYTECODE=1 python3 - <<'PY'
import os
import sys

import yaml

path = os.environ["CI_TOOLS_FILE"]
want = os.environ["CI_TOOLS_SECOND"]
try:
    with open(path) as handle:
        document = yaml.safe_load(handle) or {}
except OSError as error:
    sys.stderr.write(f"::error::ci-tools: this run cannot read {path} ({error})\n")
    raise SystemExit(1)
for row in document.get("tools") or []:
    name = row.get("name")
    if not name:
        continue
    if want and row.get("second_source") != want:
        continue
    print(name)
PY
  ) || return 1
  [ -z "$names" ] || printf '%s\n' "$names"
}

# ci_tools_oras_row: the row of the manifest that holds ORAS for this machine, printed: `oras` on
# x86_64 and `oras-aarch64` on aarch64. On any other machine it prints nothing and returns 1, so
# each caller says what it cannot do there. .github/scripts/mirror-ci-tools.sh prepares the ORAS
# it pushes with from that row, and .github/scripts/registry-probe-manifest.sh writes that row
# into the probe's manifest, so the copier and the probe read one mapping.
# shellcheck disable=SC2120 # Sourced API: both callers pass no argument; this guard rejects extras.
ci_tools_oras_row() {
  if [ "$#" -ne 0 ]; then
    ci_tools__error "ci_tools_oras_row takes no argument, and this call gave $#"
    return 1
  fi
  case "$(uname -m)" in
    x86_64) printf 'oras\n' ;;
    aarch64 | arm64) printf 'oras-aarch64\n' ;;
    *) return 1 ;;
  esac
}

# ci_tools__hold <row> <file> <source> <digest> <what that digest is of>: holds <file> to that
# digest, saying nothing where it holds and refusing where it does not. ci_tools__verify_as
# answers a row's own `digest` with it and ci_tools__primary_open its `primary_digest`.
# ci_tools__place separately rechecks this run's staging file, with a local-failure diagnostic
# rather than a refusal of the source's bytes.
# The fifth argument is the prose saying what the digest is of, which the refusal names. It is
# empty where the digest is of the bytes themselves, which is every row's own `digest`, and the
# sentence then carries no clause.
# sha256sum reads the file on standard input, here and in ci_tools__place, because it starts its
# line with `\` where a file name it is handed holds a backslash or a line break, and the word
# read off that line would then not be the digest of the bytes.
ci_tools__hold() {
  local row=$1 file=$2 source=$3 want=$4 of=$5 read_back
  read_back=$(sha256sum < "$file") || {
    ci_tools__error "$row: $source left no file this run can read at $file — refusing"
    return 1
  }
  read_back=${read_back%% *}
  if [ "$read_back" != "$want" ]; then
    ci_tools__error "$row: the bytes from $source are not the pinned ones${of:+ for $of} (pinned sha256 $want, read sha256 $read_back) — refusing"
    return 1
  fi
  return 0
}

# ci_tools__verify_as <row> <file> <source> <digest> <what that digest is of>: that comparison
# and the line that names <source>. ci_tools_verify below answers a row's own `digest` with it,
# ci_tools__place writes the line of every fetch with it, and ci_tools_fetch_primary names the
# primary's own digest through it, so one spelling of that line serves every exit.
ci_tools__verify_as() {
  local row=$1 file=$2 source=$3 want=$4 of=$5
  ci_tools__hold "$row" "$file" "$source" "$want" "$of" || return 1
  printf 'ci-tools: %s: %s served the bytes, sha256 %s\n' "$row" "$source" "$want"
}

# ci_tools_verify <row> <file> <source>: holds <file> to the row's digest, and says so either way.
# It never deletes the file: an action calls it to hold an installed binary to its row, and the
# caller that fetched the file is the one that owns it.
ci_tools_verify() {
  if [ "$#" -ne 3 ]; then
    ci_tools__error "ci_tools_verify takes a row, a file and a source, and this call gave $#"
    return 1
  fi
  local row=$1 file=$2 source=$3 want
  ci_tools__read want "$row" digest || return 1
  ci_tools__verify_as "$row" "$file" "$source" "$want" ''
}

# ci_tools_conftest_verdict <report> <namespace> <status> <variable>: what a Conftest
# `test --output json` report and the exit status of the Conftest that wrote it say together, for
# the two gates that run Conftest and refuse on what it says: .github/scripts/check-ci-tools.sh
# and .github/actions/install-model-tools/install.sh. Each gate writes its own refusals.
# Conftest omits an empty warnings or failures array, so the report is held to the shape Conftest
# writes rather than to a summary of it: an array of at least one result, each of <namespace>,
# whose successes counter is a whole number, whose failures and warnings are messages and which
# carries no exception, with at least one rule evaluated across them. The report's count of
# failures goes into <variable>.
# It returns 0 where the two agree on a verdict: status 0 with no failure is a pass, and status 1
# with at least one is a domain denial. It returns 1 where the report is not such a report, and 2
# where the status is any other, whatever the report holds; each is an evaluation failure.
ci_tools_conftest_verdict() {
  if [ "$#" -ne 4 ]; then
    ci_tools__error "ci_tools_conftest_verdict takes a report, a namespace, a status and a variable, and this call gave $#"
    return 1
  fi
  local __report=$1 __namespace=$2 __status=$3 __variable=$4 __failures
  jq -e --arg namespace "$__namespace" '
    type == "array" and length > 0 and
    all(.[]; type == "object" and .namespace == $namespace and
      (.successes | type == "number" and . >= 0 and floor == .) and
      (.failures == null or (.failures | type == "array" and all(.[]; type == "object" and (.msg | type == "string")))) and
      (.warnings == null or (.warnings | type == "array" and all(.[]; type == "object" and (.msg | type == "string")))) and
      (.exceptions == null or (.exceptions | type == "array" and length == 0))) and
    ([.[] | .successes + ((.failures // [])|length) + ((.warnings // [])|length)] | add) > 0
  ' "$__report" > /dev/null 2>&1 || return 1
  __failures=$(jq '[.[].failures[]?] | length' "$__report") || return 1
  printf -v "$__variable" '%s' "$__failures"
  if { [ "$__status" -eq 0 ] && [ "$__failures" -eq 0 ]; } ||
    { [ "$__status" -eq 1 ] && [ "$__failures" -gt 0 ]; }; then
    return 0
  fi
  return 2
}

ci_tools__tempfile() {
  local row=$1 directory
  directory=${RUNNER_TEMP:-${TMPDIR:-/tmp}}
  mktemp "$directory/ci-tools-${row//[^A-Za-z0-9._-]/-}.XXXXXX"
}

# ci_tools_curl <file> <max_time> <url> [curl argument…]: the fetch of a release asset and of an
# address a second source writes, following redirects, and the one
# .github/scripts/mirror-ci-tools.sh makes for the asset it copies, so the bytes a copy is filled
# with are fetched under the ladder an install reads them under. It carries no credential and
# reads curl's configuration file as curl does. Every request to a registry or its store puts
# `-q` first instead and reads none, for the reason ci_tools__curl_held gives: the token and blob
# GETs go through ci_tools__curl_held and the store's GET through ci_tools__curl_store below,
# under this same ladder, and ci_tools_registry_head's HEADs make one attempt each.
# `--fail` is what keeps a 504's body out of <file>, `--retry 7 --retry-all-errors` rides out a
# flap of the service, and `--max-time` bounds one attempt, so a hung attempt becomes the exit
# code that sends the caller to the second source. Exit 23 is the one exit that sends it
# nowhere: ci_tools__curl_report below reads it as this run's own write error, and the caller
# refuses where it stands.
#
# `--retry-max-time 60` bounds the ladder as a whole, and it is the bound on when a new attempt
# may start: an attempt already running when the minute is over still finishes under
# `--max-time`, and curl starts no attempt after it.
# What it buys is the hang. Without it a host that accepts and sends nothing costs the whole
# ladder — eight attempts of `--max-time` 60 s plus a back-off of 1, 2, 4, 8, 16, 32 and 64 s —
# which is about ten minutes for one row, while many jobs of .github/workflows/ci.yaml carry
# `timeout-minutes: 10`.
# Against a source that answers 504 at once, it buys almost nothing: the back-off alone reaches
# the minute, so the ladder is one attempt shorter.
# Measured at the manifest's `max_time` of 60, against a source that refuses at once, as a 504
# does, the bound makes 7 attempts. Their back-off is 1+2+4+8+16+32, so that ladder costs 63 s.
# Without the bound the same source makes 8 attempts, which is that back-off plus 64 s, or 127 s.
# The 63 s was measured twice. One such ladder against a port that refuses at once took 1m3.064s
# and exited 7. And in a run of the tool fallback job the two kinds of step are apart by a factor
# of two: seven of the eight negative controls each drive two ladders, because their primary
# meets the fault and their second source is a dead port, and measured 126 to 127 s, while seven
# of the head's own installs and seven of the second-source cases each drive one and measured 63
# to 65 s (73 s and 72 s for jj, which carry mise's own 10 s). So 126 s is two ladders and not one.
# The eighth of each is Bun, whose primary oven-sh/setup-bun fetches as a Node action and not
# through this function: its negative control drives one ladder, against the dead port, after
# that action's own failed download, and measured 104 s, while its head install and its
# second-source case drive none, because npm answers, and measured 23 s and 30 s.
# The hang is the other shape. It costs 124 s with the bound, where the ladder without the
# bound costs about ten minutes. So a row's primary costs about one minute before the second
# source is read against a source that refuses at once, and about two minutes against a host
# that hangs. Both are inside every ci.yaml budget.
# ci_tools__ladder: those retry flags, which every fetch of this file hands curl after its own
# `-fsSL` or `-fsS` and before its `--max-time`, so no two fetches can drift apart on them.
declare -ga ci_tools__ladder=(--retry 7 --retry-all-errors --retry-max-time 60)

ci_tools_curl() {
  local file=$1 max_time=$2 url=$3
  shift 3
  curl -fsSL "${ci_tools__ladder[@]}" --max-time "$max_time" -o "$file" "$@" "$url"
}

# ci_tools__curl_store <file> <max_time> <url> [curl argument…]: ci_tools_curl for the request
# that reads the store a registry's redirect names, which carries no credential: the same ladder
# and `-L`, with `-q` first, so no curl configuration file sends that store a header or a
# credential this run never gave it.
ci_tools__curl_store() {
  local file=$1 max_time=$2 url=$3
  shift 3
  curl -q -fsSL "${ci_tools__ladder[@]}" --max-time "$max_time" -o "$file" "$@" "$url"
}

# ci_tools__curl_held <file> <max_time> <url> [curl argument…]: ci_tools_curl for a request whose
# answer decides what this run trusts: the token request, whose answer is the bearer of the blob
# request, and the blob request, which carries that bearer. It is the same ladder less `-L`, so
# curl follows no redirect and the bearer reaches the origin <url> names and no origin a
# `Location` names. curl's own rule drops an `Authorization` header on a redirect to another
# host, port or scheme, but a fetch that leans on it still hands the other origin a request,
# takes that origin's answer as the package's, and is only as safe as the curl a runner has.
# It writes `<status> <redirect address>` on standard output, the address empty where the answer
# is no redirect. `--fail` makes a 4xx or 5xx curl exit 22, so exit 0 is a 2xx or a 3xx,
# and a 3xx is one answer, which no `--retry` repeats. The caller reads that line: the token
# request refuses a redirect, and the blob request follows it in a request handed no credential.
# A line that names a redirect is printed through ci_tools__redirect_target, which keeps the
# address's scheme, host and port and drops its path, its query and any user part, and the line
# goes nowhere else. The blob request carries its bearer as a header, which no address holds.
# `-q` comes first because curl reads ~/.curlrc before its command line and `-q` there is the one
# way to read none: a .curlrc that names `location` or `location-trusted` would make this call
# follow the redirect, and location-trusted would send it the bearer.
ci_tools__curl_held() {
  local file=$1 max_time=$2 url=$3
  shift 3
  curl -q -fsS "${ci_tools__ladder[@]}" --max-time "$max_time" -o "$file" \
    -w '%{http_code} %{redirect_url}' "$@" "$url"
}

# ci_tools__redirect_target <address>: what a line names of the address a redirect points at, its
# scheme and its host and port alone, since the path and the query can carry a signed grant and
# the user part a credential; and `no address` where the redirect named none.
ci_tools__redirect_target() {
  local url=$1 authority
  if [ -z "$url" ]; then
    printf 'no address\n'
    return 0
  fi
  authority=${url#*://}
  authority=${authority%%[/?#]*}
  printf '%s://%s\n' "${url%%://*}" "${authority##*@}"
}

# ci_tools__store_proto: the protocols the request after a registry's redirect may use, for curl's
# `--proto`. That request names the store's address as a command-line URL, where curl's redirect
# protocol filter does not apply, so without it a `Location` of file://, gopher://, dict://, scp://
# or sftp:// would be read. It is https alone, and https and http under CI_TOOLS_REDIRECT_HTTP=1,
# which .github/scripts/ci-tools.test.sh and .github/scripts/mirror-ci-tools.test.sh set for their
# http stand-ins and which no workflow and no action sets.
ci_tools__store_proto() {
  if [ "${CI_TOOLS_REDIRECT_HTTP:-}" = 1 ]; then
    printf '=http,https\n'
  else
    printf '=https\n'
  fi
}

ci_tools__store_address() {
  case $1 in
    https://*) return 0 ;;
    http://*) [ "${CI_TOOLS_REDIRECT_HTTP:-}" = 1 ] ;;
    *) return 1 ;;
  esac
}

# ci_tools__curl_report <curl's exit> <the file curl was given> <what every other exit says>:
# the sentence that exit is reported in, printed, and the status the caller returns with it.
# It is this file's one reader of a curl exit, so the four fetches that make one — the
# primary's, the second source's, the ghcr blob's with the token request before it, and the
# npm tarball's — say one thing about a local write error.
# Exit 23 is curl's own, and the one cause a fetch can prove: this run could not write that
# file, and the sentence says that and nothing of any source or the bytes it serves. The status
# is that 23, which a caller reads to refuse rather than fetch again elsewhere.
# Every other exit keeps the sentence its caller wrote and returns 1: the bytes did not arrive,
# and nothing here says why.
ci_tools__curl_report() {
  local status=$1 file=$2 otherwise=$3
  if [ "$status" -eq "$ci_tools_write_error" ]; then
    printf 'this run could not write %s (curl exit %s), which says nothing about any source or the bytes it serves\n' \
      "$file" "$status"
    return "$ci_tools_write_error"
  fi
  printf '%s\n' "$otherwise"
  return 1
}

ci_tools_github_url() {
  local url=$1
  case "$url" in
    https://github.com/*) printf '%s\n' "${CI_TOOLS_GITHUB_BASE:-https://github.com}${url#https://github.com}" ;;
    *) printf '%s\n' "$url" ;;
  esac
}

# ci_tools__seamed_url <url>: that URL with the CI_TOOLS_URL_BASE seam in place of its scheme and
# host, and the URL as it was written where that seam is empty, which is every CI job. It is the
# one reader of that seam, as ci_tools__ghcr is of CI_TOOLS_GHCR_BASE.
# It replaces a scheme and a host where ci_tools_github_url replaces one literal prefix, because
# a row's `second_url` is the whole address one service serves that row's bytes at and no one
# prefix every such row begins with: PyPI's host is not get.pulumi.com's.
ci_tools__seamed_url() {
  local url=$1 base=${CI_TOOLS_URL_BASE:-} path
  if [ -z "$base" ]; then
    printf '%s\n' "$url"
    return 0
  fi
  path=${url#*://}
  case "$path" in
    */*) path=/${path#*/} ;;
    *) path='' ;;
  esac
  printf '%s%s\n' "${base%/}" "$path"
}

# ci_tools__place <row> <file> <dest> <source> [<digest> [<what that digest is of>]]: the one end
# of a successful fetch. It verifies the digest before the bytes reach <dest>, so a mismatch
# leaves nothing there, and it removes <file> on every path, which is a temporary file of this
# run under RUNNER_TEMP.
# With no digest it is the row's own, which is the digest every fetch of a row's bytes places
# them under. ci_tools_fetch_primary names the primary's own digest instead, because the archive
# it places is not the file that row's `digest` is of.
# The verified bytes are published by a rename inside <dest>'s own directory and by nothing
# else: <file> is moved over a staging file beside <dest>, made with mktemp, which is held to the
# digest a second time, and `mv -T` puts that staging file over <dest>. RUNNER_TEMP may be
# another filesystem than <dest>'s, where a move is a copy a reader can find half done: the first
# move makes that copy at the staging name, which no reader opens, and the second hash reads the
# bytes it wrote. `-T` refuses a <dest> that is a directory rather than putting the file inside
# it. <file> is a mktemp of this run as the staging file is, and a move keeps a file's mode on
# either filesystem, so <dest> takes the mode mktemp gives a new file. A staging file this run
# cannot make, a move into it this run cannot make and a move onto <dest> it cannot make are
# refused as faults of this run, which name the source that served the pinned bytes and claim
# nothing against it, and each removes the staging file, so nothing new is at <dest> or beside
# it. A file at <dest> before the call stays as it was on every refusal.
ci_tools__place() {
  local row=$1 file=$2 dest=$3 source=$4 digest=${5:-} of=${6:-} stage read_back
  if [ -z "$digest" ] && ! ci_tools__read digest "$row" digest; then
    rm -f -- "$file"
    return 1
  fi
  if ! ci_tools__verify_as "$row" "$file" "$source" "$digest" "$of"; then
    rm -f -- "$file"
    return 1
  fi
  if ! stage=$(mktemp "$(dirname -- "$dest")/.ci-tools-${row//[^A-Za-z0-9._-]/-}.XXXXXX"); then
    rm -f -- "$file"
    ci_tools__error "$row: $source served the pinned bytes, and this run could not make a staging file beside $dest to publish them through, which says nothing about $source — refusing"
    return 1
  fi
  if ! mv -fT -- "$file" "$stage"; then
    rm -f -- "$file" "$stage"
    ci_tools__error "$row: $source served the pinned bytes, and this run could not move them to its staging file $stage beside $dest, which says nothing about $source — refusing"
    return 1
  fi
  read_back=$(sha256sum < "$stage") || read_back=''
  read_back=${read_back%% *}
  if [ "$read_back" != "$digest" ]; then
    rm -f -- "$stage"
    ci_tools__error "$row: $source served the pinned bytes, and what this run moved to its staging file $stage beside $dest is not those bytes (read sha256 ${read_back:-of nothing}), which is a fault of this run and says nothing about $source — refusing"
    return 1
  fi
  if ! mv -fT -- "$stage" "$dest"; then
    rm -f -- "$stage"
    ci_tools__error "$row: $source served the pinned bytes, and this run could not move them from its staging file onto $dest, which says nothing about $source — refusing"
    return 1
  fi
  return 0
}

# Read the whole answer before printing, so a second document or malformed tail yields no token.
# Only an object's non-empty string token can become a bearer.
ci_tools_token_of() {
  jq -ser '
    select(length == 1) | .[0] | objects | .token | strings | select(length > 0)
  ' "$1" 2>/dev/null
}

# ci_tools_ghcr_token [<max_time>]: the anonymous `pull` token for the package the manifest's
# `registry:` names. An empty argument takes the default bound.
#
# The package is public to read, so the token is minted with no credential at all, and ghcr.io
# answers one for it and refuses a blob without it. Every read of the package carries it: an
# install's fetch of a copy, the tool-fallback job's HEADs, and
# .github/scripts/mirror-ci-tools.sh's HEADs and its read of a blob whose tag it repairs. That
# copier writes with verified ORAS, which reads the existing Docker login and mints its own push
# token.
# This helper's requests carry only anonymous pull bearers, never that push credential.
#
# Prints the token, and prints what happened and returns non-zero where the request or the read
# of its answer failed, as the fetch functions below do, so a caller holds the sentence rather
# than a half-read token. A request this run could not write the answer to, or a temporary file
# it could not make for that answer, returns the write error itself.
# The request follows no redirect (ci_tools__curl_held): ghcr.io answers it itself (200,
# measured 2026-11-17), and the token it answers is the bearer of every request after it, so a
# token another origin answered is no token of this run.
ci_tools_ghcr_token() {
  if [ "$#" -gt 1 ]; then
    ci_tools__error "ci_tools_ghcr_token takes an optional per-attempt bound, and this call gave $#"
    return 1
  fi
  local registry
  ci_tools__registry registry || return 1
  ci_tools__ghcr_token "$registry" "${1:-}"
}

# ci_tools__ghcr_token <registry> [<max_time>]: that token for the package <registry> names, as
# ci_tools_ghcr_token above describes it. ci_tools__fetch_ghcr hands it the registry of the row
# it fetches, which that row's read already holds, so a fetch of a copy reads the manifest's row
# list no second time.
ci_tools__ghcr_token() {
  local registry=$1 max_time=${2:-60} base path url token_file token answer status=0
  ci_tools__ghcr "$registry" base path
  token_file=$(ci_tools__tempfile ghcr-token) || {
    printf 'this run could not make a temporary file for the pull token, which says nothing about any source\n'
    return "$ci_tools_write_error"
  }
  url="$base/token?service=ghcr.io&scope=repository:$path:pull"
  answer=$(ci_tools__curl_held "$token_file" "$max_time" "$url") || status=$?
  if [ "$status" -ne 0 ]; then
    rm -f -- "$token_file"
    ci_tools__curl_report "$status" "$token_file" \
      "the pull token request failed (curl exit $status)"
    return
  fi
  case $answer in
    3*)
      rm -f -- "$token_file"
      printf 'the pull token request answered %s, a redirect to %s, which this run does not follow\n' \
        "${answer%% *}" "$(ci_tools__redirect_target "${answer#* }")"
      return 1
      ;;
  esac
  token=$(ci_tools_token_of "$token_file") || token=''
  rm -f -- "$token_file"
  if [ -z "$token" ]; then
    printf 'the pull token request answered no .token this run could read\n'
    return 1
  fi
  printf '%s\n' "$token"
}

# ci_tools__registry <variable>: the package every ghcr copy lives in, which the manifest names
# once for the whole file, into that variable. Every row carries it, so the first row answers
# for all of them.
ci_tools__registry() {
  local __variable=$1 first
  first=$(ci_tools_rows) || return 1
  first=${first%%$'\n'*}
  if [ -z "$first" ]; then
    ci_tools__error "the manifest holds no row, so this run cannot read the package the copies live in"
    return 1
  fi
  ci_tools__read "$__variable" "$first" registry
}

ci_tools_registry() {
  if [ "$#" -ne 0 ]; then
    ci_tools__error "ci_tools_registry takes no argument, and this call gave $#"
    return 1
  fi
  local registry
  ci_tools__registry registry || return 1
  printf '%s\n' "$registry"
}

ci_tools__ghcr() {
  local registry=$1 __base=$2 __path=$3
  printf -v "$__base" '%s' "${CI_TOOLS_GHCR_BASE:-https://ghcr.io}"
  printf -v "$__path" '%s' "${registry#*/}"
}

ci_tools__registry_url() {
  local base path
  ci_tools__ghcr "$1" base path
  printf '%s/v2/%s\n' "$base" "$path"
}

# shellcheck disable=SC2120 # Sourced API: mirror-ci-tools.sh calls with no arguments; this guard rejects extras.
ci_tools_registry_url() {
  if [ "$#" -ne 0 ]; then
    ci_tools__error "ci_tools_registry_url takes no argument, and this call gave $#"
    return 1
  fi
  local registry
  ci_tools__registry registry || return 1
  ci_tools__registry_url "$registry"
}

ci_tools_blob_url() {
  if [ "$#" -ne 1 ]; then
    ci_tools__error "ci_tools_blob_url takes a row, and this call gave $#"
    return 1
  fi
  local row=$1 digest registry registry_url
  # The row first, so a call that names no row of the manifest is refused by its own name
  # rather than by the package it has no row in.
  ci_tools__read digest "$row" digest || return 1
  ci_tools__read registry "$row" registry || return 1
  registry_url=$(ci_tools__registry_url "$registry") || return 1
  printf '%s/blobs/sha256:%s\n' "$registry_url" "$digest"
}

# ci_tools_registry_head <token> <headers> <url> [curl argument…]: the HTTP status of one HEAD of
# the package, with <token> as its bearer and the answer's headers in the file <headers>. It is
# the HEAD .github/scripts/mirror-ci-tools.sh reads a blob and a tag with, and the one the
# tool fallback proof (//.github/ci/jobs:tool_fallback_test) reads each copy with. The curl
# arguments, an `Accept` header for a manifest, carry no credential.
# The bearer reaches curl on standard input from printf, a shell builtin, so it is in no
# process's command line, and it goes with the first request alone, which follows no redirect.
# ghcr.io answers a HEAD of a blob and of a manifest itself (200, measured 2026-11-17 for every
# ghcr-mirror row), but a registry may answer a HEAD of a blob with a redirect to the store that
# holds it, as ghcr.io answers a GET. Such a redirect is followed in a request of its own, handed
# no bearer, and the status printed is that of its last answer, whose headers are the ones
# <headers> then holds. That request reads a store at an https address alone
# (ci_tools__store_address and ci_tools__store_proto above). A redirect that names no address,
# or an address of another scheme, is printed as its own status, which no caller reads as a
# copy, beside a refusal that names it. A request the service did not answer at all reads 000.
# Both requests put `-q` first, for the reason ci_tools__curl_held gives.
ci_tools_registry_head() {
  if [ "$#" -lt 3 ]; then
    ci_tools__error "ci_tools_registry_head takes a token, a headers file and a URL, and this call gave $#"
    return 1
  fi
  local token=$1 headers=$2 url=$3 answer status location
  shift 3
  answer=$(printf 'Authorization: Bearer %s' "$token" |
    curl -q -sS -o /dev/null -D "$headers" -w '%{http_code} %{redirect_url}' -I -H @- "$@" "$url") ||
    answer=000
  status=${answer%% *}
  case $status in
    3*)
      location=${answer#* }
      if [ -z "$location" ]; then
        ci_tools__error "a HEAD of $url answered $status, a redirect that names no address"
      elif ! ci_tools__store_address "$location"; then
        ci_tools__error "a HEAD of $url answered $status, a redirect to $(ci_tools__redirect_target "$location"), which this run does not follow: it reads a store at an https address alone"
      else
        status=$(curl -q -sS --proto "$(ci_tools__store_proto)" -o /dev/null -D "$headers" -w '%{http_code}' \
          -I -L "$@" "$location") || status=000
      fi
      ;;
  esac
  printf '%s\n' "$status"
}

# ci_tools__fetch_ghcr <row> <side> <max_time> <file>: the row's blob from the copy in the
# package the manifest's `registry:` names, read with the anonymous pull token above. The blob
# is already the bytes the digest names, so nothing is taken out of it.
# The side is the second argument of every source fetch and this one does not read it: the list
# in ci_tools__source_fetch reads `ghcr-mirror` as a second source and no row's primary.
# Prints what happened, and returns non-zero, where the service did not serve the bytes, and
# returns the write error itself where this run is what could not write the token or the blob.
ci_tools__fetch_ghcr() {
  local row=$1 max_time=$3 file=$4
  local url registry token answer location status=0
  url=$(ci_tools_blob_url "$row") || return 1
  ci_tools__read registry "$row" registry || return 1
  # The token helper prints what went wrong in place of a token, and this is the caller that
  # reports it: the sentence belongs in the refusal this row's fetch builds, and its status
  # carries a write error of that request back unread.
  token=$(ci_tools__ghcr_token "$registry" "$max_time") || status=$?
  if [ "$status" -ne 0 ]; then
    printf '%s\n' "$token"
    return "$status"
  fi
  # The bearer reaches curl on standard input from printf, a shell builtin, so it is in no
  # process's command line, and it goes with this one request, which follows no redirect.
  # ghcr.io answers a blob's GET with a 307 to pkg-containers.githubusercontent.com, the store
  # that holds it (measured 2026-11-17 for the crane and changie rows), and the address it names
  # carries a grant of its own. So the store is read in a request of its own, handed no header,
  # and the bearer reaches the package and no other origin. That request reads a store at an
  # https address alone (ci_tools__store_address and ci_tools__store_proto above): the `-L` this
  # request had left the scheme to curl's redirect filter, which refuses file://.
  answer=$(printf 'Authorization: Bearer %s' "$token" |
    ci_tools__curl_held "$file" "$max_time" "$url" -H @-) || status=$?
  if [ "$status" -ne 0 ]; then
    ci_tools__curl_report "$status" "$file" "the blob request failed (curl exit $status)"
    return
  fi
  case $answer in
    3*)
      location=${answer#* }
      if [ -z "$location" ]; then
        printf 'the blob request answered %s, a redirect that names no address\n' "${answer%% *}"
        return 1
      fi
      if ! ci_tools__store_address "$location"; then
        printf 'the blob request answered %s, a redirect to %s, which this run does not follow: it reads a store at an https address alone\n' \
          "${answer%% *}" "$(ci_tools__redirect_target "$location")"
        return 1
      fi
      ci_tools__curl_store "$file" "$max_time" "$location" --proto "$(ci_tools__store_proto)" || status=$?
      if [ "$status" -ne 0 ]; then
        ci_tools__curl_report "$status" "$file" \
          "the blob request answered ${answer%% *}, a redirect to $(ci_tools__redirect_target "$location"), and that store did not serve the blob (curl exit $status)"
        return
      fi
      ;;
  esac
  return 0
}

# ci_tools__fetch_npm <row> <side> <max_time> <file>: the row's binary out of the npm package
# upstream publishes it in. npm needs no copy of ours: it is a service every job already
# reaches, and it holds the same binary upstream puts in the GitHub zip.
# The side goes unread here for the reason it goes unread above: `npm` is a second source and
# no row's primary.
# The member is taken out with ci_tools_extract below, which the tarball's own `.tgz` address
# sends to `tar -xO`: one extractor for every archive this file reads, so a tarball that does
# not give that member up is refused in the sentence that names the member and the address it
# came from, and says that npm served the bytes.
# Prints what happened, and returns non-zero, where the service did not serve the bytes;
# returns ci_tools__served_refused where it served a tarball the member did not come out of;
# and returns the write error itself where this run is what could not make or write a file.
ci_tools__fetch_npm() {
  local row=$1 max_time=$3 file=$4
  local base=${CI_TOOLS_NPM_BASE:-https://registry.npmjs.org}
  local package version member tarball url status=0
  ci_tools__read package "$row" npm_package || return 1
  ci_tools__read version "$row" version || return 1
  ci_tools__read member "$row" npm_member || return 1
  tarball=$(ci_tools__tempfile "$row-npm") || {
    printf 'this run could not make a temporary file for the package tarball, which says nothing about any source\n'
    return "$ci_tools_write_error"
  }
  # npm serves a scoped package's tarball under the package name without its scope.
  url="$base/$package/-/${package##*/}-$version.tgz"
  ci_tools_curl "$tarball" "$max_time" "$url" || status=$?
  if [ "$status" -ne 0 ]; then
    rm -f -- "$tarball"
    ci_tools__curl_report "$status" "$tarball" \
      "the package tarball request failed (curl exit $status)"
    return
  fi
  ci_tools__take_member "$tarball" "$member" "$file" "$url"
}

# ci_tools__take_member <archive> <member> <file> <url>: that member of the archive a second
# source served, at <file>, with the archive removed whichever way it answers. It is how both
# fetches of a second source that names a member answer for what came of the bytes: where the
# member did not come out it prints why and returns ci_tools__served_refused, since the source
# served the bytes and those bytes are what failed, and it returns the write error itself where
# this run could not write <file>.
ci_tools__take_member() {
  local archive=$1 member=$2 file=$3 url=$4 report status=0
  report=$(ci_tools_extract "$archive" "$member" "$file" "$url") || status=$?
  rm -f -- "$archive"
  [ "$status" -ne 0 ] || return 0
  printf '%s\n' "$report"
  if [ "$status" -eq "$ci_tools_write_error" ]; then
    return "$status"
  fi
  return "$ci_tools__served_refused"
}

# ci_tools_extract <archive> <member> <destination> <url>: that member of that archive at
# <destination>. The address the archive came from decides how it is read, and not the archive's
# own path, which is a temporary file of this run and carries no suffix: a `.whl` or a `.zip`
# with `unzip -p`, and anything else with `tar -xO`, which is how the npm fetch above reads its
# tarball. GNU tar finds the compression of a file it reads itself, gzip and xz alike.
# Prints what happened, and returns non-zero, where the member did not come out, so the caller
# refuses by the member and the archive rather than by the digest of an empty file. A failure
# leaves nothing at <destination>, the bytes a reader had already written there included, so the
# promise this file's header makes holds for a caller that hands this function the destination
# itself and not a temporary file of its own.
# OF THE CAUSES THIS FILE'S HEADER NAMES, THIS FUNCTION PROVES TWO, and refuses every other
# failure with the reader's exit and its own words and no cause:
#
#   A destination this run cannot write is the local write fault on this side, and it answers
#   with the write error, so no caller reads it as anything a source did. It is proved by the
#   pre-check both arms share, before a byte of either archive is read, where bash says on
#   stderr why the destination could not be opened; and in the zip arm by the write of the
#   member itself, which `cat` makes and refuses with an exit of its own. unzip 6.00's `-p`
#   exits 0 where every write of what it took out failed (measured 2026-12-07 with a 3 MB member
#   and /dev/full), so without `cat` a full disk would reach the digest check as bytes that are
#   not the pinned ones, which would be a claim against the source.
#   A member the archive does not hold is unzip's exit 11, which its manual gives for no
#   matching file. unzip reads <member> as a pattern, in which `*`, `?` and `[` match more than
#   themselves; no member a row names holds one, and where one did, what came out would be held
#   to the row's digest all the same.
#
# unzip's other exits are refused in its own words and with no cause: 2 is what it answers a
# member whose CRC no longer matches, after it wrote that member's bytes, and 9 a file that is
# no zip, but its manual gives each a class of fault and not a cause. `tar -xO` answers an absent
# member, a damaged stream and a destination that filled up part way through the write with the
# same exit 2 — one changed byte breaks the gzip framing — so the tar arm never names a cause and
# quotes what tar said. Nothing unverified is installed in any of them: this returns non-zero and
# the caller places nothing.
# It is public because .github/scripts/mirror-ci-tools.sh takes a row's `mirror_member` out of the
# asset it fetched, and the oras executable out of its ORAS row's verified archive, with it: a
# second extractor there would be a second rule for how an archive is read. tools/citoolsproof
# reads the member of a primary archive it staged with a Go reader of its own (payload_layout.go's
# payloadOpenMember), which picks the format by the archive's first bytes rather than by the
# address.
ci_tools_extract() {
  local archive=$1 member=$2 destination=$3 url=$4 name said statuses status=0
  # The one failure of this run either arm can prove before a byte of the archive is read: a
  # destination this run cannot even open. It guards both arms, because neither reader may call
  # the archive's bytes into question for a file this runner would not let it write.
  if ! : > "$destination"; then
    printf 'this run cannot write %s, so %s was never read for %s, and nothing here is a statement about the bytes that address served\n' \
      "$destination" "$url" "$member"
    return "$ci_tools_write_error"
  fi
  # The suffix is read off the address with no query and no fragment, which PyPI writes.
  name=${url%%\?*}
  name=${name%%#*}
  case "$name" in
    *.whl | *.zip)
      # unzip's own words and the write's are kept rather than discarded: they are the only
      # thing that says what went wrong. The subshell sets its own options, whatever the
      # caller's, so the two exits are read from PIPESTATUS and printed on the last line.
      said=$(
        set +e +o pipefail
        exec 2>&1
        unzip -p "$archive" "$member" | cat > "$destination"
        printf '\n%s %s' "${PIPESTATUS[0]}" "${PIPESTATUS[1]}"
      )
      statuses=${said##*$'\n'}
      said=$(ci_tools__one_line "${said%$'\n'*}")
      if [ "${statuses#* }" -ne 0 ]; then
        rm -f -- "$destination"
        printf 'this run could not write %s with what unzip took out of the archive at %s for %s (cat exit %s: %s), which says nothing about the bytes that address served\n' \
          "$destination" "$url" "$member" "${statuses#* }" "$said"
        return "$ci_tools_write_error"
      fi
      status=${statuses% *}
      if [ "$status" -eq 11 ]; then
        rm -f -- "$destination"
        printf 'the archive at %s holds no %s (unzip exit 11: %s)\n' "$url" "$member" "$said"
        return 1
      fi
      if [ "$status" -ne 0 ]; then
        rm -f -- "$destination"
        printf 'the archive at %s did not give up %s (unzip exit %s: %s)\n' "$url" "$member" "$status" "$said"
        return 1
      fi
      ;;
    *)
      # tar's own words go to the sentence and its output to the destination: stderr is pointed
      # at the substitution before stdout is pointed at the file.
      said=$(tar -xOf "$archive" "$member" 2>&1 > "$destination") || status=$?
      if [ "$status" -ne 0 ]; then
        rm -f -- "$destination"
        printf 'the archive at %s did not give up %s (tar exit %s: %s)\n' \
          "$url" "$member" "$status" "$(ci_tools__one_line "$said")"
        return 1
      fi
      ;;
  esac
  return 0
}

# ci_tools__one_line <text>: the lines of what a command printed, each without the blanks that
# start and end it, joined by `; `, so a refusal that quotes a reader is one annotation line.
ci_tools__one_line() {
  local line joined=''
  while IFS= read -r line; do
    line=${line#"${line%%[![:space:]]*}"}
    line=${line%"${line##*[![:space:]]}"}
    [ -z "$line" ] || joined="$joined${joined:+; }$line"
  done <<<"$1"
  printf '%s\n' "${joined:-it printed nothing}"
}

# ci_tools__fetch_address <row> <side> <max_time> <file> <seam>: the bytes one URL of the row
# serves, into <file>, with that URL put through <seam> first. It is how every source this file
# reads at an address of its own is fetched, and the word decides only which seam that is:
# ci_tools__fetch_release below passes ci_tools_github_url and ci_tools__fetch_url passes
# ci_tools__seamed_url.
#
# The side decides which fields are read. `second` reads `second_url` and takes `second_member`
# out of what arrived, because the bytes the row's own `digest` answers for are that member.
# `primary` reads `primary` and takes nothing out: the archive is held to the row's
# `primary_digest` first, and ci_tools__primary_open does that and then takes `primary_member`
# out, so one place takes the primary's member out whatever word the primary is written in.
#
# Prints what happened, and returns non-zero, where the service did not serve the bytes;
# returns ci_tools__served_refused where it served an archive the member did not come out of;
# and returns the write error itself where this run is what could not make or write a file.
ci_tools__fetch_address() {
  local row=$1 side=$2 max_time=$3 file=$4 seam=$5
  local url address member='' archive='' target=$file status=0
  if [ "$side" = primary ]; then
    ci_tools__read url "$row" primary || return 1
  else
    ci_tools__read url "$row" second_url || return 1
    ci_tools__read member "$row" second_member || return 1
  fi
  if [ -n "$member" ]; then
    archive=$(ci_tools__tempfile "$row-archive") || {
      printf 'this run could not make a temporary file for the archive at %s, which says nothing about any source\n' "$url"
      return "$ci_tools_write_error"
    }
    target=$archive
  fi
  address=$("$seam" "$url")
  ci_tools_curl "$target" "$max_time" "$address" || status=$?
  if [ "$status" -ne 0 ]; then
    [ -z "$archive" ] || rm -f -- "$archive"
    # The word of the source stands before this sentence wherever it is printed, so what is
    # left to say is what curl did, which is what the primary's line has said since this file
    # read one source. The one exit that says more is the write error, and ci_tools__curl_report
    # is where this file says it.
    ci_tools__curl_report "$status" "$target" "curl exit $status"
    return
  fi
  [ -n "$member" ] || return 0
  ci_tools__take_member "$archive" "$member" "$file" "$url"
}

ci_tools__fetch_release() {
  ci_tools__fetch_address "$1" "$2" "$3" "$4" ci_tools_github_url
}

ci_tools__fetch_url() {
  ci_tools__fetch_address "$1" "$2" "$3" "$4" ci_tools__seamed_url
}

# ci_tools__source_fetch <row> <primary|second> <source word> <variable>: the function that
# reads that word on that side, into <variable>, and a refusal naming the row, the field it was
# written in and the words that side is written in where this file reads none.
# It is the one list of the words a source is written in, and it is read for both sides:
# ci_tools_fetch and ci_tools__second_source fetch a row's bytes with the function it answers,
# and ci_tools_source_name above prints a row's word only where it answers one, so a word the
# manifest carries and no source of this file reads is refused by both, in one sentence.
# `ghcr-mirror` and `npm` answer on the second side alone, which is what makes a row whose
# `primary_source` is one of them a refusal that names the side it was written on.
#
# THE PLACES OF THIS TREE THAT DECIDE A SOURCE WORD:
#
#   - This case decides which fetch function reads a word on each side.
#   - .github/ci-tools.schema.json defines source enums and conditional fields.
#     rules/conftest/ci-tools/ci_tools.rego defines URL-source classification and host rules.
#   - `tools/citoolsproof/payload.go#payloadRoute` maps a source word to an origin route.
#   - `tools/citoolsproof/origin.go` serves those routes from the staged payload tree.
ci_tools__source_fetch() {
  local row=$1 side=$2 word=$3 __variable=$4
  case "$side/$word" in
    */github-release) printf -v "$__variable" '%s' ci_tools__fetch_release ;;
    */pypi | */pulumi-releases | */helm-releases) printf -v "$__variable" '%s' ci_tools__fetch_url ;;
    second/ghcr-mirror) printf -v "$__variable" '%s' ci_tools__fetch_ghcr ;;
    second/npm) printf -v "$__variable" '%s' ci_tools__fetch_npm ;;
    primary/*)
      ci_tools__error "$row: the manifest's primary_source is '$word', and this file reads github-release, pypi, pulumi-releases and helm-releases as a primary"
      return 1
      ;;
    *)
      ci_tools__error "$row: the manifest's second_source is '$word', and this file reads github-release, ghcr-mirror, npm, pypi, pulumi-releases and helm-releases"
      return 1
      ;;
  esac
}

# ci_tools__second_source <row> <dest> <the primary's word> <what the primary did>: the second
# source alone. The last two arguments are empty where there was no primary to try, and the
# refusal then names one source.
# A local write fault of this run is refused here in the words ci_tools_fetch refuses it in, and
# that refusal names no source as what failed. A second source that served bytes the member then
# did not come out of is refused as that: the sentence says it served the bytes and what failed,
# since "no source served the bytes" would be false of it.
ci_tools__second_source() {
  local row=$1 dest=$2 primary_word=$3 primary_report=$4
  local second source fetch max_time file report tried='' status=0
  ci_tools__read second "$row" second_source || return 1
  ci_tools__read max_time "$row" max_time || return 1
  # The row's own word is the source a line and a refusal name, so nothing here translates it,
  # and the list above decides the one thing left: which function reads that source on this
  # side. A word the manifest carries and no fetch answers to is refused there rather than left
  # to fetch nothing, since an empty temporary file would be refused by the digest check
  # instead, which is the wrong refusal for the wrong reason.
  source=$second
  ci_tools__source_fetch "$row" second "$second" fetch || return 1
  file=$(ci_tools__tempfile "$row") || {
    ci_tools__error "$row: this run could not make a temporary file to fetch into, which says nothing about any source — refusing"
    return 1
  }
  report=$("$fetch" "$row" second "$max_time" "$file") || status=$?
  if [ "$status" -ne 0 ]; then
    rm -f -- "$file"
    [ -n "$report" ] || report="the fetch failed (exit $status)"
    if [ "$status" -eq "$ci_tools_write_error" ]; then
      ci_tools__error "$row: $report — refusing"
      return 1
    fi
    if [ "$status" -eq "$ci_tools__served_refused" ]; then
      [ -z "$primary_word" ] || tried="$primary_word did not serve the bytes ($primary_report); "
      ci_tools__error "$row: $tried$source served the bytes, and $report — refusing"
      return 1
    fi
    if [ -n "$primary_word" ]; then
      ci_tools__error "$row: no source served the bytes; $primary_word: $primary_report; $source: $report"
    else
      ci_tools__error "$row: no source served the bytes; $source: $report"
    fi
    return 1
  fi
  ci_tools__place "$row" "$file" "$dest" "$source"
}

# ci_tools__primary_digest <row> <digest variable> <prose variable>: the digest the bytes the
# primary serves are held to, and the prose saying what it is of, into those two variables.
# A row whose `primary_digest` is not empty pins the archive there, because its own `digest` is
# of something inside that archive: uv's `digest` is of the binary, which GitHub's tarball and
# PyPI's wheel each hold, so the bytes GitHub serves have a digest of their own and that field
# is it. A row that leaves it empty is served exactly the bytes it pins, so the digest of what
# the primary serves is the row's own `digest` and the prose is empty.
# It is the one statement of that rule, and ci_tools_fetch_primary is its one caller: that is
# the fetch whose destination holds the archive itself, so it is the one place the fallback to
# the row's own `digest` is needed. ci_tools__primary_open below holds the archive to the
# `primary_digest` a row names and to nothing where a row names none, since a row that names
# none has nothing to take out either.
ci_tools__primary_digest() {
  local __row=$1 __digest=$2 __of=$3 __named
  ci_tools__read __named "$__row" primary_digest || return 1
  if [ -n "$__named" ]; then
    printf -v "$__digest" '%s' "$__named"
    ci_tools__read "$__of" "$__row" primary_digest_of || return 1
    return 0
  fi
  printf -v "$__of" '%s' ''
  ci_tools__read "$__digest" "$__row" digest
}

# ci_tools__primary_open <row> <file> <url> <the primary's word>: what stands between the bytes
# the primary served and the digest check of the row, for a row that names one or both of two
# fields. <url> is the address those bytes came from: it decides how an archive is read, and it
# is what a refusal names, together with the word that source is written in. A row that names
# neither field leaves <file> exactly as it arrived.
#
# `primary_digest` is the sha256 of the bytes the primary serves, and the archive is held to it
# here, before anything is taken out of it. A mismatch is the supply-chain signal a mismatch on
# the row's own `digest` is, so the caller answers for the bytes that arrived and reads no
# second source after one.
#
# `primary_member` is the member of that archive the row's own `digest` is of, and it replaces
# the archive at <file>, so what ci_tools__place then verifies and moves is the member and the
# archive reaches no destination. That replacement is what the name says: this opens the
# archive the primary served and leaves the member in its place.
ci_tools__primary_open() {
  local row=$1 file=$2 url=$3 word=$4
  local digest of='' member extracted report status=0
  ci_tools__read digest "$row" primary_digest || return 1
  if [ -n "$digest" ]; then
    ci_tools__read of "$row" primary_digest_of || return 1
    ci_tools__hold "$row" "$file" "$word" "$digest" "$of" || return 1
  fi
  ci_tools__read member "$row" primary_member || return 1
  [ -n "$member" ] || return 0
  extracted=$(ci_tools__tempfile "$row-member") || {
    ci_tools__error "$row: $word served the bytes, and this run could not make a temporary file for the $member it must take out of them, which says nothing about $word — refusing"
    return 1
  }
  report=$(ci_tools_extract "$file" "$member" "$extracted" "$url") || status=$?
  if [ "$status" -ne 0 ]; then
    rm -f -- "$extracted"
    ci_tools__error "$row: $word served the bytes, and $report — refusing"
    return 1
  fi
  if ! mv -f -- "$extracted" "$file"; then
    rm -f -- "$extracted"
    ci_tools__error "$row: $word served the bytes, and this run could not keep the $member it took out of them — refusing"
    return 1
  fi
  return 0
}

# ci_tools_fetch <row> <dest>: the row's bytes at <dest>, from the primary where it serves them
# and from the second source where it does not.
# OF THE CAUSES THIS FILE'S HEADER NAMES, THIS FETCH STOPS ON A LOCAL WRITE FAULT OF THIS RUN
# before any byte is read elsewhere: curl's exit 23, or a temporary file this run could not
# make. It stops this fetch where it stands, on either side, and no second source is read,
# because no other address cures a file this runner will not let a fetch write.
# Every other failure of the primary's transfer IS a reason to read the second source, which is
# what a 504, a reset and a timeout are, and the line above that second fetch says so. What
# stops this fetch where the bytes did arrive — a digest mismatch, a member that did not come out
# of the archive, a staging file or a move this run could not make — stops it for the opposite
# reason: those bytes have answered, and the refusal says which source served them.
ci_tools_fetch() {
  if [ "$#" -ne 2 ]; then
    ci_tools__error "ci_tools_fetch takes a row and a destination, and this call gave $#"
    return 1
  fi
  local row=$1 dest=$2 primary word fetch max_time file report status=0
  ci_tools__read primary "$row" primary || return 1
  if [ -z "$primary" ]; then
    # A third party fetches this row's primary bytes, so there is nothing here to try first.
    ci_tools__second_source "$row" "$dest" '' ''
    return
  fi
  ci_tools__read word "$row" primary_source || return 1
  ci_tools__read max_time "$row" max_time || return 1
  # Which source reads that URL is the row's own `primary_source`, and the list answers it
  # before a byte is fetched, so a word no primary is read with is refused here rather than
  # after an outage has sent this row to its second source.
  ci_tools__source_fetch "$row" primary "$word" fetch || return 1
  file=$(ci_tools__tempfile "$row") || {
    ci_tools__error "$row: this run could not make a temporary file to fetch into, which says nothing about any source — refusing"
    return 1
  }
  report=$("$fetch" "$row" primary "$max_time" "$file") || status=$?
  if [ "$status" -eq 0 ]; then
    # The bytes arrived. Whatever they are, this call answers for them: a mismatch here is a
    # supply-chain signal, and the second source is never read after one, which holds for the
    # row's `primary_digest` as much as for its own `digest`.
    if ! ci_tools__primary_open "$row" "$file" "$primary" "$word"; then
      rm -f -- "$file"
      return 1
    fi
    ci_tools__place "$row" "$file" "$dest" "$word"
    return
  fi
  rm -f -- "$file"
  [ -n "$report" ] || report="the fetch failed (exit $status)"
  if [ "$status" -eq "$ci_tools_write_error" ]; then
    # This run is what failed, so the refusal names no service, and this fetch stops here.
    ci_tools__error "$row: $report — refusing"
    return 1
  fi
  printf 'ci-tools: %s: %s did not serve the bytes (%s); trying the second source\n' \
    "$row" "$word" "$report"
  ci_tools__second_source "$row" "$dest" "$word" "$report"
}

# ci_tools_fetch_primary <row> <dest>: the row's primary bytes at <dest>, as the primary serves
# them: the archive and not the member, held to the row's `primary_digest` where it names one
# and to its own `digest` where it does not, and fetched through whichever word the row's
# `primary_source` names. It reads no second source, because the question it answers is what
# that one URL served.
# tools/citoolsproof stages a row's primary bytes with it: a row whose `digest` is of a member
# needs the archive the primary actually serves, which is not the file ci_tools_fetch leaves at a
# destination.
ci_tools_fetch_primary() {
  if [ "$#" -ne 2 ]; then
    ci_tools__error "ci_tools_fetch_primary takes a row and a destination, and this call gave $#"
    return 1
  fi
  local row=$1 dest=$2 primary word fetch max_time digest of file report status=0
  ci_tools__read primary "$row" primary || return 1
  if [ -z "$primary" ]; then
    ci_tools__error "$row: a third party fetches this row's primary bytes, so this file has no primary URL to read them from — refusing"
    return 1
  fi
  ci_tools__read word "$row" primary_source || return 1
  ci_tools__read max_time "$row" max_time || return 1
  ci_tools__source_fetch "$row" primary "$word" fetch || return 1
  ci_tools__primary_digest "$row" digest of || return 1
  file=$(ci_tools__tempfile "$row") || {
    ci_tools__error "$row: this run could not make a temporary file to fetch into, which says nothing about any source — refusing"
    return 1
  }
  report=$("$fetch" "$row" primary "$max_time" "$file") || status=$?
  if [ "$status" -ne 0 ]; then
    rm -f -- "$file"
    [ -n "$report" ] || report="the fetch failed (exit $status)"
    if [ "$status" -eq "$ci_tools_write_error" ]; then
      ci_tools__error "$row: $report — refusing"
      return 1
    fi
    ci_tools__error "$row: $word did not serve the bytes ($report) — refusing"
    return 1
  fi
  ci_tools__place "$row" "$file" "$dest" "$word" "$digest" "$of"
}

# ci_tools_fetch_fallback <row> <dest>: the second source alone, for the rows whose primary bytes a
# third party fetches. .github/actions/setup-bun and .github/actions/install-jj call it when their
# own install did not land the file.
ci_tools_fetch_fallback() {
  if [ "$#" -ne 2 ]; then
    ci_tools__error "ci_tools_fetch_fallback takes a row and a destination, and this call gave $#"
    return 1
  fi
  ci_tools__second_source "$1" "$2" '' ''
}
