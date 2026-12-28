#!/usr/bin/env python3
import argparse
import re
import tarfile
from pathlib import Path

import command_worker_canary as canary


def check_producer(args):
    seeded = canary.read_seeded_receipt(args.receipt_path, args.receipt_sha256)
    with canary.sealed_input(args.checked_output_receipt, canary.RECEIPT_LIMIT,
                             args.checked_output_sha256, 'checked output receipt checksum does not match') as source:
        checked = canary.json_object(source.read())
    origin = re.fullmatch(canary.OBJECT, seeded['object'])
    object_parts = origin['object'].split('/')
    expected = {
        'v': 1,
        'job': 'seed-0',
        'run_id': object_parts[2],
        'attempt': object_parts[4],
        'bucket': origin['bucket'],
        'object': origin['object'],
        'job_name': seeded['job'],
        'pod_name': seeded['pod'],
        'pod_uid': seeded['pod_uid'],
        'generation': seeded['generation'],
        'sha256': seeded['sha256'],
    }
    canary.require(all(checked.get(field) == value for field, value in expected.items()),
                   'checked output receipt does not identify the approved seed archive')
    canary.require(canary.matches(r'[0-9a-f]{40}', checked.get('workflow_sha'))
                   and isinstance(checked.get('repository'), str) and '/' in checked['repository']
                   and canary.matches(r'[1-9][0-9]*', checked.get('size')),
                   'checked output receipt is missing producer provenance')
    return int(checked['size'])


def main():
    parser = argparse.ArgumentParser(description='Check the disposable preview image inputs without network access.')
    commands = parser.add_subparsers(dest='command', required=True)
    common = argparse.ArgumentParser(add_help=False)
    common.add_argument('--receipt', dest='receipt_path', type=Path, required=True)
    common.add_argument('--receipt-sha256', required=True)
    common.add_argument('--checked-output-receipt', type=Path, required=True)
    common.add_argument('--checked-output-sha256', required=True)
    commands.add_parser('archive-url', parents=[common])
    for name in ('prepare', 'verify-oci'):
        command = commands.add_parser(name, parents=[common])
        command.add_argument('--archive', type=Path, required=True)
        command.add_argument('--probe-sha256', required=True)
        command.add_argument('--client-sha256', required=True)
        if name == 'prepare':
            command.add_argument('--context', type=Path, required=True)
            command.add_argument('--archive-generation', required=True)
            for role in ('probe', 'client'):
                command.add_argument(f'--{role}', type=Path, required=True)
                command.add_argument(f'--{role}-revision', required=True)
        else:
            for argument in ('image', 'base-reference', 'base-manifest'):
                command.add_argument(f'--{argument}', type=Path, required=True)
    args = parser.parse_args()
    try:
        size = check_producer(args)
        receipt = dict(receipt_path=args.receipt_path, receipt_sha256=args.receipt_sha256)
        if args.command == 'archive-url':
            print(canary.archive_url(args.receipt_path, args.receipt_sha256))
            return
        canary.require(args.archive.stat().st_size == size, 'archive size does not match the checked output receipt')
        checksums = dict(probe_sha256=args.probe_sha256, client_sha256=args.client_sha256)
        if args.command == 'prepare':
            canary.prepare_build_context(args.context, **receipt, **checksums, archive=args.archive,
                                         archive_generation=args.archive_generation, probe=args.probe, client=args.client,
                                         probe_revision=args.probe_revision, client_revision=args.client_revision)
        else:
            print(canary.verify_oci_archive(args.image, **receipt, **checksums, runtime_archive=args.archive,
                                            base_reference=args.base_reference, base_manifest=args.base_manifest))
    except (OSError, ValueError, tarfile.TarError) as error:
        parser.exit(1, f'Dispatch canary input refused: {error}\n')


if __name__ == '__main__':
    main()
