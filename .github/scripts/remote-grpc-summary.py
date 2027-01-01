#!/usr/bin/env python3
"""Print what a job's Bazel commands received from the build service, from their --remote_grpc_log files.

usage: remote-grpc-summary.py LOG...

Each LOG is a stream of length-delimited LogEntry messages (Bazel's
src/main/protobuf/remote_execution_log.proto). The script decodes the wire format itself, so it needs
no generated code. It prints, for all LOGs together:

- each method's calls and the bytes the client received (ByteStream Read: bytes_read; the other
  methods: the encoded size of their responses),
- the ByteStream Read bytes by the action mnemonic and by the target in each call's RequestMetadata.

It prints no resource name, instance name or header, since the job log is public.
"""

import collections
import sys


def varint(b, i):
    r = s = 0
    while True:
        c = b[i]
        i += 1
        r |= (c & 0x7F) << s
        s += 7
        if c < 0x80:
            return r, i


def fields(b):
    i, n = 0, len(b)
    while i < n:
        k, i = varint(b, i)
        f, t = k >> 3, k & 7
        if t == 0:
            v, i = varint(b, i)
        elif t == 2:
            size, i = varint(b, i)
            v = b[i : i + size]
            i += size
        elif t == 1:
            v, i = b[i : i + 8], i + 8
        elif t == 5:
            v, i = b[i : i + 4], i + 4
        else:
            raise ValueError(f"wire type {t}")
        yield f, t, v


def first(b, number):
    for f, _, v in fields(b):
        if f == number:
            return v
    return None


# RpcCallDetails fields (remote_execution_log.proto) and the field of each details message that holds
# what the server sent.
READ, WRITE, EXECUTE, GET_ACTION_RESULT, WAIT, FIND_MISSING = 5, 6, 7, 8, 9, 10


def received(number, details):
    if number == READ:
        return first(details, 3) or 0  # bytes_read
    if number in (EXECUTE, WAIT):
        return sum(len(v) for f, _, v in fields(details) if f == 2)  # repeated Operation responses
    if number in (GET_ACTION_RESULT, FIND_MISSING):
        response = first(details, 2)
        return len(response) if response is not None else 0
    return 0


def summarize(paths):
    calls = collections.Counter()
    got = collections.Counter()
    by_mnemonic = collections.Counter()
    reads_by_mnemonic = collections.Counter()
    by_target = collections.Counter()
    sizes = collections.Counter()
    entries = 0
    for path in paths:
        with open(path, "rb") as f:
            data = f.read()
        i = 0
        while i < len(data):
            size, i = varint(data, i)
            entry = data[i : i + size]
            i += size
            entries += 1
            method = (first(entry, 3) or b"?").decode(errors="replace").rsplit("/", 1)[-1]
            metadata = first(entry, 1) or b""
            mnemonic = (first(metadata, 5) or b"-").decode(errors="replace")
            target = (first(metadata, 6) or b"-").decode(errors="replace")
            details = first(entry, 4) or b""
            n = 0
            for number, _, value in fields(details):
                n += received(number, value)
                if number == READ:
                    reads_by_mnemonic[mnemonic] += 1
                    by_mnemonic[mnemonic] += received(number, value)
                    by_target[target] += received(number, value)
                    b = received(number, value)
                    sizes["<=64KiB" if b <= 65536 else "<=1MiB" if b <= 1 << 20 else "<=16MiB" if b <= 1 << 24 else ">16MiB"] += b
            calls[method] += 1
            got[method] += n
    total = sum(got.values())
    print(f"{entries} calls, {total / 1e6:.3f} MB received from the build service")
    for method, n in got.most_common():
        print(f"  {method}: {calls[method]} calls, {n / 1e6:.3f} MB")
    print("ByteStream Read bytes by size of the read:", {k: round(v / 1e6, 3) for k, v in sizes.items()})
    print("ByteStream Read bytes by action mnemonic:")
    for mnemonic, n in by_mnemonic.most_common(15):
        print(f"  {mnemonic}: {reads_by_mnemonic[mnemonic]} reads, {n / 1e6:.3f} MB")
    print("ByteStream Read bytes by target:")
    for target, n in by_target.most_common(15):
        print(f"  {target}: {n / 1e6:.3f} MB")


if __name__ == "__main__":
    if len(sys.argv) < 2:
        print(__doc__.strip().splitlines()[2], file=sys.stderr)
        sys.exit(2)
    summarize(sys.argv[1:])
