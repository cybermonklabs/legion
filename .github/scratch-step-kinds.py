"""Reads what the shared cache stored for each step that some `ci` runs ran themselves. Reads only.

Usage: scratch-step-kinds.py <directory of cache-access traces> <output directory>
"""
import http.client
import json
import sys
import threading
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

local = threading.local()


def get(path):
    for _ in range(3):
        try:
            if not hasattr(local, "http"):
                local.http = http.client.HTTPConnection("127.0.0.1", 9093, timeout=60)
            local.http.request("GET", path)
            response = local.http.getresponse()
            body = response.read()
            return body if response.status == 200 else None
        except (OSError, http.client.HTTPException):
            local.__dict__.pop("http", None)
    return None


def fields(data):
    at = 0

    def varint():
        nonlocal at
        value = shift = 0
        while True:
            byte = data[at]
            at += 1
            value |= (byte & 127) << shift
            if byte < 128:
                return value
            shift += 7

    while at < len(data):
        key = varint()
        wire = key & 7
        if wire == 0:
            yield key >> 3, varint()
        elif wire == 2:
            size = varint()
            yield key >> 3, data[at:at + size]
            at += size
        else:
            at += 8 if wire == 1 else 4


def stamp(data):
    parts = dict(fields(data))
    return parts.get(1, 0) + parts.get(2, 0) / 1e9


def step(key):
    row = {"key": key}
    result = get(f"/ac/{key}")
    if result is None:
        return row
    outputs = []
    for number, value in fields(result):
        if number in (2, 3):
            outputs.append(dict(fields(value)).get(1, b"").decode())
        elif number == 9:
            meta = dict(fields(value))
            if 7 in meta and 8 in meta:
                row["start"] = round(stamp(meta[7]), 2)
                row["seconds"] = round(stamp(meta[8]) - stamp(meta[7]), 3)
    row["outputs"] = outputs[:4]
    action = get(f"/cas/{key}")
    if action is not None:
        digest = dict(fields(dict(fields(action))[1]))[1].decode()
        command = get(f"/cas/{digest}")
        if command is not None:
            row["args"] = [value.decode(errors="replace")[:200] for number, value in fields(command) if number == 1][:6]
    return row


source, target = Path(sys.argv[1]), Path(sys.argv[2])
target.mkdir(parents=True, exist_ok=True)
for trace in sorted(source.glob("*/cache-access.jsonl")):
    keys = {}
    for line in trace.open():
        event = json.loads(line)
        if isinstance(event, list) and event[1] == "ac_put":
            keys.setdefault(event[2], event[0])
    with ThreadPoolExecutor(64) as workers, (target / f"{trace.parent.name}.jsonl").open("w") as output:
        found = 0
        for row in workers.map(step, keys):
            row["stored"] = keys[row["key"]]
            found += "seconds" in row
            print(json.dumps(row, separators=(",", ":")), file=output)
    assert found, "no stored result could be read"
    print(trace.parent.name, len(keys), "steps,", found, "with their time", flush=True)
