import json
import sys
import tarfile
from pathlib import Path, PurePosixPath


def check_layer(stream, expected):
    seen = set()
    directories = set()
    with tarfile.open(fileobj=stream, mode="r|*") as layer:
        for member in layer:
            name = member.name.removeprefix("./")
            if member.isdir() and name == ".":
                continue
            path = PurePosixPath(name)
            if str(path) != name or path.is_absolute() or ".." in path.parts or path.name.startswith(".wh."):
                raise ValueError(f"invalid layer path: {member.name}")
            if name in seen or name in directories:
                raise ValueError(f"duplicate layer path: {name}")
            if member.uid != 0 or member.gid != 0 or (not member.issym() and member.mode & 0o6022):
                raise ValueError(f"unsafe ownership or mode: {name}")
            if name == "usr/local/bin/bunx":
                if not member.issym() or member.linkname != "bun":
                    raise ValueError(f"{name} must link to bun")
            elif (
                name.startswith(("opt/legion/bin/", "opt/legion/codex/bin/", "usr/local/bin/"))
                or name in {
                    "opt/omp/bin/omp",
                    "opt/legion/claude-envoy/bin/dispatch",
                    "opt/legion/pi-dispatch/bin/dispatch",
                    "opt/legion/pi-envoy/bin/dispatch",
                    "opt/legion/codex-envoy/bin/dispatch",
                }
            ) and not member.isdir() and (not member.isreg() or member.mode & 0o111 != 0o111):
                raise ValueError(f"not executable: {name}")
            if member.isdir():
                directories.add(name)
            elif member.isreg() or member.issym():
                seen.add(name)
            else:
                raise ValueError(f"unexpected layer entry type: {name}")
    parents = {str(parent) for name in expected for parent in PurePosixPath(name).parents}
    missing = sorted(expected - seen)
    unexpected = sorted((seen - expected) | (directories - parents))
    if missing or unexpected:
        raise ValueError(f"missing: {missing}; unexpected: {unexpected}")
    return sorted(seen)


def check_archive(path, expected):
    def blob(descriptor):
        algorithm, digest = descriptor["digest"].split(":", 1)
        if algorithm != "sha256" or len(digest) != 64 or not all(c in "0123456789abcdef" for c in digest):
            raise ValueError(f"invalid OCI blob digest: {descriptor['digest']}")
        return archive.extractfile(f"./blobs/sha256/{digest}")

    with tarfile.open(path, "r:") as archive:
        index, = json.load(archive.extractfile("./index.json"))["manifests"]
        image, = json.load(blob(index))["manifests"]
        manifest = json.load(blob(image))
        config = json.load(blob(manifest["config"]))
        if (config["os"], config["architecture"]) != ("linux", "amd64"):
            raise ValueError("expected one linux/amd64 image")
        layer, = manifest["layers"]
        members = check_layer(blob(layer), expected)
    return index["digest"], layer["size"], members


def main():
    archive, generated, output = map(Path, sys.argv[1:])
    fixed = set(Path(__file__).with_name("inventory.txt").read_text().splitlines())
    built = set(generated.read_text().splitlines())
    digest, size, paths = check_archive(archive, fixed | built)
    output.write_text("".join(f"/{path}\n" for path in paths))
    print(f"{digest}: {len(paths)} files and links, {size} compressed layer bytes")


if __name__ == "__main__":
    main()
