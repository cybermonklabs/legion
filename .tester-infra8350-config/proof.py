#!/usr/bin/env python3
"""Complete configuration fixtures, with preparation and six independent build checkpoints."""
import hashlib, json, os, pathlib, re, shutil, sys, time, traceback
from capture import Diagnostics, Termination, atomic_json, execute, terminate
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
BUILDS = {}
FIXTURES = [kind + '-' + arm for kind in ['extract-aliases-true', 'extract-aliases-false', 'cipher']
            for arm in ['positive', 'negative']]
RESULT = {'carry_sha': SHA, 'fault_sha': FAULT, 'graph_sha': GRAPH, 'preparation_sha': PREP,
          'checks': {}, 'fixtures': {}, 'controls': {}, 'versions': {}, 'errors': {}, 'route': ROUTE}
ANY = tuple(range(256))
GATE_BLOCKED = 86


def store(name, value):
    path = OUT / name; path.parent.mkdir(parents=True, exist_ok=True)
    if isinstance(value, str):
        path.write_text(value)
    else:
        atomic_json(path, value)


def run(label, args, cwd=ROOT, ok=(0,), env=None):
    n = len(COMMANDS) + 1; prefix = OUT / 'commands' / f'{n:03d}-{label}'; prefix.parent.mkdir(exist_ok=True)
    args = list(map(str, args))
    rec = execute(prefix, args, cwd=cwd, env=dict(ENV, **(env or {})), layer='proof.run', label=label, overrides=env or {})
    a = P(rec['stdout']); b = P(rec['stderr'])
    COMMANDS.append(rec); store('commands.json', COMMANDS)
    stdout = a.read_text(errors='replace'); stderr = b.read_text(errors='replace')
    if rec['exit'] not in ok and rec['exit'] != GATE_BLOCKED:
        raise RuntimeError(label + ': exit ' + str(rec['exit']) + '\n' + stderr[-10000:])
    if rec['exit'] == GATE_BLOCKED and GATE_BLOCKED not in ok:
        raise RuntimeError(label + ': dependency gate blocked; native command unrun\n' + stderr[-2000:])
    return rec['exit'], stdout, stderr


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
    store(label + '/identity.txt', git(label + '-identity', ['rev-parse', 'HEAD', 'HEAD^{tree}'], cwd)[1])
    index = P(cwd) / git(label + '-index-path', ['rev-parse', '--git-path', 'index'], cwd)[1].strip()
    copy = ROOT / 'snapshot-index' / label; copy.parent.mkdir(parents=True, exist_ok=True)
    if index.exists(): shutil.copy2(index, copy)
    env = {'GIT_INDEX_FILE': str(copy)}
    run(label + '-stage', ['git', 'add', '-A'], cwd, env=env)
    tree = run(label + '-tree', ['git', 'write-tree'], cwd, env=env)[1].strip(); store(label + '/tree.txt', tree + '\n')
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


def specifier_preflight(source):
    pinned = (source / '.bun-version').read_text().strip()
    for label, binary, overrides in [
            ('carry', BIN / 'legion-carry', {}),
            ('fault', FAULTBIN / 'legion-carry', {'PATH': str(FAULTBIN) + ':' + ENV['PATH']})]:
        effective = dict(ENV, **overrides)
        bun = shutil.which('bun', path=effective['PATH'])
        if not bun:
            raise RuntimeError(label + ': pinned Bun is absent from the actual CLI environment')
        version = run(label + '-bun-version', [bun, '--version'], env=overrides)[1].strip()
        if version != pinned:
            raise RuntimeError(label + ': Bun version ' + version + ' differs from pin ' + pinned)
        RESULT['versions'][label + '_bun'] = {'path': bun, 'version': version,
                                             'sha256': hashlib.sha256(P(bun).read_bytes()).hexdigest()}
        cwd = ROOT / ('specifier-smoke-' + label)
        cwd.mkdir()
        files = {'lib/lib.ts': 'export const x = 1;\n',
                 'app/a.ts': "import { x } from '../lib/lib';\nexport const y = x;\n"}
        manifest = {'id': '20261225190000-specifier-smoke', 'kind': 'file_rename',
                    'sources': ['lib'], 'destinations': ['moved'],
                    'reads': ['**/*.ts'], 'writes': ['**/*.ts']}
        files['tools/moves/registry/' + manifest['id'] + '/manifest.json'] = json.dumps(manifest)
        for name, content in files.items():
            path = cwd / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(content)
        git(label + '-specifier-init', ['init', '-q'], cwd)
        commit(label + '-specifier-input', cwd)
        run(label + '-specifier-apply', [binary, '-C', cwd, 'apply', manifest['id']], env=overrides)
        importer = (cwd / 'app/a.ts').read_text()
        if importer != "import { x } from '../moved/lib';\nexport const y = x;\n" \
                or (cwd / 'lib/lib.ts').exists() or (cwd / 'moved/lib.ts').read_text() != files['lib/lib.ts']:
            raise RuntimeError(label + ': actual CLI specifier rewrite differs from the expected move')
        check(label + '_specifier_startup', True, bun=RESULT['versions'][label + '_bun'], importer=importer)


def setup():
    for label, args in [('host-go', ['go', 'version']), ('go-env', ['go', 'env']), ('git-version', ['git', '--version']),
                        ('bun-version', ['bun', '--version']), ('nproc', ['nproc']), ('uname', ['uname', '-a'])]:
        run(label, args)
    source = build_carry('carry-source', SHA, BIN, True)
    for name in ['buildozer', 'buildifier']:
        RESULT['versions'][name + '_buildinfo'] = run(name + '-version', ['go', 'version', '-m', BIN / name])[1]
        RESULT['versions'][name + '_version'] = run(name + '-actual-version', [BIN / name, '-version'])[1]
    store('binary-hashes.json', {name: hashlib.sha256((BIN / name).read_bytes()).hexdigest() for name in ['legion-carry', 'buildozer', 'buildifier']})
    fault = build_carry('fault-source', FAULT, FAULTBIN, False)
    store('fault-commit.txt', git('fault-show', ['show', '--stat', '--format=fuller', 'HEAD'], fault)[1])
    fault_diff = git('fault-diff', ['diff', '--full-index', 'HEAD^', 'HEAD'], fault)[1]
    store('fault.diff', fault_diff)
    check('fault_matches_original_plant', fault_diff == (INPUT / 'original-fault.diff').read_text())
    check('fault_parent_is_carry_sha', git('fault-parent', ['rev-parse', 'HEAD^'], fault)[1].strip() == SHA)
    names = git('fault-paths', ['diff', '--name-only', 'HEAD^', 'HEAD'], fault)[1].split()
    check('fault_changes_only_bazelformat', names == ['tools/moves/internal/transform/bazelformat.go'], paths=names)
    store('fault-binary-hash.txt', hashlib.sha256((FAULTBIN / 'legion-carry').read_bytes()).hexdigest() + '\n')
    specifier_preflight(source)
    wrapper = BIN / 'bazel'; shutil.copy2(INPUT / 'bazel-wrapper.py', wrapper); wrapper.chmod(0o755)
    shutil.copy2(INPUT / 'capture.py', BIN / 'capture.py')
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
    if kind == 'extract':
        bazel('native-tools-prebuild', ['build', '//:gazelle'], cwd)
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
            check(label + '_control_rejected_at_apply', False, exit=rc, stderr=e)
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
    item['build_exit'] = None
    item['build_state'] = 'prepared' if build else 'unrun'
    if not build:
        item['native_build_unrun'] = 'dependency query held the build back on ' + ROUTE
    BUILDS[label] = {'cwd': str(cwd), 'repo': str(repo), 'base': base, 'fault': fault, 'allowed': build,
                     'tree': item['output_tree'], 'dirs': dirs,
                     'argv': ['build', '--jobs=1', '--keep_going', *['//' + d + ':all' for d in dirs]]}
    if fault:
        store(label + '/fault-tree.diff', git(label + '-fault-diff', ['diff', '--full-index', '--binary'], cwd)[1])
        positive = RESULT['fixtures'].get(label.replace('negative', 'positive'), {}).get('output_tree')
        if positive:
            store(label + '/fault-versus-positive.diff', git(label + '-fault-vs-positive', ['diff', '--full-index', positive, item['output_tree']], cwd)[1])
    bazel(label + '-shutdown', ['shutdown'], cwd)
    store('results.json', RESULT)
    return m


def build_case(label):
    job = BUILDS[label]; cwd = P(job['cwd']); item = RESULT['fixtures'][label]
    if not job['allowed']:
        raise RuntimeError(label + ': preparation did not qualify dependency query')
    actual = snapshot(label + '-before-build', cwd, job['base'])
    if actual != job['tree']:
        raise RuntimeError(label + ': prepared tree changed before build')
    item['build_state'] = 'started'; save_state(); checkpoint(label + '-started')
    try:
        rc, s, e = bazel(label + '-native-build', job['argv'], cwd, ok=ANY)
    except Termination as error:
        item['build_state'] = 'interrupted'
        item['build_interruption'] = error.record
        raise
    item['build_exit'] = rc
    item['build_state'] = 'completed'
    save_state()
    store(label + '/native-build.stderr.txt', e)
    if rc == GATE_BLOCKED:
        item['native_build_unrun'] = 'wrapper gate blocked'
        check(label + '_native_build_ran', False, exit=rc)
    else:
        check(label + ('_native_build_control_rejected' if job['fault'] else '_native_build'),
              rc != 0 if job['fault'] else rc == 0, exit=rc)
        if job['fault']:
            strict = [line for line in (s + e).splitlines() if 'missing strict dependencies' in line or 'import of "' in line]
            item['strict_dependency_lines'] = strict[:200]
            check(label + '_missing_strict_dependencies', 'compilepkg: missing strict dependencies' in s + e, lines=len(strict))
    actual = snapshot(label + '-after-build', cwd, job['base'])
    check(label + '_build_tree_unchanged', actual == job['tree'], expected=job['tree'], actual=actual)
    checkpoint(label)
    if os.environ.get('PROOF_EXPUNGE') == '1':
        bazel(label + '-expunge', ['clean', '--expunge'], cwd)
        git(label + '-remove', ['worktree', 'remove', '--force', cwd], P(job['repo']))
    else:
        bazel(label + '-shutdown', ['shutdown'], cwd)
    save_state()
    return 0 if all(value['passed'] for name, value in RESULT['checks'].items() if name.startswith(label + '_')) else 1


def restricted_path(tool):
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


def prepare():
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
    RESULT['prepared_fixtures'] = sorted(BUILDS)
    RESULT['preparation_passed'] = sorted(BUILDS) == sorted(FIXTURES) and all(job['allowed'] for job in BUILDS.values()) \
        and bool(RESULT['checks']) and all(value['passed'] for value in RESULT['checks'].values()) and not RESULT['errors']
    save_state()
    checkpoint('preparation')
    return 0 if RESULT['preparation_passed'] else 1


def save_state():
    store('results.json', RESULT)
    state = {'carry_sha': SHA, 'fault_sha': FAULT, 'result': RESULT,
             'builds': BUILDS, 'commands': COMMANDS,
             'native_env': {key: ENV[key] for key in ['NATIVE_BAZEL', 'BAZEL_AUDIT', 'STANDALONE_GAZELLE'] if key in ENV}}
    atomic_json(ROOT / 'proof-state.json', state)
    store('proof-state.json', state)


def load_state():
    state = json.loads((ROOT / 'proof-state.json').read_text())
    if state['carry_sha'] != SHA or state['fault_sha'] != FAULT:
        raise RuntimeError('source identity differs from preparation')
    RESULT.clear(); RESULT.update(state['result'])
    BUILDS.update(state['builds']); COMMANDS.extend(state['commands']); ENV.update(state['native_env'])


def checkpoint(label):
    store('results.json', RESULT)
    path = OUT / 'checkpoints' / label
    path.mkdir(parents=True, exist_ok=True)
    atomic_json(path / 'checkpoint.json', {'stage': label, 'carry_sha': SHA, 'fault_sha': FAULT,
                                          'graph_sha': GRAPH, 'preparation_sha': PREP,
                                          'fixtures': RESULT['fixtures'], 'checks': RESULT['checks'],
                                          'commands': COMMANDS, 'versions': RESULT['versions'], 'builds': BUILDS})
    inventory = {}
    for item in sorted(OUT.rglob('*')):
        relative = item.relative_to(OUT)
        if item.is_file() and not {'checkpoints', 'host-diagnostics'}.intersection(relative.parts) \
                and not (len(relative.parts) == 1 and item.suffix in ('.stdout', '.stderr')):
            with item.open('rb') as content:
                inventory[str(item.relative_to(OUT))] = {'bytes': item.stat().st_size,
                                                         'sha256': hashlib.file_digest(content, 'sha256').hexdigest()}
    atomic_json(path / 'evidence-inventory.json', inventory)
    print('CHECKPOINT', label, str(path), file=sys.stderr, flush=True)


def summarize():
    rows = gates()
    RESULT['gate_summary'] = {'count': len(rows), 'passed': sum(bool(row['passed']) for row in rows),
                              'blocked': [row for row in rows if row['blocked_labels']]}
    expected_checks = []
    for label in FIXTURES:
        if label.endswith('-positive'):
            expected_checks += [label + '_apply', label + '_expected_labels', label + '_native_diff', label + '_native_build']
        else:
            expected_checks += [label + '_expected_label_control_rejected', label + '_native_diff_control_rejected',
                                label + '_native_build_control_rejected', label + '_missing_strict_dependencies']
    RESULT['missing_checks'] = [name for name in expected_checks if name not in RESULT['checks']]
    RESULT['missing_builds'] = [label for label in FIXTURES if RESULT['fixtures'].get(label, {}).get('build_state') != 'completed']
    RESULT['all_checks_passed'] = bool(RESULT['checks']) and all(value['passed'] for value in RESULT['checks'].values()) \
        and not RESULT['errors'] and not RESULT['missing_checks'] and not RESULT['missing_builds']
    save_state(); checkpoint('summary')
    return 0 if RESULT['all_checks_passed'] else 1


def entry():
    phase = sys.argv[1]
    if SHA == '52a719633be58224c744abe2fff02f1390024d0b':
        raise RuntimeError('refusing old H for replacement run')
    if os.environ.get('GITHUB_ACTIONS') != 'true' or ROUTE != 'github-actions' or os.environ.get('PROOF_GATE') != 'record':
        raise RuntimeError('native proof requires approved GitHub Actions route')
    started = time.monotonic()
    with Diagnostics(OUT / 'host-diagnostics' / phase):
        try:
            if phase == 'prepare':
                code = prepare()
            else:
                load_state()
                code = summarize() if phase == 'summary' else build_case(phase)
        except Termination as error:
            RESULT.setdefault('interruptions', {})[phase] = error.record
            save_state(); checkpoint(phase + '-interrupted')
            raise
        except Exception:
            RESULT['errors'][phase] = traceback.format_exc()
            print(RESULT['errors'][phase], file=sys.stderr, flush=True)
            save_state(); checkpoint(phase + '-error'); code = 1
        finally:
            store(phase + '-wall-seconds.txt', str(round(time.monotonic() - started, 3)) + '\n')
    print('PROOF_STAGE_EXIT', phase, code, file=sys.stderr, flush=True)
    return code


if __name__ == '__main__':
    try:
        sys.exit(entry())
    except Termination as error:
        terminate(error.signum)
