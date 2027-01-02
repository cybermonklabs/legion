import base64
from concurrent.futures import ThreadPoolExecutor
from contextlib import closing
import gzip
import hashlib
import os
from pathlib import Path
import re
import time
from typing import NamedTuple

import boto3
from botocore.config import Config
from botocore.exceptions import ClientError


_VOLUME_SIZE = 1
_BLOCK_SIZE = 512 * 1024
_MEDIA_SIZE = 128 * 1024 * 1024
_BLOCK_COUNT = _MEDIA_SIZE // _BLOCK_SIZE
_MEDIA_PATH = Path(__file__).with_name('ext4.gz.base64')
_WORKERS = 8
_REQUEST_MARGIN_MS = 40_000
_GRANT_ERRORS = {'AccessDenied', 'AccessDeniedException', 'UnauthorizedOperation'}
_GRANT_DELAYS = (1, 2, 4, 8, 16, 16, 16)
_BLOCK_VISIBILITY_DELAYS = (5,) * 36
_ACTIVE_STATES = {'pending', 'completed'}
_ARN_SCOPE = r'arn:(aws(?:-[a-z0-9]+)*):{service}:([a-z0-9-]+-[0-9]+):([0-9]{{12}}):'
_FUNCTION_ARN = re.compile(
    _ARN_SCOPE.format(service='lambda') + r'function:[A-Za-z0-9_-]{1,64}(?::[A-Za-z0-9_$-]+)?'
)
_KEY_ARN = re.compile(
    _ARN_SCOPE.format(service='kms') +
    r'key/(?:[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}|mrk-[0-9a-f]{32})'
)
_SNAPSHOT_ID = re.compile(r'snap-(?:[0-9a-f]{8}|[0-9a-f]{17})')


class _Scope(NamedTuple):
    region: str
    account: str
    description: str
    key: str
    media: str


class _SnapshotNotVisible(RuntimeError):
    pass


def _scope(event, context, *, upload_event=False):
    required = {'media', 'key', 'snapshotId'} if upload_event else {'media', 'key'}
    if not isinstance(event, dict) or set(event) - {'tf'} != required:
        raise ValueError('unexpected EventStore seed event fields')
    if 'tf' in event and event['tf'] != {'action': 'create'}:
        raise ValueError('the EventStore seed accepts only create invocations')

    description = os.environ.get('EVENTSTORE_SEED_DESCRIPTION', '')
    key = os.environ.get('EVENTSTORE_SEED_KEY_ARN', '')
    media = os.environ.get('EVENTSTORE_SEED_MEDIA_SHA256', '')
    function_arn = getattr(context, 'invoked_function_arn', '')
    function = _FUNCTION_ARN.fullmatch(function_arn)
    kms = _KEY_ARN.fullmatch(key)
    if not function or not kms or function.groups() != kms.groups():
        raise ValueError('the seed key and invoked function must have the same AWS partition, region and account')
    if not 1 <= len(description) <= 255 or not re.fullmatch(r'[0-9a-f]{64}', media):
        raise ValueError('the EventStore seed needs a description of 1–255 characters and a SHA-256 digest')
    if event['media'] != media or event['key'] != key:
        raise ValueError('the event does not match the configured EventStore seed scope')
    _, region, account = function.groups()
    return _Scope(region, account, description, key, media)


def _snapshot_id(value):
    if not isinstance(value, str) or not _SNAPSHOT_ID.fullmatch(value):
        raise ValueError('invalid EventStore snapshot ID')
    return value


def _client(service, scope):
    return boto3.client(service, region_name=scope.region, config=Config(
        max_pool_connections=_WORKERS, connect_timeout=3, read_timeout=10,
        retries={'mode': 'standard', 'total_max_attempts': 2},
    ))


def _check_time(context, seconds=0):
    if context.get_remaining_time_in_millis() <= _REQUEST_MARGIN_MS + 1000 * seconds:
        raise RuntimeError('Lambda time remaining is too short to confirm this snapshot')


def _sleep(context, seconds):
    _check_time(context, seconds)
    time.sleep(seconds)


def _call(context, operation, **kwargs):
    _check_time(context)
    return operation(**kwargs)


def _after_grant(context, call, *, transient=(), delays=_GRANT_DELAYS):
    for delay in (*delays, None):
        try:
            return call()
        except ClientError as error:
            code = error.response['Error']['Code']
            if delay is None or (code not in _GRANT_ERRORS and code not in transient):
                raise
        except _SnapshotNotVisible:
            if delay is None:
                raise
        _sleep(context, delay)


def _next_token(page, seen):
    token = page.get('NextToken')
    if token is not None:
        if not isinstance(token, str) or not token or token in seen:
            raise RuntimeError('invalid or repeating AWS pagination token')
        seen.add(token)
    return token


def _snapshot_state(row, snapshot, scope):
    # EC2's Snapshot shape omits lineage. The start response and IAM no-parent condition fence it at creation.
    if (row.get('SnapshotId') != snapshot or row.get('OwnerId') != scope.account or
            row.get('Description') != scope.description or row.get('Encrypted') is not True or
            row.get('KmsKeyId') != scope.key or row.get('VolumeSize') != _VOLUME_SIZE or
            row.get('Tags') or row.get('ParentSnapshotId')):
        raise RuntimeError('snapshot metadata differs from the configured untagged and encrypted 1 GiB seed scope')
    state = row.get('State')
    if state not in _ACTIVE_STATES:
        detail = row.get('StateMessage') or state
        raise RuntimeError(f'snapshot is neither pending nor completed: {detail}')
    return state


def _describe(context, ec2, snapshot, scope):
    def describe_visible():
        rows = _call(context, ec2.describe_snapshots, OwnerIds=['self'], SnapshotIds=[snapshot])['Snapshots']
        if not rows:
            raise _SnapshotNotVisible('the requested snapshot is not visible in the owning account')
        return rows

    rows = _after_grant(context, describe_visible, transient={'InvalidSnapshot.NotFound'})
    if len(rows) != 1:
        raise RuntimeError('AWS did not return one snapshot for the literal ID')
    return _snapshot_state(rows[0], snapshot, scope)


def begin(event, context):
    """Return the scoped snapshot ID so the caller can authorize the uploader."""
    scope = _scope(event, context)
    snapshot = None
    try:
        # The idempotent allocation response supplies the ID for the exact-ID write grant.
        # Matching snapshot metadata alone cannot establish which caller allocated it.
        ebs = _client('ebs', scope)
        token = hashlib.sha256('\n'.join((scope.description, scope.key, scope.media)).encode()).hexdigest()
        started = _after_grant(context, lambda: _call(
            context, ebs.start_snapshot, VolumeSize=_VOLUME_SIZE, Encrypted=True,
            KmsKeyArn=scope.key, Description=scope.description, Timeout=30, ClientToken=token,
        ))
        snapshot = _snapshot_id(started.get('SnapshotId'))
        print(f'EventStore seed allocated snapshot {snapshot}', flush=True)
        if (started.get('Status') not in _ACTIVE_STATES or started.get('BlockSize') != _BLOCK_SIZE or
                started.get('VolumeSize') != _VOLUME_SIZE or started.get('OwnerId') != scope.account or
                started.get('Description') != scope.description or started.get('KmsKeyArn') != scope.key or
                started.get('ParentSnapshotId') or started.get('Tags')):
            raise RuntimeError('StartSnapshot returned metadata outside the requested seed scope')
        _describe(context, _client('ec2', scope), snapshot, scope)
        return {'snapshotId': snapshot}
    except Exception as error:
        target = f'snapshot {snapshot}' if snapshot else 'allocation (snapshot ID unknown)'
        raise RuntimeError(f'EventStore seed {target}: {error}') from error


def _read_media(scope):
    image = gzip.decompress(base64.b64decode(_MEDIA_PATH.read_bytes(), validate=True))
    if len(image) != _MEDIA_SIZE or hashlib.sha256(image).hexdigest() != scope.media:
        raise RuntimeError('the prepared EventStore filesystem has the wrong length or SHA-256 digest')
    return image


def _block(image, index):
    start = index * _BLOCK_SIZE
    return image[start:start + _BLOCK_SIZE]


def _checksum(data):
    return base64.b64encode(hashlib.sha256(data).digest()).decode('ascii')


def _put(context, ebs, snapshot, image, index):
    data = _block(image, index)
    checksum = _checksum(data)
    response = _call(context, ebs.put_snapshot_block, SnapshotId=snapshot, BlockIndex=index,
                     DataLength=_BLOCK_SIZE, BlockData=data, Checksum=checksum, ChecksumAlgorithm='SHA256')
    if response.get('Checksum') != checksum or response.get('ChecksumAlgorithm') != 'SHA256':
        raise RuntimeError(f'EBS did not confirm the SHA-256 checksum for source block {index}')


def _complete(context, ec2, ebs, snapshot, scope, image):
    _after_grant(context, lambda: _put(context, ebs, snapshot, image, 0), transient={'ResourceNotFoundException'})
    with ThreadPoolExecutor(max_workers=_WORKERS) as pool:
        for _ in pool.map(lambda index: _put(context, ebs, snapshot, image, index), range(1, _BLOCK_COUNT)):
            pass
    result = _after_grant(context, lambda: _call(
        context, ebs.complete_snapshot, SnapshotId=snapshot, ChangedBlocksCount=_BLOCK_COUNT,
    ))
    if result.get('Status') not in _ACTIVE_STATES:
        raise RuntimeError(f'CompleteSnapshot returned unexpected status {result.get("Status")}')
    for attempt in range(36):
        if _describe(context, ec2, snapshot, scope) == 'completed':
            return
        if attempt < 35:
            _sleep(context, 5)
    raise RuntimeError('snapshot did not become completed within the readiness wait')


def _get(context, ebs, snapshot, image, index, token):
    response = _after_grant(context, lambda: _call(
        context, ebs.get_snapshot_block, SnapshotId=snapshot, BlockIndex=index, BlockToken=token,
    ))
    with closing(response['BlockData']) as body:
        data = body.read(_BLOCK_SIZE + 1)
    if len(data) != _BLOCK_SIZE or response.get('DataLength') != _BLOCK_SIZE:
        raise RuntimeError(f'EBS readback length differs at block {index}')
    if response.get('ChecksumAlgorithm') != 'SHA256' or response.get('Checksum') != _checksum(data):
        raise RuntimeError(f'EBS readback checksum differs at block {index}')
    if data != _block(image, index):
        raise RuntimeError(f'EBS readback bytes differ from the prepared filesystem at block {index}')
    return data


def _verify_readback(context, ebs, snapshot, scope, image):
    blocks = {}
    seen = set()
    request = {'SnapshotId': snapshot, 'MaxResults': 100}
    with ThreadPoolExecutor(max_workers=_WORKERS) as pool:
        while True:
            # EC2 can report completion before EBS Direct can list the stored blocks.
            delays = _GRANT_DELAYS if 'NextToken' in request else _BLOCK_VISIBILITY_DELAYS
            page = _after_grant(context, lambda: _call(context, ebs.list_snapshot_blocks, **request),
                                transient={'ResourceNotFoundException'}, delays=delays)
            if page.get('BlockSize') != _BLOCK_SIZE or page.get('VolumeSize') != _VOLUME_SIZE:
                raise RuntimeError('EBS readback reported a different block or volume size')
            rows = {}
            for row in page['Blocks']:
                index = row['BlockIndex']
                token = row['BlockToken']
                if type(index) is not int or not 0 <= index < _BLOCK_COUNT:
                    raise RuntimeError(f'EBS readback returned unexpected block index {index}')
                if index in blocks or index in rows:
                    raise RuntimeError(f'EBS readback returned duplicate block index {index}')
                if not isinstance(token, str) or not token:
                    raise RuntimeError(f'EBS readback returned no block token for index {index}')
                rows[index] = token
            # AWS can invalidate block tokens when the next page is requested.
            data = pool.map(lambda pair: _get(context, ebs, snapshot, image, *pair), rows.items())
            blocks.update(zip(rows, data, strict=True))
            token = _next_token(page, seen)
            if token is None:
                break
            request['NextToken'] = token

    if len(blocks) != _BLOCK_COUNT:
        raise RuntimeError(f'EBS readback is missing prepared filesystem blocks ({len(blocks)}/{_BLOCK_COUNT})')
    digest = hashlib.sha256()
    for index in range(_BLOCK_COUNT):
        digest.update(blocks[index])
    if digest.hexdigest() != scope.media:
        raise RuntimeError('EBS readback full filesystem SHA-256 differs from the configured digest')


def upload(event, context):
    """Return the authorized snapshot ID only after completed byte readback."""
    snapshot = _snapshot_id(event.get('snapshotId') if isinstance(event, dict) else None)
    try:
        scope = _scope(event, context, upload_event=True)
        print(f'EventStore seed upload snapshot {snapshot}', flush=True)
        ec2 = _client('ec2', scope)
        state = _describe(context, ec2, snapshot, scope)
        image = _read_media(scope)
        ebs = _client('ebs', scope)
        if state == 'pending':
            try:
                _complete(context, ec2, ebs, snapshot, scope, image)
            except ClientError:
                # The previous invocation can finish after this invocation sees pending.
                if _describe(context, ec2, snapshot, scope) != 'completed':
                    raise
        _verify_readback(context, ebs, snapshot, scope, image)
        return {'snapshotId': snapshot}
    except Exception as error:
        raise RuntimeError(f'EventStore snapshot {snapshot}: {error}') from error
