#!/usr/bin/env python3
"""INFRA-8350 c-gazelle-configuration: the fixture part at CARRY_SHA and its negative control.

Adapted from the earlier tester's proof.py (dispatch://INFRA-8350/artifact/tester-config-937dc2bc-tgz):
- no GCS receipts (the route stores /work/out with --artifacts);
- a check that fails is recorded and the run goes on to the next fixture, so one run shows all;
- the negative arms run legion-carry built from FAULT_SHA, whose bazel_format calls a standalone
  Gazelle (no repository configuration) in place of the native runner; nothing else changes;
- controls: buildozer, buildifier or bazel missing from PATH, and a failed native Gazelle command.
All repositories and changes are disposable."""
import hashlib, json, os, pathlib, re, shutil, subprocess, sys, threading, time, traceback
import xml.etree.ElementTree as ET

P = pathlib.Path
ROOT = P(os.environ['PROOF_ROOT']); OUT = P(os.environ['PROOF_OUT']); OUT.mkdir(parents=True, exist_ok=True)
INPUT = P(os.environ['PROOF_INPUT']); BIN = ROOT / 'bin'; BIN.mkdir(exist_ok=True)
FAULTBIN = ROOT / 'fault-bin'; FAULTBIN.mkdir(exist_ok=True)
SHA = os.environ['CARRY_SHA']; FAULT = os.environ['FAULT_SHA']
GRAPH = 'e1d913cca477f8dc94e99aa99fec09691b0d4e78'
PREP = 'b1e36042d63bf6e05dc4061a1f56354afebea38f'; URL = 'https://github.com/cybermonklabs/legion.git'
CPUS = os.environ.get('PROOF_CPUS', '4'); ROUTE = os.environ.get('PROOF_ROUTE', 'build-job')
ENV = dict(os.environ, GOMAXPROCS=CPUS, GOFLAGS='-p=' + CPUS, GOTOOLCHAIN='local',
           GOPATH=str(ROOT / 'gopath'), GOMODCACHE=str(ROOT / 'gomodcache'), GOCACHE=str(ROOT / 'gocache'),
           GOPROXY='https://proxy.golang.org,direct', GOSUMDB='sum.golang.org',
           GIT_CONFIG_GLOBAL='/dev/null', GIT_CONFIG_NOSYSTEM='1',
           GIT_AUTHOR_NAME='Configuration proof', GIT_AUTHOR_EMAIL='proof@example.invalid',
           GIT_COMMITTER_NAME='Configuration proof', GIT_COMMITTER_EMAIL='proof@example.invalid',
           GIT_AUTHOR_DATE='2026-12-08T00:00:00Z', GIT_COMMITTER_DATE='2026-12-08T00:00:00Z')
ENV.pop('GOWORK', None)  # the fixture's native SDK resolution reads its own go.work
SYSTEM_PATH = ENV['PATH']
ENV['PATH'] = str(BIN) + ':' + SYSTEM_PATH
COMMANDS = []
RESULT = {'carry_sha': SHA, 'fault_sha': FAULT, 'graph_sha': GRAPH, 'preparation_sha': PREP,
          'checks': {}, 'fixtures': {}, 'controls': {}, 'versions': {}, 'errors': {}, 'route': ROUTE}
ANY = tuple(range(256))
GATE_BLOCKED = 86


def store(name, value):
    path = OUT / name; path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(value if isinstance(value, str) else json.dumps(value, indent=2) + '\n')


def run(label, args, cwd=ROOT, ok=(0,), env=None):
    n = len(COMMANDS) + 1; prefix = OUT / 'commands' / f'{n:03d}-{label}'; prefix.parent.mkdir(exist_ok=True)
    args = list(map(str, args)); start = time.time()
    print('COMMAND', label, json.dumps(args), 'cwd=' + str(cwd), flush=True)
    with P(str(prefix) + '.stdout').open('wb') as out, P(str(prefix) + '.stderr').open('wb') as err:
        cp = subprocess.run(args, cwd=cwd, env=dict(ENV, **(env or {})), stdout=out, stderr=err)
    a = P(str(prefix) + '.stdout'); b = P(str(prefix) + '.stderr')
    rec = {'label': label, 'argv': args, 'cwd': str(cwd), 'env': env or {}, 'exit': cp.returncode,
           'seconds': round(time.time() - start, 3), 'stdout': str(a.relative_to(OUT)), 'stderr': str(b.relative_to(OUT)),
           'stdout_bytes': a.stat().st_size, 'stderr_bytes': b.stat().st_size}
    COMMANDS.append(rec); store('commands.json', COMMANDS)
    print('EXIT', label, cp.returncode, 'seconds=' + str(rec['seconds']), flush=True)
    stdout = a.read_text(errors='replace'); stderr = b.read_text(errors='replace')
    if cp.returncode not in ok and cp.returncode != GATE_BLOCKED:
        raise RuntimeError(label + ': exit ' + str(cp.returncode) + '\n' + stderr[-10000:])
    if cp.returncode == GATE_BLOCKED and GATE_BLOCKED not in ok:
        raise RuntimeError(label + ': dependency gate blocked; native command unrun\n' + stderr[-2000:])
    return cp.returncode, stdout, stderr


def git(label, args, cwd, ok=(0,)): return run(label, ['git', *args], cwd, ok)
def bazel(label, args, cwd, ok=(0,)): return run(label, ['bazel', *args], cwd, ok)


def check(name, passed, **data):
    RESULT['checks'][name] = {'passed': bool(passed), **data}; store('results.json', RESULT)
    print('CHECK', name, 'PASS' if passed else 'FAIL', flush=True)
    return bool(passed)


def commit(label, cwd):
    git(label + '-add', ['add', '-A'], cwd); git(label + '-commit', ['commit', '--allow-empty', '-qm', label], cwd)
    return git(label + '-identity', ['rev-parse', 'HEAD', 'HEAD^{tree}'], cwd)[1].split()


def snapshot(label, cwd, base):
    # A copy of the index records the checkout's tree, untracked files included, and leaves the
    # checkout's own index as legion-carry left it.
    store(label + '/identity.txt', git(label + '-identity', ['rev-parse', 'HEAD', 'HEAD^{tree}'], cwd)[1])
    index = P(cwd) / git(label + '-index-path', ['rev-parse', '--git-path', 'index'], cwd)[1].strip()
    copy = ROOT / 'snapshot-index' / label; copy.parent.mkdir(parents=True, exist_ok=True)
    if index.exists(): shutil.copy2(index, copy)
    env = {'GIT_INDEX_FILE': str(copy)}
    run(label + '-stage', ['git', 'add', '-A'], cwd, env=env)
    tree = run(label + '-tree', ['git', 'write-tree'], cwd, env=env)[1].strip(); store(label + '/tree.txt', tree + '\n')
    # The binary full-index diff from the public base rebuilds this exact tree.
    store(label + '/full.diff', run(label + '-diff', ['git', 'diff', '--cached', '--binary', '--full-index', base], cwd, env=env)[1])
    copy.unlink()
    return tree


def clone(label, sha, depth='1'):
    cwd = ROOT / label
    run(label + '-init', ['git', 'init', '-q', cwd]); git(label + '-remote', ['remote', 'add', 'origin', URL], cwd)
    git(label + '-fetch', ['fetch', '--depth', depth, '--filter=blob:none', '--no-tags', 'origin', sha], cwd)
    git(label + '-checkout', ['checkout', '--detach', sha], cwd)
    return cwd


def worktree(label, repo, rev):
    path = ROOT / label; git(label + '-worktree', ['worktree', 'add', '--detach', path, rev], repo); return path


def build_carry(label, sha, outdir, tools):
    source = clone(label, sha, '2')
    store(label + '-identity.txt', git(label + '-identities', ['rev-parse', 'HEAD', 'HEAD^{tree}', 'HEAD^'], source)[1])
    run(label + '-mod-download', ['go', '-C', source / 'tools', 'mod', 'download'], env={'GOWORK': 'off'})
    pkgs = ['./moves/cmd/legion-carry', *(['tool'] if tools else [])]
    run(label + '-build', ['go', '-C', source / 'tools', 'build', '-o', str(outdir) + '/', *pkgs],
        env={'GOWORK': 'off', 'GOPROXY': 'off', 'GOSUMDB': 'off'})
    s = run(label + '-vcs-version', ['go', 'version', '-m', outdir / 'legion-carry'])[1]
    check(label + '_binary_provenance', 'vcs.revision=' + sha in s and 'vcs.modified=false' in s, metadata=s)
    status = git(label + '-status', ['status', '--porcelain=v1', '--untracked-files=all'], source)[1]
    check(label + '_source_unmodified', status == '', status=status)
    return source


def setup():
    for label, args in [('host-go', ['go', 'version']), ('go-env', ['go', 'env']), ('git-version', ['git', '--version']),
                        ('nproc', ['nproc']), ('uname', ['uname', '-a'])]:
        run(label, args)
    source = build_carry('carry-source', SHA, BIN, True)
    for name in ['buildozer', 'buildifier']:
        RESULT['versions'][name + '_buildinfo'] = run(name + '-version', ['go', 'version', '-m', BIN / name])[1]
        RESULT['versions'][name + '_version'] = run(name + '-actual-version', [BIN / name, '-version'])[1]
    store('binary-hashes.json', {name: hashlib.sha256((BIN / name).read_bytes()).hexdigest() for name in ['legion-carry', 'buildozer', 'buildifier']})
    fault = build_carry('fault-source', FAULT, FAULTBIN, False)
    store('fault-commit.txt', git('fault-show', ['show', '--stat', '--format=fuller', 'HEAD'], fault)[1])
    store('fault.diff', git('fault-diff', ['diff', '--full-index', 'HEAD^', 'HEAD'], fault)[1])
    check('fault_parent_is_carry_sha', git('fault-parent', ['rev-parse', 'HEAD^'], fault)[1].strip() == SHA)
    names = git('fault-paths', ['diff', '--name-only', 'HEAD^', 'HEAD'], fault)[1].split()
    check('fault_changes_only_bazelformat', names == ['tools/moves/internal/transform/bazelformat.go'], paths=names)
    store('fault-binary-hash.txt', hashlib.sha256((FAULTBIN / 'legion-carry').read_bytes()).hexdigest() + '\n')
    wrapper = BIN / 'bazel'; shutil.copy2(INPUT / 'bazel-wrapper.py', wrapper); wrapper.chmod(0o755)
    ENV['NATIVE_BAZEL'] = os.environ['NATIVE_BAZEL']; ENV['BAZEL_AUDIT'] = str(OUT / 'native-subprocesses')
    RESULT['versions']['bazel_launcher'] = run('bazelisk-bazel-version', [ENV['NATIVE_BAZEL'], '--version'], ok=ANY, env={'USE_BAZEL_VERSION': '8.9.0'})[1].strip()
    store('bazelisk-sha256.txt', hashlib.sha256(P(ENV['NATIVE_BAZEL']).read_bytes()).hexdigest() + '\n')
    RESULT['positive_path_gazelle'] = shutil.which('gazelle', path=ENV['PATH'])
    check('positive_path_has_no_standalone_gazelle', RESULT['positive_path_gazelle'] is None, found=RESULT['positive_path_gazelle'])
    return source


def query(label, expr, cwd):
    return bazel(label, ['query', expr, '--output=xml'], cwd)[1]


def attrs(xml):
    result = {}
    for rule in ET.fromstring(xml).findall('rule'):
        values = {'class': rule.get('class')}
        for node in rule:
            if node.get('name'):
                values[node.get('name')] = [c.get('value') for c in node] if node.tag == 'list' else node.get('value')
        result[rule.get('name')] = values
    return result


def scopes(dirs): return 'set(' + ' '.join('//' + d + ':all' for d in dirs) + ')'


def underlying(cwd):
    # Discover Gazelle and the SDK from the native graph and record their actual versions.
    execution_root = P(bazel('native-execution-root', ['info', 'execution_root'], cwd)[1].strip())
    s = bazel('gazelle-binary-targets', ['query', 'kind("go_binary rule", deps(//:gazelle))'], cwd)[1]
    root = bazel('native-wrapper-files', ['cquery', '//:gazelle', '--output=files'], cwd)[1]
    store('native-wrapper-paths.txt', root)
    for f in root.splitlines():
        path = execution_root / f
        if path.is_file() and path.stat().st_size < 1024 * 1024:
            store('native-wrapper-' + path.name + '.txt', path.read_text(errors='replace'))
    candidates = []
    for label in s.split():
        for f in bazel('gazelle-binary-files', ['cquery', label, '--output=files'], cwd)[1].splitlines():
            path = (execution_root / f).resolve()
            if not path.is_file() or path.read_bytes()[:4] != b'\x7fELF': continue
            rc, metadata, _ = run('gazelle-go-metadata', ['go', 'version', '-m', path], ok=ANY)
            RESULT['versions'].setdefault('gazelle_binaries', []).append({'label': label, 'path': str(path), 'buildinfo': metadata})
            if rc == 0 and label.endswith('//cmd/gazelle:gazelle'):
                candidates.append((label, path, metadata))
    if len(candidates) != 1: raise RuntimeError('expected one native Gazelle Go binary: ' + str([(a, str(b)) for a, b, _ in candidates]))
    label, path, metadata = candidates[0]
    target = ROOT / 'standalone-gazelle'; shutil.copy2(path, target); target.chmod(0o755)
    ENV['STANDALONE_GAZELLE'] = str(target)
    (FAULTBIN / 'gazelle').symlink_to(target)
    run('standalone-help', [target, '-help'], cwd, ok=ANY)
    store('standalone-binary.json', {'native_label': label, 'native_path': str(path), 'path': str(target),
                                     'sha256': hashlib.sha256(target.read_bytes()).hexdigest(), 'metadata': metadata})
    output_base = bazel('native-output-base', ['info', 'output_base'], cwd)[1].strip()
    paths = sorted({p.resolve() for p in (P(output_base) / 'external').glob('**/bin/go') if p.is_file()})
    if not paths: raise RuntimeError('native SDK executable absent from native output graph')
    RESULT['versions']['native_sdk'] = {str(p): run('native-sdk-version-' + str(i), [p, 'version'], cwd)[1].strip() for i, p in enumerate(paths)}
    binaries = sorted((P(os.environ['BAZELISK_HOME'])).glob('downloads/**/bin/bazel'))
    store('native-bazel-hashes.json', {str(p): hashlib.sha256(p.read_bytes()).hexdigest() for p in binaries})


def baseline(repo, kind):
    cwd = worktree(kind + '-baseline', repo, GRAPH)
    RESULT['versions'][kind + '_bazel_version'] = bazel(kind + '-bazel-version', ['version'], cwd)[1]
    rc, s, _ = bazel(kind + '-baseline-native-diff', ['run', '//:gazelle', '--', '-mode=diff'], cwd, ok=ANY)
    store(kind + '-baseline/native-diff.txt', s)
    if not check(kind + '_baseline_native_clean', rc == 0 and s == '', exit=rc, diff_bytes=len(s.encode())):
        raise RuntimeError('native graph baseline not clean')
    graph = bazel(kind + '-mod-graph', ['mod', 'graph'], cwd)[1]
    RESULT['versions'][kind + '_module_versions'] = sorted(set(re.findall(r'\b((?:gazelle|rules_go|buildtools|bazel_gazelle)@[^\s)]+)', graph)))
    if kind == 'extract':
        git('fetch-preparation', ['fetch', '--depth', '250', '--filter=blob:none', '--no-tags', 'origin', GRAPH, PREP], repo)
        git('merge-preparation', ['merge', '--no-commit', '--no-ff', PREP], cwd, ok=(0, 1))
        conflicts = git('preparation-conflicts', ['diff', '--name-only', '--diff-filter=U'], cwd)[1].splitlines()
        allowed = ['.github/ci-gates/docs.py', '.github/ci-gates/worker-image.py', '.github/go-legs.yaml', '.github/workflows/docs-pages.yaml']
        if set(conflicts) - set(allowed): raise RuntimeError('unexpected setup conflicts ' + str(conflicts))
        for f in allowed:
            if git('preparation-path', ['cat-file', '-e', GRAPH + ':' + f], cwd, ok=(0, 128))[0] == 0:
                git('preparation-keep-graph', ['checkout', GRAPH, '--', f], cwd)
            else:
                git('preparation-remove', ['rm', '-f', '--ignore-unmatch', f], cwd)
        commit('documented-preparation-merge', cwd)
        bazel('prepare-native-destination', ['run', '//:gazelle', '--', 'packages/envoy/dispatchwire/live'], cwd)
        identity = commit('documented-prepared-base', cwd)
        check('prepared_base_matches_documented_tree', identity[1] == 'e1c26eb9c4a5383e0322ebab764da0c2f55d4b15', actual=identity[1])
    if 'STANDALONE_GAZELLE' not in ENV: underlying(cwd)
    sha = git(kind + '-prepared-sha', ['rev-parse', 'HEAD'], cwd)[1].strip()
    RESULT[kind + '_prepared_commit'] = sha; RESULT[kind + '_prepared_tree'] = snapshot(kind + '-prepared', cwd, GRAPH)
    bazel(kind + '-baseline-shutdown', ['shutdown'], cwd)
    return cwd, sha


def install(label, cwd, m):
    d = cwd / 'tools/moves/registry' / m['id']; d.mkdir(parents=True, exist_ok=True)
    (d / 'manifest.json').write_text(json.dumps(m, indent=2) + '\n')
    store(label + '/manifest.json', m)
    return commit(label + '-manifest', cwd)


def imports(source):
    # Lexical import declarations only, not arbitrary quoted strings from Go bodies.
    result = []
    for group in re.finditer(r'(?m)^import\s*(?:\((.*?)\)|(?:[\w.]+\s+)?"([^"\n]+)")', source, re.S):
        result.extend(re.findall(r'"([^"\n]+)"', group.group(1)) if group.group(1) is not None else [group.group(2)])
    return result


def expected(label, before, after, dirs, m):
    olddirs = [m['sources'][0] if d == m['destinations'][0] and m['kind'] == 'file_rename' else d for d in dirs]
    base = attrs(query(label + '-original-native-graph', 'kind("go_(library|test|binary) rule", deps(' + scopes(olddirs) + ', 1))', before))
    bazel(label + '-original-native-shutdown', ['shutdown'], before)
    actual = attrs(query(label + '-actual-native-graph', 'kind("go_(library|test|binary) rule", deps(' + scopes(dirs) + ', 1))', after))
    external = {v.get('importpath'): name for name, v in base.items() if name.startswith('@') and v.get('importpath')}
    rows = []; missing = []; unmapped = []
    for rule, data in actual.items():
        if not rule.startswith('//'): continue
        pkg = rule[2:].split(':')[0]
        if pkg not in dirs: continue
        for src in data.get('srcs', []):
            if not src.endswith('.go'): continue
            srcpath = src[2:].replace(':', '/', 1) if src.startswith('//') else pkg + '/' + src.lstrip(':')
            file = after / srcpath
            if not file.is_file(): continue
            for imp in imports(file.read_text()):
                if '.' not in imp.split('/')[0] or imp.startswith(('github.com/sjawhar/envoy', 'github.com/sjawhar/legion')): continue
                target = external.get(imp)
                row = {'import': imp, 'file': srcpath, 'rule': rule, 'expected_label': target,
                       'present': target in data.get('deps', []) if target else False}
                rows.append(row)
                if target is None: unmapped.append(row)
                elif not row['present']: missing.append(row)
    store(label + '/expected-labels.json', rows)
    original_labels = {name for name in base if name.startswith('@')}; surviving = set(actual)
    removed = sorted(original_labels - surviving)
    store(label + '/removed-external-labels.json', removed)
    jose = [r for r in rows if '/token/jose' in r['import']]
    RESULT['fixtures'][label].update(expected_label_rows=len(rows), present_rows=sum(r['present'] for r in rows),
                                     missing=missing, unmapped=unmapped, removed_external_labels=removed, jose=jose)
    return bool(rows) and not missing and not unmapped and not removed


def apply_case(label, repo, base, before, m, fault=False):
    cwd = worktree(label, repo, base); item = RESULT['fixtures'].setdefault(label, {'fault': fault})
    carry = (FAULTBIN if fault else BIN) / 'legion-carry'
    env = {'PATH': str(FAULTBIN) + ':' + ENV['PATH']} if fault else {}
    item['carry_binary'] = str(carry); item['carry_sha256'] = hashlib.sha256(carry.read_bytes()).hexdigest()
    item['input'] = install(label, cwd, m); item['input_tree'] = snapshot(label + '-input', cwd, base)
    rc, s, e = run(label + '-apply', [carry, '-C', cwd, 'apply', m['id']], ok=ANY, env=env)
    item['apply'] = {'exit': rc, 'stdout': s, 'stderr': e}; item['map'] = m
    if label == 'cipher-positive' and rc and 'where native Gazelle writes' in e:
        # Exactly R3's refusal, not a guessed rename or a bypass of its comparison.
        match = re.search(r'holds the Go rules \[(.*?)\] where native Gazelle writes \[(.*?)\]', e)
        if not match: raise RuntimeError('unparsed R3 refusal')
        old = match.group(1).split(', '); new = match.group(2).split(', ')
        if len(old) != len(new): raise RuntimeError('R3 rule counts differ')
        renames = {}
        for a, b in zip(old, new):
            ak, an = a.split(' ', 1); bk, bn = b.split(' ', 1)
            if ak != bk: raise RuntimeError('R3 kind lists differ')
            if an != bn: renames['//' + m['destinations'][0] + ':' + an] = bn
        if not renames: raise RuntimeError('R3 refused with no rename')
        m = dict(m, bazel_renames=renames); item['initial_refusal'] = item['apply']; item['map'] = m
        check('cipher_refusal_no_worktree_write', git('cipher-refusal-status', ['status', '--porcelain=v1'], cwd)[1] == '')
        item['initial_input'] = item['input']
        item['input'] = install(label + '-r3-map', cwd, m); item['input_tree'] = snapshot(label + '-r3-input', cwd, base)
        rc, s, e = run(label + '-apply-r3-map', [carry, '-C', cwd, 'apply', m['id']], ok=ANY, env=env)
        item['apply'] = {'exit': rc, 'stdout': s, 'stderr': e}
    if rc:
        item['failed_output_tree'] = snapshot(label + '-failed-output', cwd, base)
        if fault:
            item['rejected_at'] = 'apply'
            check(label + '_control_rejected_at_apply', True, exit=rc)
        else:
            check(label + '_apply', False, exit=rc)
        return m
    if not fault: check(label + '_apply', True, exit=rc)
    item['output_tree'] = snapshot(label + '-output', cwd, base)
    changed = git(label + '-changed-paths', ['diff', 'HEAD', '--name-only', '--no-renames'], cwd)[1].splitlines()
    changed += git(label + '-untracked-paths', ['ls-files', '--others', '--exclude-standard'], cwd)[1].splitlines()
    item['changed_paths'] = sorted(set(changed))
    dirs = sorted({str(P(f).parent) for f in changed if f.endswith('.go') and (cwd / P(f).parent).is_dir()})
    if not dirs: raise RuntimeError('actual CLI output has no changed Go directories relative to HEAD')
    item['affected_dirs'] = dirs
    labels_ok = expected(label, before, cwd, dirs, m)
    rejected = not labels_ok and bool(item['missing'] or item['removed_external_labels'])
    check(label + ('_expected_label_control_rejected' if fault else '_expected_labels'), rejected if fault else labels_ok,
          rows=item['expected_label_rows'], missing=len(item['missing']), unmapped=len(item['unmapped']),
          removed=len(item['removed_external_labels']))
    if fault:
        # A second standalone diff can be empty while the graph is already damaged.
        rc, s, e = run(label + '-second-standalone-diff', [ENV['STANDALONE_GAZELLE'], 'update', '-repo_root=' + str(cwd),
                       '-go_naming_convention_external=import', '-mode=diff', *dirs], cwd, ok=ANY, env={'GOPROXY': 'off', 'GOSUMDB': 'off'})
        item['second_standalone_diff'] = {'exit': rc, 'stdout_bytes': len(s.encode()), 'stderr_bytes': len(e.encode())}
        store(label + '/second-standalone-diff.txt', s)
        RESULT['observations'] = RESULT.get('observations', {})
        RESULT['observations'][label + '_second_standalone_diff_clean'] = rc == 0 and s == ''
    rc, s, e = bazel(label + '-whole-tree-native-diff', ['run', '//:gazelle', '--', '-mode=diff'], cwd, ok=ANY)
    store(label + '/whole-tree-native-diff.txt', s)
    item['native_diff'] = {'exit': rc, 'stdout_bytes': len(s.encode()), 'gate_blocked': rc == GATE_BLOCKED}
    check(label + ('_native_diff_control_rejected' if fault else '_native_diff'),
          (rc not in (0, GATE_BLOCKED) or s != '') if fault else (rc == 0 and s == ''), exit=rc, diff_bytes=len(s.encode()))
    destination = m['destinations'][0] if m['kind'] == 'file_rename' else str(P(m['destinations'][0]).parent)
    target = '//' + destination + ':' + P(destination).name
    expr = 'rdeps(' + scopes(dirs) + ', ' + target + ', 1)'
    rc, s, e = bazel(label + '-importer-rdeps', ['query', expr], cwd, ok=ANY)
    item['rdeps'] = {'exit': rc, 'labels': s.splitlines(), 'query': expr}
    if not fault:
        check(label + '_moved_importer_edges', rc == 0 and any(not l.startswith('//' + destination + ':') for l in s.splitlines()), query=expr, labels=s.splitlines())
    # The no-compute query on the tree the map wrote, before the native build. On the build Job
    # route a pulumi or /go/gcp/compute label holds the build back; on GitHub Actions
    # (PROOF_ROUTE=github-actions) the query is recorded and the build runs.
    rc, s, e = bazel(label + '-dependency-query', ['query', 'deps(' + scopes(dirs) + ')', '--output=label'], cwd, ok=ANY)
    labels = s.splitlines()
    blocked = [l for l in labels if 'pulumi' in l.lower() or '/go/gcp/compute' in l.lower()]
    item['dependency_query'] = {'exit': rc, 'label_count': len(labels), 'blocked_labels': blocked, 'route': ROUTE,
                                'generic_compute_labels': [l for l in labels if 'compute' in l.lower()]}
    store(label + '/dependency-query-labels.txt', s)
    if ROUTE == 'github-actions':
        check(label + '_dependency_query_recorded', rc == 0 and bool(labels), exit=rc, labels=len(labels), blocked=len(blocked))
        build = rc == 0 and bool(labels)
    else:
        build = check(label + '_no_compute_dependency_query', rc == 0 and bool(labels) and not blocked, exit=rc, labels=len(labels), blocked=blocked)
    if not build:
        item['build_exit'] = None; item['native_build_unrun'] = 'dependency query held the build back on ' + ROUTE
    else:
        rc, s, e = bazel(label + '-native-build', ['build', '--keep_going', *['//' + d + ':all' for d in dirs]], cwd, ok=ANY)
        item['build_exit'] = rc
        store(label + '/native-build.stderr.txt', e)
        if rc == GATE_BLOCKED:
            item['native_build_unrun'] = 'wrapper gate blocked'
            check(label + '_native_build_ran', False, exit=rc)
        else:
            check(label + ('_native_build_control_rejected' if fault else '_native_build'), rc != 0 if fault else rc == 0, exit=rc)
            if fault:
                strict = [l for l in (s + e).splitlines() if 'missing strict dependencies' in l or 'import of "' in l]
                item['strict_dependency_lines'] = strict[:200]
                check(label + '_missing_strict_dependencies', 'compilepkg: missing strict dependencies' in s + e, lines=len(strict))
    if fault:
        store(label + '/fault-tree.diff', git(label + '-fault-diff', ['diff', '--full-index', '--binary'], cwd)[1])
        positive = RESULT['fixtures'].get(label.replace('negative', 'positive'), {}).get('output_tree')
        if positive:
            store(label + '/fault-versus-positive.diff', git(label + '-fault-vs-positive', ['diff', '--full-index', positive, item['output_tree']], cwd)[1])
    if os.environ.get('PROOF_EXPUNGE') == '1':
        # Disk on a GitHub runner: drop this checkout's output base and the checkout itself.
        bazel(label + '-expunge', ['clean', '--expunge'], cwd)
        git(label + '-remove', ['worktree', 'remove', '--force', cwd], repo)
    else:
        bazel(label + '-shutdown', ['shutdown'], cwd)
    store('results.json', RESULT)
    return m


def restricted_path(tool):
    # PATH with no directory that holds `tool`: the proof's bin without it, and each system
    # directory that holds it replaced by a copy of its other entries, as symbolic links.
    out = ROOT / ('path-without-' + tool); shutil.rmtree(out, ignore_errors=True); out.mkdir()
    dirs = [out / 'bin']; (out / 'bin').mkdir()
    for entry in BIN.iterdir():
        if entry.name != tool: (out / 'bin' / entry.name).symlink_to(entry)
    for n, d in enumerate(SYSTEM_PATH.split(':')):
        dp = P(d)
        if not dp.is_dir(): continue
        if (dp / tool).exists():
            shadow = out / ('sys-' + str(n)); shadow.mkdir()
            for entry in dp.iterdir():
                if entry.name != tool: (shadow / entry.name).symlink_to(entry)
            dirs.append(shadow)
        else:
            dirs.append(dp)
    return ':'.join(map(str, dirs))


def controls(repo, base, m):
    # Missing native programs: legion-carry must refuse with no-bazel-tool naming the program.
    for tool in ['buildozer', 'buildifier', 'bazel']:
        label = 'missing-' + tool; item = RESULT['controls'].setdefault(label, {})
        try:
            cwd = worktree(label, repo, base); item['input'] = install(label, cwd, m)
            path = restricted_path(tool); found = shutil.which(tool, path=path)
            item['path'] = path; item['tool_found_on_path'] = found
            rc, s, e = run(label + '-apply', [BIN / 'legion-carry', '-C', cwd, 'apply', m['id']], ok=ANY, env={'PATH': path})
            status = git(label + '-status', ['status', '--porcelain=v1'], cwd)[1]
            item.update(exit=rc, stdout=s, stderr=e, worktree_status=status)
            text = s + e
            check(label + '_refused_naming_it', found is None and rc != 0 and 'no-bazel-tool' in text and tool in text,
                  exit=rc, tool_found=found, worktree_clean=status == '')
            git(label + '-remove', ['worktree', 'remove', '--force', cwd], repo)
        except Exception:
            item['error'] = traceback.format_exc(); check(label + '_refused_naming_it', False, error=item['error'][-2000:])
    # A failed native Gazelle command: legion-carry must fail, naming the command and its error.
    label = 'native-gazelle-fails'; item = RESULT['controls'].setdefault(label, {})
    try:
        cwd = worktree(label, repo, base); item['input'] = install(label, cwd, m)
        rc, s, e = run(label + '-apply', [BIN / 'legion-carry', '-C', cwd, 'apply', m['id']], ok=ANY, env={'NATIVE_FAIL': '1'})
        status = git(label + '-status', ['status', '--porcelain=v1'], cwd)[1]
        item.update(exit=rc, stdout=s, stderr=e, worktree_status=status)
        text = s + e
        check(label + '_failed_naming_command', rc != 0 and 'run' in text and '//:gazelle' in text and 'NATIVE_FAIL' in text,
              exit=rc, worktree_clean=status == '')
        git(label + '-remove', ['worktree', 'remove', '--force', cwd], repo)
    except Exception:
        item['error'] = traceback.format_exc(); check(label + '_failed_naming_command', False, error=item['error'][-2000:])


def case(label, *args, **kwargs):
    try:
        return apply_case(label, *args, **kwargs)
    except Exception:
        RESULT['errors'][label] = traceback.format_exc(); print(RESULT['errors'][label], flush=True)
        store('results.json', RESULT)
        return args[-1]


def gates():
    rows = []
    for path in sorted((OUT / 'native-subprocesses').glob('*-dependency-query.json')):
        g = json.loads(path.read_text())
        rows.append({k: g.get(k) for k in ('requested', 'command', 'cwd', 'exit', 'seconds', 'targets', 'label_count',
                                          'blocked_labels', 'generic_compute_count', 'enforced', 'passed')} | {'evidence': path.name})
    store('native-compile-query-gates.json', rows)
    return rows


def main():
    setup(); repo = clone('native-source', GRAPH)
    for kind in ['extract', 'cipher']:
        try:
            before, base = baseline(repo, kind)
        except Exception:
            RESULT['errors'][kind + '-baseline'] = traceback.format_exc(); print(RESULT['errors'][kind + '-baseline'], flush=True)
            continue
        if kind == 'extract':
            for alias in [True, False]:
                m = json.loads((INPUT / 'extraction-manifest.json').read_text()); m['aliases'] = alias; m['bazel_format'] = True
                if not alias: m['writes'] = ['**/*.go', '**/BUILD.bazel']
                if alias: controls(repo, base, m)
                label = 'extract-aliases-' + str(alias).lower()
                case(label + '-positive', repo, base, before, m)
                case(label + '-negative', repo, base, before, m, fault=True)
        else:
            m = json.loads((INPUT / 'cipherwire-manifest.json').read_text()); m['bazel_format'] = True
            m = case('cipher-positive', repo, base, before, m)
            case('cipher-negative', repo, base, before, m, fault=True)
        check(kind + '_canonical_baseline_unmodified', git(kind + '-canonical-status', ['status', '--porcelain=v1'], before)[1] == '')
        store('results.json', RESULT)
    rows = gates()
    RESULT['gate_summary'] = {'count': len(rows), 'passed': sum(bool(r['passed']) for r in rows),
                              'blocked': [r for r in rows if r['blocked_labels']]}
    expected_checks = []
    for label in ['extract-aliases-true', 'extract-aliases-false', 'cipher']:
        expected_checks += [label + '-positive_apply', label + '-positive_expected_labels', label + '-positive_native_diff',
                            label + '-positive_native_build']
    missing = [c for c in expected_checks if c not in RESULT['checks']]
    RESULT['missing_checks'] = missing
    RESULT['all_checks_passed'] = bool(RESULT['checks']) and all(v['passed'] for v in RESULT['checks'].values()) \
        and not RESULT['errors'] and not missing
    store('results.json', RESULT)
    return 0 if RESULT['all_checks_passed'] else 1


stop = threading.Event()
def sample():
    with (OUT / 'cgroup-samples.jsonl').open('w') as f:
        while not stop.is_set():
            row = {'time': time.time()}
            for name in ['memory.current', 'memory.peak', 'memory.events', 'cpu.stat', 'cpu.max']:
                path = P('/sys/fs/cgroup') / name
                if path.exists(): row[name] = path.read_text()
            f.write(json.dumps(row) + '\n'); f.flush(); stop.wait(5)
sampler = threading.Thread(target=sample, daemon=True); sampler.start(); started = time.time()
try:
    code = main()
except Exception:
    RESULT['fatal'] = traceback.format_exc(); store('results.json', RESULT); print(RESULT['fatal'], flush=True); code = 1
finally:
    stop.set(); sampler.join()
    store('proof-wall-seconds.txt', str(round(time.time() - started, 1)) + '\n')
    for name in ['memory.peak', 'memory.events', 'cpu.stat', 'cpu.max']:
        path = P('/sys/fs/cgroup') / name
        if path.exists(): store('cgroup-final-' + name + '.txt', path.read_text())
print('PROOF_EXIT', code, 'all_checks_passed', RESULT.get('all_checks_passed'), flush=True)
for name, v in RESULT['checks'].items():
    print('RESULT', 'PASS' if v['passed'] else 'FAIL', name, flush=True)
sys.exit(code)
