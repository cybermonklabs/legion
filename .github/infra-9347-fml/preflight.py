"""Preflight of a packed run's staged inputs, without Bazel or a sign-in.

  preflight.py INPUTS_DIR SCRATCH_DIR --signin BUILD_SERVICE_SH

1. measure.py's DRIVER_PINS against the staged files in INPUTS_DIR.
2. packed-reader.py's remote_config on the options that the tested commit's sign-in prints. The options come from
   the `printf '%s\\n' --config=remote ...` command in sign_in() of BUILD_SERVICE_SH (that commit's
   .github/scripts/build-service.sh), with each shell variable replaced by a well-formed stand-in, so a new option
   CI adds reaches this check the way it reaches the real run.
Exits 1 on any mismatch or refusal, and 2 (UNKNOWN) when it cannot find the sign-in's options.
"""
import argparse
import hashlib
import re
import runpy
import shlex
import sys
from pathlib import Path

STAND_INS = {
    'endpoint': 'grpcs://example.invalid:443',
    'dir': '/x/build-service',
    'host': 'example.invalid',
    'image': 'docker://example.invalid/worker@sha256:' + '0' * 64,
}


def signin_options(script):
    text = Path(script).read_text()
    body = re.search(r'^sign_in\(\) \{\n(.*?)^\}', text, re.S | re.M)
    if not body:
        return None
    lines, command = body.group(1).splitlines(), None
    for i, line in enumerate(lines):
        if re.match(r"\s*printf '%s\\n' --config=remote\b", line):
            command = []
            for part in lines[i:]:
                command.append(part.rstrip().removesuffix('\\'))
                if not part.rstrip().endswith('\\'):
                    break
            break
    if command is None:
        return None
    words = shlex.split(' '.join(command))[2:]
    unknown = set()

    def expand(word):
        def one(match):
            name = match.group(1) or match.group(2)
            if name not in STAND_INS:
                unknown.add(name)
                return ''
            return STAND_INS[name]
        return re.sub(r'\$\{(\w+)\}|\$(\w+)', one, word)

    options = [expand(word) for word in words]
    if unknown:
        sys.exit(f'UNKNOWN: the sign-in uses variables with no stand-in: {sorted(unknown)}')
    return options


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('inputs', type=Path)
    parser.add_argument('scratch', type=Path)
    parser.add_argument('--signin', type=Path, required=True)
    args = parser.parse_args()
    bad = 0
    measure = runpy.run_path(str(args.inputs / 'measure.py'), run_name='preflight')
    for name, digest in measure['DRIVER_PINS'].items():
        got = hashlib.sha256((args.inputs / name).read_bytes()).hexdigest()
        print(f'{name}: pinned {digest}, staged {got}: {"match" if got == digest else "MISMATCH"}')
        bad += got != digest
    options = signin_options(args.signin)
    if not options:
        print(f'UNKNOWN: no sign-in options found in {args.signin}')
        sys.exit(2)
    print(f'sign-in prints {len(options)} options: {[o.split("=", 1)[0] for o in options]}')
    reader = runpy.run_path(str(args.inputs / 'packed-reader.py'))
    flags = args.scratch / 'flags'
    flags.write_text('\n'.join(options) + '\n')
    try:
        reader['remote_config'](flags)
        print('remote_config: accepted')
    except ValueError as error:
        print(f'remote_config: refused: {error}')
        bad += 1
    sys.exit(1 if bad else 0)


if __name__ == '__main__':
    main()
