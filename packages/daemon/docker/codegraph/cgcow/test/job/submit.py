#!/usr/bin/env python3
"""Run equality.py in build Jobs on the MultiKueue manager and collect their CGEQ lines.

  submit.py stage   --run RUN [--commit REV]       pack the harness and the layer's source, upload it create-only
  submit.py bundle  --run RUN --repo-dir DIR ...   build the private source bundle in the run's private directory
  submit.py launch  --run RUN --repo NAME --arm A  render, server dry run, create; feed a private bundle; follow the log
  submit.py collect --run RUN [--job NAME]         follow unfinished Jobs of the run again, from the saved state
  submit.py report  --run RUN                      print the CGEQ summary of each launched Job
  submit.py cleanup --run RUN                      delete the run's Jobs and objects, by exact name, and check them gone

The pod prints CGEQ_END when it is done and waits for an empty acknowledgement object before it exits, because
MultiKueue deletes the worker's copy of a finished Job and its log with it.

State and logs go to $CGEQ_STATE/<run> (mode 0700). The manager is the current context of KUBECONFIG unless --context
names one. Every Job carries theorem.dev/omp-session from OMP_SESSION_ID. The deployment comes from the environment:
CGEQ_BUCKET and CGEQ_PREFIX (where inputs are staged), CGEQ_NAMESPACE (the build namespace), CGEQ_IMAGE (an image with
stock CodeGraph in /opt/codegraph, a C compiler, python3, git, openssl and gcloud), CGEQ_OWNER and CGEQ_PROJECT (labels) and CGEQ_TITLE (the session's title).
"""

import argparse
import base64
import fcntl
import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

HERE = Path(__file__).resolve().parent
LAYER = HERE.parent.parent
REPO_ROOT = LAYER.parents[4]
HARNESS_FILES = ['test/job/equality.py', 'test/job/dbtool.cjs', 'test/shadow_replay.py', 'cgcow.c', 'build.sh', 'preload.cjs',
                 'vendor/sqlite3.h', 'vendor/sqlite3ext.h']
REPOSITORIES = {
    'legion': {'remote': 'https://github.com/cybermonklabs/legion', 'private': False},
    'agent-infra': {'private': True},
}
VARIANTS = {'prod': '', 'wbase': '-DCGCOW_FAULT_WRITE_BASE', 'dropblock': '-DCGCOW_FAULT_DROP_BLOCK',
            'copybase': '-DCGCOW_FAULT_COPY_BASE', 'hooks': '-DCGCOW_TEST_HOOKS',
            'skipmap': '-DCGCOW_TEST_HOOKS -DCGCOW_FAULT_SKIP_MAP_SYNC'}
ARMS = {'equality': 'prod,wbase,dropblock,copybase', 'crash': 'prod,hooks,skipmap'}


def setting(name):
    value = os.environ.get(name)
    if not value:
        raise SystemExit(f'set {name}')
    return value


def state_dir(run):
    root = Path(os.environ.get('CGEQ_STATE') or Path(tempfile.gettempdir()) / 'cgeq')
    path = root / run
    path.mkdir(mode=0o700, parents=True, exist_ok=True)
    return path


def load(run):
    path = state_dir(run) / 'state.json'
    return json.loads(path.read_text()) if path.exists() else {}


def save(run, state, record=None):
    """Write state under a lock. With record, replace only that Job's record on disk, so that parallel launches of one
    run never overwrite each other's records; without it, write the other keys and keep the Job records on disk."""
    path = state_dir(run) / 'state.json'
    with open(state_dir(run) / 'state.lock', 'w') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        disk = json.loads(path.read_text()) if path.exists() else {}
        jobs = disk.get('jobs', [])
        if record is not None:
            jobs = [job for job in jobs if job['name'] != record['name']] + [record]
        else:
            mine = {job['name']: job for job in state.get('jobs', [])}
            jobs = [mine.pop(job['name'], job) for job in jobs] + list(mine.values())
        out = {**disk, **{k: v for k, v in state.items() if k != 'jobs'}, 'jobs': jobs}
        part = path.with_suffix('.part')
        part.write_text(json.dumps(out, indent=1, sort_keys=True))
        part.replace(path)


def sh(*cmd, check=True, input=None, text=True):
    return subprocess.run(cmd, check=check, capture_output=True, text=text, input=input)


def sha256_file(path):
    digest = hashlib.sha256()
    with open(path, 'rb') as stream:
        for chunk in iter(lambda: stream.read(1 << 22), b''):
            digest.update(chunk)
    return digest.hexdigest()


def upload(path, name):
    """Create-only upload; returns the object's generation."""
    bucket = setting('CGEQ_BUCKET')
    meta = sh('gcloud', 'storage', 'cp', '--if-generation-match=0', str(path), f'gs://{bucket}/{name}', '--print-created-message')
    found = re.search(r'#(\d+)', meta.stdout + meta.stderr)
    if not found:
        raise SystemExit(f'no generation for {name}')
    return found.group(1)


def delete_object(name, generation):
    bucket = setting('CGEQ_BUCKET')
    url = f'gs://{bucket}/{name}#{generation}'
    sh('gcloud', 'storage', 'rm', url, check=False)
    gone = sh('gcloud', 'storage', 'objects', 'describe', url, check=False)
    return gone.returncode != 0 and ('404' in gone.stderr or 'not found' in gone.stderr.lower() or 'No URLs matched' in gone.stderr)


def kubectl(context, *args, check=True, input=None):
    return sh('kubectl', '--context', context, *args, check=check, input=input)


def manager(args):
    return args.context or sh('kubectl', 'config', 'current-context').stdout.strip()


def stage(args):
    prefix = setting('CGEQ_PREFIX')
    state = load(args.run)
    out = state_dir(args.run)
    archive = out / 'harness.tgz'
    rel = LAYER.relative_to(REPO_ROOT)
    if args.commit:
        commit = sh('git', '-C', str(REPO_ROOT), 'rev-parse', args.commit).stdout.strip()
        data = subprocess.run(['git', '-C', str(REPO_ROOT), 'archive', '--format=tar.gz', f'--prefix=h/', commit,
                               *(f'{rel}/{f}' for f in HARNESS_FILES)], check=True, capture_output=True).stdout
        archive.write_bytes(data)
        source = {'commit': commit}
    else:
        sh('tar', '-C', str(REPO_ROOT), '--transform', 's,^,h/,', '-czf', str(archive), *(f'{rel}/{f}' for f in HARNESS_FILES))
        source = {'worktree': {f: sha256_file(LAYER / f) for f in HARNESS_FILES}}
    name = f'{prefix}/{args.run}/harness.tgz'
    state['harness'] = {'name': name, 'generation': upload(archive, name), 'sha256': sha256_file(archive),
                        'layer_dir': str(rel), **source}
    save(args.run, state)
    print(json.dumps(state['harness'], indent=1))


def bundle(args):
    state = load(args.run)
    private = state_dir(args.run) / 'private'
    private.mkdir(mode=0o700, exist_ok=True)
    clone = private / 'clone'
    if clone.exists():
        raise SystemExit(f'{clone} exists; remove it first')
    sh('git', 'clone', '-q', '--shared', '--no-checkout', args.repo_dir, str(clone))
    refs = json.loads(sh(sys.executable, str(HERE / 'equality.py'), 'refs', '--repo', str(clone), '--base', args.base,
                         '--one', args.one, '--many', args.many, '--hour', args.hour).stdout)
    path = private / 'source.bundle'
    if path.exists():
        path.unlink()
    sh('git', '-C', str(clone), 'bundle', 'create', str(path), 'cgeq-base', 'cgeq-one', 'cgeq-many', 'cgeq-hour')
    sh('rm', '-rf', '--', str(clone))
    state.setdefault('bundles', {})[args.name] = {'path': str(path), 'sha256': sha256_file(path), 'bytes': path.stat().st_size,
                                                  'trees': refs['trees'], 'source': {k: refs[k] for k in ('base', 'one', 'many', 'hour')},
                                                  'git_changed': refs['git_changed']}
    save(args.run, state)
    print(json.dumps({k: v for k, v in state['bundles'][args.name].items() if k != 'path'}, indent=1))


def render(args, state, repo):
    bucket = setting('CGEQ_BUCKET')
    prefix = setting('CGEQ_PREFIX')
    harness = state['harness']
    layer = f'/scratch/w/h/{harness["layer_dir"]}'
    variants = args.variants or ARMS[args.arm]
    builds = '\n'.join(f'sh {layer}/build.sh /scratch/w/so/{v} {flag}'.rstrip() for v, flag in VARIANTS.items()
                       if v in variants.split(','))
    common = (f'--name {repo} --work /scratch/w/run --so-root /scratch/w/so --variants {variants} --arms {args.arm} '
              f'--sets {args.sets} --crash-slots {args.crash_slots} --jobs {args.jobs} --sample-other {args.sample_other}'
              + (' --baseline' if args.baseline else ''))
    if REPOSITORIES[repo]['private']:
        info = state['bundles'][repo]
        source = (f'python3 -u {layer}/test/job/equality.py receive --object "gs://{bucket}/{prefix}/{args.run}/$POD_UID/source.p7m" '
                  f'--sha256 {info["sha256"]} --out /scratch/w/source.bundle --keys /scratch/w/keys\n'
                  f"python3 -u {layer}/test/job/equality.py job {common} --bundle /scratch/w/source.bundle "
                  f"--expect-trees '{json.dumps(info['trees'], sort_keys=True)}'")
    else:
        s = args.shas
        source = (f'python3 -u {layer}/test/job/equality.py job {common} --remote {REPOSITORIES[repo]["remote"]} '
                  f'--base {s["base"]} --one {s["one"]} --many {s["many"]} --hour {s["hour"]}')
    script = f"""set -euo pipefail
ack="gs://{bucket}/{prefix}/{args.run}/$POD_UID/ack"
finish() {{
  rc=$?
  echo "CGEQ_END $rc"
  for _ in $(seq 90); do
    if gcloud storage objects describe "$ack" >/dev/null 2>&1; then break; fi
    sleep 10
  done
  exit "$rc"
}}
trap finish EXIT
mkdir -p "$HOME" "$TMPDIR" /scratch/w/so
cd /scratch/w
gcloud storage cp -q 'gs://{bucket}/{harness['name']}#{harness['generation']}' harness.tgz
printf '%s  %s\\n' {harness['sha256']} harness.tgz | sha256sum --check --strict --quiet
tar -xzf harness.tgz
{builds}
sha256sum so/*/cgcow.so | sed 's,^,SO ,'
{source}
"""
    session = os.environ['OMP_SESSION_ID']
    labels = {'owner': setting('CGEQ_OWNER'), 'project': setting('CGEQ_PROJECT'), 'theorem.dev/omp-session': session}
    title = setting('CGEQ_TITLE')
    deadline = args.deadline
    job = {
        'apiVersion': 'batch/v1', 'kind': 'Job',
        'metadata': {'generateName': f'cgcow-{"eq" if args.arm == "equality" else args.arm}-{repo}-',
                     'namespace': setting('CGEQ_NAMESPACE'), 'labels': labels,
                     'annotations': {'theorem.dev/omp-session-title': title}},
        'spec': {
            'backoffLimit': 2, 'podReplacementPolicy': 'Failed', 'ttlSecondsAfterFinished': 7200,
            'activeDeadlineSeconds': deadline,
            'podFailurePolicy': {'rules': [
                {'action': 'Count', 'onPodConditions': [{'type': 'DisruptionTarget', 'status': 'True'}]},
                {'action': 'FailJob', 'onExitCodes': {'containerName': 'build', 'operator': 'NotIn', 'values': [0]}}]},
            'template': {
                'metadata': {'labels': {**labels, 'theorem.dev/kind': 'cgcow-equality'},
                             'annotations': {'theorem.dev/omp-session-title': title, 'size.theorem.dev/source': 'placeholder'}},
                'spec': {
                    'restartPolicy': 'Never', 'automountServiceAccountToken': False, 'activeDeadlineSeconds': deadline,
                    'terminationGracePeriodSeconds': 30,
                    'securityContext': {'fsGroup': 1000, 'seccompProfile': {'type': 'RuntimeDefault'}},
                    'nodeSelector': {'cloud.google.com/compute-class': 'spot', 'kubernetes.io/arch': 'amd64'},
                    'volumes': [{'name': 'scratch', 'emptyDir': {'sizeLimit': f'{args.disk_gib}Gi'}}],
                    'containers': [{
                        'name': 'build', 'image': setting('CGEQ_IMAGE'), 'command': ['/bin/bash', '-c'], 'args': [script],
                        'env': [{'name': 'HOME', 'value': '/scratch/home'}, {'name': 'TMPDIR', 'value': '/scratch/tmp'},
                                {'name': 'CLOUDSDK_CONFIG', 'value': '/scratch/gcloud'},
                                {'name': 'POD_UID', 'valueFrom': {'fieldRef': {'fieldPath': 'metadata.uid'}}}],
                        'resources': {k: {'cpu': str(args.cpu), 'memory': f'{args.memory_gib}Gi',
                                          'ephemeral-storage': f'{args.disk_gib + 4}Gi'} for k in ('requests', 'limits')},
                        'securityContext': {'allowPrivilegeEscalation': False, 'capabilities': {'drop': ['ALL']},
                                            'runAsNonRoot': True, 'runAsUser': 1000, 'runAsGroup': 1000},
                        'volumeMounts': [{'name': 'scratch', 'mountPath': '/scratch'}]}]}}}}
    return job


def find_pod(args, job_name):
    ctx = manager(args)
    workload = json.loads(kubectl(ctx, '-n', setting('CGEQ_NAMESPACE'), 'get', 'workloads', '-o', 'json').stdout)
    cluster = None
    for item in workload['items']:
        owners = item['metadata'].get('ownerReferences', [])
        if any(o.get('name') == job_name for o in owners):
            cluster = item.get('status', {}).get('clusterName')
    if not cluster:
        return None, None
    contexts = sh('kubectl', 'config', 'get-contexts', '-o', 'name').stdout.split()
    worker = next((c for c in contexts if c == cluster), None) or next((c for c in contexts if c.endswith('_' + cluster)), None)
    if not worker:
        raise SystemExit(f'no context for worker {cluster}')
    pods = json.loads(kubectl(worker, '-n', setting('CGEQ_NAMESPACE'), 'get', 'pods', '-l', f'job-name={job_name}', '-o', 'json').stdout)['items']
    pods.sort(key=lambda p: p['metadata']['creationTimestamp'])
    return worker, pods


def log_of(worker, pod):
    proc = kubectl(worker, '-n', setting('CGEQ_NAMESPACE'), 'logs', pod, '-c', 'build', check=False)
    return proc.stdout if proc.returncode == 0 else ''


def feed(args, state, job_name, record):
    """Encrypt the bundle to the newest pod's input certificate, upload it, and delete it after the pod reads it."""
    prefix = setting('CGEQ_PREFIX')
    info = state['bundles'][args.repo]
    fed = record.setdefault('fed', {})
    worker, pods = find_pod(args, job_name)
    if not pods:
        return
    pod = pods[-1]
    uid = pod['metadata']['uid']
    text = log_of(worker, pod['metadata']['name'])
    entry = fed.get(uid)
    if entry is None:
        cert = next((line.split(' ', 1)[1] for line in text.splitlines() if line.startswith('INPUT_CERT ')), None)
        if not cert:
            return
        private = state_dir(args.run) / 'private'
        pem = private / f'{uid}.pem'
        der = base64.b64decode(cert, validate=True)
        (private / f'{uid}.der').write_bytes(der)
        sh('openssl', 'x509', '-inform', 'DER', '-in', str(private / f'{uid}.der'), '-out', str(pem))
        envelope = private / f'{uid}.p7m'
        sh('openssl', 'cms', '-encrypt', '-binary', '-aes-256-gcm', '-outform', 'DER', '-in', info['path'], '-out',
           str(envelope), str(pem))
        name = f'{prefix}/{args.run}/{uid}/source.p7m'
        generation = upload(envelope, name)
        envelope.unlink()
        fed[uid] = {'name': name, 'generation': generation, 'pod': pod['metadata']['name'], 'received': False}
        save(args.run, state, record)
        print(f'fed {name}#{generation}', flush=True)
        return
    if not entry['received'] and f'INPUT_RECEIVED {entry["generation"]}' in text:
        entry['received'] = True
        entry['deleted'] = delete_object(entry['name'], entry['generation'])
        save(args.run, state, record)
        print(f'input read by {entry["pod"]}; ciphertext deleted: {entry["deleted"]}', flush=True)


def launch(args):
    state = load(args.run)
    if args.repo == 'legion':
        args.shas = {'base': args.base, 'one': args.one, 'many': args.many, 'hour': args.hour}
    job = render(args, state, args.repo)
    out = state_dir(args.run)
    path = out / f'job-{args.arm}-{args.repo}-{int(time.time())}.json'
    path.write_text(json.dumps(job, indent=1))
    ctx = manager(args)
    dry = kubectl(ctx, '-n', setting('CGEQ_NAMESPACE'), 'create', '--dry-run=server', '-f', str(path), '-o', 'jsonpath={.spec.managedBy}', check=False)
    print(f'dry run: rc={dry.returncode} managedBy={dry.stdout} {dry.stderr.strip()[:2000]}', flush=True)
    if dry.returncode or dry.stdout.strip() != 'kueue.x-k8s.io/multikueue':
        raise SystemExit('server dry run did not admit the Job to MultiKueue')
    if args.dry_run:
        return
    created = kubectl(ctx, '-n', setting('CGEQ_NAMESPACE'), 'create', '-f', str(path), '-o', 'jsonpath={.metadata.name} {.metadata.uid}')
    job_name, job_uid = created.stdout.split()
    record = {'name': job_name, 'uid': job_uid, 'repo': args.repo, 'arm': args.arm, 'manifest': str(path),
              'created': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())}
    state.setdefault('jobs', []).append(record)
    save(args.run, state, record)
    print(f'created {job_name} uid {job_uid}', flush=True)
    follow(args, state, record)


def follow(args, state, record):
    ctx = manager(args)
    logs = state_dir(args.run) / f'{record["name"]}.log'
    seen_pods = {}
    while True:
        if REPOSITORIES[record['repo']]['private']:
            args.repo = record['repo']
            feed(args, state, record['name'], record)
        worker, pods = find_pod(args, record['name'])
        for pod in pods or []:
            text = log_of(worker, pod['metadata']['name'])
            if text:
                seen_pods[pod['metadata']['name']] = text
        if seen_pods:
            logs.write_text(''.join(f'=== {name}\n{text}' for name, text in seen_pods.items()))
        for pod in pods or []:
            if 'CGEQ_END ' in seen_pods.get(pod['metadata']['name'], ''):
                acknowledge(args, state, record, pod['metadata']['uid'])
        job = json.loads(kubectl(ctx, '-n', setting('CGEQ_NAMESPACE'), 'get', 'job', record['name'], '-o', 'json', check=False).stdout or '{}')
        done = [c['type'] for c in job.get('status', {}).get('conditions', []) if c.get('status') == 'True' and c['type'] in ('Complete', 'Failed')]
        if done:
            record['condition'] = done[0]
            record['ended'] = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())
            for entry in record.get('acks', {}).values():
                if not entry.get('deleted'):
                    entry['deleted'] = delete_object(entry['name'], entry['generation'])
            save(args.run, state, record)
            print(f'{record["name"]}: {done[0]}', flush=True)
            return
        time.sleep(30)


def acknowledge(args, state, record, uid):
    """Let a pod that printed CGEQ_END exit: its log is saved, so create the empty object it waits for."""
    acks = record.setdefault('acks', {})
    if uid in acks:
        return
    empty = state_dir(args.run) / 'ack.empty'
    empty.write_bytes(b'')
    name = f'{setting("CGEQ_PREFIX")}/{args.run}/{uid}/ack'
    acks[uid] = {'name': name, 'generation': upload(empty, name)}
    save(args.run, state, record)
    print(f'acknowledged {uid}', flush=True)


def collect(args):
    """Follow Jobs that this run created, from the state on disk: for a session that lost its launch processes."""
    state = load(args.run)
    names = [r['name'] for r in state.get('jobs', []) if not r.get('condition') and (not args.job or r['name'] == args.job)]
    if not names:
        print('no unfinished Job in the state')
        return

    def one(name):
        fresh = load(args.run)
        record = next(r for r in fresh['jobs'] if r['name'] == name)
        follow(argparse.Namespace(**{**vars(args), 'repo': record['repo']}), fresh, record)

    with ThreadPoolExecutor(len(names)) as pool:
        for future in [pool.submit(one, name) for name in names]:
            future.result()


def report(args):
    state = load(args.run)
    for record in state.get('jobs', []):
        path = state_dir(args.run) / f'{record["name"]}.log'
        if not path.exists():
            print(f'{record["name"]}: no log')
            continue
        events = [json.loads(line[5:]) for line in path.read_text().splitlines() if line.startswith('CGEQ ')]
        if args.raw:
            for event in events:
                print(json.dumps(event, sort_keys=True))
            continue
        print(f'== {record["name"]} ({record["repo"]}, {record.get("arm", "equality")}) {record.get("condition", "running")}')
        for event in events:
            if event['ev'] == 'base':
                print(f'base: init {event.get("init_wall_s")} s, peak RSS {event.get("init_maxrss_kib")} KiB, '
                      f'{event.get("size", {}).get("alloc")} bytes allocated, counts {json.dumps(event.get("counts"))}, '
                      f'sha256 {event.get("sha256")}')
            elif event['ev'] == 'tree':
                print(table_row(event))
            elif event['ev'] == 'crash':
                keys = ('variant', 'kind', 'point', 'valve', 'slot', 'sync', 'killed', 'hook_fired', 'events', 'commits', 'next_available',
                        'outcome', 'refusal', 'integrity_ok', 'tables_differ_last', 'base_unchanged')
                print('crash ' + json.dumps({k: event[k] for k in keys if k in event}, sort_keys=True))
            elif event['ev'] in ('verdict', 'crash_verdict', 'target', 'summary', 'error'):
                print(json.dumps({k: v for k, v in event.items() if k not in ('at', 'table_digests')}, sort_keys=True))


def table_row(event):
    def alloc(entry):
        return entry.get('alloc') if isinstance(entry, dict) else None

    s, c = event.get('after_sync', {}), event.get('after_checkpoint', {})
    q = event.get('queries', {})
    if event['variant'].startswith('A'):
        sizes = (f'full copy alloc {alloc(s.get("db"))} after sync, {alloc(c.get("db"))} after checkpoint, '
                 f'peak wal {event["sync"]["peak"].get("wal")}')
    else:
        sizes = (f'container alloc {alloc(s.get("container"))} after sync, {alloc(c.get("container"))} after checkpoint, '
                 f'blocks {c.get("info", {}).get("blocks_set")}, peak P-wal {event["sync"]["peak"].get("wal")}, '
                 f'peak mirror {event["sync"]["peak"].get("mirror")}, pointer {alloc(s.get("pointer"))}, '
                 f'base unchanged {event.get("base_unchanged")}')
    return (f'{event["set"]:4} {event["variant"]:5} sync rc {event["sync"]["rc"]} {event["sync"]["wall_s"]} s '
            f'{event["sync"]["maxrss_kib"]} KiB; queries {q.get("invocations")} ({q.get("nonzero_exit")} nonzero) '
            f'{q.get("wall_s")} s; integrity {event.get("integrity_ok")}; {sizes}')


def cleanup(args):
    state = load(args.run)
    ctx = manager(args)
    for record in state.get('jobs', []):
        if record.get('deleted'):
            continue
        got = kubectl(ctx, '-n', setting('CGEQ_NAMESPACE'), 'get', 'job', record['name'], '-o', 'jsonpath={.metadata.uid}', check=False)
        if got.returncode == 0 and got.stdout.strip() == record['uid']:
            kubectl(ctx, '-n', setting('CGEQ_NAMESPACE'), 'delete', 'job', record['name'], '--wait=false')
        gone = kubectl(ctx, '-n', setting('CGEQ_NAMESPACE'), 'get', 'job', record['name'], check=False)
        record['deleted'] = gone.returncode != 0 or got.stdout.strip() != record['uid']
        for entry in [*record.get('fed', {}).values(), *record.get('acks', {}).values()]:
            if not entry.get('deleted'):
                entry['deleted'] = delete_object(entry['name'], entry['generation'])
        print(f'{record["name"]}: deleted={record["deleted"]}')
    harness = state.get('harness')
    if harness and not harness.get('deleted'):
        harness['deleted'] = delete_object(harness['name'], harness['generation'])
        print(f'{harness["name"]}: deleted={harness["deleted"]}')
    save(args.run, state)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--context')
    sub = parser.add_subparsers(dest='command', required=True)
    p = sub.add_parser('stage')
    p.add_argument('--run', required=True)
    p.add_argument('--commit')
    p = sub.add_parser('bundle')
    p.add_argument('--run', required=True)
    p.add_argument('--name', required=True)
    p.add_argument('--repo-dir', required=True)
    p.add_argument('--base', required=True)
    p.add_argument('--one', required=True)
    p.add_argument('--many', required=True)
    p.add_argument('--hour', required=True)
    p = sub.add_parser('launch')
    p.add_argument('--run', required=True)
    p.add_argument('--repo', required=True, choices=sorted(REPOSITORIES))
    p.add_argument('--arm', required=True, choices=sorted(ARMS))
    p.add_argument('--base')
    p.add_argument('--one')
    p.add_argument('--many')
    p.add_argument('--hour')
    p.add_argument('--variants', help='comma list of builds; default by arm: ' + json.dumps(ARMS))
    p.add_argument('--sets', default='one,many,hour')
    p.add_argument('--crash-slots', type=int, default=4)
    p.add_argument('--baseline', action='store_true')
    p.add_argument('--jobs', type=int, default=8)
    p.add_argument('--sample-other', type=int, default=200)
    p.add_argument('--cpu', type=int, default=8)
    p.add_argument('--memory-gib', type=int, default=24)
    p.add_argument('--disk-gib', type=int, default=60)
    p.add_argument('--deadline', type=int, default=14400)
    p.add_argument('--dry-run', action='store_true')
    p = sub.add_parser('collect')
    p.add_argument('--run', required=True)
    p.add_argument('--job')
    p = sub.add_parser('report')
    p.add_argument('--run', required=True)
    p.add_argument('--raw', action='store_true')
    sub.add_parser('cleanup').add_argument('--run', required=True)
    args = parser.parse_args()
    {'stage': stage, 'bundle': bundle, 'launch': launch, 'collect': collect, 'report': report, 'cleanup': cleanup}[args.command](args)


if __name__ == '__main__':
    main()
