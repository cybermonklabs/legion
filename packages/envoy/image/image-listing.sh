#!/usr/bin/env bash
# packages/envoy/image/image-listing.sh: the contents of an image in Docker, as lines that two
# images' listings can be diffed by. It reads the image the Docker of DOCKER_HOST holds, as every
# docker command does, and prints, each line led by its section:
#
#   config <field> <JSON>        the configuration's Entrypoint, Cmd, User, WorkingDir, Env,
#                                ExposedPorts, Volumes, Labels, Healthcheck and StopSignal
#   file <path> <kind> <uid>:<gid> <mode> [<size> sha256:<hex> | -> <target> | <major>,<minor>]
#                                every path of the image's filesystem (kind f, d, l, h, c, b or p)
#   passwd <line>, group <line>  /etc/passwd and /etc/group, line by line
#   package <name>:<arch> <version> <status>
#                                what dpkg-query, run in the image, reports installed
#
# The file list is read from `docker export` of a container created from the image and never
# started, less the paths Docker writes into every container (CONTAINER_PATHS), so it holds what
# the image's layers leave and no tool of the image reads it. Files and packages are sorted.
#
# Usage: packages/envoy/image/image-listing.sh <image>
# Exit: 0 with the listing on stdout; 1, naming the cause, when the image is not in that Docker or
# a docker command fails; 2 a usage error. packages/envoy/image/image-listing.test.sh tests it.
set -euo pipefail

name=image-listing.sh
if [ $# -ne 1 ] || [ -z "$1" ]; then
  echo "usage: $name <image>" >&2
  exit 2
fi
image=$1

# A missing image would make docker create and docker run pull it instead.
config=$(docker image inspect --format '{{json .Config}}' "$image") || {
  echo "$name: the image $image is not in the Docker of ${DOCKER_HOST:-this machine}" >&2
  exit 1
}

python3 -c '
import json, sys
config = json.loads(sys.argv[1]) or {}
for field in ("Entrypoint", "Cmd", "User", "WorkingDir", "Env", "ExposedPorts", "Volumes", "Labels", "Healthcheck", "StopSignal"):
    print("config", field, json.dumps(config.get(field), sort_keys=True, separators=(",", ":")))
' "$config"

container=$(docker create --network none "$image") || {
  echo "$name: docker create $image failed" >&2
  exit 1
}
trap 'docker rm --force "$container" >/dev/null' EXIT

# CONTAINER_PATHS: what Docker adds to each container's filesystem, the same for every image, and
# /etc/hostname and /etc/hosts hold the container's own name.
status=0
docker export "$container" | python3 -c '
import hashlib, sys, tarfile

CONTAINER_PATHS = {".dockerenv", "dev/console", "dev/pts", "dev/shm", "etc/hostname", "etc/hosts", "etc/resolv.conf"}
KINDS = {
    tarfile.REGTYPE: "f", tarfile.AREGTYPE: "f", tarfile.DIRTYPE: "d", tarfile.SYMTYPE: "l",
    tarfile.LNKTYPE: "h", tarfile.CHRTYPE: "c", tarfile.BLKTYPE: "b", tarfile.FIFOTYPE: "p",
}
files, accounts = [], {"etc/passwd": [], "etc/group": []}
with tarfile.open(fileobj=sys.stdin.buffer, mode="r|") as tar:
    for member in tar:
        path = member.name.removeprefix("./").strip("/")
        if path in ("", ".") or path in CONTAINER_PATHS:
            continue
        kind = KINDS.get(member.type, "?")
        fields = ["file", "/" + path, kind, "%d:%d" % (member.uid, member.gid), "%04o" % (member.mode & 0o7777)]
        if kind == "f":
            digest, content = hashlib.sha256(), tar.extractfile(member)
            data = b""
            while chunk := content.read(1 << 20):
                digest.update(chunk)
                if path in accounts:
                    data += chunk
            if path in accounts:
                accounts[path] = data.decode().splitlines()
            fields += [str(member.size), "sha256:" + digest.hexdigest()]
        elif kind in "lh":
            fields += ["->", member.linkname]
        elif kind in "cb":
            fields.append("%d,%d" % (member.devmajor, member.devminor))
        files.append(fields)
for fields in sorted(files, key=lambda fields: fields[1]):
    print(" ".join(fields))
for path, section in (("etc/passwd", "passwd"), ("etc/group", "group")):
    for line in accounts[path]:
        print(section, line)
' || status=$?
if [ "$status" -ne 0 ]; then
  echo "$name: docker export of a container of $image, or the read of its files, failed (exit $status)" >&2
  exit 1
fi

packages=$(docker run --rm --network none --entrypoint dpkg-query "$image" \
  -W -f '${Package}:${Architecture} ${Version} ${db:Status-Status}\n') || {
  echo "$name: dpkg-query in $image failed" >&2
  exit 1
}
LC_ALL=C sort <<<"$packages" | sed 's/^/package /'
