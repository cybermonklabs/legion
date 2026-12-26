import argparse
import errno
import hashlib
import os
import re
import stat
import sys
import time
from pathlib import Path
from urllib.parse import urlsplit

BYTE_LIMIT = 256 * 1024 * 1024
FILE_LIMIT = 256
IDENTITY_LIMIT = 3584
PHASES = (
    "helper", "final-tar", "seed-manifest", "seed-install", "seed-copy",
    "proxy-probes", "frozen-install", "proxy-tally", "prune",
)
HOSTS = ("api.github.com", "codeload.github.com", "objects.githubusercontent.com", "registry.npmjs.org")
PHASE_RECORD = re.compile(
    r"[0-9]+(?:[.,][0-9]+)? (?:enter|exit|stopped) (?:" + "|".join(PHASES) + r")(?: [0-9]{1,3})?"
)
INPUT_RECORD = re.compile(r"input (?:[0-9a-f]{64}|unavailable) [A-Za-z0-9_@%+.,:/=~-]{1,240}")
SUMMARY_RECORD = re.compile(
    r"aggregate [0-9a-f]{64} files=([0-9]+) bytes=([0-9]+) elapsed_ns=([0-9]+) "
    r"status=(complete|incomplete) reasons=([a-z,-]+)"
)


def regular_file(path):
    descriptor = os.open(path, os.O_RDONLY | os.O_NONBLOCK)
    try:
        info = os.fstat(descriptor)
        if not stat.S_ISREG(info.st_mode):
            raise OSError(errno.EINVAL, "not-regular")
        return os.fdopen(descriptor, "rb", buffering=0), info
    except BaseException:
        os.close(descriptor)
        raise


def hash_file(path, remaining, deadline):
    if time.monotonic() >= deadline:
        return None, 0, "time-limit"
    used = 0
    try:
        handle, info = regular_file(path)
        with handle:
            if info.st_size > remaining:
                return None, 0, "byte-limit"
            digest = hashlib.sha256()
            while used < info.st_size:
                if time.monotonic() >= deadline:
                    return None, used, "time-limit"
                chunk = handle.read(min(65536, info.st_size - used))
                used += len(chunk)
                if time.monotonic() >= deadline:
                    return None, used, "time-limit"
                if not chunk:
                    return None, used, "changed"
                digest.update(chunk)
            after = os.fstat(handle.fileno())
            if (info.st_size, info.st_mtime_ns) != (after.st_size, after.st_mtime_ns):
                return None, used, "changed"
            return digest.hexdigest(), used, None
    except FileNotFoundError:
        return None, used, "missing"
    except OSError:
        return None, used, "unreadable"


def copied_files(project, limit, deadline, reasons):
    files = []
    pending = [Path(project)]
    entries = 0
    while pending:
        if time.monotonic() >= deadline:
            reasons.add("time-limit")
            break
        directory = pending.pop()
        try:
            with os.scandir(directory) as children:
                for child in children:
                    entries += 1
                    if entries > 1024 or time.monotonic() >= deadline:
                        reasons.add("entry-limit" if entries > 1024 else "time-limit")
                        return files
                    if child.is_dir(follow_symlinks=False):
                        pending.append(Path(child.path))
                    elif len(files) >= limit:
                        reasons.add("file-limit")
                        return files
                    else:
                        files.append((Path(child.path).relative_to(project).as_posix(), Path(child.path)))
        except OSError:
            reasons.add("unreadable")
    return files


def bounded_lines(lines, limit, marker, keep_tail=True):
    if not lines:
        return b""
    encoded = "\n".join(lines).encode("ascii") + b"\n"
    if len(encoded) <= limit:
        return encoded
    kept = []
    used = len(marker) + 1
    for line in reversed(lines) if keep_tail else lines:
        size = len(line.encode("ascii")) + 1
        if used + size > limit:
            break
        kept.append(line)
        used += size
    return (marker + "\n" + "\n".join(reversed(kept) if keep_tail else kept) + "\n").encode("ascii")


def identify(project, tools, evidence, deadline=None):
    started = time.monotonic_ns()
    if deadline is None:
        deadline = time.monotonic() + 1.5
    reasons = set()
    tool_sources = [("tool/" + name, Path(path)) for name, path in tools]
    copied_limit = max(0, FILE_LIMIT - 2 - len(tool_sources))
    files = copied_files(Path(project), copied_limit, deadline, reasons)
    sources = tool_sources + sorted(files)
    aggregate = hashlib.sha256()
    records = []
    used = 0
    for name, path in sources:
        if time.monotonic() >= deadline:
            reasons.add("time-limit")
            break
        digest, count, error = hash_file(path, BYTE_LIMIT - used, deadline)
        used += count
        if error:
            reasons.add(error)
        safe_name = re.sub(r"[^A-Za-z0-9_@%+.,:/=~-]", "_", name)[:240]
        if safe_name != name:
            reasons.add("name-limit")
        record = "input " + (digest or "unavailable") + " " + safe_name
        aggregate.update(name.encode("utf-8", errors="surrogateescape") + b"\0")
        aggregate.update((digest or "unavailable").encode("ascii") + b"\0" + str(count).encode("ascii") + b"\n")
        records.append(record)
    elapsed = time.monotonic_ns() - started
    summary = (
        f"aggregate {aggregate.hexdigest()} files={len(records)} bytes={used} elapsed_ns={elapsed} "
        f"status={'incomplete' if reasons else 'complete'} reasons={','.join(sorted(reasons)) or 'none'}"
    )
    if sum(len(record) + 1 for record in records + [summary]) > IDENTITY_LIMIT:
        reasons.add("listing-limit")
        summary = (
            f"aggregate {aggregate.hexdigest()} files={len(records)} bytes={used} elapsed_ns={elapsed} "
            f"status=incomplete reasons={','.join(sorted(reasons))}"
        )
    listing = bounded_lines(records, IDENTITY_LIMIT - len(summary) - 1,
                            "identities incomplete listing-limit", keep_tail=False)
    payload = listing + (summary + "\n").encode("ascii")
    Path(evidence).mkdir(parents=True, exist_ok=True)
    (Path(evidence) / "identities").write_bytes(payload)


def tail(path, limit):
    try:
        handle, info = regular_file(path)
        with handle:
            offset = max(0, info.st_size - limit)
            handle.seek(offset)
            data = handle.read(limit)
        if offset:
            data = data.partition(b"\n")[2]
        return data.decode("ascii", errors="replace").splitlines(), "oversized" if offset else None
    except FileNotFoundError:
        return [], "missing"
    except OSError as error:
        return [], "not-regular" if error.errno == errno.EINVAL else "unreadable"


def section(name, records, problem=None):
    lines = [name + (" incomplete " + problem if problem else "")]
    lines.extend(records)
    return bounded_lines(lines, 4096, name + " incomplete output-limit")


def proxy_records(lines):
    records = []
    omitted = False
    for line in lines:
        match = re.match(r"^ci-fault-proxy: (504|502|pass|stall) (CONNECT|GET|HEAD|POST|PUT|DELETE|OPTIONS|PATCH) (\S+)", line)
        if not match:
            omitted = True
            continue
        outcome, method, target = match.groups()
        try:
            parsed = urlsplit("//" + target if method == "CONNECT" else target)
            host = (parsed.hostname or "").lower()
        except ValueError:
            host = ""
        safe_host = host if host in HOSTS else "other"
        records.append(f"{outcome} {method} {safe_host}")
    return records, omitted


def collect(evidence):
    started = time.monotonic()
    evidence = Path(evidence)
    lines, problem = tail(evidence / "phases", 4096)
    phases = [line.rstrip() for line in lines if PHASE_RECORD.fullmatch(line.rstrip())]
    if len(phases) != len(lines):
        problem = (problem + "," if problem else "") + "invalid-record"
    report = [b"SDK failure diagnostics\n", section("phases", phases, problem)]
    lines, problem = tail(evidence / "proxy.log", 4096)
    recent, omitted = proxy_records(lines)
    if omitted:
        problem = (problem + "," if problem else "") + "omitted-records"
    report.append(section("recent proxy", recent, problem))
    lines, problem = tail(evidence / "identities", IDENTITY_LIMIT)
    identities = []
    summary = None
    seed_reasons = set()
    for line in lines:
        matched = SUMMARY_RECORD.fullmatch(line)
        if matched:
            summary = matched
        elif INPUT_RECORD.fullmatch(line) or line == "identities incomplete listing-limit":
            identities.append(line)
        else:
            problem = (problem + "," if problem else "") + "invalid-record"
    if summary is None:
        identities.append("seeds incomplete identity-budget-unavailable")
    else:
        combined = hashlib.sha256(bytes.fromhex(summary.group(0).split()[1]))
        count, used, elapsed = (int(summary.group(index)) for index in (1, 2, 3))
        if summary.group(4) == "incomplete":
            seed_reasons.update(summary.group(5).split(","))
        seed_deadline = min(started + 0.6, time.monotonic() + max(0, 2 - elapsed / 1_000_000_000))
        for name in ("seed-package.json", "seed-bun.lock"):
            if count >= FILE_LIMIT or used > BYTE_LIMIT:
                identities.append(name + " incomplete identity-budget-unavailable")
                seed_reasons.add("identity-budget-unavailable")
                continue
            digest, size, error = hash_file(evidence / name, BYTE_LIMIT - used, seed_deadline)
            used += size
            count += 1
            combined.update(name.encode("ascii") + b"\0" + (digest or "unavailable").encode("ascii") + b"\n")
            if error:
                seed_reasons.add(error)
            identities.append((digest + " " + name) if digest else (name + " incomplete " + error))
        identities.append(
            f"aggregate {combined.hexdigest()} files={count} bytes={used} "
            f"status={'incomplete' if seed_reasons else 'complete'} reasons={','.join(sorted(seed_reasons)) or 'none'}"
        )
    identity_text = (["identities incomplete " + problem] if problem else ["identities"]) + identities
    report.append(bounded_lines(identity_text, 4096, "identities incomplete output-limit"))
    return b"".join(report)


def main(argv=None):
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest="command", required=True)
    identity = commands.add_parser("identify")
    identity.add_argument("project", type=Path)
    identity.add_argument("evidence", type=Path)
    identity.add_argument("--tool", nargs=2, action="append", default=[])
    collection = commands.add_parser("collect")
    collection.add_argument("evidence", type=Path)
    args = parser.parse_args(argv)
    try:
        if args.command == "identify":
            identify(args.project, args.tool, args.evidence)
        else:
            sys.stdout.buffer.write(collect(args.evidence))
    except Exception:
        if args.command == "collect":
            sys.stdout.buffer.write(b"SDK diagnostics incomplete collector-error\n")
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
