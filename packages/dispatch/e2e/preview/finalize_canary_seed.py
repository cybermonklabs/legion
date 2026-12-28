"""Check a staged Dispatch canary runtime before the route sealer archives it."""

import argparse
import hashlib
import os
from pathlib import Path
import stat
import subprocess
import tarfile
import tempfile

from command_worker_canary import (
    CHUNK, HashingReader, LINKS, MANIFEST, METADATA_LIMIT, OVERLAY, OVERLAY_LIMIT,
    RUNTIME_EXECUTABLES, RUNTIME_EXTERNAL_ROOTS, RUNTIME_ROOT, archive_path, inspect_overlay,
    json_object, matches, metadata, regular_input, require, resolve_path, runtime_location, verify_elf,
)

SOURCE_INPUTS = {
    '.bun-version', 'packages/daemon/docker/worker.Dockerfile', 'packages/envoy/cmd/dispatch/main.go',
    'packages/envoy/cmd/going-eval/main.go', 'packages/envoy/going/eval/seed.json',
    'packages/envoy/going/eval/tasks.json', 'packages/envoy/going/eval/labels.json',
}


def source_tree(checkout, expected_head):
    require(matches(r'[0-9a-f]{40}', expected_head), 'expected a full source commit ID')

    def git(*args):
        return subprocess.check_output(
            ['git', '--no-replace-objects', '-C', checkout, *args],
            env={**os.environ, 'GIT_NO_LAZY_FETCH': '1'},
        )

    require(git('rev-parse', '--show-toplevel').rstrip(b'\n') == os.fsencode(checkout),
            'expected the source checkout root')
    require(git('rev-parse', '--verify', 'HEAD').strip().decode() == expected_head,
            'source HEAD does not match the expected commit')
    tracked = {}
    for record in git('ls-tree', '-rz', '--full-tree', expected_head).split(b'\0')[:-1]:
        info, name = record.split(b'\t', 1)
        mode, kind, oid = info.decode().split()
        name = name.decode()
        require(kind == 'blob' and mode in ('100644', '100755', '120000'), f'unsupported source entry: {name}')
        tracked[name] = (mode, oid)
    require(all(tracked.get(name, ('',))[0] in ('100644', '100755') for name in SOURCE_INPUTS),
            'required Dispatch source files are missing from the expected commit')
    require(not tracked.keys() & (RUNTIME_EXECUTABLES | {OVERLAY, LINKS, MANIFEST}),
            'expected source commit tracks a generated runtime file')
    return tracked


def check_source(name, expected, mode, blob):
    require(expected is None or expected == (mode, blob.hexdigest()), f'staged source differs: {name}')


def git_blob(size):
    return hashlib.sha1(f'blob {size}\0'.encode())


def finalize(runtime, checkout, expected_head):
    require(not runtime.is_symlink(), 'runtime directory must not be a symlink')
    runtime = runtime.resolve(strict=True)
    checkout = checkout.resolve(strict=True)
    require(runtime.is_dir() and runtime.name == 'runtime', "expected the staged directory named 'runtime'")
    require(not checkout.is_relative_to(runtime), 'source checkout must be outside the staged runtime')
    manifest = runtime / MANIFEST
    require(not os.path.lexists(manifest), 'runtime already has a content manifest')
    tracked = source_tree(checkout, expected_head)
    checksums, links, linked = {}, {}, set()
    declared_links = None

    # Like the recipe closure, walk without following directory symlinks. The sealer
    # visits entries in name order and encodes repeat inodes as tar hard links.
    def visit(path):
        nonlocal declared_links
        info = path.lstat()
        mode = info.st_mode
        directory = stat.S_ISDIR(mode)
        # The preserving sealer clears setgid in directory headers only.
        require(not mode & (stat.S_ISUID if directory else stat.S_ISUID | stat.S_ISGID),
                f'unsafe runtime mode: {path}')
        if path != runtime:
            name = path.relative_to(runtime).as_posix()
            relative = archive_path(name)
            require('.git' not in relative.parts and name.splitlines() == [name], f'unsafe runtime path: {name}')
            expected = tracked.pop(name, None)
            if stat.S_ISLNK(mode):
                target = os.readlink(path)
                data = os.fsencode(target)
                blob = git_blob(len(data))
                blob.update(data)
                check_source(name, expected, '120000', blob)
                links[RUNTIME_ROOT / relative] = target
                return
            if not directory:
                require(stat.S_ISREG(mode), f'unsupported runtime member: {name}')
                if info.st_nlink > 1:
                    inode = (info.st_dev, info.st_ino)
                    require(inode not in linked or name not in RUNTIME_EXECUTABLES | {OVERLAY, LINKS},
                            f'required runtime file would be archived as a hard link: {name}')
                    linked.add(inode)
                with regular_input(path) as stream:
                    reader = HashingReader(stream)
                    if name in RUNTIME_EXECUTABLES:
                        require(mode & 0o111, f'non-executable runtime binary: {name}')
                        verify_elf(reader.read(64), name)
                    elif name == OVERLAY:
                        require(info.st_size <= OVERLAY_LIMIT, 'system overlay size limit exceeded')
                        inspect_overlay(reader)
                    elif name == LINKS:
                        declared_links = json_object(metadata(reader, info.st_size))
                    if expected is not None:
                        blob = git_blob(info.st_size)
                        while block := reader.read(CHUNK):
                            blob.update(block)
                        check_source(name, expected, '100755' if mode & stat.S_IXUSR else '100644', blob)
                    checksums[name] = reader.finish()
                return
            require(expected is None, f'staged source differs: {name}')
        for child in sorted(path.iterdir(), key=lambda entry: entry.name):
            visit(child)

    visit(runtime)
    require(not tracked, f'staged source is missing: {min(tracked, default="")}')
    required = RUNTIME_EXECUTABLES | {OVERLAY, LINKS}
    require(required <= checksums.keys(), f'missing runtime files: {sorted(required - checksums.keys())}')
    # The recipe requires targets to exist on the builder. Also validate the same
    # text under /work/runtime, where the archive reader and image will resolve it.
    for path in links:
        name = path.relative_to(RUNTIME_ROOT)
        try:
            destination = resolve_path(path, links, permitted=runtime_location)
            actual = (runtime / name).resolve(strict=True)
            if destination.is_relative_to(RUNTIME_ROOT):
                require(actual == runtime / destination.relative_to(RUNTIME_ROOT),
                        'target resolves differently in the staged runtime')
            else:
                require(destination.parts and destination.parts[0] in RUNTIME_EXTERNAL_ROOTS
                        and not actual.is_relative_to(runtime) and len(actual.parts) > 2
                        and actual.parts[1] in RUNTIME_EXTERNAL_ROOTS, 'target escapes permitted system paths')
        except (OSError, RuntimeError, ValueError) as error:
            raise ValueError(f'unsafe runtime link {name}: {error}') from error
    require(declared_links == {str(path.relative_to(RUNTIME_ROOT)): target for path, target in links.items()},
            'runtime link manifest does not match staged links')

    # Publish only after validation; never replace an existing manifest or leave a partial one.
    with tempfile.NamedTemporaryFile(dir=manifest.parent) as temp:
        size = 0
        for name, checksum in sorted(checksums.items()):
            line = f'{checksum}  ./{name}\n'.encode()
            size += len(line)
            require(size <= METADATA_LIMIT, 'content manifest size limit exceeded')
            temp.write(line)
        temp.flush()
        os.link(temp.name, manifest)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('runtime', type=Path)
    parser.add_argument('source_checkout', type=Path)
    parser.add_argument('expected_head')
    args = parser.parse_args()
    try:
        finalize(args.runtime, args.source_checkout, args.expected_head)
    except (OSError, subprocess.CalledProcessError, tarfile.TarError, ValueError) as error:
        parser.exit(1, f'Dispatch canary seed refused: {error}\n')


if __name__ == '__main__':
    main()
