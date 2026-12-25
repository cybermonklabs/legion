#!/usr/bin/env python3
"""`bazel` on PATH for the tester's proof: record every native command's bytes, and gate every
run/build/test/cquery on a fresh `bazel query 'deps(set(<targets>))'` in the same output base.
The gate stops (exit 86, nothing built) when any label names pulumi or /go/gcp/compute.
Adapted from the earlier tester's bazel-wrapper.py: it now reads Bazel startup options
(legion-carry at 52a71963 passes --output_base=<scratch> first), applies the stricter rule
(any `pulumi` label, not only pulumi-gcp compute), and can inject a failed native Gazelle
command (NATIVE_FAIL=1) for the failed-native-command control."""
import json, os, pathlib, subprocess, sys, time

args = sys.argv[1:]
directory = pathlib.Path(os.environ['BAZEL_AUDIT']); directory.mkdir(parents=True, exist_ok=True)
prefix = directory / (str(time.time_ns()) + '-' + str(os.getpid()))
env = os.environ.copy()
jobs = env.get('PROOF_CPUS', '4')
i = 0
while i < len(args) and args[i].startswith('--'):
    i += 1
startup, verb, rest = args[:i], (args[i] if i < len(args) else None), args[i + 1:]


def execute(stem, argv):
    start = time.time()
    with pathlib.Path(str(stem) + '.stdout').open('wb') as out, pathlib.Path(str(stem) + '.stderr').open('wb') as err:
        process = subprocess.run(argv, env=env, stdout=out, stderr=err)
    record = {'requested': args, 'command': argv, 'cwd': os.getcwd(), 'exit': process.returncode,
              'seconds': round(time.time() - start, 3)}
    pathlib.Path(str(stem) + '.json').write_text(json.dumps(record, indent=2) + '\n')
    return record


def finish(record, stdout=b'', stderr=b'', code=None):
    pathlib.Path(str(prefix) + '.json').write_text(json.dumps(record, indent=2) + '\n')
    pathlib.Path(str(prefix) + '.stdout').write_bytes(stdout)
    pathlib.Path(str(prefix) + '.stderr').write_bytes(stderr)
    sys.stderr.buffer.write(stderr)
    raise SystemExit(code)


if env.get('NATIVE_FAIL') == '1' and verb == 'run' and rest[:1] == ['//:gazelle']:
    message = b'NATIVE_FAIL: the tester injected a failure of this bazel run //:gazelle (exit 1)\n'
    finish({'requested': args, 'cwd': os.getcwd(), 'injected_failure': True, 'exit': 1}, stderr=message, code=1)

command = [env['NATIVE_BAZEL'], *startup]
if verb is not None:
    command.append(verb)
if verb in ('run', 'build', 'test', 'cquery'):
    before_separator = rest[:rest.index('--')] if '--' in rest else rest
    targets = [a for a in before_separator if a.startswith(('//', '@', ':'))]
    if not targets:
        finish({'requested': args, 'refused': 'no explicit targets'}, stderr=b'bazel-wrapper: no explicit targets; refusing\n', code=64)
    query = [env['NATIVE_BAZEL'], *startup, 'query', 'deps(set(' + ' '.join(targets) + '))', '--output=label']
    gate_prefix = pathlib.Path(str(prefix) + '-dependency-query')
    gate = execute(gate_prefix, query)
    labels = pathlib.Path(str(gate_prefix) + '.stdout').read_text().splitlines()
    blocked = [l for l in labels if 'pulumi' in l.lower() or '/go/gcp/compute' in l.lower()]
    generic = [l for l in labels if 'compute' in l.lower()]
    enforce = env.get('PROOF_GATE', 'enforce') == 'enforce'
    gate.update(targets=targets, label_count=len(labels), blocked_labels=blocked,
                generic_compute_count=len(generic), generic_compute_labels=generic, enforced=enforce,
                passed=gate['exit'] == 0 and bool(labels) and not blocked)
    pathlib.Path(str(gate_prefix) + '.json').write_text(json.dumps(gate, indent=2) + '\n')
    # On GitHub Actions (PROOF_GATE=record) the query is recorded and the native command runs.
    if enforce and not gate['passed']:
        message = ('DEPENDENCY_GATE_BLOCKED: native command unrun; ' + json.dumps(
            {k: gate[k] for k in ('exit', 'label_count', 'blocked_labels', 'targets')}) + '\n').encode()
        finish({'requested': args, 'cwd': os.getcwd(), 'ran': False, 'exit': None,
                'dependency_gate': str(gate_prefix) + '.json'}, stderr=message, code=86)
    command.append('--jobs=' + jobs)
command.extend(rest)
record = execute(prefix, command)
sys.stdout.buffer.write(pathlib.Path(str(prefix) + '.stdout').read_bytes())
sys.stderr.buffer.write(pathlib.Path(str(prefix) + '.stderr').read_bytes())
sys.exit(record['exit'])
