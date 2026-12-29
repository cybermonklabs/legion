"""Regenerate the relocated API test BUILD and cap files from the trial base.

Run with --write to regenerate and --check to compare the existing output.
Use --gazelle-builds with an extracted Gazelle tree to seed the Go dependencies.
"""

import argparse
import ast
from collections import Counter, defaultdict
from dataclasses import dataclass
import fnmatch
import json
from pathlib import Path, PurePosixPath
import re
import subprocess
import sys
from types import SimpleNamespace


BASE = 'e76df0dda3c4c6e28cbec4f03da24cd64e9026d9'
PUBLISHED = 'abce346d8512fd5008c555c4b19e5674afc1008b'
API = Path(__file__).resolve().parent
ROOT = API.parents[4]
PACKAGE = API.relative_to(ROOT).as_posix()
CAPS = 'bazel/casecap/fragments'
API_LABEL = f'//{PACKAGE}'
TEST_VISIBILITY = f'{API_LABEL}/tests:__subpackages__'
SCRIPT_LABEL = '//packages/envoy/scripts:'
CHECKS = {'api_no_database_skips_check', 'database_skips_check', 'required_cases_check'}
ROOT_DATA = f'{API_LABEL}:test_runfiles'
LOCATION_INPUTS = {
    '//packages/envoy-client:dispatch_cli_bundle': 'dispatch_cli_bundle',
    '//packages/envoy/cmd/dispatch:dispatch_test_plain': 'dispatch_test_plain',
    '//packages/envoy/cmd/listener:listener_test_plain': 'listener_test_plain',
}
CONTRACTS_DATA = f'{API_LABEL}:test_contracts_runfiles'
CENSUS_KINDS = {'Test': 'T', 'Benchmark': 'B', 'Fuzz': 'F'}
LEXEME = re.compile(r'//[^\n]*|/\*[\s\S]*?\*/|`[^`]*`|"(?:\\.|[^"\\])*"|\'(?:\\.|[^\'\\])*\'')
DECLARATION = re.compile(r'(?m)^func\s+((?:Test|Benchmark|Fuzz|Example)\w*)\s*\(([^)]*)\)')
BUILD_TAG = re.compile(r'(?m)^//go:build (.+)$')


@dataclass(frozen=True)
class Case:
    name: str
    path: str
    kind: str
    tag: str

    @property
    def owner(self):
        return str(PurePosixPath(self.path).parent)


def git(*args, input=None):
    return subprocess.run(['git', '-C', str(ROOT), *args], input=input, stdout=subprocess.PIPE, check=True).stdout


def git_text(*args):
    return git(*args).decode()


def old_files(directory):
    paths = git_text('ls-tree', '-r', '-z', '--name-only', BASE, '--', directory).split('\0')
    return [path.removeprefix(directory + '/') for path in paths if path]


def old_sources(paths):
    requests = ''.join(f'{BASE}:{PACKAGE}/{path}\n' for path in paths)
    result = git('cat-file', '--batch', input=requests.encode())
    offset = 0
    for path in paths:
        end = result.index(b'\n', offset)
        _, kind, length = result[offset:end].split()
        if kind != b'blob':
            raise ValueError(f'expected a Go source blob for {path}')
        offset = end + 1
        length = int(length)
        yield path, result[offset:offset + length].decode()
        offset += length + 1
    if offset != len(result):
        raise ValueError('unexpected bytes after the legacy source census')


def case_declarations(path, text):
    masked = LEXEME.sub(lambda match: re.sub(r'[^\n]', ' ', match[0]), text)
    tags = BUILD_TAG.findall(text.partition('\npackage ')[0])
    tag = tags[0] if tags else ''
    cases = []
    for declaration in DECLARATION.finditer(masked):
        name, parameter = declaration.groups()
        kind = re.match(r'Test|Benchmark|Fuzz|Example', name)[0]
        suffix = name[len(kind):]
        if name == 'TestMain' or (suffix and suffix[0].islower()):
            continue
        if kind == 'Example':
            end = masked.find('\n}', declaration.end())
            body = text[declaration.end():end if end != -1 else declaration.end() + 100]
            if not re.search(r'(?i)(?:unordered )?output:', body):
                continue
        elif not re.fullmatch(r'\s*(?:\w+\s+)?\*\s*(?:\w+\.)?' + CENSUS_KINDS[kind] + r'\s*', parameter):
            continue
        cases.append(Case(name, path, kind, tag))
    return cases


def case_owners(cases):
    owners = defaultdict(list)
    for case in cases:
        owners[case.name].append(case)
    return dict(owners)


def match_legacy(legacy, current):
    matched, missing, ambiguous = {}, [], []
    for name in sorted(legacy):
        if name not in current:
            missing.append(name)
        elif len(current[name]) != 1:
            ambiguous.append(name)
        else:
            matched[name] = current[name][0]
    return matched, missing, ambiguous


def read_build(old_build, paths):
    def glob(patterns, exclude=(), allow_empty=True):
        def matches(path, pattern):
            prefix, _, leaf = pattern.rpartition('/')
            if leaf == '**':
                return path.startswith(prefix + '/')
            parent, _, name = path.rpartition('/')
            return parent == prefix and fnmatch.fnmatchcase(name, leaf)

        files = [path for path in paths if any(matches(path, p) for p in patterns)
                 and not any(matches(path, p) for p in exclude)]
        if not files and not allow_empty:
            raise ValueError(f'empty legacy Bazel glob: {patterns}')
        return files

    rules = {}

    def record(kind, name, **attrs):
        if name in rules:
            raise ValueError(f'duplicate legacy target {name}')
        rules[name] = {'kind': kind, 'name': name, **attrs}

    def ignore(*args, **kwargs):
        pass

    scope = dict(
        load=ignore, workspace_sources=ignore, exports_files=ignore, filegroup=ignore,
        go_library=ignore, go_control_test=ignore, glob=glob,
        go_test=lambda **attrs: record('go_test', **attrs),
        go_test_part=lambda **attrs: record('go_test_part', **attrs),
        anchored=lambda names: '^(' + '|'.join(names) + ')$$',
        json=SimpleNamespace(encode=lambda value: json.dumps(value, sort_keys=True, separators=(',', ':'))),
    )
    # The pinned BUILD uses Python-compatible Starlark expressions and calls only the rules above.
    code = ast.parse(old_build)
    for node in ast.walk(code):
        if isinstance(node, (ast.Import, ast.ImportFrom, ast.FunctionDef, ast.Lambda)):
            raise ValueError(f'unsupported legacy BUILD syntax on line {node.lineno}')
    exec(compile(code, f'{BASE}:{PACKAGE}/BUILD.bazel', 'exec'), {'__builtins__': {'dict': dict}, **scope})
    if not rules:
        raise ValueError('no API suites were read')
    return rules


def effective_rules(rules):
    inherited = ('size', 'timeout', 'env', 'env_inherit', 'tags', 'services', 'deadline')
    result = {}
    for name, rule in rules.items():
        base = result.get(rule.get('of'), {})
        attrs = {key: base[key] for key in inherited if key in base} | rule
        attrs['extra_data'] = list(dict.fromkeys(base.get('extra_data', []) + rule.get('data', []))) if base else []
        attrs['race'] = base.get('race') if rule.get('shared') else rule.get('race')
        attrs['pattern'] = re.compile(rule['args'][1].replace('$$', '$'))
        result[name] = attrs
    return result


def selects(rule, case):
    if rule['race'] == 'on' and '!race' in case.tag:
        return False
    if rule['race'] != 'on' and re.search(r'(^|[ &|])race($|[ &|])', case.tag):
        return False
    selected = bool(rule['pattern'].search(case.name))
    return not selected if rule['args'][0] == '-test.skip' else selected


def shard_allocation(groups, total):
    if not groups or len(groups) > total:
        raise ValueError(f'cannot deal {total} shards among {len(groups)} source packages')
    count = sum(groups.values())
    allocation = {owner: max(1, size * total // count) for owner, size in groups.items()}
    while sum(allocation.values()) < total:
        owner = max(groups, key=lambda owner: (groups[owner] * total - allocation[owner] * count, owner))
        allocation[owner] += 1
    while sum(allocation.values()) > total:
        owner = min((owner for owner in groups if allocation[owner] > 1),
                    key=lambda owner: (groups[owner] * total - allocation[owner] * count, owner))
        allocation[owner] -= 1
    return allocation


def value_text(value, indent):
    if value is True:
        return 'True'
    if isinstance(value, str):
        return json.dumps(value, ensure_ascii=False)
    if isinstance(value, dict) and value:
        return '{\n' + ''.join(f'{indent}    {value_text(k, indent)}: {value_text(v, indent)},\n' for k, v in value.items()) + indent + '}'
    if isinstance(value, list) and len(value) > 1:
        return '[\n' + ''.join(f'{indent}    {value_text(v, indent)},\n' for v in value) + indent + ']'
    return json.dumps(value, ensure_ascii=False)


def call(kind, attrs, kept=()):
    return kind + '(\n' + ''.join(
        f'    {key} = {value_text(value, "    ")},{"  # keep" if key in kept else ""}\n'
        for key, value in attrs.items()
    ) + ')\n'


def test_rule(name, old, source, shared, selected, excluded, shards, cap, embeds, fixtures, contracts, deps):
    rule = {'name': name}
    for key in ('size', 'timeout'):
        if key in old:
            rule[key] = old[key]
    if source:
        rule['of'] = source
    else:
        rule['srcs'] = '__TEST_SOURCES__'
    if old['name'] == 'api_test':
        names, flag = excluded, '-test.skip'
    else:
        names, flag = selected, '-test.run'
    if names:
        selector = 'anchored([\n' + ''.join(f'            {json.dumps(name)},\n' for name in names) + '        ])'
        rule['args'] = ['__RUN_SELECTOR__']
    if cap:
        rule['case_caps'] = f'//{CAPS}:{cap}'
    if 'check' in old:
        rule['check'] = f'{API_LABEL}:{old["check"].removeprefix(SCRIPT_LABEL)}'
    data = list(old['extra_data'])
    if contracts and set(contracts) <= set(data):
        data = [CONTRACTS_DATA] + [label for label in data if label not in contracts]
    data = [f'{API_LABEL}:{LOCATION_INPUTS[label]}' if label in LOCATION_INPUTS
            else f'{API_LABEL}:{label}' if not label.startswith('//') else label for label in data]
    if not shared:
        data = [ROOT_DATA] + fixtures + data
    if data:
        rule['data'] = list(dict.fromkeys(data))
    rule['deadline'] = old['deadline']
    if not source and embeds:
        rule['embedsrcs'] = embeds
    rule['env'] = {key: rewrite_locations(value) for key, value in old['env'].items()}
    if 'env_inherit' in old:
        rule['env_inherit'] = old['env_inherit']
    if not shared and old['race']:
        rule['race'] = old['race']
    rule['services'] = old['services']
    if shared:
        rule['shared'] = True
    elif shards < 2:
        rule['shared_inner'] = True
    if shards > 1:
        rule['shards'] = shards
    if 'tags' in old:
        rule['tags'] = old['tags']
    if 'tools' in old:
        rule['tools'] = old['tools']
    kept = set(rule) - {'name'} if not source else ()
    if not source and deps:
        rule['deps'] = deps
    text = call('go_test_part' if source else 'go_test', rule, kept)
    text = text.replace('"__TEST_SOURCES__"', 'glob(["*_test.go"])')
    if names:
        text = text.replace('["__RUN_SELECTOR__"]', '[\n        ' + json.dumps(flag) + ',\n        ' + selector + ',\n    ]')
    return text


def rewrite_locations(text):
    for label, alias in LOCATION_INPUTS.items():
        text = text.replace(f'$(rlocationpath {label})', f'$(rlocationpath {API_LABEL}:{alias})')
    return text


def root_build(text, rules, paths, contracts):
    start = text.index('NO_DATABASE = ')
    end = text.index('# keep\nfilegroup(\n    name = "reads_dispatch"', start)
    data = [label for label in rules['api_test']['data'] if label.startswith('//')]
    checks = {name: SCRIPT_LABEL + name for name in sorted(CHECKS)}
    inputs = checks | {alias: label for label, alias in LOCATION_INPUTS.items()}
    aliases = '\n'.join('# keep\n' + call('alias', dict(name=name, actual=actual,
                                                     visibility=[TEST_VISIBILITY])) for name, actual in inputs.items())
    relative_part_data = sorted({label for old in rules.values() if old['kind'] == 'go_test_part'
                                 for label in old.get('data', []) if not label.startswith('//')})
    export = ''
    if relative_part_data:
        export = '# keep\nexports_files(\n    ' + value_text(relative_part_data, '    ') + ',\n    visibility = ' + value_text([TEST_VISIBILITY], '    ') + ',\n)\n\n'
    replacement = '# keep\n' + call('filegroup', {
        'name': 'test_runfiles', 'testonly': True, 'srcs': ['__ROOT_FIXTURES__'] + data,
        'visibility': [TEST_VISIBILITY],
    }).replace('[\n        "__ROOT_FIXTURES__",\n', 'glob(["testdata/**"]) + [\n')
    replacement += '\n# keep\n' + call('filegroup', {
        'name': 'test_contracts_runfiles', 'testonly': True, 'srcs': contracts,
        'visibility': [TEST_VISIBILITY],
    })
    if not set(relative_part_data) <= set(paths):
        raise ValueError('legacy relative test data was missing at the trial base')
    return (text[:start] + replacement + '\n' + export + aliases + '\n' + text[end:]).replace(
        '"anchored", "go_library", "go_test", "go_test_part"', '"go_library"')


def rule_fields(text, kind, name):
    for statement in ast.parse(text).body:
        if not isinstance(statement, ast.Expr) or not isinstance(statement.value, ast.Call):
            continue
        rule = statement.value
        if not isinstance(rule.func, ast.Name) or rule.func.id != kind:
            continue
        attrs = {field.arg: field.value for field in rule.keywords if field.arg is not None}
        if isinstance(attrs.get('name'), ast.Constant) and attrs['name'].value == name:
            return attrs
    raise ValueError(f'cannot find {kind} {name}')


def dependencies(path, kind, name):
    if not path.is_file():
        return []
    node = rule_fields(path.read_text(), kind, name).get('deps')
    return ast.literal_eval(node) if node else []


def with_root_dependencies(text, deps):
    field = rule_fields(text, 'go_library', 'api')['deps']
    lines = text.splitlines(keepends=True)
    lines[field.lineno - 1:field.end_lineno] = ['    deps = ' + value_text(deps, '    ') + ',\n']
    return ''.join(lines)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument('--write', action='store_true')
    mode.add_argument('--check', action='store_true')
    parser.add_argument('--gazelle-builds', type=Path)
    args = parser.parse_args()

    paths = old_files(PACKAGE)
    old_build = git_text('show', f'{BASE}:{PACKAGE}/BUILD.bazel')
    rules = read_build(old_build, paths)
    if 'api_test' not in rules:
        raise ValueError('no legacy API race suite was read')
    variants = effective_rules(rules)
    contracts = rules['api_contracts_test']['data']
    common_inputs = {label for label in rules['api_test']['data'] if label.startswith('//')}
    gazelle_api = args.gazelle_builds / PACKAGE if args.gazelle_builds else API
    old_paths = [path for path in paths if '/' not in path and path.endswith('_test.go')]
    prior = case_owners(case for path, text in old_sources(old_paths) for case in case_declarations(path, text))
    source_paths = sorted((API / 'tests').glob('*/*_test.go')) + sorted(API.glob('apitest/**/*_test.go')) + sorted(API.glob('*_test.go'))
    current = case_owners(case for path in source_paths
                          for case in case_declarations(path.relative_to(API).as_posix(), path.read_text()))
    matched, missing, ambiguous = match_legacy(prior, current)
    if not prior or not current or not matched:
        raise ValueError('empty API testcase census or zero exact matches')
    old_by_variant = {name: {case.name for cases in prior.values() for case in cases if selects(rule, case)}
                      for name, rule in variants.items()}
    grouped = defaultdict(lambda: defaultdict(set))
    for name, cases in current.items():
        if not name in prior and (len(cases) != 1 or not cases[0].owner.startswith('tests/')):
            continue
        if len(cases) != 1:
            continue
        case = cases[0]
        if not case.owner.startswith('tests/'):
            if name in prior:
                raise ValueError(f'legacy root test {name} is in {case.owner}, outside the moved test suites')
            continue
        for variant, rule in variants.items():
            if selects(rule, case) and (name not in prior or name in old_by_variant[variant]):
                grouped[case.owner][variant].add(name)
    allocation = shard_allocation({owner: len(group['api_test']) for owner, group in grouped.items()
                                   if group.get('api_test')}, rules['api_test']['shards'])

    cap_rows = defaultdict(list)
    residual = {}
    cap_totals = Counter()
    cap_errors = []
    for variant, rule in rules.items():
        if 'case_caps' not in rule:
            continue
        path = rule['case_caps'].split(':', 1)[1]
        rows = git_text('show', f'{BASE}:{CAPS}/{path}').splitlines(keepends=True)
        remaining = []
        for row in rows:
            key, seconds = row.rstrip('\n').split('\t')
            segments = json.loads(key)
            if not segments or not all(isinstance(segment, str) and segment for segment in segments) or int(seconds) <= 0:
                raise ValueError(f'invalid case-cap row in {path}: {row!r}')
            name = segments[0]
            case = matched.get(name)
            cap_totals['read'] += 1
            if case and name in grouped[case.owner].get(variant, ()):
                cap_rows[case.owner, variant].append(row)
                cap_totals['redistributed'] += 1
            else:
                remaining.append(row)
                reason = 'ambiguous owner' if name in ambiguous else 'missing owner' if not case else 'not selected by variant'
                cap_errors.append((variant, segments, seconds, reason))
        residual[f'{CAPS}/{path}'] = ''.join(remaining) if remaining else None

    outputs = dict(residual)
    builds = {}
    target_lookup = {}
    gaps = []
    for owner, group in sorted(grouped.items()):
        canonical = owner.split('/')[-1] + '_test'
        deps = dependencies(gazelle_api / owner / 'BUILD.bazel', 'go_test', canonical)
        active = [name for name in variants if group.get(name)]
        primary = min(active, key=lambda name: (name != 'api_test', len(variants[name]['extra_data']), not variants[name]['race']))
        active = [primary] + [name for name in active if name != primary]
        owner_cases = {name: cases[0] for name, cases in current.items() if len(cases) == 1 and cases[0].owner == owner}
        embeds = sorted({path for source in source_paths if source.parent == API / owner
                         for path in re.findall(r'(?m)^[ \t]*//go:embed ([^\s]+)$', source.read_text())})
        for path in embeds:
            if not (API / owner / path).is_file():
                gaps.append(f'{owner}: missing embed {path}')
        fixtures = sorted(str(path.relative_to(API / owner)) for path in (API / owner / 'testdata').rglob('*') if path.is_file())
        blocks = []
        cores = {}
        for variant in active:
            old = variants[variant]
            target = canonical if variant == primary else variant
            selected = sorted(group[variant])
            excluded = sorted(name for name, case in owner_cases.items() if old['race'] == 'on' and '!race' not in case.tag and name not in group[variant])
            source_rule = cores.get(old['race'])
            shared = bool(source_rule and set(source_rule[1]) <= set(old['extra_data']))
            source = source_rule[0] if shared else None if variant == primary else canonical
            if not shared:
                cores.setdefault(old['race'], (target, old['extra_data']))
            already_present = common_inputs | (set(source_rule[1]) if shared else set())
            old = old | {'extra_data': [label for label in old['extra_data'] if label not in already_present]}
            cap = None
            if cap_rows[owner, variant]:
                cap = f'{PACKAGE}/{owner}/{target}.tsv'
                outputs[f'{CAPS}/{cap}'] = ''.join(cap_rows[owner, variant])
            shards = allocation[owner] if variant == 'api_test' else 0
            target_lookup[owner, variant] = (target, shards)
            block = test_rule(target, old, source, shared, selected, excluded, shards, cap, embeds, fixtures, contracts, deps)
            blocks.append(('# keep\n' if source else '') + block)
        kinds = '"anchored", "go_test"' + (', "go_test_part"' if len(blocks) > 1 else '')
        builds[owner] = f'load("//bazel/go:defs.bzl", {kinds})\n\n# gazelle:build_tags testhooks\n\n' + '\n'.join(blocks)
    if not missing and not ambiguous:
        published = git_text('show', f'{PUBLISHED}:{PACKAGE}/BUILD.bazel')
        root = root_build(published, rules, paths, contracts)
        outputs[f'{PACKAGE}/BUILD.bazel'] = with_root_dependencies(root, dependencies(gazelle_api / 'BUILD.bazel', 'go_library', 'api'))
    else:
        gaps.append('root legacy test declarations retained because some legacy names lack a unique successor')
    for owner, build in builds.items():
        outputs[f'{PACKAGE}/{owner}/BUILD.bazel'] = build
    if args.gazelle_builds:
        for helper in ('apitest', 'apitest/testserver'):
            path = f'{helper}/BUILD.bazel'
            text = (gazelle_api / path).read_text()
            load, body = text.split('\n\n', 1)
            outputs[f'{PACKAGE}/{path}'] = load + '\n\n# gazelle:build_tags testhooks\n\n' + body

    print(f'Legacy test definitions: {len(rules)}; public runs: {len(rules) + rules["api_test"]["shards"] - 1}; partition checks: 1')
    print(f'Legacy testcase declarations: {sum(map(len, prior.values()))}; kinds: {dict(sorted(Counter(case.kind for cases in prior.values() for case in cases).items()))}')
    print(f'Legacy unique names: {len(prior)}; exact owners: {len(matched)}; missing: {len(missing)}; ambiguous: {len(ambiguous)}')
    for name in missing:
        print('Missing legacy name:', name, ', '.join(case.path for case in prior[name]))
    for name in ambiguous:
        print('Ambiguous legacy name:', name, ', '.join(case.path for case in current[name]))
    print(f'Moved subject declarations: {sum(1 for cases in current.values() for case in cases if case.owner.startswith("tests/"))}; absent from legacy: {sum(1 for name, cases in current.items() if name not in prior and any(case.owner.startswith("tests/") for case in cases))}')
    print(f'Emitted: {len(builds)} subject BUILD files, {len(target_lookup)} test definitions, {sum(max(1, shards) for _, shards in target_lookup.values())} public runs, {sum(shards > 1 for _, shards in target_lookup.values())} partition checks')
    print('Race shard allocation:', ', '.join(f'{owner}={count}' for owner, count in sorted(allocation.items())))
    for variant in variants:
        covered = set().union(*(group.get(variant, set()) for group in grouped.values()))
        lost = old_by_variant[variant] - covered
        added = covered - old_by_variant[variant]
        labels = ', '.join(f'{owner}:{target}' for (owner, name), (target, _) in target_lookup.items() if name == variant)
        print(f'{variant}: {len(old_by_variant[variant])} legacy, {len(covered)} assigned, {len(lost)} missing, {len(added)} added; {labels}')
        for name in sorted(lost):
            print(f'  Unassigned {variant}: {name}')
        for name in sorted(added):
            print(f'  New {variant}: {name}')
    print(f'Case-cap rows: {cap_totals["read"]} read, {cap_totals["redistributed"]} redistributed, {len(cap_errors)} unresolved; {sum(bool(rows) for rows in cap_rows.values())} new fragments')
    for variant, segments, seconds, reason in cap_errors:
        print(f'  Unresolved cap {variant} {json.dumps(segments)} {seconds}: {reason}')
    print(f'Observed local input issues: {len(gaps)}')
    for gap in gaps:
        print(' ', gap)
    if args.write:
        for name, content in outputs.items():
            path = ROOT / name
            if content is None:
                path.unlink(missing_ok=True)
            else:
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(content)
        print(f'Wrote or removed {len(outputs)} generated paths')
    if args.check:
        drift = [name for name, content in outputs.items() if ((ROOT / name).read_text() if (ROOT / name).exists() else None) != content]
        if drift:
            print('Generated draft differs:', *drift, sep='\n  ', file=sys.stderr)
            return 1
        print(f'Confirmed {len(outputs)} generated paths')
    return 0


if __name__ == '__main__':
    sys.exit(main())
