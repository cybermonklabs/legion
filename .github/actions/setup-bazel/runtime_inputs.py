#!/usr/bin/env python3
"""Encode runner bytes and effective service inputs, never connection coordinates."""

import argparse
import functools
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shlex
import shutil
import subprocess


RUNNER_TOOLS = (
    "ar", "as", "awk", "base64", "basename", "bash", "cat", "cc", "chmod", "cmp", "cp", "curl", "cut",
    "date", "dirname", "docker", "env", "find", "flock", "gcc", "getent", "git", "grep", "gzip", "head", "id",
    "jj", "jq", "ld", "ln", "ls", "mkdir", "mkfifo", "mktemp", "mv", "node", "openssl", "paste",
    "pgrep", "pkg-config", "ps", "python3", "readlink", "realpath", "rm", "rmdir", "sed", "seq",
    "setsid", "sh", "sha256sum", "sleep", "sort", "stat", "strace", "tail", "tar", "tee",
    "timeout", "tmux", "touch", "tr", "uname", "unzip", "wc", "wget", "xargs",
)
COMMAND_TIMEOUT_SECONDS = 10


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=True).encode()


def identity(value):
    return "v1:sha256:" + hashlib.sha256(canonical(value)).hexdigest()


def file_digest(path):
    path = Path(path)
    stat = path.stat()
    return _file_digest(path, stat.st_dev, stat.st_ino, stat.st_size, stat.st_mtime_ns, stat.st_ctime_ns)


@functools.cache
def _file_digest(path, *signature):
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def tree_bytes(root):
    """Stable relative names and bytes, including Git's helpers and templates."""
    root = Path(root)
    if not root.is_dir():
        return None
    result = {}
    digests = {}
    for path in sorted(root.rglob("*")):
        if path.is_file():
            stat = path.stat()
            inode = (stat.st_dev, stat.st_ino, stat.st_size, stat.st_mtime_ns)
            if inode not in digests:
                digests[inode] = file_digest(path)
            result[str(path.relative_to(root))] = digests[inode]
    return result


def output(args):
    return subprocess.check_output(
        args, text=True, stderr=subprocess.PIPE, timeout=COMMAND_TIMEOUT_SECONDS,
    ).strip()


def resolved_libraries(program):
    """Resolve the loader's actual paths, not a package version or an ldd banner."""
    with open(program, "rb") as source:
        if source.read(4) != b"\x7fELF":
            return {}
    result = subprocess.run(
        ["ldd", str(program)], text=True, capture_output=True, check=False,
        timeout=COMMAND_TIMEOUT_SECONDS,
    )
    libraries = {}
    for line in result.stdout.splitlines():
        if "=> not found" in line:
            raise ValueError(f"{program}: unresolved runtime library: {line.strip()}")
        match = re.search(r"(?:=>\s+)?(/\S+)\s+\(", line)
        if match:
            path = Path(match[1]).resolve(strict=True)
            libraries[str(path)] = file_digest(path)
    return libraries


def executable_inputs(path):
    path = path.resolve(strict=True)
    return {"bytes": file_digest(path), "libraries": resolved_libraries(path)}


def compiler_header_inputs(roots):
    """Read only compiler-reported header roots, following aliases within that boundary."""
    roots = [Path(root).resolve(strict=True) for root in roots]
    broad_roots = {
        Path(root).resolve() for root in ("/", "/usr", "/usr/local", "/lib", "/opt", Path.home())
    }
    if any(root in broad_roots or not root.is_dir() for root in roots):
        raise ValueError("compiler headers require dedicated include directories")

    def visit(directory, relative, ancestors, files):
        resolved = directory.resolve(strict=True)
        if resolved in ancestors or not any(resolved.is_relative_to(root) for root in roots):
            raise ValueError("compiler header directory symlink leaves its include roots or forms a cycle")
        for path in sorted(directory.iterdir()):
            if path.name in ("__pycache__", ".cache") or path.name.endswith((".pyc", ".pyo")):
                continue
            name = relative / path.name
            if path.is_dir():
                visit(path, name, ancestors | {resolved}, files)
            elif path.is_file():
                files[str(name)] = file_digest(path.resolve(strict=True))
            else:
                raise ValueError("compiler header payload contains an unreadable or unsupported file")

    inputs = []
    for root in roots:
        files = {}
        visit(root, Path(), set(), files)
        inputs.append({"directory": str(root), "files": files})
    return inputs


def compiler_link_inputs(gcc, command, support_files):
    """Resolve driver-selected link files, including GNU GROUP/INPUT script dependencies."""
    inputs = {}

    def lookup(name):
        found = Path(output([gcc, "-print-file-name=" + name]))
        return found if found.is_file() else None

    def library(name):
        names = (name[1:],) if name.startswith(":") else ("lib" + name + ".so", "lib" + name + ".a")
        for filename in names:
            found = lookup(filename)
            if found:
                return found
        return None

    def add(path):
        path = Path(path).resolve(strict=True)
        if str(path) in inputs:
            return
        inputs[str(path)] = executable_inputs(path)
        with path.open("rb") as source:
            if source.read(4) in (b"\x7fELF", b"!<ar", b"!<th"):
                return
            source.seek(0)
            text = source.read().decode("utf-8", errors="replace")
        text = re.sub(r"/\*.*?\*/", " ", text, flags=re.S)
        if not re.search(r"\b(?:GROUP|INPUT)\s*\(", text):
            return
        if re.search(r"\b(?:INCLUDE|SEARCH_DIR)\b", text):
            raise ValueError("compiler runtime linker scripts with INCLUDE or SEARCH_DIR are unsupported")
        tokens = shlex.shlex(text, posix=True, punctuation_chars="(),;")
        tokens.whitespace_split = True
        for token in tokens:
            if token.startswith("-l"):
                dependency = library(token[2:])
            elif token.startswith("/") or re.search(r"\.(?:o|a|so(?:\.[0-9]+)*)$", token):
                dependency = Path(token)
                if not dependency.is_absolute():
                    dependency = path.parent / dependency
                if not dependency.is_file():
                    dependency = lookup(token)
            else:
                continue
            if dependency:
                add(dependency)
            else:
                inputs[token] = None

    for path in support_files:
        add(path)
    for token in command:
        if token.startswith("-l"):
            found = library(token[2:])
            if found:
                add(found)
            else:
                inputs[token] = None
        elif token.startswith("/") and Path(token).is_file():
            add(token)
    return inputs


def compiler_inputs(gcc, run_cmd=None):
    """Hash selected compiler/linker support and the effective system header search payload."""
    if not gcc:
        return None
    run_cmd = run_cmd or subprocess.run
    inputs = {}
    support_files = []
    for option, names in (
        ("-print-prog-name=", ("as", "cc1", "cc1plus", "collect2", "ld", "lto-wrapper", "lto1")),
        ("-print-file-name=", (
            "crt1.o", "Scrt1.o", "rcrt1.o", "gcrt1.o", "crti.o", "crtn.o",
            "crtbegin.o", "crtbeginS.o", "crtbeginT.o", "crtend.o", "crtendS.o",
            "libgcc.a", "libgcc_eh.a", "libgcc_s.so", "libgcc_s.so.1", "liblto_plugin.so",
            "libc.so", "libc.so.6", "libc.a", "libc_nonshared.a",
            "libpthread.so", "libpthread.so.0", "libpthread.a",
            "libresolv.so", "libresolv.so.2", "libresolv.a",
            "libdl.so", "libdl.so.2", "libdl.a", "librt.so", "librt.so.1", "librt.a",
            "libm.so", "libm.so.6", "libm.a", "libmvec.so.1",
            "libatomic.so", "libatomic.so.1", "libatomic.a", "specs",
        )),
    ):
        for name in names:
            found = output([gcc, option + name])
            path = Path(found)
            if not path.is_absolute():
                path = Path(shutil.which(found) or found)
            if path.is_file():
                inputs[name] = executable_inputs(path)
                support_files.append(path)
            else:
                inputs[name] = None

    def probe(arguments):
        result = run_cmd(
            [gcc, *arguments], input="", text=True, capture_output=True, check=False,
            env={**os.environ, "LC_ALL": "C"}, timeout=COMMAND_TIMEOUT_SECONDS,
        )
        if result.returncode:
            raise ValueError("cannot inspect compiler-selected runtime inputs")
        return result.stderr

    headers = probe(["-E", "-v", "-x", "c", "-"])
    roots = []
    collecting = False
    for line in headers.splitlines():
        if line.endswith("search starts here:"):
            collecting = True
        elif line.strip() == "End of search list.":
            collecting = False
            break
        elif collecting:
            roots.append(line.strip())
    if not roots or collecting:
        raise ValueError("cannot resolve the compiler's system header search payload")
    inputs["headers"] = compiler_header_inputs(roots)

    link_command = None
    for line in probe(["-###", "-x", "c", "/dev/null", "-o", "/dev/null"]).splitlines():
        words = shlex.split(line)
        if words and Path(words[0]).name in ("collect2", "ld", "ld.bfd", "ld.gold", "ld.lld"):
            link_command = words
    if link_command is None:
        raise ValueError("cannot resolve the compiler-selected linker command")
    inputs["link_inputs"] = compiler_link_inputs(gcc, link_command, support_files)
    return inputs


def omp_inputs(omp_env=None):
    omp = os.environ.get("LEGION_TEST_OMP") if omp_env is None else omp_env
    if not omp:
        return None
    original = Path(omp).expanduser()
    try:
        exe = original.resolve(strict=True)
    except (OSError, RuntimeError) as error:
        raise ValueError("LEGION_TEST_OMP must name an existing executable") from error
    if not exe.is_file() or not os.access(exe, os.X_OK):
        raise ValueError("LEGION_TEST_OMP must name an existing executable")
    shared_roots = {
        Path(root).resolve() for root in ("/", "/usr", "/usr/local", "/bin", Path.home(), Path.home() / ".local")
    }
    install_tree = None
    # A prefix-local launcher can link to a shared interpreter outside its payload tree.
    candidates = [original.absolute(), exe] if original.is_symlink() else [exe]
    for candidate in candidates:
        root = candidate.parent.parent.resolve()
        if candidate.parent.name == "bin" and root not in shared_roots:
            install_tree = tree_bytes(root)
            break
    return {"executable": executable_inputs(exe), "install_tree": install_tree}


# The selected interpreter runs this probe in isolation, including when python3 is a shim.
PYTHON_PROBE = r"""
import ctypes
import ctypes.util
import importlib
import json
import os
import sys
import sysconfig

names = (
    "ctypes", "_ctypes", "hashlib", "json", "re", "shutil", "socket",
    "ssl", "subprocess", "urllib.parse", "yaml",
)
modules = {}
for name in names:
    try:
        module = importlib.import_module(name)
    except ModuleNotFoundError as error:
        if name != "yaml" or error.name != "yaml":
            raise
        modules[name] = None
    else:
        modules[name] = getattr(module, "__file__", None)

libpq = None
found = ctypes.util.find_library("pq")
if found:
    try:
        library = ctypes.CDLL(found)
    except OSError:
        pass
    else:
        class DlInfo(ctypes.Structure):
            _fields_ = [
                ("dli_fname", ctypes.c_char_p), ("dli_fbase", ctypes.c_void_p),
                ("dli_sname", ctypes.c_char_p), ("dli_saddr", ctypes.c_void_p),
            ]

        loader = ctypes.CDLL(None)
        if not hasattr(loader, "dladdr"):
            loader = ctypes.CDLL(ctypes.util.find_library("dl"))
        loader.dladdr.argtypes = [ctypes.c_void_p, ctypes.POINTER(DlInfo)]
        loader.dladdr.restype = ctypes.c_int
        info = DlInfo()
        address = ctypes.cast(library.PQconninfoParse, ctypes.c_void_p)
        if not loader.dladdr(address, ctypes.byref(info)) or not info.dli_fname:
            raise ValueError("cannot resolve the loaded libpq")
        libpq = os.path.realpath(os.fsdecode(info.dli_fname))

# Record imported dependencies as well as the entry modules named above.
for name, module in tuple(sys.modules.items()):
    path = getattr(module, "__file__", None)
    if path:
        if path.endswith((".pyc", ".pyo")) or not os.path.isfile(path):
            raise ValueError("Python runtime inputs require unpacked source modules")
        modules[name] = path
stdlib_roots = sorted({
    os.path.realpath(path) for path in (
        sysconfig.get_path("stdlib"), sysconfig.get_path("platstdlib"),
        sysconfig.get_config_var("DESTSHARED"),
    ) if path
})
stdlib_roots = [
    root for root in stdlib_roots
    if not any(root != other and os.path.commonpath((root, other)) == other for other in stdlib_roots)
]
yaml_module = sys.modules.get("yaml")
yaml_roots = list(getattr(yaml_module, "__path__", ()))
print(json.dumps({
    "executable": sys.executable,
    "version_info": dict(zip(("major", "minor", "micro", "releaselevel", "serial"), sys.version_info)),
    "libpq": libpq,
    "modules": {name: os.path.realpath(path) if path else None for name, path in modules.items()},
    "stdlib_roots": stdlib_roots,
    "site_roots": sorted({
        os.path.realpath(path) for path in (sysconfig.get_path("purelib"), sysconfig.get_path("platlib"))
        if path
    }),
    "yaml_roots": [os.path.realpath(path) for path in yaml_roots],
}))
"""


def python_tree_inputs(root, site_roots=()):
    """Hash one interpreter/package payload, not installed applications or derived caches."""
    root = Path(root).resolve(strict=True)
    broad_roots = {Path(path).resolve() for path in ("/", "/usr", "/usr/local", "/lib", "/opt", Path.home())}
    excluded = {Path(path).resolve() for path in site_roots}
    if not root.is_dir() or root in broad_roots or root in excluded:
        raise ValueError("Python runtime inputs require a dedicated, unpacked runtime directory")

    def unreadable(error):
        raise ValueError("cannot read the complete Python runtime payload") from error

    result = {}
    for directory, directories, files in os.walk(root, onerror=unreadable):
        directory = Path(directory)
        directories[:] = sorted(
            name for name in directories
            if name not in ("__pycache__", "site-packages", "dist-packages")
            and (directory / name).resolve() not in excluded
        )
        if any((directory / name).is_symlink() for name in directories):
            raise ValueError("Python runtime payload directory symlinks are unsupported")
        for name in sorted(files):
            if name.endswith((".pyc", ".pyo")):
                continue
            path = directory / name
            result[str(path.relative_to(root))] = executable_inputs(path)
    return result


def python_inputs(python_bin=None, probe=None):
    if not python_bin:
        return None
    runtime = json.loads((probe or output)([str(python_bin), "-I", "-c", PYTHON_PROBE]))
    return {
        "executable": executable_inputs(Path(runtime["executable"])),
        "version_info": runtime["version_info"],
        "libpq": executable_inputs(Path(runtime["libpq"])) if runtime["libpq"] else None,
        "modules": {
            name: executable_inputs(Path(path)) if path else None
            for name, path in sorted(runtime["modules"].items())
        },
        "payloads": {
            "stdlib": [
                python_tree_inputs(root, runtime["site_roots"]) for root in runtime["stdlib_roots"]
            ],
            "yaml": [python_tree_inputs(root) for root in runtime["yaml_roots"]] or None,
        },
    }


def docker_daemon_inputs(docker_bin=None, run_cmd=None):
    if not docker_bin:
        return None
    run_cmd = run_cmd or subprocess.run
    documents = []
    for command, template in (("version", "{{json .Server}}"), ("info", "{{json .}}")):
        try:
            result = run_cmd(
                [str(docker_bin), command, "--format", template],
                text=True, capture_output=True, check=False,
                timeout=COMMAND_TIMEOUT_SECONDS,
            )
        except (OSError, subprocess.CalledProcessError, subprocess.TimeoutExpired):
            return None
        if result.returncode:
            return None
        document = json.loads(result.stdout)
        if document is None:
            return None
        documents.append(document)
    version, info = documents
    # All other daemon fields (including coordinates, IDs, timestamps and counters) are omitted.
    server = {key: version.get(key) for key in (
        "Version", "ApiVersion", "MinAPIVersion", "GitCommit", "GoVersion", "Os", "Arch",
    )}
    detail_fields = (
        "ApiVersion", "Arch", "Experimental", "GitCommit", "GoVersion",
        "KernelVersion", "MinAPIVersion", "Os",
    )
    server["Components"] = sorted((
        {
            "Name": component.get("Name"),
            "Version": component.get("Version"),
            "Details": {
                key: value for key, value in (component.get("Details") or {}).items()
                if key in detail_fields
            },
        }
        for component in version.get("Components") or []
    ), key=lambda component: (component["Name"] or "", canonical(component)))
    settings = {key: info.get(key) for key in (
        "Architecture", "OSType", "KernelVersion", "OperatingSystem", "ServerVersion",
        "Driver", "CgroupDriver", "CgroupVersion", "DefaultRuntime",
        "InitBinary", "InitCommit", "ContainerdCommit", "RuncCommit",
        "LiveRestoreEnabled", "Isolation",
    )}
    settings["Runtimes"] = {
        name: {key: value for key, value in config.items() if key in ("path", "runtimeArgs", "runtimeType", "options")}
        for name, config in (info.get("Runtimes") or {}).items()
    }
    settings["SecurityOptions"] = sorted(info.get("SecurityOptions") or [])
    return {"version": server, "settings": settings}


def runner_inputs():
    omp = omp_inputs()
    paths = {name: shutil.which(name) for name in RUNNER_TOOLS}
    tools = {
        name: executable_inputs(Path(found)) if found else None for name, found in paths.items()
    }
    git = paths["git"]
    helpers = tree_bytes(output([git, "--exec-path"])) if git else None
    templates = tree_bytes(os.environ.get("GIT_TEMPLATE_DIR", "/usr/share/git-core/templates"))
    return {
        "schema": 1,
        "machine": platform.machine(),
        "tools": tools,
        "git_helpers": helpers,
        "git_templates": templates,
        "compiler": compiler_inputs(paths["gcc"]),
        "omp": omp,
        "python": python_inputs(paths["python3"]),
        "docker_daemon": docker_daemon_inputs(paths["docker"]),
    }


def docker_image_inputs(images, inspect_image=None):
    if not isinstance(images, dict):
        raise ValueError("Docker image inputs must be an object keyed by service name")
    if inspect_image is None:
        def inspect_image(reference):
            return json.loads(output(["docker", "image", "inspect", reference]))[0]

    pinned_images = {}
    settings = {}
    for name, reference in sorted(images.items()):
        if not isinstance(reference, str) or not re.fullmatch(r"[^@\s]+@sha256:[0-9a-f]{64}", reference):
            raise ValueError(f"{name}: the Docker image reference must end with a pinned sha256 digest")
        image = inspect_image(reference)
        digest = image.get("Id", "")
        if not isinstance(digest, str) or not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
            raise ValueError(f"{name}: the inspected Docker image has no platform sha256 digest")
        pinned_images[name] = {"reference": reference, "platform_image": digest}
        config = image.get("Config") or {}
        settings[name] = {
            "environment": sorted(config.get("Env") or []),
            "entrypoint": config.get("Entrypoint"),
            "command": config.get("Cmd"),
            "user": config.get("User", ""),
            "working_directory": config.get("WorkingDir", ""),
            "architecture": image.get("Architecture"),
            "os": image.get("Os"),
        }
    return pinned_images, settings


def service_inputs(
    services, inspect, extra_images=None, extra_settings=None, docker_images=None, inspect_image=None,
):
    images = dict(extra_images or {})
    settings = dict(extra_settings or {})
    pinned_images, image_settings = docker_image_inputs(
        {} if docker_images is None else docker_images, inspect_image,
    )
    for name, image in pinned_images.items():
        if name in images or name in services:
            raise ValueError(f"duplicate service input: {name}")
        images[name] = image
        settings[name] = (
            {"image": image_settings[name], "run": settings[name]}
            if name in settings else image_settings[name]
        )
    for name, service in sorted(services.items()):
        if name in images or name in settings:
            raise ValueError(f"duplicate service input: {name}")
        container = inspect(service["id"])
        config = container["Config"]
        reference = config["Image"]
        image = container["Image"]
        if not re.search(r"@sha256:[0-9a-f]{64}$", reference) or not re.fullmatch(r"sha256:[0-9a-f]{64}", image):
            raise ValueError(f"{name}: the running service has no pinned image digest")
        images[name] = {"reference": reference, "platform_image": image}
        host = container["HostConfig"]
        settings[name] = {
            "command": config.get("Cmd"),
            "entrypoint": config.get("Entrypoint"),
            "environment": sorted(config.get("Env") or []),
            "user": config.get("User", ""),
            "working_directory": config.get("WorkingDir", ""),
            "healthcheck": config.get("Healthcheck"),
            "resources": {key: host.get(key) for key in (
                "ShmSize", "Memory", "MemorySwap", "NanoCpus", "CpuQuota", "CpuPeriod",
                "PidsLimit", "CapAdd", "CapDrop", "SecurityOpt", "Privileged", "ReadonlyRootfs",
            )},
        }
    # Neither the container id, hostname, ports nor its network/address are inputs.
    return identity({"schema": 1, "images": images}), identity({"schema": 1, "settings": settings})


def checkout_inputs(root):
    """The live checkout facts used by native builds, worktrees and provenance checks.

    Hash semantic index entries, not the index's mutable stat cache. Ignored files are absent,
    while nonignored untracked bytes participate just as built-from.sh's intent-to-add diff does.
    No Git or jj storage directory is copied or used as an opaque identity.
    """
    root = Path(root).resolve(strict=True)
    environment = dict(os.environ, GIT_OPTIONAL_LOCKS="0")

    def command(*arguments, optional=False):
        result = subprocess.run(
            arguments, cwd=root, env=environment, capture_output=True, check=False,
            timeout=COMMAND_TIMEOUT_SECONDS,
        )
        if result.returncode:
            if optional and result.returncode == 1:
                return None
            raise ValueError("could not read a required checkout fact: " + arguments[0])
        return result.stdout

    def digest(value):
        return hashlib.sha256(value).hexdigest()

    head = command("git", "rev-parse", "HEAD").strip().decode("ascii")
    untracked = {}
    for name in command("git", "ls-files", "--others", "--exclude-standard", "-z").split(b"\0"):
        if not name:
            continue
        path = root / os.fsdecode(name)
        if path.is_symlink():
            content_digest = digest(os.fsencode(os.readlink(path)))
            mode = "symlink"
        elif path.is_file():
            content_digest = file_digest(path)
            mode = "executable" if path.stat().st_mode & 0o111 else "file"
        else:
            raise ValueError("checkout contains an unsupported untracked entry")
        untracked[os.fsdecode(name)] = {"mode": mode, "bytes": content_digest}
    ref = command("git", "symbolic-ref", "-q", "HEAD", optional=True)
    facts = {
        "schema": 1,
        "head": head,
        "ref": os.fsdecode(ref.strip()) if ref is not None else None,
        "shallow": command("git", "rev-parse", "--is-shallow-repository").strip().decode("ascii"),
        "history": digest(command("git", "rev-list", "--parents", "HEAD")),
        "index": digest(command("git", "ls-files", "--stage", "-v", "-z")),
        "status": digest(command("git", "status", "--porcelain=v1", "--untracked-files=all", "-z")),
        "diff": digest(command("git", "diff", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--")),
        "untracked": untracked,
        "jj": None,
    }
    if (root / ".jj").is_dir() and shutil.which("jj"):
        # The first read takes the same real working-copy snapshot built-from.sh will read.
        current = command("jj", "-R", str(root), "log", "-r", "@", "--no-graph",
                          "-T", 'commit_id ++ "\\n" ++ parents.map(|p| p.commit_id()).join(" ") ++ "\\n" ++ if(empty, "", "yes")')
        facts["jj"] = {
            "current": digest(current),
            "diff": digest(command("jj", "-R", str(root), "diff", "--git")),
            "from_git_head": digest(command("jj", "-R", str(root), "diff", "--from", head, "--to", "@", "--name-only")),
        }
    return facts


def verify_checkout(root, expected):
    if not re.fullmatch(r"v1:sha256:[0-9a-f]{64}", expected or ""):
        raise ValueError("LEGION_CHECKOUT_STATE is missing or invalid; export runtime_inputs.py checkout before invoking Bazel")
    if identity(checkout_inputs(root)) != expected:
        raise ValueError("LEGION_CHECKOUT_STATE is stale; refresh it before invoking Bazel")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="kind", required=True)
    runner = commands.add_parser("runner", help="encode available native runner inputs")
    runner.add_argument(
        "--require", action="append", default=[],
        choices=(*RUNNER_TOOLS, "omp", "python", "libpq", "docker_daemon"),
        help="fail before exporting identities if this runner input is unavailable (repeatable)",
    )
    services = commands.add_parser("services", help="encode pinned service images and settings")
    services.add_argument("--services-json", default="{}")
    services.add_argument("--images-json", default="{}")
    services.add_argument("--settings-json", default="{}")
    services.add_argument("--docker-images-json", default="{}")
    checkout = commands.add_parser("checkout", help="encode the live checkout before invoking Bazel")
    checkout.add_argument("--root", default=".")
    checkout.add_argument("--verify", action="store_true", help="refuse a missing or stale inherited checkout identity")
    args = parser.parse_args(argv)
    try:
        if args.kind == "checkout":
            if args.verify:
                verify_checkout(args.root, os.environ.get("LEGION_CHECKOUT_STATE"))
            else:
                print("LEGION_CHECKOUT_STATE=" + identity(checkout_inputs(args.root)))
            return
        if args.kind == "runner":
            inputs = runner_inputs()
            available = {
                **inputs["tools"],
                **{name: inputs.get(name) for name in ("omp", "python", "docker_daemon")},
                "libpq": (inputs.get("python") or {}).get("libpq"),
            }
            missing = sorted({name for name in args.require if available.get(name) is None})
            if missing:
                parser.error("missing required runner inputs: " + ", ".join(missing))
            runner_identity = identity(inputs)
            images, settings = service_inputs({}, None)
            print("LEGION_RUNNER_TOOLS=" + runner_identity)
        else:
            def inspect(container_id):
                return json.loads(output(["docker", "inspect", "--type", "container", container_id]))[0]

            images, settings = service_inputs(
                json.loads(args.services_json or "{}") or {}, inspect,
                json.loads(args.images_json or "{}"), json.loads(args.settings_json or "{}"),
                json.loads(args.docker_images_json or "{}"),
            )
    except subprocess.TimeoutExpired:
        parser.error("runtime input inspection timed out")
    except subprocess.CalledProcessError:
        parser.error("could not inspect a required runtime input")
    except (ValueError, OSError) as error:
        parser.error(str(error))
    print("LEGION_SERVICE_IMAGES=" + images)
    print("LEGION_SERVICE_SETTINGS=" + settings)


if __name__ == "__main__":
    main()
