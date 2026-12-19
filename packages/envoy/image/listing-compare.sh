#!/usr/bin/env bash
# packages/envoy/image/listing-compare.sh: the differences between two listings image-listing.sh
# printed, a captured one and an image's, each allowed by a named difference or not. Every line of
# either listing that the other lacks or holds otherwise, by its key (a configuration field, a
# path, an account's name, a package), is a difference. The revision label's value is stamped input
# (a release's commit, or empty), so neither side's value is compared.
#
# The named differences file holds `<section> <key> <reason>` lines (# starts a comment), each key a
# pattern in which * matches any characters:
#   config, file, passwd, group, package   allow a difference of that section's key;
#   version <name>:<arch>                  allows a package that differs in its version alone,
#                                          and every difference of a file the image's own dpkg
#                                          database gives that package (dpkg-query -L in the image,
#                                          merged /usr, and its /var/lib/dpkg/info files);
#   derived <path> <name>:<arch> <reason>  allows a difference of a file no package owns that a
#                                          build writes from that package, where a version entry
#                                          allows that package's move.
# So a relock that moves a package to another version passes, and a path of no package that
# differs, or a file of a package that kept its version, fails unless a line names it. A path the
# image lacks is never a moved package's: the image's database no longer lists it.
#
# Usage: packages/envoy/image/listing-compare.sh <captured listing> <image's listing> <named differences> <image>
# Prints a NAMED: line per allowed difference with its reason, an UNNAMED: line per other one, and a
# NOTE: line per named line that allowed nothing. Exit: 0 when every difference is named; 1 when
# one is not; 2 a usage error or an unreadable input. It runs dpkg-query in the image, with the
# Docker of DOCKER_HOST, only for a package that moved. packages/envoy/image/listing-compare.test.sh
# tests it.
set -euo pipefail

if [ $# -ne 4 ]; then
  echo "usage: listing-compare.sh <captured listing> <image's listing> <named differences> <image>" >&2
  exit 2
fi
exec python3 - "$@" <<'PY'
import fnmatch, json, subprocess, sys

captured_path, built_path, named_path, image = sys.argv[1:]
REVISION = "org.opencontainers.image.revision"
MERGED = ("/bin/", "/sbin/", "/lib/", "/lib64/")


def fail(message):
    print(f"listing-compare.sh: {message}", file=sys.stderr)
    sys.exit(2)


def keyed(path):
    lines = {}
    for line in open(path, encoding="utf-8").read().splitlines():
        section, _, rest = line.partition(" ")
        if section == "config":
            field, _, value = rest.partition(" ")
            if field == "Labels" and value != "null":
                labels = json.loads(value)
                if REVISION in labels:
                    labels[REVISION] = "<stamped>"
                value = json.dumps(labels, sort_keys=True, separators=(",", ":"))
            lines[(section, field)] = value
        elif section in ("file", "package"):
            lines[(section, rest.split(" ", 1)[0])] = rest
        elif section in ("passwd", "group"):
            lines[(section, rest.split(":", 1)[0])] = rest
        else:
            fail(f"{path}: a line of no section image-listing.sh prints: {line}")
    return lines


named = []
for number, line in enumerate(open(named_path, encoding="utf-8").read().splitlines(), start=1):
    if not line.strip() or line.startswith("#"):
        continue
    section, pattern, reason = (line.split(" ", 2) + ["", ""])[:3]
    package = None
    if section == "derived":
        package, _, reason = reason.partition(" ")
    if section not in ("config", "file", "passwd", "group", "package", "version", "derived") or not pattern or not reason:
        fail(f"{named_path}:{number}: not `<section> <key> <reason>` (or `derived <path> <name>:<arch> <reason>`): {line}")
    named.append({"section": section, "pattern": pattern, "package": package, "reason": reason, "used": False})


def entry(section, key):
    for item in named:
        if item["section"] == section and fnmatch.fnmatchcase(key, item["pattern"]):
            return item
    return None


captured, built = keyed(captured_path), keyed(built_path)
differences = [(key, captured.get(key), built.get(key)) for key in sorted(set(captured) | set(built)) if captured.get(key) != built.get(key)]

# The packages that moved to another version of themselves, under a version entry, and each path
# the image's database gives one of them.
moved = {}
for (section, key), old, new in differences:
    if section == "package" and old and new:
        old_fields, new_fields = old.split(" ", 2), new.split(" ", 2)
        if old_fields[2:] == new_fields[2:] and old_fields[1] != new_fields[1] and entry("version", key):
            moved[key] = entry("version", key)
owned, info = {}, []
for package in moved:
    listed = subprocess.run(
        ["docker", "run", "--rm", "--network", "none", "--entrypoint", "dpkg-query", image, "-L", package],
        capture_output=True, text=True,
    )
    if listed.returncode != 0:
        fail(f"dpkg-query -L {package} in {image} failed: {listed.stderr.strip()}")
    for path in listed.stdout.splitlines():
        owned["/usr" + path if path.startswith(MERGED) else path] = package
    name = package.split(":", 1)[0]
    info += [(f"/var/lib/dpkg/info/{name}.*", package), (f"/var/lib/dpkg/info/{package}.*", package)]


def owner(path):
    if path in owned:
        return owned[path]
    return next((package for pattern, package in info if fnmatch.fnmatchcase(path, pattern)), None)


unnamed = 0
for (section, key), old, new in differences:
    reason = None
    if section == "package" and key in moved:
        moved[key]["used"] = True
        reason = moved[key]["reason"]
    elif section == "file" and new and owner(key):
        reason = f"a file of {owner(key)}, which moved to another version (a version entry)"
    else:
        derived = next((item for item in named if item["section"] == "derived" and item["package"] in moved
                        and fnmatch.fnmatchcase(key, item["pattern"])), None) if section == "file" else None
        item = derived or entry(section, key)
        if item:
            item["used"] = True
            reason = item["reason"]
    what = f"{section} {key}: the captured {old or '(none)'}, the image's {new or '(none)'}"
    if reason:
        print(f"NAMED: {what} -- {reason}")
    else:
        unnamed += 1
        print(f"UNNAMED: {what}")
for item in named:
    if not item["used"]:
        print(f"NOTE: {named_path} names {item['section']} {item['pattern']}, which allowed no difference")
sys.exit(1 if unnamed else 0)
PY
