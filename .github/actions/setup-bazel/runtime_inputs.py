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
import shutil
import subprocess


RUNNER_TOOLS = (
    "ar", "as", "bash", "cc", "chmod", "cp", "curl", "dirname", "docker",
    "find", "flock", "gcc", "git", "grep", "jq", "ld", "ln", "mkdir", "mktemp", "mv",
    "pgrep", "pkg-config", "python3", "readlink", "rm", "sed", "seq", "sh",
    "sha256sum", "sort", "strace", "tar", "uname", "unzip", "xargs",
)


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=True).encode()


def identity(value):
    return "v1:sha256:" + hashlib.sha256(canonical(value)).hexdigest()


@functools.cache
def file_digest(path):
    with open(path, "rb") as source:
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
    return subprocess.check_output(args, text=True, stderr=subprocess.PIPE).strip()


@functools.cache
def resolved_libraries(program):
    """Resolve the loader's actual paths, not a package version or an ldd banner."""
    with open(program, "rb") as source:
        if source.read(4) != b"\x7fELF":
            return {}
    result = subprocess.run(["ldd", str(program)], text=True, capture_output=True, check=False)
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


def compiler_inputs(gcc):
    """Resolve only the compiler's named runtime helpers and support objects."""
    if not gcc:
        return None
    inputs = {}
    for option, names in (
        ("-print-prog-name=", ("cc1", "collect2", "lto-wrapper", "lto1")),
        ("-print-file-name=", (
            "crtbegin.o", "crtbeginS.o", "crtend.o", "crtendS.o",
            "libgcc.a", "libgcc_s.so.1", "liblto_plugin.so", "specs",
        )),
    ):
        for name in names:
            found = output([gcc, option + name])
            path = Path(found)
            if not path.is_absolute():
                path = Path(shutil.which(found) or found)
            inputs[name] = executable_inputs(path) if path.is_file() else None
    return inputs


def runner_inputs():
    tools = {}
    for name in RUNNER_TOOLS:
        found = shutil.which(name)
        tools[name] = None if found is None else executable_inputs(Path(found))
    git = shutil.which("git")
    helpers = tree_bytes(output([git, "--exec-path"])) if git else None
    templates = tree_bytes(os.environ.get("GIT_TEMPLATE_DIR", "/usr/share/git-core/templates"))
    return {
        "schema": 1,
        "machine": platform.machine(),
        "tools": tools,
        "git_helpers": helpers,
        "git_templates": templates,
        "compiler": compiler_inputs(shutil.which("gcc")),
    }


def service_inputs(services, inspect, extra_images=None, extra_settings=None):
    images = dict(extra_images or {})
    settings = dict(extra_settings or {})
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


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("kind", choices=("runner", "services"))
    parser.add_argument("--services-json", default="{}")
    parser.add_argument("--images-json", default="{}")
    parser.add_argument("--settings-json", default="{}")
    args = parser.parse_args()
    if args.kind == "runner":
        print("LEGION_RUNNER_TOOLS=" + identity(runner_inputs()))
        images, settings = service_inputs({}, None)
    else:
        def inspect(container_id):
            return json.loads(output(["docker", "inspect", "--type", "container", container_id]))[0]

        images, settings = service_inputs(
            json.loads(args.services_json or "{}") or {}, inspect,
            json.loads(args.images_json or "{}"), json.loads(args.settings_json or "{}"),
        )
    print("LEGION_SERVICE_IMAGES=" + images)
    print("LEGION_SERVICE_SETTINGS=" + settings)


if __name__ == "__main__":
    main()
