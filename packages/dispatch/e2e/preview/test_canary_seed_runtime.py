import hashlib
import json
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile
import unittest

from command_worker_canary import verify_runtime_archive


ENTRY = Path(__file__).resolve().with_name('build-canary-seed.sh')
# Minimal headers for the portable reader, not executable stand-ins for a native build.
ELF = b'\x7fELF\x02\x01\x01' + bytes(11) + b'\x3e\x00' + bytes(44)


class CanarySeedRuntimeTest(unittest.TestCase):
    def test_finalize_checks_and_preserves_runtime_for_the_route_sealer(self):
        with tempfile.TemporaryDirectory() as directory:
            run = Path(directory)
            output = run / 'seed-output'
            runtime = output / 'runtime'
            overlay = runtime / '.preview/system.tar'
            manifest = runtime / '.preview/contents.sha256'
            source = b'fixture Legion source\n'
            dependency = b'fixture installed workspace dependency\n'
            store = 'node_modules/.bun/fixture@1/node_modules/fixture/index.js'
            source_inputs = {
                '.bun-version': b'1.3.14\n',
                'packages/daemon/docker/worker.Dockerfile': b'ARG NODE_VERSION=24.13.0\n',
                'packages/envoy/cmd/dispatch/main.go': source,
                'packages/envoy/cmd/going-eval/main.go': b'fixture loader source\n',
                'packages/envoy/going/eval/seed.json': b'fixture synthetic data\n',
                'packages/envoy/going/eval/tasks.json': b'fixture synthetic tasks\n',
                'packages/envoy/going/eval/labels.json': b'fixture synthetic labels\n',
            }
            checkout = run / 'source'
            checkout.mkdir()
            env = {'PATH': os.defpath, 'HOME': str(run), 'GIT_CONFIG_NOSYSTEM': '1'}

            def git(*args):
                return subprocess.check_output(['git', *args], cwd=checkout, env=env, text=True).strip()

            git('init', '-q', '--object-format=sha1')
            for name, data in source_inputs.items():
                path = checkout / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(data)
            git('add', '--', *source_inputs)
            git('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.test',
                'commit', '-qm', 'Synthetic source', '--no-gpg-sign')
            head = git('rev-parse', 'HEAD')
            links = {
                '.preview/home/.bun/bin/bunx': 'bun',
                'node_modules/fixture': '.bun/fixture@1/node_modules/fixture',
            }
            executables = {
                'packages/envoy/dispatch-e2e': ELF + b'fixture server',
                'packages/envoy/going-eval': ELF + b'fixture loader',
                '.preview/home/.bun/bin/bun': ELF + b'fixture Bun',
                '.preview/node/bin/node': ELF + b'fixture Node',
            }
            inputs = {
                **source_inputs,
                '.preview/links.json': json.dumps(links).encode(),
                **executables,
            }
            for name, data in inputs.items():
                path = runtime / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(data)
                if name in executables:
                    path.chmod(0o755)
            for name, target in links.items():
                path = runtime / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.symlink_to(target)
            library = run / 'fixture.so'
            library.write_bytes(b'fixture package delta')
            with tarfile.open(overlay, 'w') as archive:
                archive.add(library, arcname='usr/lib/fixture.so')
            inputs['.preview/system.tar'] = overlay.read_bytes()

            def finalize(expected_head=head):
                # job.sh invokes sh -c in the staged input directory under umask 077.
                # Invoke the staged shell entry through Bash; its executable bit is not a route input.
                return subprocess.run(
                    ['sh', '-c', 'umask 077; exec bash "$@"', 'seed', str(ENTRY), 'finalize',
                     str(runtime), str(checkout), expected_head],
                    cwd=run, env=env, stdin=subprocess.DEVNULL,
                    capture_output=True, text=True, timeout=10,
                )

            # A pruned Bun store leaves a dangling workspace link. It must stop the handoff.
            rejected = finalize()
            self.assertNotEqual(rejected.returncode, 0, rejected.stdout)
            self.assertIn('node_modules/fixture', rejected.stderr)
            self.assertFalse(manifest.exists())

            path = runtime / store
            path.parent.mkdir(parents=True)
            path.write_bytes(dependency)
            inputs[store] = dependency

            wrong_head = finalize('0' * 40)
            self.assertNotEqual(wrong_head.returncode, 0, wrong_head.stdout)
            self.assertIn('source HEAD', wrong_head.stderr)
            self.assertFalse(manifest.exists())

            staged_source = runtime / 'packages/envoy/cmd/dispatch/main.go'
            staged_source.write_bytes(b'replaced source\n')
            wrong_source = finalize()
            self.assertNotEqual(wrong_source.returncode, 0, wrong_source.stdout)
            self.assertIn('packages/envoy/cmd/dispatch/main.go', wrong_source.stderr)
            self.assertFalse(manifest.exists())
            staged_source.write_bytes(source)

            loader = runtime / 'packages/envoy/going-eval'
            loader.unlink()
            missing_loader = finalize()
            self.assertNotEqual(missing_loader.returncode, 0, missing_loader.stdout)
            self.assertIn('packages/envoy/going-eval', missing_loader.stderr)
            self.assertFalse(manifest.exists())
            loader.write_bytes(executables['packages/envoy/going-eval'])
            loader.chmod(0o755)

            node = runtime / '.preview/node/bin/node'
            node.chmod(0o644)
            non_executable = finalize()
            self.assertNotEqual(non_executable.returncode, 0, non_executable.stdout)
            self.assertIn('.preview/node/bin/node', non_executable.stderr)
            self.assertFalse(manifest.exists())
            node.chmod(0o755)

            accepted = finalize()
            self.assertEqual(accepted.returncode, 0, accepted.stdout + accepted.stderr)
            self.assertEqual(list(output.iterdir()), [runtime])
            self.assertEqual(set(run.iterdir()), {output, library, checkout})
            for name, data in inputs.items():
                self.assertEqual((runtime / name).read_bytes(), data, name)
            for name, target in links.items():
                self.assertEqual(os.readlink(runtime / name), target, name)

            # The separate preserving sealer handles archive creation in CI. Serialize the
            # fixture here only to feed the actual portable reader; do not test a second sealer.
            archive_path = run / 'runtime.tar.gz'
            with tarfile.open(archive_path, 'w:gz') as archive:
                archive.add(runtime, arcname='runtime')
            verify_runtime_archive(archive_path, hashlib.sha256(archive_path.read_bytes()).hexdigest())


if __name__ == '__main__':
    unittest.main()
