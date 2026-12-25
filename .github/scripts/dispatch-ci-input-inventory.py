#!/usr/bin/env python3
"""Read the checked-in Dispatch recipes and verify their exact archive set without building them."""
from pathlib import Path
import re
import sys

ROOT = Path(__file__).resolve().parents[2]
PLATFORMS = ('linux-amd64', 'linux-arm64')


def releases():
    pins = {}
    for line in (ROOT / 'packages/envoy/scripts/dispatch-build-pins.txt').read_text().splitlines():
        if line and not line.startswith('#'):
            name, sep, value = line.partition('=')
            if not sep or not name or not value or name in pins:
                sys.exit('Invalid Dispatch build pins')
            pins[name] = value
    module = (ROOT / 'MODULE.bazel').read_text()
    seen = set()
    rows = []
    for release in re.findall(r'(?ms)^dispatch_release_sources\.release\((.*?)^\)', module):
        names = re.findall(r'(?m)^    name = "(dispatch_[a-z_]+)",$', release)
        direct = re.findall(r'(?m)^    commit = "([a-f0-9]{40})",$', release)
        indirect = re.findall(r'(?m)^    pin = "([A-Z_]+)",$', release)
        include = re.findall(r'(?m)^    include_pi_shared = (True|False),$', release)
        if len(names) != 1 or names[0] in seen or len(direct) + len(indirect) != 1 or len(include) > 1:
            sys.exit('Invalid Dispatch release declaration')
        commit = direct[0] if direct else pins.get(indirect[0], '')
        if not re.fullmatch('[a-f0-9]{40}', commit):
            sys.exit(f'{names[0]} does not name a full Dispatch commit')
        seen.add(names[0])
        rows.append((names[0], commit, 'with-pi-shared' if include == ['True'] else 'without-pi-shared'))
    if not rows:
        sys.exit('No pinned Dispatch releases in MODULE.bazel')
    return rows


def main(args):
    if args == ['rows']:
        for row in releases():
            print(*row, sep='\t')
    elif len(args) == 2 and args[0] == 'verify':
        assets = Path(args[1])
        expected = {f'{name}-{commit}-{platform}-{variant}.tar.zst'
                    for name, commit, variant in releases() for platform in PLATFORMS}
        found = {path.name: path for path in assets.iterdir()}
        if found.keys() != expected:
            sys.exit('Archive inventory does not match the pinned Dispatch releases on both platforms')
        for name in sorted(expected):
            path = found[name]
            if path.is_symlink() or not path.is_file() or not 0 < path.stat().st_size < 2**31:
                sys.exit(f'{name} is not a nonempty release archive below 2 GiB')
            print(name)
    else:
        sys.exit('usage: dispatch-ci-input-inventory.py rows | verify DIRECTORY')


if __name__ == '__main__':
    main(sys.argv[1:])
