#!/usr/bin/env bash
# packages/envoy/image/listener-contents.test.sh
#
# The listener image this package builds, loaded into the test's Docker under LISTENER_IMAGE,
# against testdata/listener.listing, the listing image-listing.sh printed once of the image
# packages/envoy/docker/Dockerfile built (an amd64 image, built with a scratch commit stamped).
#
#   1. Its listing: every line of either listing that the other lacks or holds otherwise, by its
#      key (a configuration field, a path, an account's name, a package), fails unless
#      listener-differences.txt names it; each named difference is printed with its reason. The
#      revision label's value is stamped input (the release's commit, or empty), so neither side's
#      value is compared. A `version` entry names a package that differs in its version alone,
#      and with it each file of that package (dpkg-query -L in the image, merged /usr) that
#      differs in size and digest alone.
#   2. Each of the four programs runs in the image: agent-secrets --version, envoy-dispatch
#      routes, envoy-broker's refusal of an unknown subcommand, and envoy-listener's refusal to
#      start with no machine ID.
#   3. The assertion RUNs of packages/envoy/docker/Dockerfile, each by its line:
#      21-27, the Bun the web app is built with is the one .bun-version pins (the bun tool, which
#      //packages/dispatch:web_dist runs); 167-169, the commit the image names is a full sha or
#      nothing (its revision label). Lines 148-155, notices whose license cannot be determined fail
#      the build, are go_notices' (bazel/image/go-notices.sh, //bazel/image:go_notices_test); here
#      the image's notices are the listing's, byte for byte, as case 1 holds.
#
# It prints a PASS: or FAIL: line per property, a NAMED: line per allowed difference, and then
# `listener-contents.test.sh: passed` or `listener-contents.test.sh: failed (<n> of <m>)`.
#
# Usage: packages/envoy/image/listener-contents.test.sh (LISTENER_IMAGE set; the bun tool on PATH)
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../../.." && pwd)"
image=${LISTENER_IMAGE:?the tag the listener image is loaded under}
work="$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/listener-contents.XXXXXX")"
trap 'rm -rf -- "$work"' EXIT

passed=0
failed=0
check() { # <property> <true|false> <what was seen>
  if [ "$2" = true ]; then
    passed=$((passed + 1))
    echo "PASS: $1"
  else
    failed=$((failed + 1))
    echo "FAIL: $1 ($3)"
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
holds() { case $1 in *"$2"*) echo true ;; *) echo false ;; esac; }

# run <name> <docker run argument>...: one container of the image, its output and exit status.
run() {
  local name=$1
  shift
  set +e
  docker run --rm --network none "$@" >"$work/$name.out" 2>"$work/$name.err"
  status=$?
  set -e
  out=$(<"$work/$name.out")
  err=$(<"$work/$name.err")
}

echo "case 1: the image's listing against the Dockerfile's"
status=0
bash "$here/image-listing.sh" "$image" >"$work/built.listing" 2>"$work/listing.err" || status=$?
check "image-listing.sh lists the image" "$(is "$status" 0)" "exit $status: $(<"$work/listing.err")"
status=0
python3 - "$here/testdata/listener.listing" "$work/built.listing" "$here/listener-differences.txt" "$image" \
  >"$work/compare.out" 2>"$work/compare.err" <<'PY' || status=$?
import fnmatch, json, re, subprocess, sys

captured_path, built_path, named_path, image = sys.argv[1:]
REVISION = "org.opencontainers.image.revision"
MERGED = ("/bin/", "/sbin/", "/lib/", "/lib64/")


def keyed(path):
    lines = {}
    for line in open(path, encoding="utf-8").read().splitlines():
        section, _, rest = line.partition(" ")
        if section == "config":
            field, _, value = rest.partition(" ")
            if field == "Labels" and value != "null":
                labels = json.loads(value)
                labels[REVISION] = "<stamped>" if REVISION in labels else None
                value = json.dumps({k: v for k, v in labels.items() if v is not None}, sort_keys=True, separators=(",", ":"))
            lines[(section, field)] = value
        elif section == "file":
            lines[(section, rest.split(" ", 1)[0])] = rest
        elif section in ("passwd", "group"):
            lines[(section, rest.split(":", 1)[0])] = rest
        elif section == "package":
            lines[(section, rest.split(" ", 1)[0])] = rest
        else:
            sys.exit(f"{path}: a line of no section this test reads: {line}")
    return lines


named = []
for number, line in enumerate(open(named_path, encoding="utf-8").read().splitlines(), start=1):
    if not line.strip() or line.startswith("#"):
        continue
    section, pattern, reason = (line.split(" ", 2) + ["", ""])[:3]
    if section not in ("config", "file", "passwd", "group", "package", "version") or not pattern or not reason:
        sys.exit(f"{named_path}:{number}: not `<section> <key> <reason>`: {line}")
    named.append({"section": section, "pattern": pattern, "reason": reason, "used": False})


def entry(section, key):
    for item in named:
        if item["section"] == section and fnmatch.fnmatchcase(key, item["pattern"]):
            return item
    return None


captured, built = keyed(captured_path), keyed(built_path)
differences = []
for key in sorted(set(captured) | set(built)):
    old, new = captured.get(key), built.get(key)
    if old != new:
        differences.append((key, old, new))

# A package that differs in its version alone, under a version entry, explains the size and digest
# of each of its files.
upgraded, owned = {}, set()
for (section, key), old, new in differences:
    if section == "package" and old and new:
        old_version, old_status = old.split(" ")[1], old.split(" ", 2)[2:]
        new_version, new_status = new.split(" ")[1], new.split(" ", 2)[2:]
        if old_status == new_status and old_version != new_version and entry("version", key):
            upgraded[key] = entry("version", key)
for package in upgraded:
    name = package.split(":")[0]
    listed = subprocess.run(
        ["docker", "run", "--rm", "--network", "none", "--entrypoint", "dpkg-query", image, "-L", package],
        capture_output=True, text=True,
    )
    if listed.returncode != 0:
        sys.exit(f"dpkg-query -L {package} in {image} failed: {listed.stderr.strip()}")
    for path in listed.stdout.splitlines():
        owned.add("/usr" + path if path.startswith(MERGED) else path)
    owned.add(f"/var/lib/dpkg/info/{name}.*")
    owned.add(f"/var/lib/dpkg/info/{package}.*")


def same_but_content(old, new):
    old_fields, new_fields = old.split(" "), new.split(" ")
    return old_fields[1:4] == new_fields[1:4] and old_fields[1] == "f"


unnamed = 0
for (section, key), old, new in differences:
    reason = None
    if section == "package" and key in upgraded:
        item = upgraded[key]
        item["used"] = True
        reason = item["reason"]
    elif section == "file" and old and new and same_but_content(old, new) and any(
        fnmatch.fnmatchcase(key, path) for path in owned
    ):
        reason = "a file of a package whose version differs (a version entry)"
    else:
        item = entry(section, key)
        if item:
            item["used"] = True
            reason = item["reason"]
    what = f"{section} {key}: the Dockerfile's {old or '(none)'}, this image's {new or '(none)'}"
    if reason:
        print(f"NAMED: {what} -- {reason}")
    else:
        unnamed += 1
        print(f"UNNAMED: {what}")
for item in named:
    if not item["used"]:
        print(f"NOTE: {named_path} names {item['section']} {item['pattern']}, which differs in no line")
sys.exit(1 if unnamed else 0)
PY
cat "$work/compare.out"
check "every difference from the Dockerfile's image is one listener-differences.txt names" \
  "$(is "$status" 0)" "exit $status: $(grep -c '^UNNAMED:' "$work/compare.out" || true) unnamed; $(<"$work/compare.err")"
# The web app's files are named differences one by one (their names hash their content), so the
# app as a whole is held here: as many files and directories as the Dockerfile's, each kind at its
# owner and mode.
web_shape() { awk '$1 == "file" && $2 ~ "^/srv/dispatch-web/" { print $3, $4, $5 }' "$1" | sort | uniq -c; }
check "the web app holds as many files and directories as the Dockerfile's, at its owners and modes" \
  "$(is "$(web_shape "$work/built.listing")" "$(web_shape "$here/testdata/listener.listing")")" \
  "this image: $(web_shape "$work/built.listing" | tr '\n' ';'), the Dockerfile's: $(web_shape "$here/testdata/listener.listing" | tr '\n' ';')"

echo "case 2: each program runs in the image"
run agent-secrets --entrypoint agent-secrets "$image" --version
check "agent-secrets --version exits 0 naming itself" \
  "$(is "$status $(holds "$out" "agent-secrets ")" "0 true")" "exit $status, stdout $out, stderr $err"
run dispatch --entrypoint envoy-dispatch "$image" routes
check "envoy-dispatch routes exits 0 and prints the route index" \
  "$(is "$status $([ -n "$out" ] && echo printed)" "0 printed")" "exit $status, stderr $err"
run broker --entrypoint envoy-broker "$image" --help
check "envoy-broker refuses an unknown subcommand, exit 2, naming its subcommands" \
  "$(is "$status $(holds "$err" "the subcommands are")" "2 true")" "exit $status, stderr $err"
run listener "$image"
check "envoy-listener, the entrypoint, refuses to start with no machine ID, exit 1" \
  "$(is "$status $(holds "$out$err" "ENVOY_MACHINE_ID is required")" "1 true")" "exit $status, stderr $err"

echo "case 3: the Dockerfile's assertion RUNs"
pinned=$(tr -d '[:space:]' <"$root/.bun-version")
running=$(bun --version)
check "Dockerfile:21-27: the Bun the web app is built with is the one .bun-version pins" \
  "$(is "$running" "$pinned")" "bun --version answers $running, .bun-version pins $pinned"
revision=$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$image")
check "Dockerfile:167-169: the commit the image names is a full sha or nothing" \
  "$([[ $revision =~ ^([0-9a-f]{40})?$ ]] && echo true || echo false)" "revision label '$revision'"

if [ "$failed" -eq 0 ]; then
  echo "listener-contents.test.sh: passed"
else
  echo "listener-contents.test.sh: failed ($failed of $((passed + failed)))"
  exit 1
fi
