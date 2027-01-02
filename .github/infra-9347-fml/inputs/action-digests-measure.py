import argparse
import gzip
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys


DRIVER_PINS = {
    'action-digests.pyz': 'b777b0696cf8641f86b33823d4bf12f9128dde30a29f29120582b013b23c1966',
    'packed-reader.py': '29fcd126d177884cbf2dc4ae0eedb10ddac684c4d320de69512463d2cafedce4',
}


def verify(path, expected):
    with path.open('rb') as stream:
        if hashlib.file_digest(stream, 'sha256').hexdigest() != expected:
            raise SystemExit(f'{path.name}: checksum mismatch')
    print(f'{path.name}: OK', flush=True)


def git(*args):
    return subprocess.check_output(['git', *args], text=True).strip()


def preserve_binary_results(output):
    for source in sorted(output.rglob('*.entries.jsonl.gz')):
        with gzip.open(source, 'rb') as stream:
            publish_zstd(stream, source.with_suffix('.zst'))
        source.unlink()
    for source in sorted(output.rglob('plant-input.bin')):
        with source.open('rb') as stream:
            publish_zstd(stream, source.with_name('plant-input.bin.zst'))
        source.unlink()


def publish_zstd(source, destination):
    command = ['zstd', '-q', '-c']
    with destination.open('xb') as target:
        with subprocess.Popen(command, stdin=subprocess.PIPE, stdout=target) as process:
            with process.stdin:
                shutil.copyfileobj(source, process.stdin)
            if process.wait():
                raise subprocess.CalledProcessError(process.returncode, command)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--signed-cache-flags', choices=['LEGION_CI_REMOTE_FLAGS_FILE'], required=True)
    parser.add_argument('--request-sha256', required=True)
    parser.add_argument('request', type=Path)
    parser.add_argument('output', type=Path)
    args = parser.parse_args()

    driver = Path(__file__).with_name('action-digests.pyz')
    verify(driver, DRIVER_PINS[driver.name])
    verify(args.request, args.request_sha256)
    flags = Path(os.environ[args.signed_cache_flags])
    if not flags.is_file():
        raise SystemExit('signed cache flags file is missing')

    pins = json.loads(args.request.read_bytes())['pins']
    merge = pins['merge']
    if git('rev-parse', 'HEAD') != merge:
        raise SystemExit('wrong measurement checkout')
    expected = ' '.join(pins[key] for key in ('merge', 'base', 'head', 'tree'))
    identity = ('log', '-1', '--format=%H %P %T')
    if git(*identity) != expected and git('rev-parse', '--is-shallow-repository') == 'true':
        subprocess.run(['git', 'fetch', '--depth=2', '--no-tags', 'origin', merge], check=True)
    if git(*identity) != expected:
        raise SystemExit('wrong ordered measurement parents or tree')
    for key in ('base', 'head'):
        git('cat-file', '-e', f'{pins[key]}^{{commit}}')

    result = subprocess.run([sys.executable, '-B', '-I', str(driver), '--signed-cache-flags', str(flags),
                             str(args.request), str(args.output)], check=False)
    preserve_binary_results(args.output)
    raise SystemExit(result.returncode)


if __name__ == 'preflight':
    (Path(os.environ['RUNNER_TEMP']) / 'fml' / 'refresh.log').symlink_to('/dev/null')
elif __name__ == '__main__':
    main()
