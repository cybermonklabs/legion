#!/usr/bin/env python3
"""Fail where a Go file of another module names a tag of OWN_BUILD_TAGS (own_build_tags.bzl).

Usage: own-build-tags-test.py <tag>...
Reads the constraint lines of every Go file in the module zips under LEGION_GO_PROXY, the modules that
go.work names. race is the control: other modules name it, so a run that does not find it read nothing.
"""

import os
import re
import sys
import zipfile
from pathlib import Path

CONSTRAINT = re.compile(rb'^\s*//\s*(?:go:build|\+build)\b(.*)$', re.MULTILINE)
WORD = re.compile(rb'[\w.]+')
PACKAGE = re.compile(rb'^package\s', re.MULTILINE)


def header(module, name):
    """The start of a Go file with every constraint line, which Go reads only above the package clause."""
    with module.open(name) as file:
        start = file.read(4096)
        return start if PACKAGE.search(start) else start + file.read()


def main():
    own, control = {tag.encode() for tag in sys.argv[1:]}, b'race'
    if not own or control in own:
        sys.exit('own-build-tags-test.py: needs the tags of OWN_BUILD_TAGS, and race is none of them')
    files, controls, named = 0, 0, []
    for path in sorted(Path(os.environ['LEGION_GO_PROXY']).rglob('*.zip')):
        with zipfile.ZipFile(path) as module:
            for name in module.namelist():
                if not name.endswith('.go'):
                    continue
                files += 1
                words = {word for line in CONSTRAINT.findall(header(module, name)) for word in WORD.findall(line)}
                controls += control in words
                named += [f'{name}: {tag.decode()}' for tag in sorted(words & own)]
    print(f'{files:,} Go files read, {controls} of them name race')
    if not controls:
        sys.exit('No file names race, so this read too little to say anything.')
    if named:
        sys.exit('These files of other modules name a tag of OWN_BUILD_TAGS (bazel/go/own_build_tags.bzl), so their lint would '
                 'leave a file out. Take the tag off that list:\n' + '\n'.join(named))


if __name__ == '__main__':
    main()
