#!/usr/bin/env python3
"""Scratch-only host file observations for one capture ref; not a production input identity.

run wraps every native command, including the server, and owns/reaps its ordinary parent
strace -f. An in-trace supervisor waits for the native child; host-input-exec.sh sends that
child's PID/start ticks before exec, then the supervisor sends its exact wait status. The
server hook forwards only the validated identity to pg_server.sh's existing pipe.
The bounded reducer keeps draining after parser/size limits. finalize hashes observed,
allowlisted files after native stop and records source-bound static ldd resolution.

Each native execution context first runs a harmless bounded preflight of the installed strace
(options accepted, no payload, PID, exit and signal status, end of output); an absent,
unsupported or failing tracer leaves the command native and its observation unavailable.
Exec/read payload strings are suppressed by -s 0 and the installed-tool privacy preflight;
getdents and fork arguments use raw decoding. Event-time decoded filenames and FD paths,
never a later /proc path, attribute exec/read/open/map operations. Tracer stderr is discarded.
Mapped is not read; a negative lookup is not absence; ldd is static resolution; no status claims input
completeness. Hooks require both GITHUB_ACTIONS=true and LEGION_HOST_INPUTS_CAPTURE=1.
Without both, run execs the native command. Browser phases require the prepared runtime's
source/run/profile-bound selection; selected payloads are provenance, not read evidence.

    host_inputs.py run --phase P --out FILE --context-dir DIR --tree PROCESS_TREE
                       [--instance ID] [--identity-stdout --log FILE] [--archive DIR]
                       [--browser-selection FILE --browser-profile PROFILE] -- CMD...
    host_inputs.py finalize --source BAZEL_TEST_OUT --out DIR [--expect PHASE...]
                            [--expect-owned-postgres] [--expect-if-stage1-selected]
"""

import argparse
import collections
import contextlib
import hashlib
import json
import os
from pathlib import Path
import re
import resource
import selectors
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import time

SCHEMA = "scratch-host-input-observation-1"
LIMITS = {"trace_bytes": 128 << 20, "line_bytes": 16384, "paths": 4096,
          "processes": 8192, "accesses": 32768, "execs_per_process": 16,
          "hash_file_bytes": 512 << 20, "hash_bytes": 2 << 30, "hash_seconds": 45,
          "reports": 512, "report_bytes": 16 << 20, "finalize_bytes": 64 << 20,
          "static_images": 16, "static_libraries": 512, "aliases": 8, "record_bytes": 4 << 20,
          "selection_bytes": 65536, "browser_entries": 16}
READS = {"read", "pread64", "readv", "preadv", "preadv2"}
FORKS = {"clone", "clone3", "fork", "vfork"}
RAW = FORKS | {"getdents64"}
CALLS = RAW | READS | {"execve", "execveat", "open", "openat", "openat2", "mmap"}
# `?` skips a name an architecture lacks (aarch64 has no open, fork or vfork).
# -q drops attach notices. SIGTERM stays selected for its signalled-exit control;
# strace filters that terminal line too. -y names each open result and mmap descriptor.
TRACE_FLAGS = ["-f", "-q", "-y", "-s", "0", "-e", "signal=SIGTERM",
               "-e", "trace=" + ",".join("?" + name for name in sorted(CALLS)),
               "-e", "raw=" + ",".join("?" + name for name in sorted(RAW))]
POSTGRES_PHASES = ("initdb", "inspect-connections", "inspect-preloads",
                   "inspect-compression", "inspect-boolean", "postgres-server")
BROWSER_PHASES = {
    "browser-chromium-alone": "chromium-alone", "browser-chromium-bus": "chromium-bus",
    "browser-firefox-alone": "firefox-alone", "browser-webkit-alone": "webkit-alone",
    "browser-multiprocess-two-builds": "multiprocess", "browser-multiprocess": "multiprocess",
    "browser-multiprocess-oidc": "multiprocess", "browser-embedder": "embedder",
    "browser-ask-card": "ask-card",
}
PHASES = ("docs-media", *POSTGRES_PHASES, *BROWSER_PHASES)
SELECTION_SCHEMA = "scratch-browser-selection-1"
SELECTION_PROVENANCE = "prepared-browser-runtime-selection-not-read-proof"
SELECTION_REASONS = {"missing-browser-selection", "invalid-browser-selection",
                     "browser-profile-mismatch", "browser-selection-context-mismatch",
                     "invalid-browser-path-context"}
BLIND_SPOTS = ["observations-not-input-completeness", "mmap-does-not-prove-pages-consumed",
               "io-uring-splice-sendfile-not-observed", "kernel-exec-loader-reads-not-syscalls",
               "stat-access-readlink-lookups-not-traced",
               "outside-tree-clients-including-readiness-psql-not-traced",
               "file-identities-sampled-after-events-not-content-at-read",
               "directory-read-paths-suppressed", "relative-exec-paths-unresolved",
               "unknown-exec-boundaries-and-process-identity-races",
               "negative-lookups-not-proof-of-absence", "ptrace-changes-native-timing"]
REASONS = {"strace-not-installed", "preflight-failed", "preflight-error",
           "preflight-observer-error", "installed-options-pid-status-eof-controls-passed"}
PREFIX = re.compile(r"^(?:\[pid\s+)?([1-9][0-9]*)\]?\s+(.*)$")
CALL = re.compile(r"^([a-z0-9_]+)\((.*)\)\s+=\s+(-?(?:0x[0-9a-f]+|[0-9]+))(.*)$")
EXIT = re.compile(r"^\+\+\+ (?:exited with ([0-9]+)|killed by (SIG[A-Z0-9]+)(?: \(core dumped\))?) \+\+\+$")
QUOTED = re.compile(r'"((?:[^"\\]|\\.)*)"')
FD_PATH = re.compile(r"(?:^|[, ])(-?[0-9]+)<([^<>]*)>")
SAFE = re.compile(r"^/[A-Za-z0-9_./+@ -]+$")
BROWSER = re.compile(r"/(?:chromium|chromium_headless_shell)-[0-9]+/(?:chrome-linux(?:64)?|chrome-headless-shell-linux64)/(?:chrome|headless_shell|chrome-headless-shell)$")
LIBRARY = re.compile(r"/(?:[^/]*\.so(?:\.[A-Za-z0-9._-]+)?|ld-linux[^/]*)$")
# runtimeinputs.libraryPath's Unicode-whitespace convention (tools/bazelci/runtimeinputs/runner.go):
# ldd's resolved path, whether the line names the library first or not.
LDD_PATH = re.compile(r"(?:=>\s+)?(/[^\s]+)\s+\(")
CONTEXT = None


def number(text):
    text = text.strip()
    return int(text, 16 if text.lower().startswith(("0x", "-0x")) else 10)


def start_ticks(pid):
    # The same last-') ' / field-22 rule as process-tree.sh's proc_start; comm is no identity.
    try:
        fields = Path(f"/proc/{pid}/stat").read_bytes().rsplit(b") ", 1)[1].split()
        return None if fields[0] == b"Z" else fields[19].decode("ascii")
    except (OSError, IndexError, UnicodeError):
        return None


def environment():
    """Presence and a safe mode of each locale/timezone/loader variable; a hash only of a value
    whose form is a locale or zone name. No value itself."""
    result = {}
    for name in ("LANG", "LC_ALL", "LOCPATH", "TZ", "LD_LIBRARY_PATH", "LD_PRELOAD"):
        value = os.environ.get(name)
        mode = "unset" if value is None else "empty" if not value else "redacted"
        safe = False
        if value:
            if name in ("LANG", "LC_ALL"):
                safe = bool(re.fullmatch(r"(?:C|POSIX|C\.[A-Za-z0-9-]+|[A-Za-z]{2,3}_[A-Za-z]{2}(?:\.[A-Za-z0-9_-]+)?(?:@[A-Za-z0-9_-]+)?)", value))
                mode = "locale-name" if safe else mode
            elif name == "TZ":
                safe = bool(re.fullmatch(r"(?:UTC|GMT|[A-Za-z_+-]+(?:/[A-Za-z0-9_+.-]+)+)", value))
                mode = "zone-name" if safe else mode
            elif name == "LOCPATH":
                safe = value.startswith("/usr/lib/locale/") and bool(SAFE.fullmatch(value))
                mode = "system-locale-path" if safe else mode
        result[name] = {"present": value is not None, "mode": mode}
        if safe:
            result[name]["sha256"] = hashlib.sha256(value.encode()).hexdigest()
    return result


def write_json(path, value):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    temporary = path.with_name(path.name + f".{os.getpid()}.new")
    try:
        with temporary.open("x", encoding="utf-8") as stream:
            os.chmod(temporary, 0o600)
            json.dump(value, stream, sort_keys=True, separators=(",", ":"))
            stream.write("\n")
        temporary.replace(path)
    finally:
        temporary.unlink(missing_ok=True)


def read_json(path, limit=LIMITS["report_bytes"]):
    with Path(path).open("rb") as stream:
        body = stream.read(limit + 1)
    if len(body) > limit:
        raise ValueError("json-bound")
    return json.loads(body)


def options_digest():
    return hashlib.sha256("\0".join(TRACE_FLAGS).encode()).hexdigest()


def enabled():
    return (os.environ.get("GITHUB_ACTIONS") == "true"
            and os.environ.get("LEGION_HOST_INPUTS_CAPTURE") == "1")


def capability():
    """This context's preflight, projected to its closed vocabulary."""
    value = CONTEXT if isinstance(CONTEXT, dict) else {}
    availability = value.get("availability")
    if availability not in ("ready", "absent", "unsupported", "error"):
        return {"availability": "unavailable", "reason": "missing-or-stale-context-preflight"}
    strace = shutil.which("strace")
    if availability == "ready" and (value.get("options_sha256") != options_digest() or value.get("strace") != strace):
        return {"availability": "unavailable", "reason": "missing-or-stale-context-preflight"}
    reason = value.get("reason")
    result = {"availability": availability, "reason": reason if isinstance(reason, str) and reason in REASONS else "invalid-preflight-reason"}
    checks = value.get("checks")
    if isinstance(checks, dict):
        result["checks"] = {code: {name: checks[code].get(name) is True for name in
                                   ("passed", "eof", "status_matches", "identity_matches",
                                    "exit_line_matches", "payload_suppressed")}
                            for code in ("0", "23", "-15") if isinstance(checks.get(code), dict)}
    if availability == "ready" and (len(result.get("checks", {})) != 3 or
            not all(all(check.values()) for check in result["checks"].values())):
        return {"availability": "unavailable", "reason": "incomplete-context-preflight"}
    if availability == "ready":
        result.update(strace=strace, options_sha256=options_digest())
    return result


def load_context(directory):
    """Cache the installed-tool preflight in this native execution context, outside reports."""
    global CONTEXT
    if not enabled():
        return
    cache = Path(directory) / "host-input-context.json"
    try:
        CONTEXT = read_json(cache, 8192)
        if capability()["availability"] != "unavailable":
            return
    except (OSError, ValueError):
        pass
    CONTEXT = None
    try:
        with tempfile.TemporaryDirectory(prefix="host-input-preflight-", dir=cache.parent) as scratch:
            CONTEXT = preflight(shutil.which("strace"), scratch)
    except Exception:
        CONTEXT = {"availability": "error", "reason": "preflight-observer-error"}
    with contextlib.suppress(OSError, ValueError):
        write_json(cache, CONTEXT)


def safe_absolute(path):
    return (isinstance(path, str) and len(path) <= 4096 and bool(SAFE.fullmatch(path))
            and path == os.path.normpath(path) and path != "/")


def selection_unavailable(profile, reason):
    return {"status": "unavailable", "profile": profile if profile in BROWSER_PHASES.values() else None,
            "reason": reason if reason in SELECTION_REASONS else "invalid-browser-selection"}


def selection_pair(value, engine):
    if not isinstance(value, dict) or set(value) != {"directory", "executable"}:
        raise ValueError("invalid-browser-selection")
    directory, executable = value["directory"], value["executable"]
    prefix = {"chromium": r"chromium(?:_headless_shell)?", "firefox": "firefox", "webkit": "webkit"}.get(engine)
    # The registry selects one revision directory, never the cache or an installation prefix.
    if (not prefix or not safe_absolute(directory) or
            not re.fullmatch(prefix + r"-[0-9]+", Path(directory).name) or
            not safe_absolute(executable) or not executable.startswith(directory + "/")):
        raise ValueError("invalid-browser-selection")
    return {"directory": directory, "executable": executable}


def validate_selection(carrier, profile, payloads=None):
    fields = {"schema", "profile", "head", "run_id", "run_attempt", "runtime_identity", "browsers"}
    if not isinstance(carrier, dict) or set(carrier) != fields or carrier["schema"] != SELECTION_SCHEMA:
        raise ValueError("invalid-browser-selection")
    if profile not in BROWSER_PHASES.values() or carrier["profile"] != profile:
        raise ValueError("browser-profile-mismatch")
    for field, variable, pattern in (("head", "GITHUB_SHA", r"[0-9a-f]{40}"),
                                     ("run_id", "GITHUB_RUN_ID", r"[1-9][0-9]{0,19}"),
                                     ("run_attempt", "GITHUB_RUN_ATTEMPT", r"[1-9][0-9]{0,19}")):
        value = carrier[field]
        if not isinstance(value, str) or not re.fullmatch(pattern, value) or value != os.environ.get(variable):
            raise ValueError("browser-selection-context-mismatch")
    if (not isinstance(carrier["runtime_identity"], str) or
            not re.fullmatch(r"v1:sha256:[0-9a-f]{64}", carrier["runtime_identity"])):
        raise ValueError("invalid-browser-selection")
    browsers = carrier["browsers"]
    if not isinstance(browsers, list) or not 1 <= len(browsers) <= LIMITS["browser_entries"]:
        raise ValueError("invalid-browser-selection")
    if payloads is not None and (not isinstance(payloads, list) or len(payloads) != len(browsers)):
        raise ValueError("invalid-browser-selection")
    projects, frozen = set(), []
    for index, browser in enumerate(browsers):
        if not isinstance(browser, dict) or set(browser) != {"project", "engine", "directory", "executable"}:
            raise ValueError("invalid-browser-selection")
        project, engine = browser["project"], browser["engine"]
        if (not isinstance(project, str) or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._ -]{0,127}", project)
                or project in projects or not isinstance(engine, str)):
            raise ValueError("invalid-browser-selection")
        projects.add(project)
        pair = selection_pair({field: browser[field] for field in ("directory", "executable")}, engine)
        if payloads is None:
            resolved = selection_pair({field: os.path.realpath(path) for field, path in pair.items()}, engine)
            info = os.stat(resolved["executable"])
            if not stat.S_ISREG(info.st_mode) or not info.st_mode & 0o111:
                raise ValueError("invalid-browser-selection")
        else:
            resolved = selection_pair(payloads[index], engine)
        frozen.append(resolved)
    return {"status": "selected", "provenance": SELECTION_PROVENANCE,
            "carrier": carrier, "payloads": frozen}


def selection_for_run(args):
    profile = BROWSER_PHASES.get(args.phase)
    filename = getattr(args, "browser_selection", "")
    requested = getattr(args, "browser_profile", "")
    if profile is None and not filename and not requested:
        return None
    if profile is None or requested != profile:
        return selection_unavailable(profile, "browser-profile-mismatch")
    if not filename:
        return selection_unavailable(profile, "missing-browser-selection")
    try:
        if not os.path.isabs(filename):
            raise ValueError("invalid-browser-selection")
        fd = os.open(filename, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(fd, "rb") as stream:
            before = os.fstat(stream.fileno())
            if (not stat.S_ISREG(before.st_mode) or before.st_uid != os.getuid()
                    or stat.S_IMODE(before.st_mode) != 0o600):
                raise ValueError("invalid-browser-selection")
            body = stream.read(LIMITS["selection_bytes"] + 1)
            if len(body) > LIMITS["selection_bytes"] or identity(before) != identity(os.fstat(stream.fileno())):
                raise ValueError("invalid-browser-selection")
        return validate_selection(json.loads(body), profile)
    except FileNotFoundError:
        return selection_unavailable(profile, "missing-browser-selection")
    except Exception as error:
        return selection_unavailable(profile, str(error) if isinstance(error, ValueError) else "invalid-browser-selection")


def paths_from_report(value):
    profile = BROWSER_PHASES.get(value["phase"])
    selection = value.get("browser_selection")
    if profile is not None or selection is not None:
        if not isinstance(selection, dict):
            raise ValueError("missing-browser-selection")
        if selection.get("status") == "selected":
            if (set(selection) != {"status", "provenance", "carrier", "payloads"}
                    or selection["provenance"] != SELECTION_PROVENANCE or not isinstance(selection["payloads"], list)):
                raise ValueError("invalid-browser-selection")
            selection = validate_selection(selection["carrier"], profile, selection["payloads"])
        elif (selection.get("status") != "unavailable" or selection.get("profile") != profile
              or selection.get("reason") not in SELECTION_REASONS):
            raise ValueError("invalid-browser-selection")
        else:
            selection = selection_unavailable(profile, selection["reason"])
            value["status"] = "unavailable"
        value["browser_selection"] = selection
    context = value.get("path_context")
    if context is None and selection is None:
        return Paths(value.get("archive_root", ""), archive_spelling=value.get("archive_spelling", ""))
    if (not isinstance(context, dict) or set(context) != {"archive_root", "archive_spelling", "browser_home"}
            or any(not isinstance(path, str) or path and not safe_absolute(path) for path in context.values())):
        raise ValueError("invalid-browser-path-context")
    return Paths(context["archive_root"], browser_home=context["browser_home"],
                 archive_spelling=context["archive_spelling"], selection=selection, frozen=True)


class Paths:
    """Which observed paths may be kept: the pinned PostgreSQL archive, the Playwright browser
    payload, and host locale, timezone, font, fontconfig and loader files. Nothing else."""

    def __init__(self, archive="", browser_home=None, archive_spelling="", selection=None, frozen=False):
        self.archive = archive if frozen else os.path.realpath(archive) if archive else ""
        self.archive_spelling = archive_spelling if archive and archive_spelling != "/" else ""
        self.home = browser_home if browser_home is not None else os.environ.get("HOME", "")
        if not safe_absolute(self.home):
            self.home = ""
        self.selection = selection
        self.browser_roots = ()
        if selection is not None and selection["status"] == "selected":
            self.browser_roots = tuple(dict.fromkeys(
                browser["directory"] for browser in (*selection["carrier"]["browsers"], *selection["payloads"])))
        self.cache = {}

    def context(self):
        return {"archive_root": self.archive, "archive_spelling": self.archive_spelling,
                "browser_home": self.home}

    def browser_executable(self, path):
        if self.selection is not None:
            return bool(self.safe(path) and any(path.startswith(root + "/") for root in self.browser_roots))
        return bool(self.safe(path) and BROWSER.search(path))

    def classify(self, path):
        if path in self.cache:
            return self.cache[path]
        kind = self._classify(path)
        if len(self.cache) < 65536:
            self.cache[path] = kind
        return kind

    def _classify(self, path):
        if not isinstance(path, str) or len(path) > 4096 or not SAFE.fullmatch(path):
            return None
        if path != os.path.normpath(path):
            return None
        if any(root and root != "/" and path.startswith(root + "/")
               for root in (self.archive, self.archive_spelling)):
            return ("archive", "postgres-payload")
        if any(path.startswith(root + "/") for root in self.browser_roots):
            return ("host", "browser-payload")
        if self.selection is None and self.home and path.startswith(self.home + "/.cache/ms-playwright/"):
            suffix = path[len(self.home + "/.cache/ms-playwright/"):]
            if re.match(r"(?:chromium|chromium_headless_shell)-[0-9]+/", suffix):
                return ("host", "browser-payload")
        for kind, prefixes in (
                ("locale", ("/usr/lib/locale/", "/usr/share/locale/", "/usr/lib/x86_64-linux-gnu/gconv/", "/usr/lib/aarch64-linux-gnu/gconv/")),
                ("timezone", ("/usr/share/zoneinfo/",)),
                ("font", ("/usr/share/fonts/", "/usr/local/share/fonts/")),
                ("fontconfig", ("/etc/fonts/", "/usr/share/fontconfig/", "/var/cache/fontconfig/"))):
            if path.startswith(prefixes):
                return ("host", kind)
        if path in ("/etc/localtime", "/etc/timezone"):
            return ("host", "timezone")
        if path in ("/etc/ld.so.cache", "/etc/ld.so.conf") or path.startswith("/etc/ld.so.conf.d/"):
            return ("host", "loader-config")
        if path.startswith(("/lib/", "/lib64/", "/usr/lib/", "/usr/lib64/")) and LIBRARY.search(path):
            return ("host", "loader-library")
        if self.home and path.startswith(self.home + "/.cache/fontconfig/"):
            return ("host", "fontconfig")
        return None

    def safe(self, path):
        return path if self.classify(path) else None


def identity(info):
    return {"device": info.st_dev, "inode": info.st_ino, "size": info.st_size,
            "mode": stat.S_IMODE(info.st_mode), "mtime_ns": info.st_mtime_ns,
            "ctime_ns": info.st_ctime_ns}


def exec_path(args):
    """Only the filename may contain a string; argv/env strings must be empty under -s 0."""
    match = QUOTED.search(args)
    if match is None or any(value for value in QUOTED.findall(args[match.end():])):
        return None, False
    return (match[1] if "\\" not in match[1] else None), True


def read_path(args):
    """The descriptor's event-time -y path, not a later /proc descriptor lookup."""
    match = re.match(r"^([0-9]+)<([^<>]*)>,(.*)$", args)
    payload = match[3] if match else args
    if any(value for value in QUOTED.findall(payload)):
        return None, False
    return (match[2] if match else None), True


class Reducer:
    """Bounded event-time path facts. Live /proc is optional metadata, never causality."""

    def __init__(self, paths=None, limits=None):
        self.paths = paths or Paths()
        self.limits = dict(LIMITS, **(limits or {}))
        self.count = collections.Counter()
        self.processes = {}
        self.current = {}
        self.pending = {}
        self.files = {}
        self.accesses = {}
        self.buffer = bytearray()
        self.dropping = self.disabled = self.eof = False
        self.native = None

    def reserve(self, size):
        # Include serialized-path/record overhead, so a stop never serializes a trace-sized report.
        if self.disabled:
            return False
        if self.count["retained_record_bytes"] + size > self.limits["record_bytes"]:
            self.count["record_bound"] += 1
            self.disabled = True
            return False
        self.count["retained_record_bytes"] += size
        return True

    def process(self, pid):
        """pid's incarnation, held to its kernel start ticks: a reused pid is a new process."""
        ticks = start_ticks(pid)
        key = self.current.get(pid)
        if key and (ticks is None or self.processes[key]["start_ticks"] in (None, ticks)):
            return key
        if len(self.processes) >= self.limits["processes"]:
            self.count["process_bound"] += 1
            return None
        key = f"{pid}:{ticks or 'unavailable'}:{len(self.processes)}"
        if not self.reserve(512 + len(key)):
            return None
        self.current[pid] = key
        self.processes[key] = {"pid": pid, "start_ticks": ticks, "parent": None,
                               "parent_epoch": 0, "epoch": 0, "execs": [], "exited": False}
        if ticks is None:
            self.count["missed_process_identity"] += 1
        return key

    def feed(self, data):
        self.count["drained_bytes"] += len(data)
        if self.disabled:
            return
        if self.count["drained_bytes"] > self.limits["trace_bytes"]:
            self.count["byte_bound"] += 1
            self.buffer.clear()
            self.pending.clear()
            self.disabled = True
            return
        for part in data.splitlines(keepends=True):
            if self.disabled:
                return
            end = part.endswith(b"\n")
            if not self.dropping:
                if len(self.buffer) + len(part) > self.limits["line_bytes"]:
                    self.count["line_bound"] += 1
                    self.buffer.clear()
                    self.dropping = True
                else:
                    self.buffer.extend(part)
            if end:
                if not self.dropping:
                    try:
                        self.line(self.buffer.decode("ascii", "strict").rstrip("\n"))
                    except Exception:
                        # No rejected body or exception text is retained.
                        self.count["parser_error"] += 1
                self.buffer.clear()
                self.dropping = False

    def line(self, line):
        self.count["lines"] += 1
        match = PREFIX.fullmatch(line)
        if not match:
            self.count["unrecognized_line"] += 1
            return
        pid, body = int(match[1]), match[2]
        key = self.current.get(pid) or self.process(pid)
        if body.startswith("+++ "):
            if EXIT.fullmatch(body) is None:
                self.count["unrecognized_line"] += 1
            if key:
                self.processes[key]["exited"] = True
                self.current.pop(pid, None)
            if self.pending.pop(pid, None) is not None:
                self.count["call_ended_by_exit"] += 1
            return
        if "<unfinished ...>" in body:
            if pid in self.pending:
                self.count["overwritten_unfinished"] += 1
            if len(self.pending) < self.limits["processes"]:
                self.pending[pid] = body.split("<unfinished ...>", 1)[0]
            else:
                self.count["pending_bound"] += 1
            return
        if body.startswith("<... "):
            resumed = re.match(r"<\.\.\. ([a-z0-9_]+) resumed>(.*)", body)
            previous = self.pending.pop(pid, None)
            if not resumed or previous is None or not previous.startswith(resumed[1] + "("):
                self.count["unmatched_resume"] += 1
                return
            body = previous + resumed[2]
        match = CALL.fullmatch(body)
        if not match or match[1] not in CALLS:
            self.count["unrecognized_line"] += 1
            return
        name, args, result, rest = match[1], match[2], number(match[3]), match[4]
        self.count["parsed_calls"] += 1
        if name in ("execve", "execveat"):
            path, private = exec_path(args)
            if not private:
                self.count["privacy_option_failure"] += 1
            if result == 0 and key:
                entry = self.processes[key]
                entry["epoch"] += 1
                safe = self.paths.safe(path)
                if len(entry["execs"]) < self.limits["execs_per_process"]:
                    if not self.reserve(128 + len(safe or "")):
                        return
                    entry["execs"].append({"epoch": entry["epoch"], "path": safe,
                                           "browser": self.paths.browser_executable(safe)})
                else:
                    self.count["exec_bound"] += 1
                if safe:
                    self.touch(safe, key, "exec", 0)
                else:
                    self.count["excluded_or_unresolved_exec"] += 1
            elif result != 0:
                self.count["failed_exec"] += 1
            return
        if name in FORKS:
            if result > 0 and key:
                child = self.process(result)
                if child:
                    self.processes[child]["parent"] = key
                    self.processes[child]["parent_epoch"] = self.processes[key]["epoch"]
                    self.count["lineage_edges"] += 1
            return
        if name in ("open", "openat", "openat2"):
            requested = QUOTED.search(args)
            path = requested[1] if requested and "\\" not in requested[1] else None
            if result < 0:
                self.count["negative_lookup"] += 1
                if "EACCES" in rest or "EPERM" in rest:
                    self.count["denied_path"] += 1
                if path and self.paths.safe(path):
                    self.touch(path, key, "negative-lookup", 0)
                elif path and not path.startswith("/"):
                    self.count["unresolved_relative_lookup"] += 1
                return
            fdpath = FD_PATH.search(f"{result}{rest}")
            if not fdpath:
                self.count["unresolved_open"] += 1
                return
            write = any(flag in args for flag in ("O_WRONLY", "O_RDWR", "O_CREAT", "O_TRUNC"))
            self.touch(fdpath[2], key, "open-write" if write else "open", 0, requested=path)
        elif name in READS:
            path, private = read_path(args)
            if not private:
                self.count["privacy_option_failure"] += 1
            elif result > 0:
                if path is None:
                    self.count["unresolved_read"] += 1
                else:
                    self.touch(path, key, "read", result)
        elif name == "getdents64" and result > 0:
            # Raw directory entries suppress names; a live FD sample cannot prove this path.
            self.count["unattributed_directory_reads"] += 1
            self.count["unattributed_directory_bytes"] += result
        elif name == "mmap" and result != -1:
            fields = args.rsplit(",", 2)
            descriptor = FD_PATH.search(fields[1]) if len(fields) == 3 else None
            if descriptor and int(descriptor[1]) >= 0:
                self.touch(descriptor[2], key, "map", number(args.split(",", 2)[1]))
            elif len(fields) != 3 or not re.match(r"\s*-1\s*$", fields[1]):
                self.count["unresolved_map"] += 1


    def sample_identity(self, path):
        """Metadata sampled by the known event pathname, never by a live/reused descriptor."""
        try:
            self.count["file_identity_by_path"] += 1
            return os.stat(path), "path-sampled-after-event"
        except OSError:
            self.count["missed_file_identity"] += 1
            return None, None

    def touch(self, path, process, operation, size, requested=None):
        kind = self.paths.classify(path)
        if kind is None:
            owner = "pseudo" if path.startswith(("/proc/", "/sys/", "/dev/")) else "excluded"
            if owner == "excluded" and any(root and path.startswith(root.rstrip("/") + "/")
                    for root in (os.environ.get("TEST_TMPDIR"), os.environ.get("RUNNER_TEMP"))):
                owner = "scratch"
            self.count[owner + ":" + operation] += 1
            return
        if path not in self.files:
            if len(self.files) >= self.limits["paths"]:
                self.count["path_bound"] += 1
                return
            if not self.reserve(512 + len(path)):
                return
            self.files[path] = {"path": path, "owner": kind[0], "class": kind[1], "identity": None,
                                "identity_source": None, "aliases": [], "identity_changed": False}
        row = self.files[path]
        if requested and requested != path and self.paths.safe(requested) and requested not in row["aliases"]:
            if len(row["aliases"]) < self.limits["aliases"]:
                if not self.reserve(32 + len(requested)):
                    return
                row["aliases"].append(requested)
            else:
                self.count["alias_bound"] += 1
        # One optional sample per file: known paths survive exited tracees and missing metadata.
        if operation != "negative-lookup" and row["identity_source"] is None:
            info, source = self.sample_identity(path)
            row["identity_source"] = source or "unavailable-after-event"
            if info is not None and stat.S_ISREG(info.st_mode):
                row["identity"], row["identity_source"] = identity(info), source
        epoch = self.processes[process]["epoch"] if process else None
        key = (path, process, epoch, operation)
        if key not in self.accesses:
            if len(self.accesses) >= self.limits["accesses"]:
                self.count["access_bound"] += 1
                return
            if not self.reserve(256 + len(path) + len(process or "")):
                return
            self.accesses[key] = [0, 0]
        self.accesses[key][0] += 1
        self.accesses[key][1] += size

    def finish(self, eof=True):
        self.count["unfinished_at_eof"] += len(self.pending)
        self.count["truncated_line"] += bool(self.buffer or self.dropping)
        self.pending.clear()
        self.buffer.clear()
        self.eof = eof

    def scope(self, key, epoch, cache):
        """Classify at this exec epoch, never by the task's later image or descendants."""
        chain, visited = [], set()
        result = ("observer-or-unresolved", False)
        while key is not None and key not in visited:
            coordinate = (key, epoch)
            if coordinate in cache:
                result = cache[coordinate]
                break
            visited.add(key)
            entry = self.processes[key]
            browser = any(e["browser"] and e["epoch"] <= epoch for e in entry["execs"])
            chain.append((coordinate, browser))
            if self.native and entry["pid"] == self.native["pid"] and entry["start_ticks"] in (None, self.native["start_ticks"]):
                # Popen execs the bash shim first; its next success starts the actual command.
                result = ("native" if epoch >= 2 else "pre-exec", False)
                break
            key, epoch = entry["parent"], entry["parent_epoch"]
        for coordinate, browser in reversed(chain):
            result = (result[0], result[0] != "observer-or-unresolved" and (result[1] or browser))
            cache[coordinate] = result
        return result

    def result(self):
        cache = {}
        processes = {key: dict(value, native_root=bool(self.native and value["pid"] == self.native["pid"]
                     and value["start_ticks"] in (None, self.native["start_ticks"])),
                     scope=self.scope(key, value["epoch"], cache)[0])
                     for key, value in self.processes.items()}
        accesses = []
        for (path, process, epoch, operation), counts in self.accesses.items():
            role, browser = self.scope(process, epoch, cache) if process else ("unattributed", False)
            accesses.append({"path": path, "process": process, "exec_epoch": epoch, "scope": role,
                             "browser_subtree": browser, "operation": operation,
                             "calls": counts[0], "bytes": counts[1]})
        return {"files": list(self.files.values()), "processes": processes, "accesses": accesses,
                "counters": dict(self.count), "trace_eof": self.eof}


def outcome(code):
    return {"kind": "signal", "code": -code} if code < 0 else {"kind": "exit", "code": code}


def default_signals():
    # Python ignores SIGPIPE; an exec keeps an ignored disposition. A native command must not.
    for sig in (signal.SIGPIPE, signal.SIGXFSZ, signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(sig, signal.SIG_DFL)


def exec_native(command):
    default_signals()
    os.execvp(command[0], command)


def hold_signals():
    # Group signals reach the native tree directly. A handler, unlike an ignored disposition,
    # does not pass to the processes this one starts.
    for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(sig, lambda _sig, _frame: None)


def native_exit(code):
    if code < 0:
        resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
        if -code not in (signal.SIGKILL, signal.SIGSTOP):
            signal.signal(-code, signal.SIG_DFL)
        signal.pthread_sigmask(signal.SIG_UNBLOCK, {-code})
        os.kill(os.getpid(), -code)
    raise SystemExit(code)


def tracer_command(args, trace_fd, identity_fd, stderr_fd, trace=True):
    command = [sys.executable, "-B", str(Path(__file__).absolute()), "child",
               "--identity-fd", str(identity_fd), "--trace-fd", str(trace_fd),
               "--stderr-fd", str(stderr_fd), "--tree", args.tree, "--log", args.log,
               "--", *args.command]
    if trace and capability()["availability"] == "ready":
        return [capability()["strace"], *TRACE_FLAGS, "-o", f"/proc/self/fd/{trace_fd}", "--", *command]
    return command


def run_child(args):
    os.dup2(args.stderr_fd, 2)
    os.close(args.stderr_fd)
    with contextlib.suppress(OSError):
        os.close(args.trace_fd)
    hold_signals()
    process = subprocess.Popen(["bash", str(Path(__file__).with_name("host-input-exec.sh")),
                                str(args.identity_fd), args.tree, args.log, "--", *args.command],
                               pass_fds=(args.identity_fd,))
    code = process.wait()
    with contextlib.suppress(OSError):
        os.write(args.identity_fd, f"status {code}\n".encode())
    os.close(args.identity_fd)
    native_exit(code)


def save_report(args, reducer, native=None):
    cap = capability()
    if (cap["availability"] == "ready" and not reducer.count["drained_bytes"]
            and (reducer.paths.selection is None or reducer.paths.selection["status"] == "selected")):
        reducer.count["tracer_produced_no_trace"] += 1
    value = {"schema": SCHEMA, "phase": args.phase,
             "status": "partial" if cap["availability"] == "ready" and reducer.count["drained_bytes"]
                       and (reducer.paths.selection is None or reducer.paths.selection["status"] == "selected") else "unavailable",
             "input_completeness": "unproven", "tooling": cap, "environment": environment(),
             "instance": args.instance, "native": native,
             "archive_root": reducer.paths.archive, "archive_spelling": reducer.paths.archive_spelling,
             "path_context": reducer.paths.context(), "browser_selection": reducer.paths.selection, **reducer.result()}
    with contextlib.suppress(OSError, ValueError):
        write_json(args.out, value)


def drain_reducer(reducer, data):
    try:
        reducer.feed(data)
    except Exception:
        reducer.disabled = True
        reducer.count["reducer_failure_draining"] += 1




def fallback_native(args):
    if args.identity_stdout:
        exec_native(["bash", str(Path(__file__).with_name("host-input-exec.sh")),
                     "1", args.tree, args.log, "--", *args.command])
    exec_native(args.command)


def run_native(args):
    if not enabled():
        fallback_native(args)
    load_context(args.context_dir)
    selection = selection_for_run(args)
    reducer = Reducer(Paths(args.archive, archive_spelling=args.archive_spelling, selection=selection))
    trace_read, trace_write = os.pipe()
    id_read, id_write = os.pipe()
    stderr_fd = os.dup(2)
    # The native command shares this process group, so a group signal reaches it directly;
    # forwarding as well would deliver it twice.
    hold_signals()
    process = None
    native = None
    stopped = None
    trace_eof = False
    identity_buffer = bytearray()
    try:
        try:
            process = subprocess.Popen(tracer_command(args, trace_write, id_write, stderr_fd,
                                       trace=selection is None or selection["status"] == "selected"),
                                       pass_fds=(trace_write, id_write, stderr_fd), stderr=subprocess.DEVNULL)
        except OSError:
            # Popen started no executable: a tracer that disappeared after preflight
            # cannot suppress or double-run the native command.
            reducer.count["tracer_spawn_failure"] += 1
            process = subprocess.Popen(tracer_command(args, trace_write, id_write, stderr_fd, trace=False),
                                       pass_fds=(trace_write, id_write, stderr_fd), stderr=subprocess.DEVNULL)
        for descriptor in (trace_write, id_write, stderr_fd):
            os.close(descriptor)
        selector = selectors.DefaultSelector()
        selector.register(trace_read, selectors.EVENT_READ, "trace")
        selector.register(id_read, selectors.EVENT_READ, "identity")
        while selector.get_map():
            for event, _ in selector.select(0.1):
                data = os.read(event.fd, 65536)
                if not data:
                    selector.unregister(event.fd)
                    if event.data == "trace":
                        trace_eof = True
                elif event.data == "trace":
                    drain_reducer(reducer, data)
                elif len(identity_buffer) + len(data) <= 1024:
                    identity_buffer.extend(data)
                    for line in identity_buffer.split(b"\n")[:-1]:
                        identity_line = re.fullmatch(rb"identity ([1-9][0-9]*) ([0-9]+)", line)
                        status = re.fullmatch(rb"status (-?[0-9]+)", line)
                        if identity_line and reducer.native is None and int(identity_line[1]) > 1:
                            reducer.native = {"pid": int(identity_line[1]), "start_ticks": identity_line[2].decode()}
                            if args.identity_stdout:
                                os.write(1, line + b"\n")
                        elif status and -127 <= int(status[1]) <= 255 and native is None:
                            native = int(status[1])
                            stopped = time.monotonic()
                        else:
                            reducer.count["invalid_identity_message"] += 1
                    del identity_buffer[:identity_buffer.rfind(b"\n") + 1]
                else:
                    reducer.count["identity_pipe_bound"] += 1
            # Plain ptrace (no seccomp filter, no EXITKILL): killing the owned tracer that still
            # follows descendants the native command left detaches them unchanged.
            if stopped is not None and time.monotonic() - stopped >= 0.5 and process.poll() is None:
                process.kill()
                reducer.count["tracer_drain_bound"] += 1
            if stopped is not None and time.monotonic() - stopped >= 0.75:
                # A descendant must not hold the private pipe open past the receipt budget.
                reducer.count["pipe_drain_bound"] += bool(selector.get_map())
                break
        selector.close()
        tracer_code = process.wait()
        reducer.finish(eof=trace_eof)
        if native is None:
            # No status from the supervisor: never report the tracer's success as the command's.
            reducer.count["missing_native_status"] += 1
            native = tracer_code or 1
        elif native != tracer_code:
            reducer.count["tracer_status_disagreement"] += 1
        native_result = dict(outcome(native), **(reducer.native or {}))
        save_report(args, reducer, native_result)
    finally:
        for descriptor in (trace_read, id_read):
            with contextlib.suppress(OSError):
                os.close(descriptor)
        if process is None:
            for descriptor in (trace_write, id_write, stderr_fd):
                with contextlib.suppress(OSError):
                    os.close(descriptor)
        elif process.poll() is None:
            process.kill()
            process.wait()
    native_exit(native)




def preflight(strace, scratch):
    """Installed-tool controls: event filenames survive -s 0, argv/env/read payloads do not,
    the tracee PID matches, exit/signal statuses survive, and output ends with the tracer."""
    if not strace:
        return {"availability": "absent", "reason": "strace-not-installed"}
    result = {"availability": "unsupported", "reason": "preflight-failed", "strace": strace,
              "options_sha256": options_digest(), "checks": {}}
    marker = b"HOST_INPUT_PRIVATE_PREFLIGHT"
    fixture = Path(scratch) / "input"
    fixture.write_bytes(marker)
    fixture_path = os.path.realpath(fixture)
    for desired in (0, 23, -signal.SIGTERM):
        readfd, writefd = os.pipe()
        proc = None
        try:
            proc = subprocess.Popen([strace, *TRACE_FLAGS, "-o", f"/proc/self/fd/{writefd}", "--",
                                     sys.executable, "-B", str(Path(__file__).absolute()), "probe",
                                     str(desired), str(fixture), str(writefd), marker.decode()],
                                    pass_fds=(writefd,), stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                    start_new_session=True,
                                    env=dict(os.environ, HOST_INPUT_PRIVATE_PREFLIGHT=marker.decode()))
            os.close(writefd)
            selector = selectors.DefaultSelector()
            selector.register(readfd, selectors.EVENT_READ)
            deadline = time.monotonic() + 5
            buffer = bytearray()
            counters = collections.Counter()
            bad = eof = False
            first_pid = exit_line = None
            while time.monotonic() < deadline and not eof:
                for _, _mask in selector.select(max(0, deadline - time.monotonic())):
                    chunk = os.read(readfd, 65536)
                    if not chunk:
                        eof = True
                        break
                    counters["bytes"] += len(chunk)
                    bad |= counters["bytes"] > 2 << 20
                    # Raw bytes live only in this bounded in-memory buffer, never on disk or a log.
                    buffer.extend(chunk)
                    while b"\n" in buffer:
                        line, _, rest = buffer.partition(b"\n")
                        buffer[:] = rest
                        bad |= marker in line
                        prefix = PREFIX.fullmatch(line.decode("ascii", "replace"))
                        if prefix is None:
                            continue
                        if first_pid is None:
                            first_pid = int(prefix[1])
                        body = prefix[2]
                        if int(prefix[1]) == first_pid and EXIT.fullmatch(body):
                            exit_line = EXIT.fullmatch(body)
                        call = CALL.fullmatch(body)
                        if call and call[1] in ("execve", "execveat"):
                            path, private = exec_path(call[2])
                            bad |= not private
                            counters["exec"] += bool(path and path.startswith("/"))
                        if call and call[1] in READS:
                            path, private = read_path(call[2])
                            bad |= not private
                            counters["read"] += bool(path == fixture_path and number(call[3]) > 0)
                    if len(buffer) > LIMITS["line_bytes"]:
                        bad = True
                        buffer.clear()
            selector.close()
            if not eof:
                with contextlib.suppress(ProcessLookupError):
                    os.killpg(proc.pid, signal.SIGKILL)
            code = proc.wait(timeout=1)
            os.set_blocking(proc.stdout.fileno(), False)
            try:
                stdout = proc.stdout.read(256) or b""
            except BlockingIOError:
                stdout = b""
            proc.stdout.close()
            fields = stdout.decode("ascii", "strict").split()
            pid_ok = len(fields) == 2 and fields[0].isdigit() and int(fields[0]) == first_pid and fields[1].isdigit()
            expected_line = (str(desired) if desired >= 0 else None, signal.Signals(-desired).name if desired < 0 else None)
            line_ok = exit_line is not None and exit_line.groups() == expected_line
            passed = eof and not bad and code == desired and pid_ok and line_ok and counters["exec"] > 0 and counters["read"] > 0
            result["checks"][str(desired)] = {"passed": passed, "eof": eof, "status_matches": code == desired,
                                             "identity_matches": pid_ok, "exit_line_matches": line_ok,
                                             "payload_suppressed": not bad}
            if not passed:
                return result
        except (OSError, ValueError, subprocess.TimeoutExpired):
            result["reason"] = "preflight-error"
            return result
        finally:
            os.close(readfd)
            with contextlib.suppress(OSError):
                os.close(writefd)
            if proc is not None and proc.poll() is None:
                with contextlib.suppress(ProcessLookupError):
                    os.killpg(proc.pid, signal.SIGKILL)
                proc.wait()
    result.update(availability="ready", reason="installed-options-pid-status-eof-controls-passed")
    return result


def static_closure(path, paths, deadline):
    """ldd's static resolution of an observed source-bound executable. It runs in the owning
    workflow's environment, which may differ from the traced command's; it proves no load."""
    entry = {"executable": path, "kind": "static-ldd-not-dynamic-read-proof",
             "environment": "workflow-environment-may-differ-from-tracee", "libraries": []}
    resolved = os.path.realpath(path)
    if not ((paths.archive and resolved.startswith(paths.archive + "/")) or
            paths.browser_executable(resolved)):
        entry["status"] = "not-source-bound"
        return entry
    try:
        with open(path, "rb") as stream:
            if stream.read(4) != b"\x7fELF":
                entry["status"] = "not-elf"
                return entry
        timeout = min(10, deadline - time.monotonic())
        ldd = shutil.which("ldd")
        if timeout <= 0 or not ldd:
            entry["status"] = "time-bound" if timeout <= 0 else "unavailable"
            return entry
        proc = subprocess.Popen([ldd, path], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                env=dict(os.environ, LC_ALL="C"), start_new_session=True)
        selector = selectors.DefaultSelector()
        selector.register(proc.stdout, selectors.EVENT_READ)
        data = bytearray()
        until = time.monotonic() + timeout
        bounded = False
        while selector.get_map() and not bounded and time.monotonic() < until:
            for event, _ in selector.select(max(0, until - time.monotonic())):
                chunk = os.read(event.fd, 65536)
                if not chunk:
                    selector.unregister(event.fileobj)
                    break
                bounded = len(data) + len(chunk) > 1 << 20
                data.extend(b"" if bounded else chunk)
        timed_out = bool(selector.get_map())
        if bounded or timed_out:
            with contextlib.suppress(ProcessLookupError):
                os.killpg(proc.pid, signal.SIGKILL)
        code = proc.wait()
        proc.stdout.close()
        selector.close()
        text = data.decode("utf-8", "replace")
        entry["status"] = ("bound" if bounded or timed_out else "unresolved" if "=> not found" in text
                           else "resolved-static" if code == 0 else "ldd-error")
        for match in LDD_PATH.finditer(text):
            if len(entry["libraries"]) >= LIMITS["static_libraries"]:
                entry["status"] = "library-bound"
                break
            value = os.path.realpath(match[1])
            if paths.safe(value) and value not in entry["libraries"]:
                entry["libraries"].append(value)
    except (OSError, ValueError):
        entry["status"] = "error"
    return entry


def hash_file(row, budget, deadline):
    """The bytes of a file whose identity is still the one the trace sampled, within bounds."""
    row.pop("sha256", None)
    if row.get("identity_changed") or row.get("identity") is None:
        row["digest_status"] = "missing-or-raced-observation-identity"
        return
    try:
        fd = os.open(os.path.realpath(row["path"]), os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(fd, "rb") as stream:
            before = os.fstat(stream.fileno())
            if not stat.S_ISREG(before.st_mode) or identity(before) != row["identity"]:
                row["digest_status"] = "changed-since-observation"
                return
            if before.st_size > LIMITS["hash_file_bytes"] or before.st_size > budget[0] or time.monotonic() >= deadline:
                row["digest_status"] = "hash-bound"
                return
            digest = hashlib.sha256()
            remaining = before.st_size
            while remaining:
                if time.monotonic() >= deadline:
                    row["digest_status"] = "hash-bound"
                    return
                chunk = stream.read(min(1 << 20, remaining))
                if not chunk:
                    row["digest_status"] = "changed-during-hash"
                    return
                budget[0] -= len(chunk)
                remaining -= len(chunk)
                digest.update(chunk)
            if identity(os.fstat(stream.fileno())) != row["identity"]:
                row["digest_status"] = "changed-during-hash"
                return
            row.update(digest_status="hashed-after-native-stop", sha256=digest.hexdigest())
    except OSError:
        row["digest_status"] = "unreadable-or-gone"


def link_chain(path, paths):
    """The symlinks along an observed spelling, sampled after stop; never arbitrary targets."""
    if not paths.safe(path) or not paths.safe(os.path.realpath(path)):
        return []
    links = []
    current = Path("/")
    for component in Path(path).parts[1:]:
        current /= component
        info = current.lstat()
        if stat.S_ISLNK(info.st_mode):
            text = os.readlink(current)
            if len(links) >= 40 or not re.fullmatch(r"[A-Za-z0-9_./+@ -]+", text):
                raise ValueError("symlink-bound-or-unsafe")
            links.append({"path": str(current), "text": text, "identity": identity(info)})
    return links


def memoized_hash(row, budget, deadline, memo):
    """Reuse only an exact path/identity digest that still has that identity now."""
    key = (row["path"], json.dumps(row.get("identity"), sort_keys=True))
    if not row.get("identity_changed") and row.get("identity") is not None and key in memo:
        try:
            if identity(os.stat(row["path"])) == row["identity"]:
                row.update(memo[key])
                return
        except OSError:
            pass
    hash_file(row, budget, deadline)
    if row.get("digest_status") == "hashed-after-native-stop":
        memo[key] = {name: row[name] for name in ("digest_status", "sha256")}


def finalize_links(row, paths, reasons):
    try:
        row["links"] = link_chain(row["path"], paths)
    except (OSError, ValueError):
        reasons.append("symlink-unavailable")
        row["links"] = []
    aliases = []
    for alias in row.get("aliases", []):
        if not paths.safe(alias) or not paths.safe(os.path.realpath(alias)):
            reasons.append("rejected-alias")
            continue
        try:
            aliases.append({"path": alias, "resolved": os.path.realpath(alias),
                            "links": link_chain(alias, paths)})
        except (OSError, ValueError):
            reasons.append("alias-chain-unavailable")
    row["aliases"] = aliases


def phase_coverage(args, summary):
    expected = set(args.expect)
    if args.expect_owned_postgres:
        expected.update(POSTGRES_PHASES)
    if args.expect_if_stage1_selected:
        try:
            if "//scripts:stage1_skeleton_test" in Path(args.source, "targets.txt").read_text().splitlines():
                expected.update(POSTGRES_PHASES)
        except OSError:
            summary["reasons"].append("native-selection-unavailable")
    instances = {}
    joined = set()
    for index, report in enumerate(summary["reports"]):
        if report["phase"] in POSTGRES_PHASES:
            key = (report["capture_context"], report.get("instance"))
            instance = instances.setdefault(key, {"instance": report.get("instance"), "reports": [],
                                                  "missing_phases": [], "unavailable_phases": []})
            instance["reports"].append(index)
            native = report.get("native") or {}
            if report["phase"] == "postgres-server" and type(native.get("pid")) is int:
                joined.add((native["pid"], native.get("start_ticks")))
    missing = expected - {row["phase"] for row in summary["reports"]}
    for instance in instances.values():
        reports = [summary["reports"][i] for i in instance["reports"]]
        instance["missing_phases"] = sorted(set(POSTGRES_PHASES) - {row["phase"] for row in reports})
        instance["unavailable_phases"] = sorted({row["phase"] for row in reports if row["status"] != "partial"})
        missing.update(instance["missing_phases"])
    summary["instances"] = list(instances.values())
    # A wholly absent capture for a launched PG instance must not be satisfied by another one.
    receipt_bytes = 0
    receipts = sorted(Path(args.source).glob("testlogs/**/services-lifecycle.jsonl"))
    if len(receipts) > LIMITS["reports"]:
        summary["reasons"].append("receipt-file-bound")
    for source in receipts[:LIMITS["reports"]]:
        with source.open("rb") as stream:
            while True:
                line = stream.readline(LIMITS["line_bytes"] + 1)
                if not line:
                    break
                receipt_bytes += len(line)
                if len(line) > LIMITS["line_bytes"] or receipt_bytes > LIMITS["finalize_bytes"]:
                    summary["reasons"].append("receipt-byte-bound")
                    break
                try:
                    row = json.loads(line)
                    pid, ticks = row.get("pid"), row.get("start_ticks")
                    if row.get("service") != "postgres" or row.get("part") != "launch":
                        continue
                    if type(pid) is not int or pid <= 1 or not isinstance(ticks, str) or not ticks.isdigit():
                        raise ValueError("invalid-receipt-identity")
                    if (pid, ticks) not in joined:
                        summary["instances"].append({"pid": pid, "start_ticks": ticks,
                            "reports": [], "missing_phases": list(POSTGRES_PHASES), "unavailable_phases": []})
                        missing.update(POSTGRES_PHASES)
                except (ValueError, AttributeError):
                    summary["reasons"].append("invalid-receipt")
        if receipt_bytes > LIMITS["finalize_bytes"]:
            break
    summary["missing_phases"] = sorted(missing)
    summary["unavailable_reports"] = [i for i, row in enumerate(summary["reports"]) if row["status"] != "partial"]
    if missing:
        summary["status"] = "missing"
        summary["reasons"].append("expected-capture-missing")
    elif summary["reports"]:
        unavailable = summary["unavailable_reports"]
        summary["status"] = ("mixed" if unavailable and len(unavailable) < len(summary["reports"])
                             else "unavailable" if unavailable else "partial")


def finalize(args):
    summary = {"schema": SCHEMA, "status": "no-observation", "input_completeness": "unproven",
               "blind_spots": BLIND_SPOTS, "limits": LIMITS, "reports": [], "static_closures": [],
               "reasons": [], "files": [], "missing_phases": []}
    budget = [LIMITS["hash_bytes"]]
    deadline = time.monotonic() + LIMITS["hash_seconds"]
    memo = {}
    try:
        reports = sorted(Path(args.source).glob("testlogs/**/host-inputs/*.json"))
        if len(reports) > LIMITS["reports"]:
            summary["reasons"].append("report-bound")
        images_seen = set()
        report_bytes = 0
        for source in reports[:LIMITS["reports"]]:
            report_bytes += source.stat().st_size
            if report_bytes > LIMITS["finalize_bytes"]:
                summary["reasons"].append("finalization-byte-bound")
                break
            value = read_json(source)
            if not isinstance(value, dict) or value.get("schema") != SCHEMA or value.get("phase") not in PHASES:
                summary["reasons"].append("invalid-report")
                continue
            try:
                paths = paths_from_report(value)
            except Exception as error:
                value["status"] = "unavailable"
                value["browser_selection"] = selection_unavailable(BROWSER_PHASES.get(value["phase"]),
                    str(error) if isinstance(error, ValueError) else "invalid-browser-selection")
                value.pop("path_context", None)
                value["files"], value["processes"], value["accesses"] = [], {}, []
                summary["reasons"].append("rejected-report-path-context")
                paths = Paths(browser_home="", selection=value["browser_selection"])
            value["capture_context"] = str(source.parent.relative_to(args.source))
            for row in value.get("files", []):
                if len(summary["files"]) >= LIMITS["paths"]:
                    summary["reasons"].append("finalization-path-bound")
                    break
                path = row.get("path")
                # The reducer allowlisted this path; check again before hashing or following links.
                if not paths.safe(path) or not paths.safe(os.path.realpath(path)):
                    summary["reasons"].append("rejected-final-path")
                    continue
                memoized_hash(row, budget, deadline, memo)
                row["canonical"] = os.path.realpath(path)
                finalize_links(row, paths, summary["reasons"])
                row["observation"] = len(summary["reports"])
                summary["files"].append(row)
            images = {event["path"] for process in value.get("processes", {}).values()
                      for event in process.get("execs", []) if paths.safe(event.get("path"))
                      and (paths.browser_executable(event["path"]) or paths.classify(event["path"]) == ("archive", "postgres-payload"))}
            for path in sorted(images - images_seen):
                if len(images_seen) >= LIMITS["static_images"]:
                    summary["reasons"].append("static-image-bound")
                    break
                images_seen.add(path)
                closure = static_closure(path, paths, deadline)
                summary["static_closures"].append(closure)
                for library in closure["libraries"]:
                    if len(summary["files"]) >= LIMITS["paths"]:
                        summary["reasons"].append("finalization-path-bound")
                        break
                    try:
                        row = {"path": library, "owner": paths.classify(library)[0], "class": "static-loader-only",
                               "identity": identity(os.stat(library)), "identity_changed": False,
                               "identity_source": "finalization-not-trace"}
                    except OSError:
                        summary["reasons"].append("static-library-unreadable")
                        continue
                    memoized_hash(row, budget, deadline, memo)
                    summary["files"].append(row)
            value.pop("files", None)
            value.pop("archive_root", None)
            summary["reports"].append(value)
        phase_coverage(args, summary)
        summary["hashed_bytes"] = LIMITS["hash_bytes"] - budget[0]
    except Exception:
        summary["status"] = "unavailable"
        summary["reasons"].append("finalization-error")
    summary["reasons"] = sorted(set(summary["reasons"]))
    with contextlib.suppress(OSError, ValueError):
        write_json(Path(args.out) / "host-inputs.json", summary)


def main():
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n", 1)[0])
    commands = parser.add_subparsers(dest="mode", required=True)
    sub = commands.add_parser("run")
    sub.add_argument("--phase", choices=PHASES, required=True)
    sub.add_argument("--archive", default="")
    sub.add_argument("--archive-spelling", default="")
    sub.add_argument("--browser-selection", default="")
    sub.add_argument("--browser-profile", default="")
    sub.add_argument("--instance", default="docs-media")
    sub.add_argument("--out", required=True)
    sub.add_argument("--context-dir", required=True)
    sub.add_argument("--tree", required=True)
    sub.add_argument("--log", default="-")
    sub.add_argument("--identity-stdout", action="store_true")
    sub.add_argument("command", nargs=argparse.REMAINDER)
    child = commands.add_parser("child")
    for field in ("identity-fd", "trace-fd", "stderr-fd"):
        child.add_argument("--" + field, type=int, required=True)
    child.add_argument("--tree", required=True)
    child.add_argument("--log", required=True)
    child.add_argument("command", nargs=argparse.REMAINDER)
    probe = commands.add_parser("probe")
    probe.add_argument("code", type=int)
    probe.add_argument("file")
    probe.add_argument("trace_fd", type=int)
    probe.add_argument("marker")
    final = commands.add_parser("finalize")
    final.add_argument("--source", required=True)
    final.add_argument("--out", required=True)
    final.add_argument("--expect", action="append", choices=PHASES, default=[])
    final.add_argument("--expect-owned-postgres", action="store_true")
    final.add_argument("--expect-if-stage1-selected", action="store_true")
    args = parser.parse_args()
    if hasattr(args, "command"):
        if args.command[:1] == ["--"]:
            args.command = args.command[1:]
        if not args.command:
            parser.error("a native command is required")
    if args.mode == "run" and args.identity_stdout and args.log == "-":
        parser.error("--identity-stdout requires --log to keep identity separate from native output")
    if args.mode == "finalize":
        finalize(args)
    elif args.mode == "run":
        run_native(args)
    elif args.mode == "child":
        run_child(args)
    elif args.mode == "probe":
        os.close(args.trace_fd)
        print(os.getpid(), start_ticks(os.getpid()), flush=True)
        with open(args.file, "rb", buffering=0) as stream:
            os.read(stream.fileno(), 4096)
            os.pread(stream.fileno(), 4096, 0)
            stream.seek(0)
            os.readv(stream.fileno(), [bytearray(4096)])
            os.preadv(stream.fileno(), [bytearray(4096)], 0)
        native_exit(args.code)


if __name__ == "__main__":
    main()
