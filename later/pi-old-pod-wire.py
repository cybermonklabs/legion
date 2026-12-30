from pathlib import Path
import shutil
import sys


def install(library):
    library = Path(library).resolve()
    source = Path(__file__).resolve().parent
    documentation_source = source / 'pi-old-pod-fence.md'
    if not documentation_source.is_file():
        documentation_source = library.parent / 'docs/lib/pi-old-pod-fence.md'
    required = {
        'host-records-pi-rows.ts': ['export function saysItMayBeARepeat(', 'export function piRecords('],
        'host-records-relay-wire.ts': ['settled(session:', 'async replay(', 'static async open('],
        'host-records-runtime.ts': ['export function bounded<', 'export function cleanEnvironment(', 'export class Process'],
        'host-records-pi-install.sh': ['OMP_SHA256', 'pack-plugin.sh', 'pi-rig.json'],
        'host-records-stack.sh': [
            'HOST_RECORDS_PREBUILT_DIR', 'HOST_RECORDS_ADVERTISE_HOST',
            'start_held nats_forward', 'start_held listener_forward', 'start_held dispatch_forward',
            '--host "$advertise" -- socat ACCEPT-FD:3,fork',
        ],
    }
    for name, needles in required.items():
        path = library / name
        if not path.is_file():
            raise SystemExit(f'pi-old-pod-wire: required qualified helper is absent: {path}')
        text = path.read_text()
        missing = [needle for needle in needles if needle not in text]
        if missing:
            raise SystemExit(f'pi-old-pod-wire: {name} has drifted: missing {missing}')
    names = ['host-records-pi-old-pod-stage.ts', 'host-records-pi-old-pod-controller.ts',
             'pi-old-pod-fence.sh', 'pi-old-pod-fence.Dockerfile', 'pi-old-pod-wire.py']
    for name in names:
        origin, target = source / name, library / name
        if origin.resolve() != target.resolve():
            shutil.copy2(origin, target)
    documentation = library.parent / 'docs/lib/pi-old-pod-fence.md'
    documentation.parent.mkdir(parents=True, exist_ok=True)
    if documentation_source.resolve() != documentation.resolve():
        shutil.copy2(documentation_source, documentation)
    print('Pi whole-container proof sources copied; existing driver/product helpers unchanged. Required standalone selectors: candidate reclaims-control')


if __name__ == '__main__':
    if len(sys.argv) != 2:
        raise SystemExit('usage: python3 pi-old-pod-wire.py QUALIFIED_TREE/scripts/e2e/lib')
    install(sys.argv[1])
