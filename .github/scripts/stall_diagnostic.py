#!/usr/bin/env python3
"""Cache-neutral observations for the retained native stall job."""

import argparse
import hashlib
import json
import os
import re
import resource
import shlex
import signal
import stat
import subprocess
import sys
import time

PREFIX = 'STALL_DIAGNOSTIC '
TARGET = '//packages/envoy-client:bun_test_comment_mention'
SCOPES = ('prebuild-main', 'prebuild-untrimmed', 'prebuild-stack', 'comment-mention', 'micro')
COUNT_NAMES = ('compile', 'cgo', 'asm', 'link', 'c_compile', 'c_link')
LINE_LIMIT = 65536
BYTE_LIMIT = 16777216


def emit(record, output=None):
    print(PREFIX + json.dumps(dict(schema=1, diagnostic=True, **record), separators=(',', ':'), sort_keys=True), file=output or sys.stdout, flush=True)


def root_hash(value):
    return hashlib.sha256(os.fsencode(value)).hexdigest()


def target_selected(env):
    return env.get('LEGION_STALL_DIAGNOSTIC') == 'true' and env.get('TEST_TARGET') == TARGET


def cache_branch(env):
    branch = env.get('LEGION_STALL_CACHE_BRANCH')
    return branch if branch in ('retained', 'private_fallback') else 'not_observed'


def cache_state(value):
    result = dict(explicit=value is not None, nonempty_value=bool(value), root_hash=root_hash(value) if value else None, present=None, empty=None, writable=None, error=False)
    if not value:
        return result
    try:
        result['present'] = os.path.isdir(value)
        if result['present']:
            with os.scandir(value) as entries:
                result['empty'] = next(entries, None) is None
            result['writable'] = os.access(value, os.W_OK)
    except OSError:
        result['error'] = True
    return result


def inventory(value, entry_limit=100000, seconds=0.25):
    started = time.monotonic()
    result = dict(files=None, bytes=None, entries=0, complete=False, error=False, elapsed_ms=0)
    if not value:
        return result
    result.update(files=0, bytes=0)
    pending = [value]
    try:
        if not os.path.exists(value):
            result['complete'] = True
        while pending:
            with os.scandir(pending.pop()) as entries:
                for entry in entries:
                    result['entries'] += 1
                    if result['entries'] > entry_limit or time.monotonic() - started > seconds:
                        return result
                    info = entry.stat(follow_symlinks=False)
                    if stat.S_ISDIR(info.st_mode):
                        pending.append(entry.path)
                    elif stat.S_ISREG(info.st_mode):
                        result['files'] += 1
                        result['bytes'] += info.st_size
        result['complete'] = True
    except FileNotFoundError:
        if result['entries']:
            result['error'] = True
        else:
            result['complete'] = True
    except OSError:
        result['error'] = True
    finally:
        result['elapsed_ms'] = round((time.monotonic() - started) * 1000, 3)
    return result


class GoOutput:
    def __init__(self, byte_limit=BYTE_LIMIT):
        self.counts = dict.fromkeys(COUNT_NAMES, 0)
        self.byte_limit = byte_limit
        self.bytes_seen = 0
        self.truncated = False
        self.unknown = 0
        self.version_probes = 0
        self.asm_symabis = 0
        self.c_probes = 0
        self.include_roots = set()
        self.include_roots_truncated = False
        self.heredoc = False
        self.work_seen = False
        self.ordinary_continuation = False

    def consume(self, line, oversized=False):
        self.bytes_seen += len(line)
        if oversized or self.bytes_seen > self.byte_limit:
            self.truncated = True
        text = line.decode('utf-8', 'replace').rstrip('\r\n')
        if self.heredoc:
            if text == 'EOF':
                self.heredoc = False
            return None
        if text.startswith('cat >') and "<< 'EOF' # internal" in text:
            self.heredoc = True
            return None
        if text.startswith('WORK='):
            self.work_seen = True
            return None
        ordinary_error = re.match(r'^(?:\S+:\d+(?::\d+)?[: ]|\S+: |(?:stat|open|read|write|mkdir|fork/exec) .*: |(?:fatal )?error:|warning:)', text) is not None
        if self.ordinary_continuation or ordinary_error:
            self.ordinary_continuation = not line.endswith(b'\n')
            return line
        if oversized:
            return None
        try:
            words = shlex.split(text)
        except ValueError:
            if text.startswith(('/', './', '$', 'WORK=')):
                self.unknown += 1
                return None
            return line
        while words and re.match(r'^[A-Za-z_][A-Za-z_0-9]*=', words[0]):
            words.pop(0)
        if not words:
            return line
        name = os.path.basename(words[0])
        args = words[1:]
        if name in ('cd', 'mkdir', 'cp', 'mv', 'rm', 'ln', 'echo', 'cat', 'touch') or '# internal' in text or (text.startswith('# ') and text.endswith(' not created')):
            return None
        is_c = re.fullmatch(r'(?:[A-Za-z0-9_]+-)*(?:gcc|g\+\+|cc|c\+\+|clang|clang\+\+)(?:-[0-9.]+)?', name) is not None
        if name in ('compile', 'cgo', 'asm', 'link') or is_c:
            if self.bytes_seen > self.byte_limit:
                return None
            if any(arg == '--version' or arg.startswith('-V=') for arg in args):
                self.version_probes += 1
                return None
            for index, arg in enumerate(args):
                include = args[index + 1] if arg in ('-I', '-isystem') and index + 1 < len(args) else arg[2:] if arg.startswith('-I') else None
                if include and os.path.isabs(include):
                    if len(self.include_roots) < 64:
                        self.include_roots.add(root_hash(include))
                    else:
                        self.include_roots_truncated = True
            if is_c:
                if '||' in args or '-###' in args or '-E' in args:
                    self.c_probes += 1
                elif '-c' in args:
                    self.counts['c_compile'] += 1
                elif '-o' in args:
                    self.counts['c_link'] += 1
                else:
                    self.unknown += 1
            elif name == 'asm' and '-gensymabis' in args:
                self.asm_symabis += 1
            else:
                self.counts[name] += 1
            return None
        if name in ('go', 'git', 'pkg-config', 'swig', 'ar', 'ranlib'):
            return None
        if text.startswith(('/', './', '$WORK', '$GOROOT')) or (args and args[0].startswith('-') and not text.startswith('go:')):
            self.unknown += 1
            return None
        return line

    def summary(self, status):
        complete = self.work_seen and not (self.truncated or self.heredoc or self.unknown or status != 0)
        return dict(observation='complete' if complete else 'incomplete', counts=self.counts if complete else None, observed_lower_bounds=self.counts, unknown_commands=self.unknown, truncated=self.truncated, unterminated_config=self.heredoc, version_probes=self.version_probes, asm_symabis=self.asm_symabis, c_probes=self.c_probes, include_root_hashes=sorted(self.include_roots), include_roots_truncated=self.include_roots_truncated, scope='Go -x command attempts; compiler descendants and compiler-driver internal tools are not separately counted; launch failures cannot be distinguished', work_marker_seen=self.work_seen)


def run_build(command, scope):
    parser = GoOutput()
    before = {name: cache_state(os.environ.get(name)) for name in ('GOCACHE', 'GOMODCACHE', 'GOROOT', 'LEGION_STALL_OUTER_GOCACHE', 'LEGION_STALL_OUTER_GOMODCACHE')}
    module_before = inventory(os.environ.get('GOMODCACHE'))
    cpu_before = resource.getrusage(resource.RUSAGE_CHILDREN)
    started = time.monotonic()
    status = 127
    child = None
    saved_signals = {}
    try:
        child = subprocess.Popen([command[0], 'build', '-x', *command[2:]], stderr=subprocess.PIPE, stdout=subprocess.DEVNULL if scope == 'comment-mention' else None)
        for sig in (signal.SIGINT, signal.SIGTERM):
            saved_signals[sig] = signal.signal(sig, lambda received, frame: child.send_signal(received) if child.poll() is None else None)
        dropping = False
        while True:
            line = child.stderr.readline(LINE_LIMIT + 1)
            if not line:
                break
            oversized = len(line) > LINE_LIMIT or dropping
            dropping = not line.endswith(b'\n') and oversized
            ordinary = parser.consume(line, oversized=oversized)
            if ordinary is not None:
                sys.stderr.buffer.write(ordinary)
                sys.stderr.buffer.flush()
        status = child.wait()
    except OSError:
        print('stall diagnostic: native build observation unavailable', file=sys.stderr)
        if child is not None:
            status = child.wait()
        parser.unknown += 1
    finally:
        for sig, handler in saved_signals.items():
            signal.signal(sig, handler)
        elapsed_ms = round((time.monotonic() - started) * 1000, 3)
        cpu_after = resource.getrusage(resource.RUSAGE_CHILDREN)
        module_after = inventory(os.environ.get('GOMODCACHE'))
        growth = None
        if module_before['complete'] and module_after['complete'] and not module_before['error'] and not module_after['error'] and module_before['files'] is not None and module_after['files'] is not None:
            growth = dict(files=module_after['files'] - module_before['files'], bytes=module_after['bytes'] - module_before['bytes'])
        cache_inputs = {name: dict(present=name in os.environ, value_hash=root_hash(os.environ[name]) if name in os.environ else None) for name in ('GOFLAGS', 'CGO_ENABLED', 'CGO_CFLAGS', 'CGO_CPPFLAGS', 'CGO_CXXFLAGS', 'CGO_LDFLAGS', 'CC', 'CXX', 'GOPATH', 'GOPROXY', 'GOWORK', 'GOENV', 'GOTOOLCHAIN', 'LEGION_GO_WORKSPACE_PROXY')}
        emit(dict(kind='cache-inputs', scope=scope, cwd_hash=root_hash(os.getcwd()), inputs=cache_inputs))
        emit(dict(kind='go-build', scope=scope, native_status=status, elapsed_ms=elapsed_ms, waited_tree_user_ms=round((cpu_after.ru_utime - cpu_before.ru_utime) * 1000, 3), waited_tree_system_ms=round((cpu_after.ru_stime - cpu_before.ru_stime) * 1000, 3), cpu_scope='RUSAGE_CHILDREN delta for this wrapper and waited descendants, not wall-clock hydration', cache_before=before, cache_after={name: cache_state(os.environ.get(name)) for name in before}, cache_branch=cache_branch(os.environ), inherited_cache_hashes={name: root_hash(os.environ[name]) if os.environ.get(name) else None for name in ('LEGION_STALL_OUTER_GOCACHE', 'LEGION_STALL_OUTER_GOMODCACHE')}, module_before=module_before, module_after=module_after, module_growth=growth, module_scope='bounded read-only regular-file inventory; includes download protocol and extracted files; growth is not hydration time', go=parser.summary(status)))
    if status < 0:
        sig = -status
        signal.signal(sig, signal.SIG_DFL)
        os.kill(os.getpid(), sig)
    return status


class Arguments(argparse.ArgumentParser):
    def error(self, message):
        self.exit(2, 'stall diagnostic: invalid observation request\n')


def main():
    argument_parser = Arguments(description=__doc__)
    argument_parser.add_argument('action', choices=('go',))
    argument_parser.add_argument('--scope', required=True, choices=SCOPES)
    args, command = argument_parser.parse_known_args()
    if command[:1] == ['--']:
        command = command[1:]
    if len(command) < 2 or command[1] != 'build':
        print('stall diagnostic: expected a native Go build', file=sys.stderr)
        return 2
    if args.scope == 'comment-mention' and not target_selected(os.environ):
        print('stall diagnostic: target observation is not admitted', file=sys.stderr)
        return 2
    return run_build(command, args.scope)


if __name__ == '__main__':
    sys.exit(main())
