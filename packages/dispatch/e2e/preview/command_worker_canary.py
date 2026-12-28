"""Data checks for the split preview recipe's disposable image, without storage or registry access."""

import fcntl
import hashlib
import json
import os
import re
import shutil
import stat
import subprocess
import tarfile
import tempfile
import zlib
from collections import deque
from contextlib import contextmanager
from pathlib import Path, PurePosixPath
from urllib.parse import quote

MANIFEST = '.preview/contents.sha256'
OVERLAY = '.preview/system.tar'
LINKS = '.preview/links.json'
PROBE_PATH = '/opt/s7a/dispatch-command-worker-boundary.sh'
CLIENT_PATH = '/opt/s7a/agentwire-probe'
CLIENT_TARGET = '//packages/envoy/cmd/dispatch/testdata/agentwire-probe:agentwire-probe'
PLATFORM = 'linux/amd64'
RUNTIME_EXECUTABLES = {
    'packages/envoy/dispatch-e2e', 'packages/envoy/going-eval',
    '.preview/node/bin/node', '.preview/home/.bun/bin/bun',
}
SHA = r'[0-9a-f]{64}'
OBJECT = (
    r'gs://(?P<bucket>[a-z0-9][a-z0-9-]{1,61}[a-z0-9])/'
    r'(?P<object>ci/out/[1-9][0-9]*/seed-0/[1-9][0-9]*/'
    r'(?P<pod>ci-route-[a-z0-9](?:[a-z0-9-]{0,52}[a-z0-9])?)/outputs/runtime\.tar\.gz)'
)
REPOSITORY = r'[a-z0-9][a-z0-9.-]*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)+'
OCI_MANIFEST = 'application/vnd.oci.image.manifest.v1+json'
OCI_CONFIG = 'application/vnd.oci.image.config.v1+json'
OCI_INDEX = 'application/vnd.oci.image.index.v1+json'
OCI_TAR = 'application/vnd.oci.image.layer.v1.tar'
OCI_LAYER_TYPES = {OCI_TAR, OCI_TAR + '+gzip'}
GIB = 1024 ** 3
MIB = 1024 ** 2
CHUNK = MIB
# The recorded preview archive was 730 MB, and the selected v43 base's compressed layers
# total under 330 MB. Budget for growth without accepting an unbounded build input.
RUNTIME_COMPRESSED_LIMIT = 2 * GIB
RUNTIME_TAR_LIMIT = 6 * GIB
OVERLAY_LIMIT = GIB
OCI_ARCHIVE_LIMIT = 3 * GIB
OCI_EXPANSION_LIMIT = 8 * GIB
PROBE_LIMIT = MIB
CLIENT_LIMIT = 64 * MIB
RECEIPT_LIMIT = MIB
METADATA_LIMIT = 32 * MIB
OCI_JSON_LIMIT = MIB
TAR_EXTENSION_LIMIT = 16 * 1024
TAR_HEADER_LIMIT = 500_000
OCI_LAYER_LIMIT = 32
OVERLAY_ROOTS = {'bin', 'etc', 'lib', 'lib64', 'sbin', 'usr', 'var', 'run'}
RUNTIME_ROOT = PurePosixPath('work/runtime')
RUNTIME_EXTERNAL_ROOTS = {'bin', 'lib', 'usr'}


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def matches(pattern, value):
    return isinstance(value, str) and re.fullmatch(pattern, value) is not None


def digest(data):
    return hashlib.sha256(data).hexdigest()


@contextmanager
def regular_input(path):
    with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), 'rb') as stream:
        require(stat.S_ISREG(os.fstat(stream.fileno()).st_mode), 'expected a regular input file')
        yield stream


@contextmanager
def sealed_input(path, limit, expected=None, checksum_error='input checksum does not match'):
    """Hold exactly the verified bytes, even if another writer can change the source inode."""
    with regular_input(path) as source, os.fdopen(
        os.memfd_create('canary-input', os.MFD_ALLOW_SEALING | os.MFD_CLOEXEC), 'w+b',
    ) as snapshot:
        require(0 < os.fstat(source.fileno()).st_size <= limit, 'invalid input size')
        reader = BoundedReader(source, limit, 'input size limit exceeded')
        while data := reader.read(CHUNK):
            snapshot.write(data)
        snapshot.flush()
        fcntl.fcntl(snapshot, fcntl.F_ADD_SEALS,
                    fcntl.F_SEAL_WRITE | fcntl.F_SEAL_GROW | fcntl.F_SEAL_SHRINK | fcntl.F_SEAL_SEAL)
        snapshot.seek(0)
        if expected is not None:
            require(hashlib.file_digest(snapshot, 'sha256').hexdigest() == expected, checksum_error)
            snapshot.seek(0)
        yield snapshot


class BoundedReader:
    def __init__(self, stream, limit, reason):
        self.stream = stream
        self.remaining = limit
        self.reason = reason

    def read(self, size):
        data = self.stream.read(min(size, self.remaining + 1))
        self.remaining -= len(data)
        require(self.remaining >= 0, self.reason)
        return data


class GzipReader:
    """Read one gzip stream, bounding each inflater call and checking its end and checksum."""
    def __init__(self, stream):
        self.stream = stream
        self.decoder = zlib.decompressobj(wbits=31)

    def read(self, size):
        result = bytearray()
        while len(result) < size and not self.decoder.eof:
            data = self.decoder.unconsumed_tail or self.stream.read(64 * 1024)
            require(data, 'invalid gzip: truncated stream')
            try:
                result.extend(self.decoder.decompress(data, size - len(result)))
            except zlib.error as exc:
                raise ValueError('invalid gzip stream') from exc
            if self.decoder.eof:
                require(not self.decoder.unused_data and not self.stream.read(1), 'gzip trailing data')
        return bytes(result)


class CheckedTarInfo(tarfile.TarInfo):
    """Bound tarfile's header parsing before it allocates or follows extensions."""
    allow_extensions = True

    @classmethod
    def _fromtarfile(cls, archive, **kwargs):
        archive.canary_headers = getattr(archive, 'canary_headers', 0) + 1
        require(archive.canary_headers <= TAR_HEADER_LIMIT, 'tar header count limit exceeded')
        try:
            return super()._fromtarfile(archive, **kwargs)
        except tarfile.EOFHeaderError:
            require(archive.fileobj.read(512) == bytes(512), 'invalid tar end marker')
            while data := archive.fileobj.read(CHUNK):
                require(not data.strip(b'\0'), 'invalid tar trailing data')
            raise
        except tarfile.HeaderError as exc:
            raise ValueError(f'invalid tar header: {exc}') from exc

    def _proc_member(self, archive):
        require(self.size >= 0 and self.type not in (tarfile.GNUTYPE_SPARSE, tarfile.XGLTYPE),
                'invalid tar member')
        extension = self.type in (tarfile.GNUTYPE_LONGNAME, tarfile.GNUTYPE_LONGLINK,
                                  tarfile.XHDTYPE, tarfile.SOLARIS_XHDTYPE)
        if extension:
            require(self.allow_extensions, 'unexpected OCI container tar extension')
            require(0 < self.size <= TAR_EXTENSION_LIMIT, 'invalid tar extension size')
        depth = getattr(archive, 'canary_depth', 0)
        require(depth < 4, 'nested tar extension limit exceeded')
        archive.canary_depth = depth + 1
        try:
            return super()._proc_member(archive)
        finally:
            archive.canary_depth = depth

    def _reject_sparse(self, *_):
        raise ValueError('unsupported sparse tar member')

    _proc_gnusparse_00 = _proc_gnusparse_01 = _proc_gnusparse_10 = _reject_sparse


class LayoutTarInfo(CheckedTarInfo):
    # All Open Container Initiative envelope paths fit in the ordinary tar header.
    allow_extensions = False


def streamed_tar(stream):
    # In stream mode tarfile automatically detects compression by default ('r|*').
    # Use plain tar here; callers put the specific, bounded decompressor in front.
    return tarfile.open(fileobj=stream, mode='r|', tarinfo=CheckedTarInfo)


def tar_members(archive):
    while (member := archive.next()) is not None:
        yield member
        archive.members.clear()


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        require(key not in result, 'duplicate JSON key')
        result[key] = value
    return result


def json_object(data):
    result = json.loads(data, object_pairs_hook=unique_object)
    require(isinstance(result, dict), 'expected a JSON object')
    return result


def validate_seeded_receipt(receipt):
    require(type(receipt.get('schema')) is int and receipt['schema'] == 1, 'unsupported receipt schema')
    require('command_worker_canary' not in receipt, 'expected original seeded receipt')
    require(matches(r'[0-9a-f]{40}', receipt.get('head')), 'invalid seeded head')
    archive = receipt.get('object')
    origin = re.fullmatch(OBJECT, archive) if isinstance(archive, str) else None
    require(origin is not None and origin['pod'] == receipt.get('pod'), 'invalid seeded archive object')
    require(matches(r'[1-9][0-9]*', receipt.get('generation')), 'invalid archive generation')
    require(matches(SHA, receipt.get('sha256')), 'invalid archive checksum')
    require(receipt.get('runtime_root') == '/work/runtime' and receipt.get('closure_manifest') == MANIFEST,
            'invalid runtime closure location')
    require(all(isinstance(receipt.get(field), str) and receipt[field] for field in ('built_at', 'job', 'pod', 'pod_uid'))
            and 'native_binding' in receipt and receipt['native_binding'] is None, 'incomplete seeded build provenance')
    images = receipt.get('runtime_images')
    require(isinstance(images, dict) and all(matches(REPOSITORY + '@sha256:' + SHA, images.get(container))
                                             for container in ('serve', 'browser')), 'runtime image is not pinned')


def read_seeded_receipt(path, reviewed_sha256):
    with regular_input(path) as stream:
        data = stream.read(RECEIPT_LIMIT + 1)
    require(len(data) <= RECEIPT_LIMIT, 'invalid receipt size')
    require(digest(data) == reviewed_sha256, 'reviewed receipt checksum does not match')
    receipt = json_object(data)
    validate_seeded_receipt(receipt)
    return receipt


def archive_url(receipt_path, reviewed_sha256):
    receipt = read_seeded_receipt(receipt_path, reviewed_sha256)
    origin = re.fullmatch(OBJECT, receipt['object'])
    return (f'https://storage.googleapis.com/storage/v1/b/{origin["bucket"]}/o/{quote(origin["object"], safe="")}'
            f'?alt=media&generation={receipt["generation"]}')


def archive_path(name):
    path = PurePosixPath(name)
    require(path.parts and len(name) <= 4096 and len(path.parts) <= 128 and not path.is_absolute()
            and str(path) == name and '..' not in path.parts
            and not any(ord(char) < 32 or ord(char) == 127 or char == '\\' for char in name), 'unsafe archive path')
    return path


def inspect_member(member, paths, *, hardlinks=False):
    path = archive_path(member.name)
    require(path not in paths, 'duplicate archive path')
    require(member.isdir() or member.issym() or member.type in (tarfile.REGTYPE, tarfile.AREGTYPE)
            or (hardlinks and member.islnk()), 'unsafe archive member type')
    require(member.size >= 0 and (member.isfile() or member.size == 0), 'invalid archive member size')
    require(not member.sparse and not member.mode & 0o6000, 'unsafe archive member mode')
    paths[path] = member.isdir()
    return path


def inspect_ancestors(paths):
    require(all(paths.get(parent, True) for path in paths for parent in path.parents),
            'unsafe archive path below non-directory member')


def resolve_path(path, links, *, follow_final=True, permitted=lambda _: True):
    # Resolve inside the container root, never on the host. Relative '..' is evaluated
    # after links. Linux itself refuses to follow more than 40 symlinks in a path.
    pending = deque(path.parts)
    resolved = []
    followed = 0
    while pending:
        part = pending.popleft()
        if part == '/':
            resolved.clear()
        elif part == '..':
            require(resolved, 'unsafe archive link outside image root')
            resolved.pop()
        else:
            resolved.append(part)
        current = PurePosixPath(*resolved)
        require(permitted(current), 'unsafe archive link outside permitted roots')
        if current in links and (pending or follow_final):
            target = links[current]
            followed += 1
            require(followed <= 40, 'unsafe archive link cycle or depth')
            require(0 < len(target) <= 4096 and not target.startswith('//')
                    and not any(ord(c) < 32 or ord(c) == 127 or c == '\\' for c in target),
                    'unsafe archive link target')
            resolved.pop()
            pending.extendleft(reversed(PurePosixPath(target).parts))
    return PurePosixPath(*resolved)


def allowed_root(path, roots):
    return not path.parts or path.parts[0] in roots


def runtime_location(path):
    return allowed_root(path, RUNTIME_EXTERNAL_ROOTS) or path == RUNTIME_ROOT.parent or path.is_relative_to(RUNTIME_ROOT)


class HashingReader:
    def __init__(self, stream):
        self.stream = stream
        self.hash = hashlib.sha256()

    def read(self, size):
        data = self.stream.read(size)
        self.hash.update(data)
        return data

    def finish(self):
        while self.read(CHUNK):
            pass
        return self.hash.hexdigest()


def inspect_overlay(stream):
    paths, links, files = {}, {}, {}
    # closure.py archives installed package file names. Merged-/usr directory aliases
    # from the selected base are checked when reading the materialized image.
    with streamed_tar(BoundedReader(stream, OVERLAY_LIMIT, 'system overlay size limit exceeded')) as archive:
        for member in tar_members(archive):
            path = inspect_member(member, paths, hardlinks=True)
            require(path.parts[0] in OVERLAY_ROOTS, 'unsafe overlay path')
            if member.issym():
                links[path] = member.linkname
            elif member.islnk():
                target = archive_path(member.linkname)
                require(target in files, 'unsafe overlay hard link')
                files[path] = files[target]
            elif member.isfile():
                with archive.extractfile(member) as body:
                    files[path] = (HashingReader(body).finish(), member.mode & 0o111)
    require(paths, 'empty system overlay')
    inspect_ancestors(paths)
    for path in links:
        resolve_path(path, links, permitted=lambda name: allowed_root(name, OVERLAY_ROOTS))
    return {path for path in paths if paths[path]}, links, files


def verify_elf(header, role):
    require(len(header) == 64 and header[:7] == b'\x7fELF\x02\x01\x01'
            and header[18:20] == b'\x3e\x00', f'{role} is not a linux/amd64 executable')


def metadata(stream, size, limit=METADATA_LIMIT):
    require(0 <= size <= limit, 'oversized archive metadata')
    return stream.read(size)


def verify_runtime_archive(path, expected_sha256):
    with sealed_input(path, RUNTIME_COMPRESSED_LIMIT, expected_sha256, 'archive checksum does not match') as source:
        inspect_runtime(source)


def inspect_runtime(source):
    paths, links, files, executables = {}, {}, {}, set()
    manifest = link_manifest = overlay = None
    unpacked = BoundedReader(GzipReader(source), RUNTIME_TAR_LIMIT, 'runtime expansion limit exceeded')
    with streamed_tar(unpacked) as archive:
        for member in tar_members(archive):
            name = inspect_member(member, paths, hardlinks=True)
            require(name.parts[0] == 'runtime' and (len(name.parts) > 1 or member.isdir()), 'invalid runtime root')
            path = RUNTIME_ROOT / name.relative_to('runtime')
            relative = str(path.relative_to(RUNTIME_ROOT))
            if member.issym():
                links[path] = member.linkname
            elif member.islnk():
                target = archive_path(member.linkname)
                require(target.parts[0] == 'runtime' and len(target.parts) > 1, 'unsafe archive hard link')
                target = RUNTIME_ROOT / target.relative_to('runtime')
                require(target in files and relative not in (OVERLAY, LINKS, MANIFEST),
                        'unsafe archive hard link: expected earlier runtime file')
                if relative in RUNTIME_EXECUTABLES:
                    require(target in executables, 'invalid executable hard link')
                    executables.add(path)
                files[path] = files[target]
            elif member.isfile():
                with archive.extractfile(member) as body:
                    if relative in (MANIFEST, LINKS):
                        data = metadata(body, member.size)
                        if relative == MANIFEST:
                            manifest = data
                        else:
                            link_manifest = json_object(data)
                        checksum = digest(data)
                    else:
                        reader = HashingReader(body)
                        if relative == OVERLAY:
                            require(member.size <= OVERLAY_LIMIT, 'system overlay size limit exceeded')
                            overlay = inspect_overlay(reader)
                        if relative in RUNTIME_EXECUTABLES:
                            require(member.mode & 0o111, 'non-executable runtime binary')
                            verify_elf(reader.read(64), relative)
                            executables.add(path)
                        checksum = reader.finish()
                    files[path] = (checksum, member.mode & 0o111)
    require(executables == {RUNTIME_ROOT / name for name in RUNTIME_EXECUTABLES} and overlay is not None,
            'missing runtime executable or system overlay')
    inspect_ancestors(paths)
    directories = {RUNTIME_ROOT} | {RUNTIME_ROOT / name.relative_to('runtime') for name in paths if paths[name]}
    directories.update(parent for path in files.keys() | links.keys() for parent in path.parents
                       if parent.is_relative_to(RUNTIME_ROOT))
    for path in links:
        destination = resolve_path(path, links, permitted=runtime_location)
        require(destination.is_relative_to(RUNTIME_ROOT) and (destination in files or destination in directories)
                or destination.parts and destination.parts[0] in RUNTIME_EXTERNAL_ROOTS,
                'unsafe archive link: target missing from runtime')
    require(link_manifest == {str(name.relative_to(RUNTIME_ROOT)): target for name, target in links.items()},
            'runtime link manifest does not match archive')
    require(manifest, 'missing content manifest')
    expected = {}
    for line in manifest.decode().splitlines():
        match = re.fullmatch(f'({SHA})  \\./(.+)', line)
        require(match, 'invalid content manifest line')
        name = RUNTIME_ROOT / archive_path(match[2])
        require(name not in expected, 'duplicate content manifest file')
        expected[name] = match[1]
    require(expected == {name: info[0] for name, info in files.items() if name != RUNTIME_ROOT / MANIFEST},
            'content manifest does not match archive')
    return (directories, links, files), overlay


def verify_proof_inputs(probe, probe_sha256, client, client_sha256):
    with sealed_input(probe, PROBE_LIMIT, probe_sha256, 'probe checksum does not match'):
        with sealed_input(client, CLIENT_LIMIT, client_sha256, 'client checksum does not match') as stream:
            verify_elf(stream.read(64), 'client')


def prepare_build_context(directory, *, receipt_path, receipt_sha256, archive, archive_generation, probe,
                          probe_revision, probe_sha256, client, client_revision, client_sha256):
    """Stage a bounded copy; the builder must recheck the reviewed digests when it consumes it."""
    if not directory.is_absolute():
        raise ValueError('build context path must be absolute')
    if directory.exists() or directory.is_symlink():
        raise FileExistsError(directory)
    require(all(matches(r'[0-9a-f]{40}', value) for value in (probe_revision, client_revision)),
            'proof inputs require full source revisions')
    receipt = read_seeded_receipt(receipt_path, receipt_sha256)
    require(archive_generation == receipt['generation'], 'archive read returned a different generation')
    with tempfile.TemporaryDirectory(dir=directory.parent) as temporary:
        stage = Path(temporary) / 'context'
        stage.mkdir(mode=0o700)
        with sealed_input(archive, RUNTIME_COMPRESSED_LIMIT, receipt['sha256'], 'archive checksum does not match') as runtime:
            inspect_runtime(runtime)
            runtime.seek(0)
            with (stage / 'runtime.tar.gz').open('xb') as output:
                shutil.copyfileobj(runtime, output, CHUNK)
        for path, destination, limit, expected, role in (
            (probe, PROBE_PATH, PROBE_LIMIT, probe_sha256, 'probe'),
            (client, CLIENT_PATH, CLIENT_LIMIT, client_sha256, 'client'),
        ):
            with sealed_input(path, limit, expected, f'{role} checksum does not match') as source:
                if role == 'client':
                    verify_elf(source.read(64), role)
                    source.seek(0)
                with (stage / PurePosixPath(destination).name).open('xb') as output:
                    shutil.copyfileobj(source, output, CHUNK)
        record = stage / 'build-inputs.json'
        record.write_text(json.dumps({
            'head': receipt['head'], 'receipt_sha256': receipt_sha256,
            'object': receipt['object'], 'generation': receipt['generation'],
            'archive_sha256': receipt['sha256'], 'base_image': receipt['runtime_images']['serve'],
            'platform': PLATFORM, 'probe_revision': probe_revision, 'probe_sha256': probe_sha256,
            'client_revision': client_revision, 'client_sha256': client_sha256, 'client_target': CLIENT_TARGET,
        }, indent=2) + '\n', encoding='utf-8')
        # These files are staging, not proof of what the builder actually consumed.
        stage.rename(directory)


def linux_amd64(config):
    return isinstance(config, dict) and config.get('os') == 'linux' and config.get('architecture') == 'amd64'


def descriptor_identity(descriptor, types):
    require(isinstance(descriptor, dict) and isinstance(descriptor.get('mediaType'), str)
            and descriptor['mediaType'] in types, 'unexpected OCI media type')
    require('urls' not in descriptor and 'data' not in descriptor, 'OCI blob must come from the archive')
    ref, size = descriptor.get('digest'), descriptor.get('size')
    require(matches('sha256:' + SHA, ref) and type(size) is int and size > 0, 'invalid OCI descriptor')
    return descriptor['mediaType'], ref, size


def selected_base_layers(seeded, reference, manifest):
    require(len(reference) <= OCI_JSON_LIMIT and len(manifest) <= OCI_JSON_LIMIT, 'oversized base manifest')
    pin = seeded['runtime_images']['serve'].rsplit('@', 1)[1]
    require('sha256:' + digest(reference) == pin, 'pinned base reference digest does not match')
    base = json_object(reference)
    if base.get('mediaType') == OCI_INDEX:
        choices = base.get('manifests')
        require(isinstance(choices, list), 'invalid base index')
        selected = [entry for entry in choices if isinstance(entry, dict) and linux_amd64(entry.get('platform'))]
        require(len(selected) == 1, 'expected one linux/amd64 manifest in pinned base')
        _, ref, size = descriptor_identity(selected[0], {OCI_MANIFEST})
        require('sha256:' + digest(manifest) == ref and len(manifest) == size, 'selected base manifest does not match')
        base = json_object(manifest)
    else:
        require(manifest == reference, 'selected base manifest does not match')
    require(base.get('schemaVersion') == 2 and base.get('mediaType') == OCI_MANIFEST, 'invalid base OCI manifest')
    layers = base.get('layers')
    require(isinstance(layers, list) and 0 < len(layers) < OCI_LAYER_LIMIT, 'invalid pinned base layers')
    return [descriptor_identity(layer, OCI_LAYER_TYPES) for layer in layers]


def layer_path(name):
    name = name.removeprefix('./')
    return PurePosixPath('.') if name in ('.', '') else archive_path(name)


def verify_layer(compressed, kind, diff_id, remaining):
    expanded = GzipReader(compressed) if kind.endswith('+gzip') else compressed
    limited = BoundedReader(expanded, remaining, 'OCI layer expansion limit exceeded')
    unpacked = HashingReader(limited)
    with streamed_tar(unpacked) as archive:
        for member in tar_members(archive):
            path = layer_path(member.name)
            require(member.isdir() or (path.parts and (member.isfile() or member.islnk() or member.issym())),
                    'invalid OCI layer member')
            require(member.size >= 0 and (member.isfile() or member.size == 0), 'invalid OCI layer member size')
            if member.islnk():
                require(layer_path(member.linkname).parts, 'invalid OCI layer hard link')
    require('sha256:' + unpacked.hash.hexdigest() == diff_id, 'OCI layer diff ID does not match')
    return limited.remaining


def check_oci_layout(snapshot, seeded, base_layers):
    with tarfile.open(fileobj=snapshot, mode='r:', tarinfo=LayoutTarInfo) as archive:
        paths, members = {}, {}
        for member in tar_members(archive):
            name = str(inspect_member(member, paths))
            require((member.isdir() and name in ('blobs', 'blobs/sha256')) or
                    (member.isfile() and (name in ('oci-layout', 'index.json') or
                                          matches('blobs/sha256/' + SHA, name))), 'unexpected OCI archive member')
            require(len(paths) <= OCI_LAYER_LIMIT + 6, 'too many OCI archive members')
            if member.isfile():
                members[name] = member
        inspect_ancestors(paths)

        def blob_member(identity):
            _, ref, size = identity
            name = 'blobs/sha256/' + ref[7:]
            require(name in members and members[name].size == size, 'missing or wrong-sized OCI blob')
            return name

        def read_json(name, expected=None):
            require(name in members, 'missing OCI metadata')
            member = members.pop(name)
            with archive.extractfile(member) as stream:
                data = metadata(stream, member.size, OCI_JSON_LIMIT)
            if expected is not None:
                require('sha256:' + digest(data) == expected, 'OCI blob digest does not match')
            return json_object(data)

        require(read_json('oci-layout').get('imageLayoutVersion') == '1.0.0', 'invalid OCI layout')
        index = read_json('index.json')
        descriptors = index.get('manifests')
        require(index.get('schemaVersion') == 2 and isinstance(descriptors, list) and len(descriptors) == 1,
                'expected a single OCI image manifest')
        descriptor = descriptors[0]
        image = descriptor_identity(descriptor, {OCI_MANIFEST})
        manifest = read_json(blob_member(image), image[1])
        require(manifest.get('schemaVersion') == 2 and manifest.get('mediaType', OCI_MANIFEST) == OCI_MANIFEST
                and 'subject' not in manifest and 'artifactType' not in manifest, 'invalid OCI image manifest')
        config_blob = descriptor_identity(manifest.get('config'), {OCI_CONFIG})
        config = read_json(blob_member(config_blob), config_blob[1])
        require(linux_amd64(descriptor.get('platform', config)) and linux_amd64(config), 'expected linux/amd64')
        runtime = config.get('config')
        env = runtime.get('Env') if isinstance(runtime, dict) else None
        require(isinstance(env, list) and all(isinstance(value, str) for value in env), 'missing OCI runtime environment')
        for name, expected in (('COMMIT', seeded['head']), ('ARCHIVE_SHA256', seeded['sha256'])):
            values = [value for value in env if value.startswith(name + '=')]
            require(values == [f'{name}={expected}'], 'OCI image does not match seeded runtime identity')
        layers = manifest.get('layers')
        require(isinstance(layers, list) and 0 < len(layers) <= OCI_LAYER_LIMIT, 'missing or too many OCI image layers')
        identities = [descriptor_identity(layer, OCI_LAYER_TYPES) for layer in layers]
        require(len(identities) > len(base_layers) and identities[:len(base_layers)] == base_layers,
                'OCI image does not extend the pinned base layers')
        rootfs = config.get('rootfs')
        ids = rootfs.get('diff_ids') if isinstance(rootfs, dict) and rootfs.get('type') == 'layers' else None
        require(isinstance(ids, list) and len(ids) == len(layers) and all(matches('sha256:' + SHA, ref) for ref in ids),
                'invalid OCI rootfs diff IDs')
        names = [blob_member(identity) for identity in identities]
        require(members.keys() == set(names), 'unreferenced OCI archive members')
        remaining = OCI_EXPANSION_LIMIT
        verified = {}
        for identity, name, diff_id in zip(identities, names, ids, strict=True):
            kind, ref, _ = identity
            if identity not in verified:
                with archive.extractfile(members[name]) as stream:
                    require('sha256:' + HashingReader(stream).finish() == ref, 'OCI blob digest does not match')
                with archive.extractfile(members[name]) as stream:
                    after = verify_layer(stream, kind, diff_id, remaining)
                verified[identity] = (diff_id, remaining - after)
            checked_id, expansion = verified[identity]
            require(checked_id == diff_id, 'OCI layer diff ID does not match')
            require(expansion <= remaining, 'OCI layer expansion limit exceeded')
            remaining -= expansion
        return image


def read_filesystem(stream):
    dirs, links, files, hardlinks, seen = set(), {}, {}, {}, set()
    with streamed_tar(BoundedReader(stream, OCI_EXPANSION_LIMIT, 'materialized filesystem size limit exceeded')) as archive:
        for member in tar_members(archive):
            path = layer_path(member.name)
            require(path not in seen, 'duplicate materialized filesystem path')
            seen.add(path)
            if member.isdir():
                dirs.add(path)
            elif member.issym():
                links[path] = member.linkname
            elif member.islnk():
                hardlinks[path] = layer_path(member.linkname)
            else:
                require(member.isfile(), 'invalid materialized filesystem member')
                with archive.extractfile(member) as body:
                    files[path] = (HashingReader(body).finish(), member.mode & 0o111)
    require(seen, 'empty materialized filesystem')
    for path, target in hardlinks.items():
        require(target in files, 'materialized hard link must name a regular file')
        files[path] = files[target]
    return dirs, links, files


def materialize(snapshot, image):
    """Apply standard OCI layer semantics to a read-only snapshot, without executing the image."""
    umoci, bwrap = shutil.which('umoci'), shutil.which('bwrap')
    require(umoci and bwrap, 'OCI filesystem validation requires umoci and bubblewrap on PATH')
    kind, ref, size = image
    index = json.dumps({'schemaVersion': 2, 'manifests': [{
        'mediaType': kind, 'digest': ref, 'size': size,
        'annotations': {'org.opencontainers.image.ref.name': 'canary'},
    }]})
    snapshot.seek(0)
    command = [
        '/usr/bin/timeout', '--signal=KILL', '900', bwrap, '--unshare-all', '--die-with-parent', '--new-session',
        '--clearenv', '--setenv', 'PATH', '/usr/bin', '--setenv', 'HOME', '/scratch',
        '--ro-bind', '/usr', '/usr', '--ro-bind', '/bin', '/bin', '--ro-bind', '/lib', '/lib',
        '--ro-bind-try', '/lib64', '/lib64', '--ro-bind', str(Path(umoci).resolve()), '/umoci',
        '--proc', '/proc', '--dev', '/dev',
        '--size', str(OCI_ARCHIVE_LIMIT + OCI_EXPANSION_LIMIT + GIB), '--tmpfs', '/scratch',
        '--', '/bin/sh', '-ec',
        'mkdir /scratch/layout; '
        'tar --no-same-owner --no-same-permissions -xf - -C /scratch/layout; '
        'printf "%s" "$1" > /scratch/layout/index.json; '
        '/umoci raw unpack --rootless --image /scratch/layout:canary /scratch/rootfs; '
        'exec tar -cf - -C /scratch/rootfs .',
        'canary-filesystem', index,
    ]
    with subprocess.Popen(command, stdin=snapshot, stdout=subprocess.PIPE) as process:
        try:
            result = read_filesystem(process.stdout)
            require(process.wait() == 0, 'isolated OCI materializer failed')
            return result
        finally:
            if process.poll() is None:
                process.kill()


def check_filesystem(actual, runtime, overlay, probe_sha256, client_sha256):
    dirs, links, files = actual
    runtime_dirs, runtime_links, runtime_files = runtime
    for path, expected in runtime_links.items():
        require(links.get(path) == expected, f'runtime closure link differs: /{path}')
        destination = resolve_path(path, links, permitted=runtime_location)
        require(destination in dirs or destination in files, f'runtime closure link target missing: /{path}')
    for path, expected in runtime_files.items():
        require(files.get(path) == expected, f'runtime closure file differs: /{path}')
    require(RUNTIME_ROOT.parent in dirs and {path for path in dirs if path.is_relative_to(RUNTIME_ROOT)} == runtime_dirs,
            'OCI runtime closure directories differ')
    require(not any(path.is_relative_to(RUNTIME_ROOT) and path not in runtime_links for path in links)
            and not any(path.is_relative_to(RUNTIME_ROOT) and path not in runtime_files for path in files),
            'OCI runtime closure contains unreviewed files or links')
    overlay_dirs, overlay_links, overlay_files = overlay

    def installed_path(path):
        return resolve_path(path, links, follow_final=False, permitted=lambda name: allowed_root(name, OVERLAY_ROOTS))

    for path in overlay_dirs:
        require(installed_path(path) in dirs, f'installed system overlay directory differs: /{path}')
    for path, expected in overlay_files.items():
        require(files.get(installed_path(path)) == expected, f'installed system overlay file differs: /{path}')
    for path, expected in overlay_links.items():
        installed = installed_path(path)
        require(links.get(installed) == expected, f'installed system overlay link differs: /{path}')
        destination = resolve_path(installed, links, permitted=lambda name: allowed_root(name, OVERLAY_ROOTS))
        require(destination in dirs or destination in files, f'system overlay link target missing: /{path}')
    for name, checksum in ((PROBE_PATH, probe_sha256), (CLIENT_PATH, client_sha256)):
        path = PurePosixPath(name[1:])
        require(all(parent in dirs for parent in path.parents) and path in files
                and files[path][0] == checksum and files[path][1], f'OCI proof file differs or is not executable: {name}')


def verify_oci_archive(path, *, receipt_path, receipt_sha256, runtime_archive, base_reference, base_manifest,
                       probe_sha256, client_sha256):
    """Return only the digest of the image whose packaged filesystem was checked; do not issue a receipt."""
    seeded = read_seeded_receipt(receipt_path, receipt_sha256)
    with regular_input(base_reference) as source:
        reference = source.read(OCI_JSON_LIMIT + 1)
    with regular_input(base_manifest) as source:
        manifest = source.read(OCI_JSON_LIMIT + 1)
    require(matches(SHA, probe_sha256) and matches(SHA, client_sha256), 'invalid reviewed proof checksums')
    base_layers = selected_base_layers(seeded, reference, manifest)
    with sealed_input(runtime_archive, RUNTIME_COMPRESSED_LIMIT, seeded['sha256'], 'archive checksum does not match') as source:
        runtime, overlay = inspect_runtime(source)
    with sealed_input(path, OCI_ARCHIVE_LIMIT) as snapshot:
        image = check_oci_layout(snapshot, seeded, base_layers)
        check_filesystem(materialize(snapshot, image), runtime, overlay, probe_sha256, client_sha256)
        return image[1]
