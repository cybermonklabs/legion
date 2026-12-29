#!/usr/bin/env python3
"""Capture native command bytes without adding dependency-query output to command stdout."""
import json
import os
from pathlib import Path
import sys
import time
from capture import Termination, execute as capture_execute, terminate

args = sys.argv[1:]
env = os.environ.copy()


def execute(stem, argv, forward_stdout=1):
    return capture_execute(stem, argv, env=env, layer='bazel-wrapper.execute',
                           forward_stdout=forward_stdout, requested=args)


def main():
    directory = Path(env['BAZEL_AUDIT']); directory.mkdir(parents=True, exist_ok=True)
    prefix = directory / (str(time.time_ns()) + '-' + str(os.getpid()))
    jobs = env.get('PROOF_CPUS', '4')
    i = 0
    while i < len(args) and args[i].startswith('--'):
        i += 1
    startup, verb, rest = args[:i], (args[i] if i < len(args) else None), args[i + 1:]

    def finish(record, stderr, code):
        Path(str(prefix) + '.json').write_text(json.dumps(record, indent=2) + '\n')
        Path(str(prefix) + '.stdout').write_bytes(b'')
        Path(str(prefix) + '.stderr').write_bytes(stderr)
        sys.stderr.buffer.write(stderr); sys.stderr.buffer.flush()
        return code

    if env.get('NATIVE_FAIL') == '1' and verb == 'run' and rest[:1] == ['//:gazelle']:
        message = b'NATIVE_FAIL: the tester injected a failure of this bazel run //:gazelle (exit 1)\n'
        return finish({'requested': args, 'cwd': os.getcwd(), 'injected_failure': True, 'exit': 1}, message, 1)
    command = [env['NATIVE_BAZEL'], *startup]
    if verb is not None:
        command.append(verb)
    if verb in ('run', 'build', 'test', 'cquery'):
        before_separator = rest[:rest.index('--')] if '--' in rest else rest
        targets = [arg for arg in before_separator if arg.startswith(('//', '@', ':'))]
        if not targets:
            return finish({'requested': args, 'refused': 'no explicit targets'}, b'bazel-wrapper: no explicit targets; refusing\n', 64)
        query = [env['NATIVE_BAZEL'], *startup, 'query', 'deps(set(' + ' '.join(targets) + '))', '--output=label']
        gate_prefix = Path(str(prefix) + '-dependency-query')
        gate = execute(gate_prefix, query, forward_stdout=2)
        labels = Path(str(gate_prefix) + '.stdout').read_text().splitlines()
        blocked = [label for label in labels if 'pulumi' in label.lower() or '/go/gcp/compute' in label.lower()]
        generic = [label for label in labels if 'compute' in label.lower()]
        enforce = env.get('PROOF_GATE', 'enforce') == 'enforce'
        gate.update(targets=targets, label_count=len(labels), blocked_labels=blocked,
                    generic_compute_count=len(generic), generic_compute_labels=generic, enforced=enforce,
                    passed=gate['exit'] == 0 and bool(labels) and not blocked)
        Path(str(gate_prefix) + '.json').write_text(json.dumps(gate, indent=2) + '\n')
        if enforce and not gate['passed']:
            message = ('DEPENDENCY_GATE_BLOCKED: native command unrun; ' + json.dumps(
                {key: gate[key] for key in ('exit', 'label_count', 'blocked_labels', 'targets')}) + '\n').encode()
            return finish({'requested': args, 'cwd': os.getcwd(), 'ran': False, 'exit': None,
                           'dependency_gate': str(gate_prefix) + '.json'}, message, 86)
        command.append('--jobs=' + jobs)
    if verb in ('run', 'build', 'test'):
        command.extend([
            '--build_event_json_file=' + str(prefix) + '.bep.json',
            '--nobuild_event_json_file_path_conversion',
            '--build_event_publish_all_actions',
            '--execution_log_compact_file=' + str(prefix) + '.execution-log',
            '--build_metadata=COMMIT_SHA=' + env['CARRY_SHA'],
        ])
    command.extend(rest)
    return execute(prefix, command)['exit']


if __name__ == '__main__':
    try:
        sys.exit(main())
    except Termination as error:
        terminate(error.signum)
