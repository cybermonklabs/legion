#!/usr/bin/env python3
"""Cut a Bazel disk cache down to a byte target, leaving no dangling entry.

Usage: disk-cache-prune.py <cache directory> <target bytes>

Bazel's disk cache holds an action result under ac/<2 hex>/<hash> and every blob
those results name under cas/<2 hex>/<hash> (Bazel 8.9.0). The whole cache of one
Legion build is about 91 GB, which no runner can hold beside the build, and most
of those bytes belong to a few large link outputs: on the 2026-12-29 02:56Z main
build, 1,603 GoLink spawns held 39.97 GB of 90.77 GB, while 99.36% of the
cacheable spawns fit in 25 GB.

So this script keeps the action results with the smallest output, in that order,
until the target is reached. It then deletes every other action result and every
blob no kept result names, so a restored cache has no result whose blob is gone.
Bazel re-runs the actions whose results were dropped.

Deleting blobs alone would leave results naming blobs that are not there, and
this script does not assume what Bazel does with one.

The script writes a report to stdout and refuses, changing nothing, when it finds
no action result: an empty enumeration is not an empty cache.
"""
import os
import sys

# build.bazel.remote.execution.v2 field numbers (remote-apis, remote_execution.proto).
AR_OUTPUT_FILES, AR_OUTPUT_DIRECTORIES = 2, 3
AR_STDOUT_DIGEST, AR_STDERR_DIGEST = 6, 8
OF_DIGEST = 2
OD_TREE_DIGEST, OD_ROOT_DIRECTORY_DIGEST = 3, 5
TREE_ROOT, TREE_CHILDREN = 1, 2
DIR_FILES, DIR_DIRECTORIES = 1, 2
NODE_DIGEST = 2
DIGEST_HASH, DIGEST_SIZE = 1, 2


def read_varint(buf, pos):
    result = shift = 0
    while True:
        byte = buf[pos]
        pos += 1
        result |= (byte & 0x7F) << shift
        if not byte & 0x80:
            return result, pos
        shift += 7
        if shift > 70:
            raise ValueError("varint too long")


def fields(buf, start, end):
    pos = start
    while pos < end:
        key, pos = read_varint(buf, pos)
        number, wire = key >> 3, key & 7
        if wire == 0:
            value, pos = read_varint(buf, pos)
            yield number, wire, value
        elif wire == 2:
            length, pos = read_varint(buf, pos)
            stop = pos + length
            if stop > end:
                raise ValueError("a length-delimited field runs past its message")
            yield number, wire, (pos, stop)
            pos = stop
        elif wire == 5:
            yield number, wire, 0
            pos += 4
        elif wire == 1:
            yield number, wire, 0
            pos += 8
        else:
            raise ValueError(f"unsupported wire type {wire}")


def digest_hash(buf, span):
    """The hash of a Digest that names a stored blob, or None.

    A digest of size zero names no blob: CombinedCache.uploadFile returns without
    writing when getSizeBytes() == 0, and DiskCacheClient.checkDigestExists returns
    without looking (Bazel 8.9.0). Bazel sets stdout_digest and stderr_digest
    whenever the file exists, empty or not (UploadManifest.setStdoutStderr), so
    nearly every action result names the empty digest. Reading those as blobs the
    cache does not hold condemns nearly every result: on run 52509505230 it cut
    8,281 of 8,282 results and 11.70 GB of blobs that were all reachable.

    size_bytes is proto3, so an absent field is a size of zero.
    """
    name = None
    size = 0
    for number, wire, value in fields(buf, span[0], span[1]):
        if number == DIGEST_HASH and wire == 2:
            name = bytes(buf[value[0]:value[1]]).decode("ascii", "replace")
        elif number == DIGEST_SIZE and wire == 0:
            size = value
    return name if size else None


def directory_hashes(buf, span, out):
    for number, wire, value in fields(buf, span[0], span[1]):
        if number in (DIR_FILES, DIR_DIRECTORIES) and wire == 2:
            for inner, inner_wire, inner_value in fields(buf, value[0], value[1]):
                if inner == NODE_DIGEST and inner_wire == 2:
                    name = digest_hash(buf, inner_value)
                    if name:
                        out.add(name)


def tree_hashes(data, out):
    buf = memoryview(data)
    for number, wire, value in fields(buf, 0, len(data)):
        if number in (TREE_ROOT, TREE_CHILDREN) and wire == 2:
            directory_hashes(buf, value, out)


def result_hashes(data, cas, read_blob):
    """Every CAS hash an ActionResult names, trees walked."""
    buf = memoryview(data)
    out = set()
    trees = []
    for number, wire, value in fields(buf, 0, len(data)):
        if number == AR_OUTPUT_FILES and wire == 2:
            for inner, inner_wire, inner_value in fields(buf, value[0], value[1]):
                if inner == OF_DIGEST and inner_wire == 2:
                    name = digest_hash(buf, inner_value)
                    if name:
                        out.add(name)
        elif number in (AR_STDOUT_DIGEST, AR_STDERR_DIGEST) and wire == 2:
            name = digest_hash(buf, value)
            if name:
                out.add(name)
        elif number == AR_OUTPUT_DIRECTORIES and wire == 2:
            for inner, inner_wire, inner_value in fields(buf, value[0], value[1]):
                if inner in (OD_TREE_DIGEST, OD_ROOT_DIRECTORY_DIGEST) and inner_wire == 2:
                    name = digest_hash(buf, inner_value)
                    if name:
                        out.add(name)
                        trees.append(name)
    for name in trees:
        path = cas.get(name)
        if path is None:
            continue
        tree_hashes(read_blob(path), out)
    return out


def index(directory):
    found = {}
    for root, _dirs, files in os.walk(directory):
        for name in files:
            found[name] = os.path.join(root, name)
    return found


def main():
    if len(sys.argv) != 3:
        print("usage: disk-cache-prune.py <cache directory> <target bytes>", file=sys.stderr)
        return 2
    cache, target = sys.argv[1], int(sys.argv[2])
    ac_dir, cas_dir = os.path.join(cache, "ac"), os.path.join(cache, "cas")
    for path in (ac_dir, cas_dir):
        if not os.path.isdir(path):
            print(f"disk-cache-prune: UNKNOWN: {path} is not a directory; nothing was changed")
            return 1
    cas = index(cas_dir)
    ac = index(ac_dir)
    size = {}
    for name, path in cas.items():
        size[name] = os.path.getsize(path)
    before = sum(size.values()) + sum(os.path.getsize(path) for path in ac.values())
    if not ac:
        print("disk-cache-prune: UNKNOWN: the cache holds no action result; nothing was changed")
        return 1

    def read_blob(path):
        with open(path, "rb") as handle:
            return handle.read()

    entries = []
    unusable = []
    for name, path in ac.items():
        try:
            names = result_hashes(read_blob(path), cas, read_blob)
        except (ValueError, IndexError) as error:
            print(f"disk-cache-prune: cannot read the action result {name}: {error}")
            unusable.append(name)
            continue
        if any(blob not in cas for blob in names):
            unusable.append(name)
            continue
        entries.append((sum(size[blob] for blob in names), name, names))
    entries.sort()

    kept_blobs = set()
    kept = []
    running = 0
    for own, name, names in entries:
        added = sum(size[blob] for blob in names if blob not in kept_blobs)
        if running + added > target:
            continue
        kept_blobs |= names
        kept.append(name)
        running += added

    keep_ac = set(kept)
    dropped_ac = 0
    for name, path in ac.items():
        if name not in keep_ac:
            os.remove(path)
            dropped_ac += 1
    dropped_cas = dropped_bytes = 0
    for name, path in cas.items():
        if name not in kept_blobs:
            dropped_bytes += size[name]
            os.remove(path)
            dropped_cas += 1

    left = index(cas_dir)
    missing = sum(1 for blob in kept_blobs if blob not in left)
    after = (sum(os.path.getsize(path) for path in left.values())
             + sum(os.path.getsize(path) for path in index(ac_dir).values()))
    print(f"disk-cache-prune: target {target} B ({target / 1e9:.2f} GB)")
    print(f"  action results: {len(ac)} read, {len(entries)} usable, {len(unusable)} already "
          f"naming a blob the cache does not hold, {len(kept)} kept, {dropped_ac} deleted")
    print(f"  blobs: {len(cas)} read, {len(kept_blobs)} kept, {dropped_cas} deleted "
          f"({dropped_bytes / 1e9:.2f} GB)")
    print(f"  cache bytes: {before} ({before / 1e9:.2f} GB) before, {after} "
          f"({after / 1e9:.2f} GB) after")
    if missing:
        print(f"disk-cache-prune: UNKNOWN: {missing} kept blobs are not in the cache after the cut")
        return 1
    print("  every kept action result names only blobs the cache still holds")
    return 0


sys.exit(main())
