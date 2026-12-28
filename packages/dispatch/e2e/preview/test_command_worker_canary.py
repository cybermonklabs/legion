import errno
import gzip
import hashlib
import io
import json
import os
import tarfile
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import command_worker_canary as canary


BASE = 'docker.io/library/golang@sha256:' + 'a' * 64
DESTINATION = 'registry.example.test/legion/dispatch-command-worker-canary'
POD = 'ci-route-seed-abcd-efghi'
OBJECT = f'gs://preview-archive-fixture/ci/out/987/seed-0/3/{POD}/outputs/runtime.tar.gz'
ELF = b'\x7fELF\x02\x01\x01' + bytes(11) + b'\x3e\x00' + bytes(44)
PROBE = b'#!/bin/sh\nexit 0\n'
CLIENT = ELF + b'fixture client'


def sha(data):
    return hashlib.sha256(data).hexdigest()


def encoded(value):
    return json.dumps(value).encode()


def tar_bytes(files, links=(), mode='w', executable=()):
    result = io.BytesIO()
    with tarfile.open(fileobj=result, mode=mode) as archive:
        for name, data in files.items():
            item = tarfile.TarInfo(name)
            item.size = len(data)
            item.mode = 0o755 if data.startswith(b'\x7fELF') or name in executable else 0o644
            archive.addfile(item, io.BytesIO(data))
        for name, target in links:
            item = tarfile.TarInfo(name)
            item.type, item.linkname = tarfile.SYMTYPE, target
            archive.addfile(item)
    return result.getvalue()


def runtime(change=lambda _: None, overlay=None, extra_links=(), link_target='bun'):
    target = '.preview/home/.bun/bin/bun'
    link = '.preview/home/.bun/bin/bunx'
    files = {
        'packages/envoy/dispatch-e2e': ELF,
        'packages/envoy/going-eval': ELF + b'fixture eval loader',
        '.preview/node/bin/node': ELF,
        target: ELF,
        '.preview/system.tar': overlay if overlay is not None else tar_bytes({'usr/lib/example.so': b'library'}),
        '.preview/links.json': encoded({link: link_target}),
    }
    manifest = ''.join(f'{sha(data)}  ./{name}\n' for name, data in files.items()).encode()
    change(files)
    files['.preview/contents.sha256'] = manifest
    return tar_bytes({f'runtime/{name}': data for name, data in files.items()},
                     [(f'runtime/{link}', link_target), *extra_links], mode='w:gz')


def receipt(archive_hash):
    return {
        'schema': 1, 'head': 'b' * 40, 'object': OBJECT, 'generation': '451',
        'sha256': archive_hash, 'runtime_root': '/work/runtime',
        'runtime_images': {'serve': BASE, 'browser': DESTINATION + '@sha256:' + 'c' * 64},
        'closure_manifest': '.preview/contents.sha256', 'native_binding': None,
        'built_at': '1970-01-01T00:00:00+00:00', 'job': 'ci-route-seed-abcd', 'pod': POD,
        'pod_uid': '11111111-1111-4111-8111-111111111111',
        'another_field': {'kept': [1, 2]},
    }


BASE_LAYER = tar_bytes({'usr/bin/base-tool': b'base'}, [('bin', 'usr/bin')])


def descriptor(kind, data):
    return {'mediaType': kind, 'digest': 'sha256:' + sha(data), 'size': len(data)}


def base_metadata():
    layer = descriptor('application/vnd.oci.image.layer.v1.tar', BASE_LAYER)
    manifest = encoded({
        'schemaVersion': 2, 'mediaType': 'application/vnd.oci.image.manifest.v1+json',
        'layers': [layer],
    })
    index = encoded({'schemaVersion': 2, 'mediaType': 'application/vnd.oci.image.index.v1+json',
                     'manifests': [descriptor('application/vnd.oci.image.manifest.v1+json', manifest) |
                                   {'platform': {'os': 'linux', 'architecture': 'amd64'}}]})
    return index, manifest


def filesystem(source, change=lambda _: None, links=()):
    files = {}
    runtime_links = []
    with tarfile.open(fileobj=io.BytesIO(source), mode='r:gz') as archive:
        for entry in archive:
            name = f'work/{entry.name}'
            if entry.isfile():
                files[name] = archive.extractfile(entry).read()
            elif entry.issym():
                runtime_links.append((name, entry.linkname))
    files |= {'opt/s7a/dispatch-command-worker-boundary.sh': PROBE, 'opt/s7a/agentwire-probe': CLIENT,
              'usr/lib/example.so': b'library', 'usr/bin/overlay-tool': b'overlay'}
    change(files)
    return tar_bytes(files, (dict(runtime_links) | dict(links)).items(),
                     executable={'opt/s7a/dispatch-command-worker-boundary.sh'})


def oci(unpacked, *, archive_sha256, architecture='amd64', second_manifest=False, bad_layer=False,
        compressed=None, base_layer=BASE_LAYER, wrong_diff_id=False, last_layer=None):
    layer = gzip.compress(unpacked) if compressed is None else compressed
    layers = [descriptor('application/vnd.oci.image.layer.v1.tar', base_layer),
              descriptor('application/vnd.oci.image.layer.v1.tar+gzip', layer)]
    diff_ids = ['sha256:' + sha(base_layer), 'sha256:' + ('f' * 64 if wrong_diff_id else sha(unpacked))]
    if last_layer is not None:
        layers.append(descriptor('application/vnd.oci.image.layer.v1.tar', last_layer))
        diff_ids.append('sha256:' + sha(last_layer))
    config = encoded({'os': 'linux', 'architecture': architecture, 'config': {
        'Env': ['COMMIT=' + 'b' * 40, 'ARCHIVE_SHA256=' + archive_sha256],
    }, 'rootfs': {'type': 'layers', 'diff_ids': diff_ids}})
    manifest = encoded({
        'schemaVersion': 2, 'mediaType': 'application/vnd.oci.image.manifest.v1+json',
        'config': descriptor('application/vnd.oci.image.config.v1+json', config),
        'layers': layers,
    })
    reference = descriptor('application/vnd.oci.image.manifest.v1+json', manifest)
    index = encoded({'schemaVersion': 2, 'manifests': [reference] * (2 if second_manifest else 1)})
    files = {
        'oci-layout': encoded({'imageLayoutVersion': '1.0.0'}), 'index.json': index,
        'blobs/sha256/' + sha(config): config, 'blobs/sha256/' + sha(manifest): manifest,
        'blobs/sha256/' + sha(base_layer): base_layer,
        'blobs/sha256/' + sha(layer): bytes(len(layer)) if bad_layer else layer,
    }
    if last_layer is not None:
        files['blobs/sha256/' + sha(last_layer)] = last_layer
    return tar_bytes(files), manifest


def oci_inputs(directory, source):
    base_index, base_manifest = base_metadata()
    seeded = receipt(sha(source))
    seeded['runtime_images']['serve'] = BASE.split('@')[0] + '@sha256:' + sha(base_index)
    runtime_path = directory / 'selected-runtime.tar.gz'
    runtime_path.write_bytes(source)
    receipt_path = directory / 'build.json'
    raw = encoded(seeded)
    receipt_path.write_bytes(raw)
    reference_path = directory / 'base-index.json'
    reference_path.write_bytes(base_index)
    manifest_path = directory / 'base-manifest.json'
    manifest_path.write_bytes(base_manifest)
    return seeded, dict(receipt_path=receipt_path, receipt_sha256=sha(raw), runtime_archive=runtime_path,
                        base_reference=reference_path, base_manifest=manifest_path,
                        probe_sha256=sha(PROBE), client_sha256=sha(CLIENT))


class CanaryTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.directory = Path(temporary.name)

    def file(self, name, data):
        path = self.directory / name
        path.write_bytes(data)
        return path

    def test_reads_only_exact_reviewed_generation(self):
        data = encoded(receipt('d' * 64))
        self.assertEqual(canary.archive_url(self.file('build.json', data), sha(data)),
                         'https://storage.googleapis.com/storage/v1/b/preview-archive-fixture/o/'
                         'ci%2Fout%2F987%2Fseed-0%2F3%2Fci-route-seed-abcd-efghi%2Foutputs%2F'
                         'runtime.tar.gz?alt=media&generation=451')
        with self.assertRaisesRegex(ValueError, 'reviewed receipt checksum'):
            canary.archive_url(self.file('build.json', data + b'\n'), sha(data))
        changed_bucket = data.replace(b'preview-archive-fixture', b'other-archive-fixture')
        with self.assertRaisesRegex(ValueError, 'reviewed receipt checksum'):
            canary.archive_url(self.file('build.json', changed_bucket), sha(data))
        for updates in ({'generation': '451&alt=json'}, {'object': OBJECT.replace('/seed-0/', '/../seed-0/')},
                        {'runtime_images': {'serve': 'golang:latest', 'browser': BASE}},
                        {'command_worker_canary': {}}, {'pod_uid': ''}):
            with self.subTest(updates=updates), self.assertRaises(ValueError):
                mutated = encoded(receipt('d' * 64) | updates)
                canary.read_seeded_receipt(self.file('build.json', mutated), sha(mutated))

    def test_requires_the_dedicated_ci_seed_object(self):
        checked = receipt('d' * 64)
        for change in (
            {'object': 'gs://preview-archive-fixture/out/infra/seeded-preview/runtime.tar.gz'},
            {'object': OBJECT.replace('/seed-0/', '/derive-0/')},
            {'object': OBJECT.replace('/3/', '/0/')},
            {'pod': 'ci-route-another-pod'},
        ):
            with self.subTest(change=change), self.assertRaisesRegex(ValueError, 'seeded archive object'):
                altered = encoded(checked | change)
                canary.read_seeded_receipt(self.file('ci-seed.json', altered), sha(altered))

    def test_archive_requires_checksum_complete_manifest_and_safe_links(self):
        valid = runtime()
        missing_loader = runtime(lambda files: files.pop('packages/envoy/going-eval'))
        with self.assertRaisesRegex(ValueError, 'missing runtime executable'):
            canary.verify_runtime_archive(self.file('missing-loader.tar.gz', missing_loader), sha(missing_loader))
        with self.assertRaisesRegex(ValueError, 'archive checksum'):
            canary.verify_runtime_archive(self.file('runtime.tar.gz', valid), '0' * 64)
        for data, reason in (
            (runtime(lambda files: files.update({'undeclared': b'extra'})), 'content manifest'),
            (runtime(lambda files: files.update({'../../escape': b'extra'})), 'unsafe archive path'),
            (runtime(extra_links=[('runtime/redirect', '../../etc')]), 'unsafe.*link'),
            (runtime(overlay=tar_bytes({'../../host': b'extra'})), 'unsafe archive path'),
        ):
            with self.subTest(reason=reason), self.assertRaisesRegex(ValueError, reason):
                canary.verify_runtime_archive(self.file('runtime.tar.gz', data), sha(data))
        self.assertFalse((self.directory / 'runtime').exists())
        canary.verify_runtime_archive(self.file('runtime.tar.gz', valid), sha(valid))
        absolute = runtime(link_target='/work/runtime/.preview/home/.bun/bin/bun')
        canary.verify_runtime_archive(self.file('absolute.tar.gz', absolute), sha(absolute))

    def test_each_proof_input_must_match_reviewed_bytes(self):
        probe = self.file('probe', PROBE)
        client = self.file('client', CLIENT)
        canary.verify_proof_inputs(probe, sha(PROBE), client, sha(CLIENT))
        with self.assertRaisesRegex(ValueError, 'probe checksum'):
            canary.verify_proof_inputs(self.file('probe', PROBE + b'# altered\n'), sha(PROBE), client, sha(CLIENT))
        with self.assertRaisesRegex(ValueError, 'client checksum'):
            canary.verify_proof_inputs(self.file('probe', PROBE), sha(PROBE), self.file('client', CLIENT + b'changed'), sha(CLIENT))
        with self.assertRaisesRegex(ValueError, 'linux/amd64'):
            canary.verify_proof_inputs(probe, sha(PROBE), self.file('client', b'plain'), sha(b'plain'))

    def test_build_context_copies_only_verified_inputs(self):
        archive = runtime()
        source = self.file('source.tar.gz', archive)
        probe = self.file('probe', PROBE)
        client = self.file('client', CLIENT)
        raw = encoded(receipt(sha(archive)))
        seeded = self.file('build.json', raw)
        self.file('unrelated-credential', b'never copy this')
        directory = self.directory / 'context'
        options = dict(receipt_path=seeded, receipt_sha256=sha(raw), archive=source, archive_generation='451', probe=probe,
                       probe_revision='e' * 40, probe_sha256=sha(PROBE), client=client,
                       client_revision='f' * 40, client_sha256=sha(CLIENT))
        canary.prepare_build_context(directory, **options)
        self.assertEqual({p.name for p in directory.iterdir()},
                         {'runtime.tar.gz', 'dispatch-command-worker-boundary.sh', 'agentwire-probe', 'build-inputs.json'})
        self.assertEqual((directory / 'agentwire-probe').read_bytes(), CLIENT)
        self.assertEqual((directory / 'dispatch-command-worker-boundary.sh').read_bytes(), PROBE)
        self.assertEqual((directory / 'runtime.tar.gz').read_bytes(), archive)
        self.assertEqual(json.loads((directory / 'build-inputs.json').read_bytes()), {
            'head': 'b' * 40, 'receipt_sha256': sha(raw), 'object': OBJECT, 'generation': '451',
            'archive_sha256': sha(archive), 'base_image': BASE, 'platform': 'linux/amd64',
            'probe_revision': 'e' * 40, 'probe_sha256': sha(PROBE),
            'client_revision': 'f' * 40, 'client_sha256': sha(CLIENT),
            'client_target': '//packages/envoy/cmd/dispatch/testdata/agentwire-probe:agentwire-probe',
        })
        with self.assertRaises(FileExistsError):
            canary.prepare_build_context(directory, **options)
        for altered, reason in (({'archive': self.file('altered', archive + b'!')}, 'archive checksum'),
                                ({'probe': self.file('changed-probe', PROBE + b'!')}, 'probe checksum'),
                                ({'archive_generation': '452'}, 'different generation')):
            invalid = self.directory / 'invalid'
            with self.subTest(reason=reason), self.assertRaisesRegex(ValueError, reason):
                canary.prepare_build_context(invalid, **(options | altered))
            self.assertFalse(invalid.exists())

    def test_runtime_rejects_invalid_trailers_and_oversized_headers(self):
        oversized = tarfile.TarInfo('././@LongLink')
        oversized.type = tarfile.GNUTYPE_LONGNAME
        oversized.size = 512 * 1024
        for data, reason in ((runtime() + gzip.compress(b'not part of the tar'), 'gzip trailing data'),
                             (gzip.compress(oversized.tobuf()), 'tar extension size')):
            with self.subTest(reason=reason), self.assertRaisesRegex(ValueError, reason):
                canary.verify_runtime_archive(self.file('broken.tar.gz', data), sha(data))
        valid = runtime()
        for limit, value, reason in (('RUNTIME_TAR_LIMIT', 512, 'runtime expansion limit'),
                                     ('TAR_HEADER_LIMIT', 2, 'tar header count limit')):
            with self.subTest(limit=limit), patch.object(canary, limit, value), self.assertRaisesRegex(ValueError, reason):
                canary.verify_runtime_archive(self.file('runtime.tar.gz', valid), sha(valid))

    def test_snapshot_is_bound_to_verified_bytes_at_consumption(self):
        source = self.file('mutable', b'original')
        with canary.sealed_input(source, 8, sha(b'original')) as snapshot:
            source.write_bytes(b'replaced')
            os.replace(self.file('other', b'switched'), source)
            with self.assertRaises(OSError) as error:
                os.pwrite(snapshot.fileno(), b'tampered', 0)
            self.assertEqual(error.exception.errno, errno.EPERM)
            self.assertEqual(snapshot.read(), b'original')
        with self.assertRaisesRegex(ValueError, 'input checksum'):
            with canary.sealed_input(source, 8, sha(b'original')):
                self.fail('replaced input was accepted')
        with self.assertRaisesRegex(ValueError, 'input size'):
            with canary.sealed_input(source, 4):
                self.fail('oversized input was accepted')

    def test_oci_rejects_bad_layers_and_unbound_base_before_materializing(self):
        source = runtime()
        seeded, options = oci_inputs(self.directory, source)
        fs = filesystem(source)
        for updates, reason in (
            ({'architecture': 'arm64'}, 'linux/amd64'),
            ({'second_manifest': True}, 'single'),
            ({'bad_layer': True}, 'blob digest'),
            ({'archive_sha256': 'e' * 64}, 'seeded runtime identity'),
            ({'compressed': b'not gzip'}, 'invalid gzip'),
            ({'unpacked': b'not a tar header'}, 'invalid tar'),
            ({'wrong_diff_id': True}, 'diff ID'),
            ({'base_layer': tar_bytes({'different': b'base'})}, 'pinned base layers'),
        ):
            with self.subTest(reason=reason), self.assertRaisesRegex(ValueError, reason):
                fixture = {'unpacked': fs, 'archive_sha256': seeded['sha256']} | updates
                canary.verify_oci_archive(self.file('image.oci.tar', oci(**fixture)[0]), **options)
        image = self.file('image.oci.tar', oci(fs, archive_sha256=seeded['sha256'])[0])
        unbound = self.file('unbound.json', b'{}')
        for updates, reason in (({'receipt_path': unbound}, 'reviewed receipt checksum'),
                                ({'base_reference': unbound}, 'pinned base reference'),
                                ({'base_manifest': unbound}, 'selected base manifest'),
                                ({'runtime_archive': self.file('other-runtime', b'wrong')}, 'archive checksum')):
            with self.subTest(reason=reason), self.assertRaisesRegex(ValueError, reason):
                canary.verify_oci_archive(image, **(options | updates))

    def test_oci_rejects_invalid_gzip_even_with_matching_labels_and_hashes(self):
        seeded, options = oci_inputs(self.directory, runtime())
        fixture, _ = oci(b'not a tar', compressed=b'data', archive_sha256=seeded['sha256'])
        with self.assertRaisesRegex(ValueError, 'invalid gzip'):
            canary.verify_oci_archive(self.file('image.oci.tar', fixture), **options)


class MaterializedCanaryTest(unittest.TestCase):
    def test_effective_image_must_contain_reviewed_files_links_and_overlay(self):
        overlay = tar_bytes({'bin/overlay-tool': b'overlay', 'usr/lib/example.so': b'library'})
        source = runtime(overlay=overlay, link_target='/work/runtime/.preview/home/.bun/bin/bun')
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            seeded, options = oci_inputs(directory, source)
            image = directory / 'image.oci.tar'

            def verify(change=lambda _: None, links=(), last_layer=None):
                fixture, manifest = oci(filesystem(source, change, links), archive_sha256=seeded['sha256'],
                                        last_layer=last_layer)
                image.write_bytes(fixture)
                return canary.verify_oci_archive(image, **options), 'sha256:' + sha(manifest)

            actual, expected = verify()
            self.assertEqual(actual, expected)
            for path in ('opt/s7a/dispatch-command-worker-boundary.sh', 'opt/s7a/agentwire-probe',
                         'work/runtime/packages/envoy/dispatch-e2e', 'usr/bin/overlay-tool',
                         'usr/lib/example.so'):
                for change in (lambda fs: fs.pop(path), lambda fs: fs.update({path: b'replaced'})):
                    with self.subTest(path=path), self.assertRaisesRegex(ValueError, path.rsplit('/', 1)[-1]):
                        verify(change)
            with self.assertRaisesRegex(ValueError, 'runtime closure'):
                verify(lambda fs: fs.update({'work/runtime/unbound': b'extra'}))
            with self.assertRaisesRegex(ValueError, 'bunx'):
                verify(links=[('work/runtime/.preview/home/.bun/bin/bunx', '/usr/bin/base-tool')])
            with self.assertRaisesRegex(ValueError, 'agentwire-probe'):
                verify(last_layer=tar_bytes({'opt/s7a/.wh.agentwire-probe': b''}))


if __name__ == '__main__':
    unittest.main()
