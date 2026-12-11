#!/usr/bin/env python3
"""Scratch-only capture before setup; never a production writer or a native-test receipt.

capture --out RUNNER_TEMP/pi-runtime-fixtures runs only in the existing Pi scratch job.
reference --writer FILE --out DIR -- KIND OPTIONS calls the historical CLI unchanged,
except for an identity observer that saves its real canonical payload and calls identity.
docker-replay --fixtures FILE -- ARGS serves only previously captured inspection documents.
The separate Go emitter uses public computations and the production canonical encoder.
All generated executables, reference bytes and owned checkouts stay under RUNNER_TEMP.
"""
import argparse
import ast
import errno
import hashlib
import functools
import importlib.util
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import stat
import subprocess
import sys
import tempfile

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
REFERENCE = "628371e5b5bdb2b8d0ae8abe61675ee70d5ec367"
CANDIDATE = "3db8d1f949831ce30fcdc9acac4f1cc1b778e162"
PILOT = "8817b3c763bd138bced10487f618f21cec8fdeae"
RECOVERY = "dispatch://INFRA-8856/comment/0cdbf2ae-8fc9-4516-81c5-cb49c15ccc9b"
LAYOUT_DIRECTION = "dispatch://INFRA-8856/comment/a5d140ad-e97f-460c-86b4-f24b6386a4fe"
CAPTURE_SHA256 = "f06285a8275b46f0f7b79cb1d50f8cd65fe1f36a54cefc089ee05403abd0b222"
IDENTITY = re.compile(r"^(LEGION_(?:RUNNER_TOOLS|SERVICE_IMAGES|SERVICE_SETTINGS|CHECKOUT_STATE))=(v1:sha256:[0-9a-f]{64})$")
SENSITIVE_NAME = re.compile(r"(?:token|password|passwd|secret|credential|authorization|private.?key)|(?:^|[_-])auth(?:$|[_-])", re.I)
RESOURCE_FIELDS = ("ShmSize", "Memory", "MemorySwap", "NanoCpus", "CpuQuota", "CpuPeriod", "PidsLimit", "CapAdd", "CapDrop", "SecurityOpt", "Privileged", "ReadonlyRootfs")
SERVER_FIELDS = ("Version", "ApiVersion", "MinAPIVersion", "GitCommit", "GoVersion", "Os", "Arch", "Components")
DETAIL_FIELDS = ("ApiVersion", "Arch", "Experimental", "GitCommit", "GoVersion", "KernelVersion", "MinAPIVersion", "Os")
DAEMON_FIELDS = ("Architecture", "OSType", "KernelVersion", "OperatingSystem", "ServerVersion", "Driver", "CgroupDriver", "CgroupVersion", "DefaultRuntime", "InitBinary", "InitCommit", "ContainerdCommit", "RuncCommit", "LiveRestoreEnabled", "Isolation", "Runtimes", "SecurityOptions")
CONFIG_FIELDS = ("Env", "Entrypoint", "Cmd", "User", "WorkingDir")
FIXTURE_OWNER_LABEL = "legion.pi-runtime-fixture-owner"
EXPECTED_CASES = ("runner", "services-empty", "services-judge", "services-legacy", "unicode-unpaired",
                  "unicode-replacement", "services-existing-container", "actual-checkout", "plain-git", "colocated-jj")
UNICODE_UNPAIRED_ARGUMENTS = ["services", "--settings-json", r'{"text":"\ud800"}']
STRICT_UNICODE_REFUSAL = re.compile(
    rb"\b(?:invalid|unpaired|unmatched|lone|isolated|malformed|ill-formed)\b[^\r\n]*"
    rb"(?:UTF-8|\bUnicode\b|\bsurrogates?\b)|"
    rb"(?:UTF-8|\bUnicode\b|\bsurrogates?\b)[^\r\n]*"
    rb"\b(?:invalid|unpaired|unmatched|lone|isolated|malformed|ill-formed|not valid|not paired)\b",
    re.I,
)


class CaptureInterrupted(BaseException):
    """Do not let a per-surface error handler swallow job cancellation."""


def digest(data):
    return hashlib.sha256(data).hexdigest()


def raw(value):
    return value.encode("utf-8", "surrogateescape") if isinstance(value, str) else value or b""


def value_record(value):
    return capture_module().value_record(value)


def load(path, name):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


@functools.cache
def capture_module():
    path = HERE / "own-servers-capture.py"
    if digest(path.read_bytes()) != CAPTURE_SHA256:
        raise ValueError("frozen capture-2 source changed")
    return load(path, "runtime_fixture_capture_metadata")


def write_bytes(path, data):
    # No full environment is retained. Reject any accidentally echoed known credential.
    for name, value in os.environ.items():
        if SENSITIVE_NAME.search(name) and len(value) >= 8 and raw(value) in data:
            raise ValueError("credential-bearing diagnostic refused")
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(data)


def save(path, value):
    write_bytes(path, (json.dumps(value, indent=2, sort_keys=True, ensure_ascii=True) + "\n").encode())


def select(document, fields):
    return {name: document[name] for name in fields if name in document}


def credential_free(value):
    if isinstance(value, dict):
        for name, item in value.items():
            if SENSITIVE_NAME.search(name) and item not in (None, "", [], {}):
                raise ValueError("sensitive consumed Docker field; fixture incomplete, not redacted")
            credential_free(item)
    elif isinstance(value, list):
        for item in value:
            credential_free(item)
    elif isinstance(value, str):
        name, equals, content = value.partition("=")
        if equals and content and SENSITIVE_NAME.search(name):
            raise ValueError("sensitive consumed Docker environment; fixture incomplete, not redacted")
        if "-----BEGIN " in value and "PRIVATE KEY-----" in value:
            raise ValueError("private key in consumed Docker field")


def docker_fixture(words, data):
    """Keep the union of fields consumed by the two source-bound projections, absent keys intact."""
    document = json.loads(data)
    if words[0] == "version":
        result = select(document, SERVER_FIELDS) if document is not None else None
        if result is not None and isinstance(result.get("Components"), list):
            components = []
            for item in result["Components"]:
                component = select(item, ("Name", "Version", "Details"))
                if isinstance(component.get("Details"), dict):
                    component["Details"] = select(component["Details"], DETAIL_FIELDS)
                components.append(component)
            result["Components"] = components
    elif words[0] == "info":
        result = select(document, DAEMON_FIELDS) if document is not None else None
        if result is not None and isinstance(result.get("Runtimes"), dict):
            result["Runtimes"] = {name: select(config, ("path", "runtimeArgs", "runtimeType", "options"))
                                  for name, config in result["Runtimes"].items()}
    else:
        result = []
        for item in document:
            image = words[:2] == ["image", "inspect"]
            kept = select(item, ("Id", "Architecture", "Os", "Config") if image else ("Image", "Config", "HostConfig"))
            if isinstance(kept.get("Config"), dict):
                kept["Config"] = select(kept["Config"], CONFIG_FIELDS + (() if image else ("Image", "Healthcheck")))
            if not image and isinstance(kept.get("HostConfig"), dict):
                kept["HostConfig"] = select(kept["HostConfig"], RESOURCE_FIELDS)
            result.append(kept)
    credential_free(result)
    return result


class Recorder:
    """Observe native commands; never replace a result or turn a refusal into a value."""
    def __init__(self, out, phase):
        self.out, self.phase = Path(out), phase
        self.count = 0
        self.files = {}
        self.file_changes = []
        self.cache = {}

    def file(self, path, known_digest=None):
        path = Path(path)
        before = path.stat()
        real = path.resolve(strict=True)
        signature = (before.st_dev, before.st_ino, before.st_size, before.st_mtime_ns, before.st_ctime_ns)
        if known_digest is None:
            if signature not in self.cache:
                with real.open("rb") as source:
                    self.cache[signature] = hashlib.file_digest(source, "sha256").hexdigest()
            known_digest = self.cache[signature]
        after = path.stat()
        entry = {"path": str(path), "resolved": str(real), "sha256": known_digest,
                 "mode": stat.S_IMODE(before.st_mode), "signature": list(signature),
                 "symlink": os.readlink(path) if path.is_symlink() else None}
        if (after.st_dev, after.st_ino, after.st_size, after.st_mtime_ns, after.st_ctime_ns) != signature:
            self.file_changes.append(str(path))
        previous = self.files.get(str(path))
        if previous is not None and previous != entry:
            self.file_changes.append(str(path))
        self.files[str(path)] = entry
        return entry

    def record(self, words, kwargs, done=None, error=None):
        self.count += 1
        base = self.out / "commands" / self.phase / f"{self.count:05d}"
        output = raw(done.stdout if done is not None else getattr(error, "stdout", None))
        diagnostic = raw(done.stderr if done is not None else getattr(error, "stderr", None))
        name = Path(words[0]).name
        entry = {"argv": words, "argv_record": capture_module().argument_records(words),
                 "cwd": str(kwargs.get("cwd") or Path.cwd()), "exit": done.returncode if done is not None else None,
                 "error_type": type(error).__name__ if error else None,
                 "stdout": value_record(output), "stderr": value_record(diagnostic)}
        selected = shutil.which(words[0], path=(kwargs.get("env") or os.environ).get("PATH"))
        try:
            entry["selected_program"] = self.file(selected) if selected else {"absent": True}
        except (OSError, RuntimeError):
            entry["selected_program"] = {"incomplete": True}
        if done is not None and done.returncode == 0 and name == "docker" and words[1:2] in (["version"], ["info"], ["inspect"], ["image"]):
            try:
                projected = docker_fixture(words[1:], output)
                save(str(base) + ".docker.json", projected)
                entry["fixture"] = str(base.relative_to(self.out)) + ".docker.json"
                entry["omissions"] = "Only source-consumed fields retained; no daemon IDs, addresses, counters, proxies, registry configuration, labels, timestamps, network/port/mount metadata or unrelated Config/HostConfig fields. Raw stdout is hashed, never saved. Present consumed fields are neither redacted nor defaulted."
            except (ValueError, TypeError, KeyError, AttributeError):
                entry["fixture_error"] = "Docker shape invalid or consumed field sensitive; not publishable"
        elif name in ("gcc", "cc", "ldd", "python3") and done is not None:
            # Only the fixed compiler/loader/interpreter probes call this path.
            write_bytes(str(base) + ".stdout", output)
            entry["stdout_file"] = str(base.relative_to(self.out)) + ".stdout"
            if name in ("gcc", "cc", "ldd"):
                write_bytes(str(base) + ".stderr", diagnostic)
                entry["stderr_file"] = str(base.relative_to(self.out)) + ".stderr"
        elif name in ("git", "jj") and kwargs.get("cwd") and not Path(kwargs["cwd"]).resolve().is_relative_to(ROOT):
            write_bytes(str(base) + ".stdout", output)
            entry["stdout_file"] = str(base.relative_to(self.out)) + ".stdout"
        # Refusal text is useful, but arbitrary child diagnostics may contain credentials.
        entry["refusal"] = next((message for message in (
            "compiler header directory symlink leaves its include roots or forms a cycle",
            "compiler headers require dedicated include directories", "runtime input inspection timed out",
            "cannot inspect the selected Python runtime", "missing required runner inputs",
        ) if message.encode() in diagnostic), None)
        save(str(base) + ".json", entry)
        return entry

    def run(self, words, **kwargs):
        words = [os.fspath(word) for word in words]
        checked = kwargs.pop("check", False)
        try:
            done = subprocess.run(words, **kwargs)
        except CaptureInterrupted as error:
            self.record(words, kwargs, error=error)
            raise
        except (OSError, subprocess.TimeoutExpired) as error:
            self.record(words, kwargs, error=error)
            raise
        self.record(words, kwargs, done=done)
        if checked:
            done.check_returncode()
        return done

    def command(self, words, *, env=None, cwd=None, timeout=10):
        return self.run(words, env=env, cwd=cwd, input=b"", capture_output=True, timeout=timeout)

    def check_output(self, words, **kwargs):
        kwargs["stdout"] = subprocess.PIPE
        done = self.run(words, **kwargs)
        done.check_returncode()
        return done.stdout

    def __getattr__(self, name):
        return getattr(subprocess, name)

    def finish(self):
        save(self.out / (self.phase + "-files.json"), {"files": self.files, "changed_during_read": self.file_changes})


def observe(module, recorder):
    original = module.file_digest
    def file_digest(path):
        before = Path(path).stat()
        value = original(path)
        entry = recorder.file(path, value)
        signature = (before.st_dev, before.st_ino, before.st_size, before.st_mtime_ns, before.st_ctime_ns)
        if list(signature) != entry["signature"]:
            recorder.file_changes.append(str(path))
        return value
    module.file_digest = file_digest
    module.subprocess = recorder


def attempt(out, name, function):
    try:
        value = function()
        save(Path(out) / (name + ".json"), {"status": "captured", "value": value})
        return value
    except (OSError, ValueError, RuntimeError, subprocess.SubprocessError, KeyError, TypeError) as error:
        save(Path(out) / (name + ".json"), {"status": "incomplete", "error_type": type(error).__name__,
                                         "diagnostic": value_record(str(error))})
        return None


def compiler_inventory(writer):
    tree = ast.parse(Path(writer).read_text())
    function = next(node for node in tree.body if isinstance(node, ast.FunctionDef) and node.name == "compiler_inputs")
    loop = next(node for node in function.body if isinstance(node, ast.For))
    return ast.literal_eval(loop.iter)


def header_links(roots, recorder):
    """Diagnose aliases independently of the refusing writer, without crossing its roots."""
    report = {"reported_order": roots, "roots": [], "root_aliases": [], "links": [], "errors": [],
              "entries": 0, "entry_bound": 250000, "depth_bound": 128, "complete": bool(roots)}
    broad = {Path(path).resolve() for path in ("/", "/usr", "/usr/local", "/lib", "/opt", Path.home())}
    resolved, originals = [], []
    for root in roots:
        row = {"original_path": root}
        path = Path(root)
        try:
            row["link_text"] = os.readlink(path) if path.is_symlink() else None
            real = path.resolve(strict=True)
            row.update(resolved=str(real), broad=real in broad, directory=real.is_dir())
            if real not in broad and real.is_dir():
                resolved.append(real)
                originals.append(path)
            else:
                report["complete"] = False
        except (OSError, RuntimeError) as error:
            row.update(error_type=type(error).__name__, errno=getattr(error, "errno", None),
                       cycle=isinstance(error, RuntimeError) or getattr(error, "errno", None) == errno.ELOOP)
            report["complete"] = False
        report["roots"].append(row)
    # Include aliases in the reported root's own path, not only below its resolved target.
    for path in originals:
        for prefix in [*reversed(path.parents), path]:
            if prefix.is_symlink():
                row = {"original_path": str(prefix), "link_text": os.readlink(prefix)}
                try:
                    real = prefix.resolve(strict=True)
                    row.update(resolved_target=str(real), include_root_memberships=[
                        str(root) for root in resolved if real.is_relative_to(root)])
                except (OSError, RuntimeError) as error:
                    row.update(error_type=type(error).__name__, errno=getattr(error, "errno", None),
                               cycle=isinstance(error, RuntimeError) or getattr(error, "errno", None) == errno.ELOOP)
                    report["complete"] = False
                report["root_aliases"].append(row)
    def visit(path, ancestors, depth):
        if report["entries"] >= report["entry_bound"] or depth > report["depth_bound"]:
            report["complete"] = False
            report["errors"].append({"path": str(path), "error": "diagnostic traversal bound"})
            return
        report["entries"] += 1
        row = None
        try:
            if path.is_symlink():
                row = {"original_path": str(path), "link_text": os.readlink(path)}
                report["links"].append(row)
            real = path.resolve(strict=True)
            member = [str(root) for root in resolved if real.is_relative_to(root)]
            cycle, directory = real in ancestors, path.is_dir()
            if row is not None:
                row.update(resolved_target=str(real), include_root_memberships=member, directory=directory,
                           cycle=cycle, escape=not member)
            if not member or cycle or real in broad:
                if row is None:
                    report["errors"].append({"path": str(path), "error": "non-alias boundary refusal"})
                return
            if directory:
                for child in sorted(path.iterdir()):
                    if report["entries"] >= report["entry_bound"]:
                        report["complete"] = False
                        report["errors"].append({"path": str(path), "error": "diagnostic entry bound"})
                        break
                    if child.name not in ("__pycache__", ".cache") and not child.name.endswith((".pyc", ".pyo")):
                        visit(child, ancestors | {real}, depth + 1)
            elif path.is_file():
                recorder.file(path)
            else:
                raise ValueError("unsupported header entry")
        except (OSError, RuntimeError, ValueError) as error:
            report["complete"] = False
            if row is None:
                row = {"original_path": str(path)}
                report["errors"].append(row)
            row.update(error_type=type(error).__name__, errno=getattr(error, "errno", None),
                       cycle=isinstance(error, RuntimeError) or getattr(error, "errno", None) == errno.ELOOP)
    for root in originals:
        visit(root, set(), 0)
    return report


def capture_surfaces(writer, out, phase):
    recorder = Recorder(out, phase)
    module = load(writer, "reference_surfaces_" + phase)
    observe(module, recorder)
    folder = Path(out) / "surfaces" / phase
    folder.mkdir(parents=True)
    paths = {name: shutil.which(name) for name in module.RUNNER_TOOLS}
    selected = {}
    for name, path in paths.items():
        selected[name] = attempt(folder, "selected-" + name, lambda path=path:
                                 recorder.file(path) if path else {"absent": True})
    save(folder / "selected-tools.json", selected)
    for name, path in paths.items():
        if path:
            attempt(folder, "tool-" + name, lambda path=path: module.executable_inputs(Path(path)))
    attempt(folder, "omp", module.omp_inputs)
    # Run the exact isolated probe even when compiler_headers will refuse the runner later.
    attempt(folder, "python", lambda: module.python_inputs(paths["python3"]))
    if paths["docker"]:
        for command, template in (("version", "{{json .Server}}"), ("info", "{{json .}}")):
            attempt_command(recorder, [paths["docker"], command, "--format", template])
    def daemon():
        value = module.docker_daemon_inputs(paths["docker"])
        credential_free(value)
        return value
    attempt(folder, "docker-daemon", daemon)
    if paths["git"]:
        attempt(folder, "git-helpers", lambda: module.tree_bytes(module.output([paths["git"], "--exec-path"])))
    attempt(folder, "git-templates", lambda: module.tree_bytes(os.environ.get("GIT_TEMPLATE_DIR", "/usr/share/git-core/templates")))
    gcc = paths["gcc"]
    if gcc:
        support = []
        for option, names in compiler_inventory(writer):
            for name in names:
                def query(option=option, name=name):
                    found = module.output([gcc, option + name])
                    path = Path(found)
                    if not path.is_absolute():
                        path = Path(shutil.which(found) or found)
                    if path.is_file():
                        support.append(path)
                        return {"reported": found, "selected": recorder.file(path), "inputs": module.executable_inputs(path)}
                    return {"reported": found, "absent": True}
                attempt(folder, "compiler-" + name, query)
        env = dict(os.environ, LC_ALL="C")
        # Capture the requested command and the writer's exact argument order separately.
        for suffix, arguments in (("headers", ["-E", "-x", "c", "-", "-v"]),
                                  ("writer-headers", ["-E", "-v", "-x", "c", "-"])):
            done = attempt_command(recorder, [gcc, *arguments], env=env)
            if suffix == "writer-headers":
                roots, collecting = [], False
                if done is not None and done.returncode == 0:
                    for line in done.stderr.decode("utf-8", "surrogateescape").splitlines():
                        if line.endswith("search starts here:"):
                            collecting = True
                        elif line.strip() == "End of search list.":
                            collecting = False
                            break
                        elif collecting:
                            roots.append(line.strip())
                report = header_links(roots, recorder)
                report["complete"] = report["complete"] and not collecting
                save(folder / "compiler-header-links.json", report)
        # -### does not link or execute anything. The requested output belongs to this capture.
        owned = Path(out) / "compiler-probe-output"
        for suffix, output in (("owned", str(owned)), ("writer", "/dev/null")):
            done = attempt_command(recorder, [gcc, "-###", "-x", "c", "/dev/null", "-o", output], env=env)
            if done is not None and done.returncode == 0:
                def link_inputs(done=done):
                    command = None
                    for line in done.stderr.decode("utf-8", "surrogateescape").splitlines():
                        words = shlex.split(line)
                        if words and Path(words[0]).name in ("collect2", "ld", "ld.bfd", "ld.gold", "ld.lld"):
                            command = words
                    if command is None:
                        raise ValueError("no selected linker command")
                    return {"selected_command": command, "inputs": module.compiler_link_inputs(gcc, command, support)}
                attempt(folder, "compiler-link-" + suffix, link_inputs)
    else:
        save(folder / "compiler-header-links.json", {"complete": False, "missing": "gcc"})
    recorder.finish()
    return folder


def attempt_command(recorder, words, **kwargs):
    try:
        return recorder.command(words, **kwargs)
    except (OSError, subprocess.SubprocessError):
        return None


def reference_cli(args):
    module = load(args.writer, "historical_runtime_inputs")
    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    recorder = Recorder(out, "historical-cli")
    observe(module, recorder)
    arguments = args.arguments[1:] if args.arguments[:1] == ["--"] else args.arguments
    names = (["LEGION_CHECKOUT_STATE"] if arguments[0] == "checkout" else
             ["LEGION_RUNNER_TOOLS", "LEGION_SERVICE_IMAGES", "LEGION_SERVICE_SETTINGS"] if arguments[0] == "runner" else
             ["LEGION_SERVICE_IMAGES", "LEGION_SERVICE_SETTINGS"])
    original = module.identity
    calls = []
    def identity(value):
        name = names[len(calls)]
        # Observe the actual argument; use the reference's own encoder and identity.
        canonical = module.canonical(value)
        result = original(value)
        if name == "LEGION_RUNNER_TOOLS":
            credential_free(value.get("docker_daemon"))
        write_bytes(out / (name + ".canonical.json"), canonical)
        calls.append({"name": name, "identity": result, "canonical_sha256": digest(canonical)})
        return result
    module.identity = identity
    sys.argv = [args.writer, *arguments]
    try:
        module.main()
    finally:
        save(out / "identity-calls.json", calls)
        recorder.finish()


def docker_replay(args):
    documents = json.loads(Path(args.fixtures).read_text())
    words = args.arguments[1:] if args.arguments[:1] == ["--"] else args.arguments
    key = json.dumps(words, separators=(",", ":"))
    if key not in documents:
        print("uncaptured Docker inspection refused", file=sys.stderr)
        return 2
    sys.stdout.write(json.dumps(documents[key], ensure_ascii=True, separators=(",", ":")) + "\n")
    return 0


def isolated_environment(home):
    prefixes = ("GIT_", "JJ_", "LEGION_", "GH_", "GITHUB_", "OMP_SESSION_")
    env = {name: value for name, value in os.environ.items()
           if not name.startswith(prefixes) and name not in ("SSH_AUTH_SOCK", "SSH_ASKPASS")}
    env.update(HOME=str(home), XDG_CONFIG_HOME=str(home / ".config"), XDG_STATE_HOME=str(home / ".local/state"),
               GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL="/dev/null", GIT_ALLOW_PROTOCOL="file", GIT_TERMINAL_PROMPT="0",
               GIT_AUTHOR_NAME="Fixture", GIT_AUTHOR_EMAIL="fixture@example.invalid", GIT_COMMITTER_NAME="Fixture",
               GIT_COMMITTER_EMAIL="fixture@example.invalid", JJ_CONFIG=str(home / "jj.toml"))
    return env


def make_checkout(private, name, recorder):
    root, home = private / name, private / (name + "-home")
    root.mkdir()
    home.mkdir()
    (home / "jj.toml").write_text('[user]\nname = "Fixture"\nemail = "fixture@example.invalid"\n')
    env = isolated_environment(home)
    def command(*words):
        done = recorder.command(list(words), cwd=root, env=env)
        done.check_returncode()
    command("git", "init", "-q", "-b", "main")
    (root / ".gitignore").write_text("ignored.txt\n")
    (root / "tracked.txt").write_text("first\n")
    command("git", "add", ".gitignore", "tracked.txt")
    command("git", "commit", "-q", "-m", "fixture base")
    if name == "colocated-jj":
        command("jj", "git", "init", "--colocate")
    (root / "tracked.txt").write_bytes(b"controlled working copy\x00\n")
    (root / "untracked.txt").write_text("controlled untracked bytes\n")
    (root / "ignored.txt").write_text("excluded by the real Git ignore rule\n")
    (root / "untracked-link").symlink_to("missing-fixture-target")
    if name == "colocated-jj":
        # Finish jj's first real snapshot before either comparison reads Git state.
        command("jj", "log", "-r", "@", "--no-graph", "-T", "commit_id")
    return root, env


def assignment_map(done):
    if done is None:
        return None
    result = {}
    for line in done.stdout.decode("ascii", "replace").splitlines():
        match = IDENTITY.fullmatch(line)
        if not match or match[1] in result:
            return None
        result[match[1]] = match[2]
    return result


def field_differences(left, right, path="$"):
    if type(left) is not type(right):
        return [{"path": path, "reference": left, "go": right, "difference": "type-or-value"}]
    if isinstance(left, dict):
        rows = []
        for key in sorted(left.keys() | right.keys()):
            child = path + "[" + json.dumps(key, ensure_ascii=True) + "]"
            if key not in left or key not in right:
                rows.append({"path": child, "reference_present": key in left, "go_present": key in right,
                             "reference": left.get(key), "go": right.get(key)})
            else:
                rows.extend(field_differences(left[key], right[key], child))
        return rows
    if isinstance(left, list):
        if len(left) != len(right):
            return [{"path": path, "reference": left, "go": right, "difference": "list-length"}]
        return [row for index, pair in enumerate(zip(left, right))
                for row in field_differences(*pair, path=f"{path}[{index}]")]
    return [] if left == right else [{"path": path, "reference": left, "go": right}]


def compare_case(out, private, writer, binary, emitter, case, env):
    name, arguments = case["name"], case["arguments"]
    folder = Path(out) / "comparison" / name
    folder.mkdir(parents=True)
    recorder = Recorder(folder, "invocations")
    reference = [sys.executable, str(HERE / "pi-runtime-fixtures.py"), "reference", "--writer", str(writer),
                 "--out", str(folder / "reference-payloads"), "--", *arguments]
    actual = [str(binary), *arguments]
    emitter_out = private / (name + "-go-payloads")
    emitted = [str(emitter), "--out", str(emitter_out), *arguments[1:], arguments[0]]
    row = {**case, "reference_command": reference, "go_command": actual, "go_payload_command": emitted,
           "historical_cli": [sys.executable, str(writer), *arguments], "reference_commit": REFERENCE,
           "environment": {key: value_record(value) for key, value in sorted(env.items())},
           "status": "incomplete", "complete": False, "differences": [], "allowed_differences": []}
    # Save commands before starting: a cancellation or unknown exit must leave a case receipt.
    row["results"] = {}
    save(folder / "comparison.json", row)
    results = {}
    commands = (("historical_cli", [sys.executable, str(writer), *arguments]),
                ("historical_observed_cli", reference), ("go_cli", actual), ("go_payload", emitted))
    for key, command in commands:
        done = attempt_command(recorder, command, env=env, timeout=480)
        results[key] = done
        row["results"][key] = {"exit": done.returncode if done else None,
                               "assignments": assignment_map(done), "stderr": value_record(done.stderr if done else None)}
        save(folder / "comparison.json", row)
        recorder.finish()
    direct, current, payload = (results[key] for key in ("historical_cli", "go_cli", "go_payload"))
    # Do not publish a live runner payload until its consumed Docker fields are credential-free.
    # The emitter writes under the owned private root, never straight into the upload directory.
    for path in emitter_out.glob("*.canonical.json"):
        value = json.loads(path.read_bytes())
        if path.name == "LEGION_RUNNER_TOOLS.canonical.json":
            credential_free(value.get("docker_daemon"))
        write_bytes(folder / "go-payloads" / path.name, path.read_bytes())
    for key, done in results.items():
        if done is not None:
            assignments = assignment_map(done)
            if assignments is not None:
                write_bytes(folder / (key + ".assignments"), done.stdout)
    expected = (["LEGION_CHECKOUT_STATE"] if arguments[0] == "checkout" else
                ["LEGION_RUNNER_TOOLS", "LEGION_SERVICE_IMAGES", "LEGION_SERVICE_SETTINGS"] if arguments[0] == "runner" else
                ["LEGION_SERVICE_IMAGES", "LEGION_SERVICE_SETTINGS"])
    row["missing_payloads"] = []
    row["payloads"] = {}
    for key in expected:
        files = [folder / side / (key + ".canonical.json") for side in ("reference-payloads", "go-payloads")]
        if not all(path.is_file() for path in files):
            row["missing_payloads"].append(key)
            continue
        old, new = [path.read_bytes() for path in files]
        ids = ["v1:sha256:" + digest(data) for data in (old, new)]
        row["payloads"][key] = {"reference": ids[0], "go": ids[1], "canonical_bytes_equal": old == new}
        differences = field_differences(json.loads(old), json.loads(new), path=key)
        if old != new and not differences:
            differences.append({"path": key, "difference": "canonical-encoding", "reference": ids[0], "go": ids[1]})
        row["differences"].extend(differences)
        for side, identity in zip(("historical_observed_cli", "go_payload"), ids):
            if (row["results"][side]["assignments"] or {}).get(key) != identity:
                row["differences"].append({"path": key, "difference": side + "-payload-assignment"})
    all_healthy = all(done is not None and done.returncode == 0 for done in results.values())
    assignments = [assignment_map(done) for done in results.values()]
    all_assigned = all(value is not None and set(value) == set(expected) for value in assignments)
    if all_healthy and all_assigned and not row["missing_payloads"]:
        row["status"] = "match" if not row["differences"] and all(value == assignments[0] for value in assignments) else "different"
        row["complete"] = True
    if direct is not None and current is not None and direct.returncode == 2 and current.returncode == 1:
        row["allowed_differences"].append("Go computation/refusal exit 1 versus historical Python 2; refusal still leaves this case incomplete")
    if name == "unicode-unpaired" and arguments == UNICODE_UNPAIRED_ARGUMENTS:
        observed = results["historical_observed_cli"]
        reference_assignments = assignment_map(direct)
        reference_values = {
            "LEGION_SERVICE_IMAGES": {"schema": 1, "images": {}},
            "LEGION_SERVICE_SETTINGS": {"schema": 1, "settings": {"text": chr(0xD800)}},
        }
        reference_payloads = {}
        reference_payloads_complete = True
        for key, value in reference_values.items():
            path = folder / "reference-payloads" / (key + ".canonical.json")
            if not path.is_file():
                reference_payloads_complete = False
                continue
            canonical = path.read_bytes()
            identity = "v1:sha256:" + digest(canonical)
            reference_payloads[key] = {
                "reference": identity, "go": None,
                "go_absence": "expected strict-Unicode negative-control refusal",
            }
            if json.loads(canonical) != value or (reference_assignments or {}).get(key) != identity:
                reference_payloads_complete = False
        proof = {
            "historical_cli_and_observer_succeeded": all(
                done is not None and done.returncode == 0 for done in (direct, observed)),
            "historical_assignments_complete_and_equal": (
                reference_assignments is not None and set(reference_assignments) == set(reference_values)
                and reference_assignments == assignment_map(observed)),
            "historical_payloads_complete_and_bound": reference_payloads_complete,
            "go_cli_refused": current is not None and current.returncode == 1,
            "go_emitter_refused": payload is not None and payload.returncode == 1,
            "go_cli_and_emitter_stdout_empty": all(
                done is not None and not done.stdout for done in (current, payload)),
            "go_payloads_absent": (
                not any(emitter_out.glob("*.canonical.json"))
                and not any((folder / "go-payloads").glob("*.canonical.json"))),
            "go_emitter_diagnostic_proves_unicode_refusal": bool(
                payload is not None and STRICT_UNICODE_REFUSAL.search(payload.stderr)),
            # The actual CLI masks ParseObject's cause with this source-owned diagnostic.
            # It is acceptable only alongside the emitter's specific Unicode rejection.
            "go_cli_diagnostic_identifies_parser_refusal": bool(
                current is not None and (
                    STRICT_UNICODE_REFUSAL.search(current.stderr)
                    or current.stderr == b"runtime-inputs: --settings-json: invalid JSON object\n")),
            "no_other_payload_differences": not row["differences"],
        }
        row["strict_unicode_control"] = proof
        if all(proof.values()):
            row.update(
                status="authorized-difference", complete=True, missing_payloads=[],
                payloads=reference_payloads,
                expected_absences=["Go CLI assignments", "Go emitter assignments", "Go payloads"],
                authorized_difference={"code": "strict-unicode-refusal", "complete": True, "evidence": proof},
            )
            row["differences"].append({
                "code": "strict-unicode-refusal",
                "reference": "accepts the exact unpaired-surrogate control",
                "go": "CLI and public-computation emitter refuse before exporting",
            })
            row["allowed_differences"].append("plan-authorized strict Unicode refusal; no lossy acceptance authorized")
    if row["status"] == "incomplete":
        row["incomplete_reason"] = "refusal, unknown exit, missing payload or incomplete assignments; matching failures are not equivalence"
    recorder.finish()
    save(folder / "comparison.json", row)
    return row


def fixture_database(out, private, documents, name):
    folder = private / (name + "-replay")
    folder.mkdir()
    database = folder / "inspections.json"
    save(database, {json.dumps(words, separators=(",", ":")): value for words, value in documents})
    # A service-only replay: runner always selects/hashes the real Docker executable.
    launcher = folder / "docker"
    launcher.write_text("#!" + sys.executable + "\nimport os, sys\nos.execv(sys.executable, [sys.executable, " +
                        repr(str(HERE / "pi-runtime-fixtures.py")) + ", 'docker-replay', '--fixtures', " +
                        repr(str(database)) + ", '--', *sys.argv[1:]])\n")
    launcher.chmod(0o700)
    save(Path(out) / "fixtures" / (name + "-replay.json"), json.loads(database.read_text()))
    write_bytes(Path(out) / "sources" / (name + "-docker-replay.py"), launcher.read_bytes())
    return dict(os.environ, PATH=str(folder) + os.pathsep + os.environ.get("PATH", os.defpath))


def snapshot_checkout(writer, out, root, env, phase):
    folder = Path(out) / "stability" / phase
    # Capture all named commands independently, even if the writer refuses an earlier fact.
    recorder = Recorder(out, phase)
    function = next(node for node in ast.parse(Path(writer).read_text()).body
                    if isinstance(node, ast.FunctionDef) and node.name == "checkout_inputs")
    calls = sorted((node for node in ast.walk(function) if isinstance(node, ast.Call) and
                    isinstance(node.func, ast.Name) and node.func.id == "command"), key=lambda node: node.lineno)
    head = None
    for call in calls:
        words = []
        for argument in call.args:
            if isinstance(argument, ast.Constant) and isinstance(argument.value, str):
                words.append(argument.value)
            elif isinstance(argument, ast.Name) and argument.id == "head":
                words.append(head)
            elif isinstance(argument, ast.Call) and isinstance(argument.func, ast.Name) and argument.func.id == "str":
                words.append(str(root))
            else:
                raise ValueError("unrecognized historical checkout command")
        if words[0] == "jj" and not (root / ".jj").is_dir():
            continue
        if None in words:
            save(folder / "missing-head-command.json", {"status": "incomplete", "source_line": call.lineno})
            continue
        done = attempt_command(recorder, words, cwd=root, env=dict(env, GIT_OPTIONAL_LOCKS="0"))
        if words == ["git", "rev-parse", "HEAD"] and done is not None and done.returncode == 0:
            head = done.stdout.decode("ascii").strip()
    # The observer runs in an isolated child; no environment change leaks between cases.
    done = attempt_command(recorder, [sys.executable, str(HERE / "pi-runtime-fixtures.py"), "reference",
                                     "--writer", str(writer), "--out", str(folder), "--",
                                     "checkout", "--root", str(root)], env=env, timeout=60)
    recorder.finish()
    return {"exit": done.returncode if done else None, "assignments": assignment_map(done),
            "payload": str(folder / "LEGION_CHECKOUT_STATE.canonical.json")}


def cleanup_fixture_container(recorder, container, cidfile, name, owner):
    """Remove only a full container ID whose per-capture ownership label matches."""
    receipt = {
        "container_gone": False, "container_id": None, "container_name": name,
        "ownership_label": {"key": FIXTURE_OWNER_LABEL, "value": owner},
        "ownership_verified": False, "rm_attempted": False, "rm_succeeded": False,
        "container_status": "unknown",
    }
    if container is None:
        try:
            container = cidfile.read_text().strip()
        except FileNotFoundError:
            pass
        except OSError:
            receipt["container_status"] = "cidfile-unreadable"
            return receipt
    if container is not None and not re.fullmatch(r"[0-9a-f]{64}", container):
        receipt["container_status"] = "cidfile-invalid"
        return receipt
    selector = "id=" + container if container else "name=^/" + name + "$"
    receipt["lookup_selector"] = "exact-id" if container else "exact-name"
    listed = attempt_command(recorder, [
        "docker", "container", "ls", "--all", "--no-trunc", "--filter", selector, "--format", "{{.ID}}"])
    if listed is None or listed.returncode != 0:
        return receipt
    try:
        candidates = listed.stdout.decode("ascii").splitlines()
    except UnicodeDecodeError:
        receipt["container_status"] = "invalid-lookup-output"
        return receipt
    if not candidates:
        receipt.update(container_gone=True, container_status="absent-without-removal")
        return receipt
    if (len(candidates) != 1 or not re.fullmatch(r"[0-9a-f]{64}", candidates[0])
            or container is not None and candidates[0] != container):
        receipt["container_status"] = "ambiguous-or-invalid-lookup"
        return receipt
    candidate = candidates[0]
    template = ('{"id":{{json .Id}},"owner":{{json (index .Config.Labels "'
                + FIXTURE_OWNER_LABEL + '")}}}')
    inspected = attempt_command(recorder, ["docker", "container", "inspect", "--format", template, candidate])
    if inspected is None or inspected.returncode != 0:
        return receipt
    try:
        metadata = json.loads(inspected.stdout)
    except ValueError:
        receipt["container_status"] = "invalid-ownership-output"
        return receipt
    if not isinstance(metadata, dict) or metadata.get("id") != candidate or metadata.get("owner") != owner:
        receipt["container_status"] = "ownership-mismatch"
        return receipt
    receipt.update(container_id=candidate, ownership_verified=True, rm_attempted=True)
    removed = attempt_command(recorder, ["docker", "rm", "-f", "-v", candidate], timeout=20)
    receipt["rm_exit"] = removed.returncode if removed is not None else None
    receipt["rm_succeeded"] = removed is not None and removed.returncode == 0
    check = attempt_command(recorder, [
        "docker", "container", "ls", "--all", "--no-trunc",
        "--filter", "id=" + candidate, "--format", "{{.ID}}"])
    receipt["container_gone"] = check is not None and check.returncode == 0 and not check.stdout.strip()
    receipt["container_status"] = "gone-after-removal-attempt" if receipt["container_gone"] else "unknown-after-removal"
    return receipt


def capture(args):
    runner_temp = Path(os.environ["RUNNER_TEMP"]).resolve(strict=True)
    out = Path(args.out).resolve()
    if not out.is_relative_to(runner_temp) or out == runner_temp or out.is_relative_to(ROOT):
        raise ValueError("fixture output must be an owned child of RUNNER_TEMP outside the checkout")
    out.mkdir(parents=True, exist_ok=False)
    private = Path(tempfile.mkdtemp(prefix="pi-runtime-fixtures-private-", dir=runner_temp))
    recorder = Recorder(out, "preparation")
    ledger = {"schema": 1, "scope": "scratch capture/comparison only; not native ownership or final-H evidence",
              "candidate_status": "written before fixture capture; unverified and unchanged",
              "source_head": CANDIDATE, "historical_commit": REFERENCE, "pilot_ancestor": PILOT,
              "recovery_decision": RECOVERY, "layout_direction": LAYOUT_DIRECTION,
              "status": "incomplete", "missing_shapes": [], "cases": [], "cleanup": {"container_gone": False, "private_removed": False}}
    container = None
    container_name = "pi-runtime-fixture-" + private.name.rsplit("-", 1)[-1]
    container_owner = os.urandom(16).hex()
    created_attempted = False
    signal_number = None
    def interrupted(number, frame):
        nonlocal signal_number
        signal_number = number
        raise CaptureInterrupted()
    previous_handlers = {number: signal.signal(number, interrupted) for number in (signal.SIGINT, signal.SIGTERM)}
    try:
        pilot = load(HERE / "pi-ownership-pilot.py", "fixture_pilot")
        frozen = pilot.capture()
        pilot.require_pilot(frozen)
        if digest((HERE / "own-servers-capture.py").read_bytes()) != CAPTURE_SHA256:
            raise ValueError("capture-2 source changed")
        # Complete all exact-object fetches before recording checkout history or jj facts.
        for commit in (REFERENCE, CANDIDATE, PILOT):
            done = recorder.command(["git", "cat-file", "-e", commit + "^{commit}"], cwd=ROOT)
            if done.returncode:
                recorder.command(["git", "fetch", "--no-tags", "--depth=1", "origin", commit], cwd=ROOT, timeout=120).check_returncode()
        sources = out / "sources"
        sources.mkdir(exist_ok=True)
        writer = sources / "historical-runtime-inputs.py"
        historical = recorder.command(["git", "show", REFERENCE + ":.github/actions/setup-bazel/runtime_inputs.py"], cwd=ROOT)
        historical.check_returncode()
        write_bytes(writer, historical.stdout)
        emitter_source = private / "main.go"
        write_bytes(emitter_source, (HERE / "pi-runtime-fixtures-emitter.go.txt").read_bytes())
        write_bytes(sources / "emitter.go.txt", emitter_source.read_bytes())
        write_bytes(sources / "capture.py", Path(__file__).read_bytes())
        source_paths = [path for directory in ("runtimeinputs", "inputidentity", "cmd/runtime-inputs")
                        for path in (ROOT / "tools/bazelci" / directory).glob("*.go")]
        source_hashes = {str(path.relative_to(ROOT)): digest(path.read_bytes())
                         for path in sorted(source_paths) if not path.name.endswith("_test.go")}
        source_hashes.update({str(path.relative_to(ROOT)): digest(path.read_bytes()) for path in (
            HERE / "pi-ownership-pilot.py", HERE / "pi-ownership-pilot.sh", HERE / "pi-runtime-fixtures.py",
            HERE / "pi-runtime-fixtures-emitter.go.txt", ROOT / ".github/workflows/ci-job-pi-legion.yaml")})
        ledger["sources"] = {"historical_writer_sha256": digest(writer.read_bytes()), "current_files": source_hashes,
                             "emitter_sha256": digest(emitter_source.read_bytes()), "capture_2_sha256": CAPTURE_SHA256}
        # Capture each native surface even if a later build, preload or fixture setup fails.
        before = capture_surfaces(writer, out, "before")
        # Concrete binaries only. No Bazel bootstrap, suite, production dump API or checkout output.
        binary, emitter = private / "runtime-inputs", private / "emit-runtime-inputs"
        # Preserve the workspace graph, but put any workspace-sum writes outside the checkout.
        workspace = re.sub(r"(?m)^([ \t]*)\./([^ \t\r\n]+)[ \t]*$",
                           lambda match: match[1] + json.dumps(str(ROOT / match[2])),
                           (ROOT / "go.work").read_text())
        write_bytes(private / "go.work", workspace.encode())
        write_bytes(private / "go.work.sum", (ROOT / "go.work.sum").read_bytes())
        write_bytes(sources / "build.go.work.txt", workspace.encode())
        build_env = dict(os.environ, GOTOOLCHAIN="local", GOFLAGS="-mod=readonly", GOWORK=str(private / "go.work"))
        builds = []
        for target, output in ((str(ROOT / "tools/bazelci/cmd/runtime-inputs"), binary), (str(emitter_source), emitter)):
            done = attempt_command(recorder, ["go", "build", "-o", str(output), target], cwd=private, env=build_env, timeout=180)
            builds.append(done is not None and done.returncode == 0)
        ledger["builds"] = builds
        if not all(builds):
            ledger["missing_shapes"].append("current CLI or public payload emitter did not build")
        images_text, settings_text = os.environ.get("PI_RUNTIME_IMAGES", ""), os.environ.get("PI_RUNTIME_SETTINGS", "")
        services_text = os.environ.get("PI_RUNTIME_SERVICES", "")
        try:
            images, settings = json.loads(images_text), json.loads(settings_text)
            if not isinstance(images, dict) or not isinstance(settings, dict):
                raise ValueError("judge preload outputs are not objects")
        except ValueError:
            images, settings = {}, {}
            ledger["missing_shapes"].append("missing or malformed judge preload outputs; no judge case can pass")
        try:
            services = json.loads(services_text)
        except ValueError:
            services = None
            ledger["missing_shapes"].append("missing or malformed job-services carrier")
        if services not in (None, {}):
            raise ValueError("scratch Pi job must have no job services")
        if set(images) != {"judge"} or set(settings) != {"judge"}:
            ledger["missing_shapes"].append("source-owned pinned judge preload outputs missing")
        options_safe = True
        try:
            credential_free({"images": images, "settings": settings})
        except ValueError:
            options_safe = False
            ledger["missing_shapes"].append("sensitive declared Docker input; raw carrier not retained")
        declared = {"carrier_values": {name: value_record(os.environ.get(name)) for name in (
            "PI_RUNTIME_IMAGES", "PI_RUNTIME_SETTINGS", "PI_RUNTIME_SERVICES", "PI_RUNTIME_REQUIRE_TOOLS")},
            "require_tools": os.environ.get("PI_RUNTIME_REQUIRE_TOOLS", "").split(), "credential_free": options_safe}
        if options_safe:
            declared.update(services=services, images=images, settings=settings)
        save(out / "fixtures" / "declared-options.json", declared)
        real_documents = []
        for reference in images.values():
            done = attempt_command(recorder, ["docker", "image", "inspect", reference])
            document = attempt(out / "fixtures", "image-inspection", lambda done=done, reference=reference:
                docker_fixture(["image", "inspect", reference], done.stdout)
                if done is not None and done.returncode == 0 else None)
            if document is not None:
                real_documents.append((["image", "inspect", reference], document))
            else:
                ledger["missing_shapes"].append("preloaded platform image inspection")
        # Never start a service. docker create records a real existing-container shape with no execution,
        # no network, mounts, privilege or secret, and both CPU and memory bounds. No pull is permitted.
        if images.get("judge"):
            created_attempted = True
            cidfile = private / "container.id"
            done = attempt_command(recorder, ["docker", "create", "--pull=never", "--name", container_name,
                "--label", FIXTURE_OWNER_LABEL + "=" + container_owner,
                "--cidfile", str(cidfile), "--cpus", "0.25", "--memory", "64m", "--pids-limit", "16",
                "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
                "--entrypoint", "/bin/true", images["judge"]])
            if cidfile.is_file() and re.fullmatch(r"[0-9a-f]{64}\s*", cidfile.read_text()):
                container = cidfile.read_text().strip()
            if done is not None and done.returncode == 0 and container:
                inspected = attempt_command(recorder, ["docker", "inspect", "--type", "container", container])
                document = attempt(out / "fixtures", "container-inspection", lambda:
                    docker_fixture(["inspect", "--type", "container", container], inspected.stdout)
                    if inspected is not None and inspected.returncode == 0 else None)
                if document is not None:
                    real_documents.append((["inspect", "--type", "container", container], document))
                else:
                    ledger["missing_shapes"].append("owned existing-container inspection")
            else:
                ledger["missing_shapes"].append("bounded owned fixture container not created")
        else:
            ledger["missing_shapes"].append("owned container has no preloaded judge image")
        real_env = fixture_database(out, private, real_documents, "real-docker")
        # Retain the existing canonical service fixtures as data, not as an executed test.
        source = (ROOT / "tools/bazelci/runtimeinputs/services_test.go").read_text()
        constants = {name: value for name, value in re.findall(r"const (\w+) = `([^`]*)`", source)}
        legacy = {name: json.loads(constants[name]) for name in ("postgresInspect", "natsInspect", "jobServices", "extraImages", "extraSettings")}
        save(out / "fixtures" / "legacy-services.json", legacy)
        legacy_env = fixture_database(out, private, [(["inspect", "--type", "container", identity], [legacy[name + "Inspect"]])
            for name, entry in legacy["jobServices"].items() for identity in [entry["id"]]], "legacy-services")
        checkouts = {}
        for name in ("plain-git", "colocated-jj"):
            try:
                checkouts[name] = make_checkout(private, name, recorder)
            except (OSError, subprocess.SubprocessError):
                ledger["missing_shapes"].append(name + " fixture setup")
        # All helpers, fixtures and fetches are now complete. Git-fact capture starts here.
        head = recorder.command(["git", "rev-parse", "HEAD"], cwd=ROOT)
        head.check_returncode()
        ledger["instrumented"] = {"commit": head.stdout.decode().strip(), "ref": os.environ.get("GITHUB_REF"),
            "event": os.environ.get("GITHUB_EVENT_NAME"), "run_id": os.environ.get("GITHUB_RUN_ID"),
            "attempt": os.environ.get("GITHUB_RUN_ATTEMPT"), "source_is_candidate_not_final_H": True}
        if ledger["instrumented"]["commit"] != os.environ.get("GITHUB_SHA"):
            ledger["missing_shapes"].append("instrumented checkout differs from event commit")
        # Keep actual shallow ancestry as a fixture, not as a synthetic ancestry verdict.
        # The parent owns branch history; this command reads the commit object's real parents.
        parents = recorder.command(["git", "cat-file", "-p", "HEAD"], cwd=ROOT)
        parents.check_returncode()
        ledger["instrumented"]["parents"] = [
            line[7:].decode("ascii") for line in parents.stdout.split(b"\n\n", 1)[0].splitlines()
            if line.startswith(b"parent ")]
        before_env = {key: value_record(value) for key, value in sorted(os.environ.items())}
        checkout_before = {name: snapshot_checkout(writer, out, root, env, name + "-before")
                           for name, (root, env) in {"actual-checkout": (ROOT, dict(os.environ)), **checkouts}.items()}
        cases = [{"name": "runner", "arguments": ["runner", *[word for name in os.environ.get("PI_RUNTIME_REQUIRE_TOOLS", "").split() for word in ("--require", name)]],
                  "input_mode": "real selected programs/files; before/after manifests and independent probes, no replacement reader"},
                 {"name": "services-empty", "arguments": ["services", "--services-json", "{}", "--images-json", "{}", "--settings-json", "{}", "--docker-images-json", "{}"]},
                 {"name": "services-judge", "arguments": [
                     "services", "--services-json", services_text, "--images-json", "{}",
                     "--settings-json", settings_text, "--docker-images-json", images_text]
                  if options_safe and set(images) == {"judge"} and set(settings) == {"judge"} else None,
                  "missing": None if options_safe and set(images) == {"judge"} and set(settings) == {"judge"}
                  else "required safe source-owned judge inputs missing"},
                 {"name": "services-legacy", "input_mode": "existing credential-free canonical test data; not a real job service",
                  "arguments": ["services", "--services-json", constants["jobServices"], "--images-json", constants["extraImages"], "--settings-json", constants["extraSettings"]]},
                 {"name": "unicode-unpaired", "arguments": UNICODE_UNPAIRED_ARGUMENTS},
                 {"name": "unicode-replacement", "arguments": ["services", "--settings-json", '{"text":"\\ufffd"}']}]
        if json.loads((before / "docker-daemon.json").read_text()).get("status") == "incomplete":
            cases[0]["missing"] = "no complete credential-free daemon diagnostic; no live payload published"
        if container and any(words[0] == "inspect" for words, _ in real_documents):
            cases.append({"name": "services-existing-container", "arguments": ["services", "--services-json", json.dumps({"fixture": {"id": container}})]})
        else:
            ledger["missing_shapes"].append("services-existing-container case omitted: no captured real document")
        for name, (root, env) in {"actual-checkout": (ROOT, dict(os.environ)), **checkouts}.items():
            cases.append({"name": name, "arguments": ["checkout", "--root", str(root)]})
        ledger["expected_cases"] = list(EXPECTED_CASES)
        for case in cases:
            env = checkouts[case["name"]][1] if case["name"] in checkouts else dict(os.environ)
            if case["name"] == "services-legacy":
                env = legacy_env
            elif case["name"].startswith("services-"):
                env = real_env
            if case.get("missing"):
                ledger["cases"].append({**case, "status": "incomplete"})
            elif binary.is_file() and emitter.is_file():
                try:
                    ledger["cases"].append(compare_case(out, private, writer, binary, emitter, case, env))
                except (OSError, ValueError, RuntimeError, subprocess.SubprocessError, KeyError, TypeError) as error:
                    ledger["cases"].append({**case, "status": "incomplete", "error_type": type(error).__name__,
                                            "comparison_file": "comparison/" + case["name"] + "/comparison.json"})
            else:
                ledger["cases"].append({**case, "status": "incomplete", "missing": "current executables"})
        checkout_after = {name: snapshot_checkout(writer, out, root, env, name + "-after")
                          for name, (root, env) in {"actual-checkout": (ROOT, dict(os.environ)), **checkouts}.items()}
        after = capture_surfaces(writer, out, "after")
        stability = {"environment_unchanged": before_env == {key: value_record(value) for key, value in sorted(os.environ.items())},
                     "checkouts": {}, "surface_differences": [], "incomplete_surfaces": [], "docker": [],
                     "non_input_observations": []}
        for name, first in checkout_before.items():
            last = checkout_after[name]
            stability["checkouts"][name] = {"before": first, "after": last,
                "stable": first["exit"] == last["exit"] == 0 and first["assignments"] == last["assignments"] and bool(first["assignments"])}
        for path in sorted(before.glob("*.json")):
            counterpart = after / path.name
            first = json.loads(path.read_text())
            last = json.loads(counterpart.read_text()) if counterpart.is_file() else None
            if path.name.startswith("compiler-link-") and first.get("status") == "captured" and last and last.get("status") == "captured":
                # Keep full driver argv above. Only existing files/-l lookups are read by the
                # original compiler_link_inputs; GCC's nonexistent temporary object is not an input.
                if first["value"]["selected_command"] != last["value"]["selected_command"]:
                    stability["non_input_observations"].append({
                        "surface": path.name, "field": "selected_command",
                        "reason": "driver argv retained verbatim; compare actual compiler_link_inputs below"})
                differences = field_differences(first["value"]["inputs"], last["value"]["inputs"])
            else:
                differences = field_differences(first, last)
            if differences:
                stability["surface_differences"].append({"surface": path.name, "fields": differences})
            if first.get("status") == "incomplete" or (path.name == "compiler-header-links.json" and not first.get("complete")):
                stability["incomplete_surfaces"].append(path.name)
        for words, document in real_documents:
            done = attempt_command(recorder, ["docker", *words])
            repeated = attempt(out / "fixtures", "recheck-" + str(len(stability["docker"])), lambda:
                docker_fixture(words, done.stdout) if done is not None and done.returncode == 0 else None)
            stable = repeated is not None and repeated == document
            stability["docker"].append({"command": ["docker", *words], "consumed_fields_unchanged": stable})
        manifests = [json.loads((out / (phase + "-files.json")).read_text()) for phase in ("before", "after")]
        stability["file_manifest_differences"] = field_differences(*manifests)
        stability["files_changed_during_read"] = any(item["changed_during_read"] for item in manifests)
        save(out / "input-stability.json", stability)
        ledger["input_stability"] = {"file": "input-stability.json", "healthy": stability["environment_unchanged"] and
            all(row["stable"] for row in stability["checkouts"].values()) and not stability["surface_differences"] and
            not stability["incomplete_surfaces"] and not stability["file_manifest_differences"] and
            not stability["files_changed_during_read"] and all(row["consumed_fields_unchanged"] for row in stability["docker"])}
        by_name = {row["name"]: row for row in ledger["cases"]}
        invalid = by_name.get("unicode-unpaired", {}).get("results", {}).get("go_cli", {})
        replacement = by_name.get("unicode-replacement", {}).get("results", {}).get("go_cli", {})
        ledger["unicode_lossy_collision"] = invalid.get("exit") == replacement.get("exit") == 0 and bool(invalid.get("assignments")) and invalid.get("assignments") == replacement.get("assignments")
        if ledger["unicode_lossy_collision"]:
            ledger["missing_shapes"].append("unapproved lossy Unicode acceptance/identity collision; no correctness fix in this slice")
        if set(by_name) != set(ledger["expected_cases"]):
            ledger["missing_shapes"].append("required comparison case missing")
        complete_comparisons = all(
            row.get("complete") is True and (
                row["status"] == "match" or (
                    row["status"] == "authorized-difference"
                    and row["name"] == "unicode-unpaired" and row["arguments"] == UNICODE_UNPAIRED_ARGUMENTS
                    and row.get("authorized_difference", {}).get("code") == "strict-unicode-refusal"
                    and row["authorized_difference"].get("complete") is True))
            for row in ledger["cases"])
        if not ledger["missing_shapes"] and ledger["input_stability"]["healthy"] and complete_comparisons:
            authorized = [row for row in ledger["cases"] if row["status"] == "authorized-difference"]
            ledger["complete_authorized_differences"] = [
                {"case": row["name"], **row["authorized_difference"]} for row in authorized]
            ledger["status"] = "equivalent-except-authorized-differences" if authorized else "equivalent"
            ledger["comparison_relation"] = (
                "equality except recorded plan-authorized differences" if authorized
                else "exact payload and assignment equality")
        else:
            ledger["status"] = "failed-or-incomplete"
    except CaptureInterrupted:
        ledger["fatal"] = {"error_type": "CaptureInterrupted", "signal": signal_number}
    except (OSError, ValueError, RuntimeError, subprocess.SubprocessError, KeyError, TypeError) as error:
        ledger["fatal"] = {"error_type": type(error).__name__, "diagnostic": value_record(str(error))}
    finally:
        # A create timeout may leave a daemon-owned container. A name is a lookup handle,
        # never removal authority: verify the per-capture label before removing its exact ID.
        for number in previous_handlers:
            signal.signal(number, signal.SIG_IGN)
        if created_attempted:
            ledger["cleanup"].update(cleanup_fixture_container(
                recorder, container, private / "container.id", container_name, container_owner))
        else:
            ledger["cleanup"]["container_gone"] = True
        try:
            shutil.rmtree(private)
            ledger["cleanup"]["private_removed"] = not private.exists()
        except OSError:
            ledger["cleanup"]["private_removed"] = False
        present = {row["name"] for row in ledger["cases"]}
        for name in EXPECTED_CASES:
            if name not in present:
                partial = out / "comparison" / name / "comparison.json"
                if partial.is_file():
                    row = json.loads(partial.read_text())
                    row.update(status="incomplete", missing="capture interrupted or case did not finish")
                else:
                    row = {"name": name, "status": "incomplete",
                           "missing": "fixture or executable prerequisite not available",
                           "reference_command": None, "go_command": None}
                ledger["cases"].append(row)
                ledger["status"] = "failed-or-incomplete"
        recorder.finish()
        if not all(ledger["cleanup"][key] for key in ("container_gone", "private_removed")):
            ledger["status"] = "failed-or-incomplete"
        ledger["signal"] = signal_number
        save(out / "fixture-receipt.json", {key: ledger[key] for key in (
            "schema", "scope", "candidate_status", "source_head", "historical_commit", "pilot_ancestor",
            "recovery_decision", "layout_direction", "cleanup", "sources", "instrumented") if key in ledger})
        save(out / "comparison-ledger.json", ledger)
        for number, handler in previous_handlers.items():
            signal.signal(number, handler)
    if signal_number:
        return 128 + signal_number
    if ledger["status"] not in ("equivalent", "equivalent-except-authorized-differences"):
        print("runtime fixture comparison failed or incomplete; retained pi-runtime-fixtures diagnostics", file=sys.stderr)
        return 1
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="operation", required=True)
    command = sub.add_parser("capture")
    command.add_argument("--out", required=True)
    command.set_defaults(function=capture)
    command = sub.add_parser("reference")
    command.add_argument("--writer", required=True)
    command.add_argument("--out", required=True)
    command.add_argument("arguments", nargs=argparse.REMAINDER)
    command.set_defaults(function=reference_cli)
    command = sub.add_parser("docker-replay")
    command.add_argument("--fixtures", required=True)
    command.add_argument("arguments", nargs=argparse.REMAINDER)
    command.set_defaults(function=docker_replay)
    args = parser.parse_args()
    try:
        return args.function(args) or 0
    except (OSError, ValueError, RuntimeError, subprocess.SubprocessError, KeyError, TypeError) as error:
        print("runtime-fixtures: " + type(error).__name__ + "; incomplete evidence", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
