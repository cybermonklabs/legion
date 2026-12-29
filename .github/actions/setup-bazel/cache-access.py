import calendar
import json
from pathlib import Path
import re
import sys
import tempfile
import time

HASH = r"[a-f0-9]{64}"
EMPTY = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
STREAM = re.compile(
    rf"GRPC BYTESTREAM (WRITE COMPLETED:|READ COMPLETED) \S*?"
    rf"(?:compressed-blobs/zstd/|blobs/)({HASH})/([0-9]+)(?:/\S*)?$"
)
CAS_READ = re.compile(rf"GRPC CAS GET ({HASH}) OK$")
BACKEND = re.compile(
    rf"S3 (UPLOAD|DOWNLOAD) \S+ (scratch/)?(cas\.v2|ac)/([a-f0-9]{{2}})/({HASH}) OK$"
)


def event(message, scope):
    if match := STREAM.fullmatch(message):
        operation, digest, size = match.groups()
        if digest == EMPTY or int(size) == 0:
            return None
        return "size" if operation.startswith("WRITE") else "read", digest, int(size)
    if match := CAS_READ.fullmatch(message):
        digest = match[1]
        return ("read", digest, None) if digest != EMPTY else None
    if match := BACKEND.fullmatch(message):
        operation, prefix, kind, shard, digest = match.groups()
        if bool(prefix) != (scope == "scratch"):
            raise ValueError("backend namespace differs from capture metadata")
        if not digest.startswith(shard):
            return None
        if kind == "ac":
            return "ac_" + ("put" if operation == "UPLOAD" else "get"), digest, None
        if digest != EMPTY:
            return "put" if operation == "UPLOAD" else "get", digest, None
    return None


def capture(source, destination, run, job, scope, pending, dropped, failed, ambiguous, end):
    with source.open("rb") as log:
        if not end:
            raise ValueError("the native cache access log is empty")
        log.seek(end - 1)
        truncated = log.read(1) != b"\n"
        log.seek(0)
        with tempfile.NamedTemporaryFile(mode="w", dir=destination.parent, delete=False) as output:
            temp = Path(output.name)
            try:
                # Stock bazel-remote has no receipt that covers both request handlers and upload workers.
                print(json.dumps({"format": 1, "run": run, "job": job, "scope": scope,
                                  "queue_pending": pending, "dropped_uploads": dropped,
                                  "failed_uploads": failed, "action_upload_accounting_ambiguous": ambiguous,
                                  "upload_quiescence_confirmed": False, "truncated": truncated}), file=output)
                previous = b""
                while log.tell() < end:
                    row = log.readline(end - log.tell())
                    if not row.endswith(b"\n"):
                        break
                    entry = event(row[20:-1].decode("utf-8", errors="replace"), scope)
                    if entry is None:
                        continue
                    if row[:19] != previous:
                        previous = row[:19]
                        stamp = calendar.timegm(time.strptime(previous.decode("ascii"), "%Y/%m/%d %H:%M:%S"))
                    print(json.dumps([stamp, *entry], separators=(",", ":")), file=output)
                output.close()
                temp.replace(destination)
            finally:
                temp.unlink(missing_ok=True)


if __name__ == "__main__":
    source, destination, run, job, scope, pending, dropped, failed, ambiguous, end = sys.argv[1:]
    if (not re.fullmatch(r"github:[1-9][0-9]*", run)
            or not re.fullmatch(r"[1-9][0-9]*:[A-Za-z0-9_-]+(?::[A-Za-z0-9_-]+)?", job)
            or scope not in {"shared", "scratch"} or ambiguous not in {"0", "1"}
            or min(int(pending), int(dropped), int(failed), int(end)) < 0):
        raise SystemExit("invalid cache capture metadata")
    try:
        capture(Path(source), Path(destination), run, job, scope, int(pending), int(dropped), int(failed),
                ambiguous == "1", int(end))
    except (OSError, ValueError):
        raise SystemExit("could not sanitize the native cache access log") from None
