#!/usr/bin/env python3
import argparse
import base64
import hashlib
import json
from pathlib import Path
import shutil
import struct

from payload import LABELS, load_jsonl, require


def check_build(output):
    records, errors = load_jsonl(output / 'build.json')
    row = {'success': False, 'errors': list(errors), 'target_completions': []}

    def check(condition, message):
        if not condition:
            row['errors'].append(message)

    try:
        code = int((output / 'build.exit').read_text().strip())
        row['command_exit'] = code
        check(code == 0, 'compile command failed: ' + str(code))
    except (OSError, ValueError) as exc:
        row['errors'].append(str(exc))
    check(bool(records) and records[-1].get('lastMessage') is True, 'build BEP has no terminal lastMessage')
    check(not any('aborted' in record for record in records), 'build BEP contains aborted evidence')
    starts = [record['started'] for record in records if 'started' in record]
    check(len(starts) == 1 and isinstance(starts[0], dict) and starts[0].get('command') == 'build', 'not one compile-only build')
    check(not any('testResult' in record or 'testSummary' in record for record in records),
          'compile preflight unexpectedly contains a native test result')
    finished = [record['finished'] for record in records if 'finished' in record]
    check(len(finished) == 1 and isinstance(finished[0], dict), 'build has no unique finished event')
    if len(finished) == 1 and isinstance(finished[0], dict):
        exit_code = finished[0].get('exitCode', {})
        check(isinstance(exit_code, dict) and finished[0].get('overallSuccess') is True and exit_code.get('name') == 'SUCCESS' and
              type(exit_code.get('code', 0)) is int and exit_code.get('code', 0) == 0,
              'BEP does not confirm successful build completion')
    completions = []
    for record in records:
        identifier = record.get('id', {})
        if not isinstance(identifier, dict):
            check(False, 'malformed build BEP id')
            continue
        identity = identifier.get('targetCompleted')
        if identity is None:
            continue
        if not isinstance(identity, dict):
            check(False, 'malformed target completion identity')
            continue
        if identity.get('aspect'):
            continue
        label = identity.get('label')
        completions.append(label)
        row['target_completions'].append({'identity': identity, 'completed': record.get('completed')})
        completed = record.get('completed')
        check(isinstance(completed, dict) and completed.get('success') is True, 'target build failed or aborted: ' + str(label))
    check(len(completions) == len(LABELS) and all(isinstance(label, str) for label in completions) and set(completions) == set(LABELS),
          'build completion labels differ from the exact four public targets')
    row['success'] = not row['errors']
    (output / 'build-gate.json').write_text(json.dumps(row, indent=2) + '\n')
    return row


def build_id_notes(path):
    with path.open('rb') as stream:
        size = path.stat().st_size
        header = stream.read(64)
        require(len(header) == 64 and header[:6] == b'\x7fELF\x02\x01', 'executable is not ELF64 little-endian')
        elf = struct.unpack('<16sHHIQQQIHHHHHH', header)
        require(elf[2] == 62 and elf[3] == 1 and elf[8] == 64, 'executable is not native ELF64 x86_64 version 1')
        require(elf[11] == 64 and 0 < elf[12] <= 65535 and 0 < elf[13] < elf[12], 'unsupported ELF section table')
        require(elf[6] + elf[11] * elf[12] <= size, 'ELF section table is truncated')
        stream.seek(elf[6])
        sections = [struct.unpack('<IIQQQQIIQQ', stream.read(64)) for _ in range(elf[12])]
        strings_section = sections[elf[13]]
        require(strings_section[4] + strings_section[5] <= size and strings_section[5] <= 16 * 1024 * 1024,
                'ELF section names are invalid or truncated')
        stream.seek(strings_section[4])
        strings = stream.read(strings_section[5])
        notes = {}
        for section in sections:
            require(section[0] < len(strings), 'ELF section name is outside the string table')
            name = strings[section[0]:].split(b'\x00', 1)[0].decode('ascii', errors='replace')
            if name not in ('.note.go.buildid', '.note.gnu.build-id'):
                continue
            require(name not in notes and section[1] == 7 and 0 < section[5] <= 1024 * 1024 and
                    section[4] + section[5] <= size, 'invalid build-ID note section: ' + name)
            stream.seek(section[4])
            data = stream.read(section[5])
            require(len(data) >= 12, 'truncated build-ID note: ' + name)
            name_size, descriptor_size, kind = struct.unpack('<III', data[:12])
            descriptor_offset = 12 + ((name_size + 3) & ~3)
            require(name_size > 0 and descriptor_size > 0 and descriptor_offset + descriptor_size <= len(data),
                    'empty or truncated build-ID descriptor: ' + name)
            owner = data[12:12 + name_size].rstrip(b'\x00')
            require((owner, kind) == ((b'Go', 4) if name == '.note.go.buildid' else (b'GNU', 3)),
                    'build-ID note owner/type differs: ' + name)
            notes[name] = data
        require(bool(notes), 'actual executable has no nonempty Go or GNU ELF build-ID note')
        return notes


def identify(output, execution_root, files):
    destination = output / 'preflight'
    destination.mkdir(parents=True, exist_ok=True)
    row = {'success': False, 'errors': [], 'build_id_notes': {}, 'executable_invoked': False}
    try:
        candidates = [line.strip() for line in files.read_text().splitlines() if line.strip()]
        require(len(candidates) == 1, 'configured common inner target must produce exactly one output')
        relative = Path(candidates[0])
        require(not relative.is_absolute() and '..' not in relative.parts, 'cquery output is not an execution-root-relative file')
        source = execution_root / relative
        require(source.is_file() and source.stat().st_size > 0, 'configured common inner executable is missing or empty')
        executable = destination / 'executable'
        shutil.copy2(source, executable)
        with executable.open('rb') as stream:
            digest = hashlib.file_digest(stream, 'sha256').hexdigest()
        row.update(configured_output=str(relative), execution_root=str(execution_root),
                   bytes=executable.stat().st_size, sha256=digest, retained_executable='preflight/executable')
        for name, data in build_id_notes(executable).items():
            (destination / name.lstrip('.')).write_bytes(data)
            row['build_id_notes'][name] = base64.b64encode(data).decode('ascii')
    except (OSError, ValueError, TypeError, IndexError, struct.error) as exc:
        row['errors'].append(str(exc))
    row['success'] = not row['errors']
    (output / 'executable-identity.json').write_text(json.dumps(row, indent=2) + '\n')
    return row


def same_executable(root, execution_root, files):
    row = {'success': False, 'errors': []}
    try:
        first = json.loads((root.parent / 'executable-identity.json').read_text())
        names = [line.strip() for line in files.read_text().splitlines() if line.strip()]
        require(names == [first['configured_output']], 'this arm configures another inner executable path')
        with (execution_root / names[0]).open('rb') as stream:
            row['sha256'] = hashlib.file_digest(stream, 'sha256').hexdigest()
        require(row['sha256'] == first['sha256'], 'this arm ran another inner executable')
    except (OSError, ValueError, KeyError, TypeError) as exc:
        row['errors'].append(str(exc))
    row['success'] = not row['errors']
    (root / 'same-executable.json').write_text(json.dumps(row, indent=2) + '\n')
    return row


def main():
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest='command', required=True)
    commands.add_parser('check-build').add_argument('output', type=Path)
    for name in ('identify', 'same-executable'):
        identity = commands.add_parser(name)
        identity.add_argument('output', type=Path)
        identity.add_argument('execution_root', type=Path)
        identity.add_argument('files', type=Path)
    args = parser.parse_args()
    row = check_build(args.output) if args.command == 'check-build' else {'identify': identify, 'same-executable': same_executable}[args.command](args.output, args.execution_root, args.files)
    print(json.dumps(row, indent=2))
    raise SystemExit(0 if row['success'] else 2)


if __name__ == '__main__':
    main()
