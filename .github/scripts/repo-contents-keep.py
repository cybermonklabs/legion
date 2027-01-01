#!/usr/bin/env python3
"""Cut a Bazel repo contents cache down to the repositories that gate the Go analysis.

Usage: repo-contents-keep.py <output base> <repo contents cache>

Bazel 8.9.0 keeps each repository whose rule says it is reproducible in the repo contents cache, as
<cache>/<predeclared inputs hash>/<UUID>/ with <UUID>.recorded_inputs beside it, and makes
<output base>/external/<canonical name> a symbolic link to that directory
(LocalRepoContentsCache.moveToCache). The analysis of each Go target waits for the Go modules
(gazelle's go_deps), for the tools gazelle builds to fetch them, and for the Zig C++ toolchain; in a
CI job that fetches them again they take about a minute before the first test action can start.

So this script keeps the entries that those repositories' links name and deletes every other entry,
the trash and the lock, which leaves a small cache that a CI job restores before Bazel starts. The
writer must stop the Bazel server first: a server holds the lock while a command runs.

The script writes a report to stdout and refuses, changing nothing, when an expected repository is
not a link into the cache: a cache without it would save a job nothing, and an empty enumeration is
not a small cache.
"""
import os
import re
import shutil
import sys
from pathlib import Path

RECORDED_INPUTS_SUFFIX = '.recorded_inputs'
# Canonical names under Bazel 8.9.0 with the module versions MODULE.bazel pins.
GO_MODULES = re.compile(r'gazelle\+\+go_deps\+.+')
REQUIRED = (
    'gazelle++non_module_deps+bazel_gazelle_go_repository_tools',
    'hermetic_cc_toolchain++toolchains+zig_config',
)


def wanted(name):
    return name in REQUIRED or GO_MODULES.fullmatch(name) is not None


def tree_bytes(path):
    total = 0
    for root, dirs, files in os.walk(path):
        for name in files + dirs:
            try:
                total += os.lstat(os.path.join(root, name)).st_size
            except FileNotFoundError:
                pass
    return total


def cache_entry(link, cache):
    """Return (hash, UUID) of the cache entry that the link names, or None."""
    if not link.is_symlink():
        return None
    target = Path(os.readlink(link))
    if not target.is_absolute():
        target = link.parent / target
    target = Path(os.path.normpath(target))
    try:
        relative = target.relative_to(cache)
    except ValueError:
        return None
    if len(relative.parts) != 2 or not target.is_dir():
        return None
    entry_hash, uuid = relative.parts
    if not (cache / entry_hash / (uuid + RECORDED_INPUTS_SUFFIX)).is_file():
        return None
    return entry_hash, uuid


def main(argv):
    if len(argv) != 3:
        print(__doc__.split('\n\n')[1], file=sys.stderr)
        return 2
    external = Path(argv[1]) / 'external'
    cache = Path(os.path.normpath(os.path.abspath(argv[2])))
    if not external.is_dir() or not cache.is_dir():
        print(f'repo-contents-keep: {external} or {cache} is not a directory', file=sys.stderr)
        return 1

    kept = {}
    not_cached = []
    for link in sorted(external.iterdir()):
        if not wanted(link.name):
            continue
        entry = cache_entry(link, cache)
        if entry is None:
            not_cached.append(link.name)
        else:
            kept[link.name] = entry
    go_modules = sorted(name for name in kept if GO_MODULES.fullmatch(name))
    missing = [name for name in REQUIRED if name not in kept]
    if missing or not go_modules:
        print('repo-contents-keep: refusing, changing nothing; not a link into the cache:',
              ', '.join(missing) or 'any go_deps repository', file=sys.stderr)
        return 1

    keep = {}
    for entry_hash, uuid in kept.values():
        keep.setdefault(entry_hash, set()).update({uuid, uuid + RECORDED_INPUTS_SUFFIX})
    removed = 0
    for child in sorted(cache.iterdir()):
        names = keep.get(child.name)
        if names is None or not child.is_dir() or child.is_symlink():
            removed += 1
            if child.is_dir() and not child.is_symlink():
                shutil.rmtree(child)
            else:
                child.unlink()
            continue
        for item in sorted(child.iterdir()):
            if item.name not in names:
                removed += 1
                if item.is_dir() and not item.is_symlink():
                    shutil.rmtree(item)
                else:
                    item.unlink()

    print(f'repo-contents-keep: kept {len(kept)} repositories ({len(go_modules)} go_deps, '
          f'{", ".join(REQUIRED)}) in {len(keep)} entries, {tree_bytes(cache)} bytes; '
          f'removed {removed} other top-level entries or items')
    if not_cached:
        print(f'repo-contents-keep: {len(not_cached)} matching repositories are not in the cache '
              f'(their rules are not reproducible): {", ".join(not_cached)}')
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
