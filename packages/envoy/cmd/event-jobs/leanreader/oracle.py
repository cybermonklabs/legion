import argparse
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile


AXIOMS = re.compile(r"^'.+' (?:depends on axioms: \[(.*)\]|does not depend on any axioms)$", re.S)
SORRY = re.compile(r"\bsorry\b(?:\s+`[^\s,()⟩]+)?")


def require(condition, message):
    if not condition:
        raise ValueError(message)


def lean_messages(lake, project, env):
    run = subprocess.run(
        [lake, 'lean', 'Witness.lean', '--', '--json'],
        cwd=project, env=env, capture_output=True, text=True, timeout=45,
    )
    messages = []
    for line in run.stdout.splitlines():
        if line.startswith('{'):
            messages.append(json.loads(line))
    errors = [message for message in messages if message['severity'] == 'error']
    require(run.returncode in (0, 1) and bool(run.returncode) == bool(errors),
            f'Lean did not return a compilation result (exit {run.returncode})\n{run.stdout}{run.stderr}')
    return messages, errors


def print_answers(lake, project, env, declarations, print_before):
    witness = project / 'Witness.lean'
    queries = {}
    for declaration in declarations:
        name = declaration['name']
        queries[('axioms', name)] = f'#print axioms {name}'
        queries[('print', name)] = f'#print {name}'
        for helper in declaration.get('helpers', []):
            queries[('print', helper)] = f'#print {helper}'

    commands = ''
    for index, command in enumerate(queries.values()):
        commands += f'\n#print "oracle query {index}"\n{command}\n'
    commands = ('\nset_option pp.fullNames true\nset_option pp.sorrySource true\n' + commands).encode()
    original = witness.read_bytes()
    if print_before:
        _, errors = lean_messages(lake, project, env)
        require(not errors, 'the unmodified witness failed before adding print commands')
        marker = b'\n' + print_before.encode() + b'\n'
        require(original.count(marker) == 1, f'missing or duplicated print insertion point {print_before!r}')
        original = original.replace(marker, commands + marker, 1)
    else:
        original += commands
    witness.write_bytes(original)
    messages, errors = lean_messages(lake, project, env)
    require(not errors, 'oracle print commands failed\n' + '\n'.join(error['data'] for error in errors))
    info = [message['data'].strip() for message in messages if message['severity'] == 'information']
    answers = {}
    for index, (key, command) in enumerate(queries.items()):
        marker = f'oracle query {index}'
        require(info.count(marker) == 1, f'{command}: missing or duplicated marker {marker!r}\n{info!r}')
        position = info.index(marker)
        next_marker = f'oracle query {index + 1}'
        end = info.index(next_marker) if next_marker in info else len(info)
        require(end == position + 2, f'{command}: expected one message, got {info[position + 1:end]!r}')
        answers[key] = info[position + 1]
    return answers


def declaration_answer(spec, answers):
    name = spec['name']
    axiom_output = answers['axioms', name]
    axioms = AXIOMS.fullmatch(axiom_output)
    require(axioms is not None, f'{name}: unrecognized #print axioms output {axiom_output!r}')
    presence = 'sorryAx' in (axioms[1] or '').split(', ')
    printed = answers['print', name]
    kinds = {'theorem': 'thm', 'def': 'defn', 'axiom': 'axiom', 'opaque': 'opaque',
             'inductive': 'induct', 'structure': 'induct', 'class': 'induct'}
    printed_kind = re.search(r'\b(theorem|def|axiom|opaque|inductive|structure|class)\s', printed.splitlines()[0])
    require(printed_kind is not None, f'{name}: unrecognized #print output {printed!r}')
    result = {'name': name, 'const': kinds[printed_kind[1]]}
    for key in ('kind', 'syntax_count'):
        if key in spec:
            result[key] = spec[key]
    if 'count' not in spec:
        require(spec.get('has_sorry', presence) == presence,
                f'{name}: expected presence {spec.get("has_sorry")}, got {axiom_output!r}')
        result['has_sorry'] = presence
        return result, presence

    terms = [term for symbol in [name, *spec.get('helpers', [])]
             for term in SORRY.findall(answers['print', symbol])]
    if 'via' in spec:
        require(presence and printed.rpartition(':=')[2].strip() == spec['via'],
                f'{name}: expected a sorried dependency and the sole value {spec["via"]}, got {printed!r}')
    if name == 'nested':
        require(len(terms) == 2 and len(set(terms)) == 2 and all('`' in term for term in terms),
                f'{name}: expected two different printed labels, got {printed!r}')
    if spec.get('unlabeled'):
        require(terms == ['sorry', 'sorry'], f'{name}: expected two equal unlabeled terms, got {printed!r}')
        terms = terms[:1]
    if spec.get('bare'):
        require(presence and printed.rpartition(':=')[2].strip().lstrip('@') == 'sorryAx',
                f'{name}: expected bare sorryAx, got {printed!r}')
        terms = ['sorryAx']
    require(len(terms) == spec['count'], f'{name}: expected {spec["count"]} printed placeholders, got {terms!r}\n{printed}')
    require(bool(terms) == presence or 'via' in spec, f'{name}: print and axiom evidence disagree\n{printed}\n{axiom_output}')
    result['count'] = len(terms)
    return result, presence


def compare_probe(case, spec, declarations, presence, probes):
    group, name = spec['probe']
    previous = probes[group][name]
    require(previous['lean_accepted'], f'{case}: recorded probe refused the file')
    recorded = {(kind, name): has_sorry for kind, name, _, has_sorry in previous['lean_decls']}
    expected_names = {(d['kind'], d.get('probe', d['name'])) for d in declarations}
    require(set(recorded) == expected_names, f'{case}: recorded declarations differ {set(recorded)!r} != {expected_names!r}')
    for declaration, has_sorry in zip(declarations, presence, strict=True):
        symbol = declaration.get('probe', declaration['name'])
        direct = previous['lean_uses'][symbol]
        helpers = declaration.get('probe_helpers', [])
        expected = direct or any(previous['lean_uses'][helper] for helper in helpers)
        require(expected == has_sorry, f'{case}/{symbol}: #print axioms differs from the recorded Lean probe')
        if not declaration.get('probe_command_count'):
            require(recorded[declaration['kind'], symbol] == has_sorry,
                    f'{case}/{symbol}: #print axioms differs from the recorded declaration')


def read_case(lake, project, env, case, spec, probes):
    declarations = spec['declarations']
    if declarations or spec.get('custom_command_theorems'):
        require(not spec.get('error'), f'{case}: a failing fixture has oracle print commands')
    else:
        _, errors = lean_messages(lake, project, env)
        require(bool(errors) == spec.get('error', False),
                f'{case}: unexpected compiler outcome\n' + '\n'.join(error['data'] for error in errors))
        if errors:
            return {'error': True}
        return {'declarations': []}

    custom = spec.get('custom_command_theorems', [])
    queries = declarations + [{'name': name} for name in custom]
    answers = print_answers(lake, project, env, queries, spec.get('print_before'))
    result, presence = zip(*(declaration_answer(d, answers) for d in queries), strict=True)
    if probes and 'probe' in spec:
        compare_probe(case, spec, declarations, presence, probes)
    output = {'declarations': result}
    if custom:
        output['custom_command_theorems'] = custom
    return output


def main():
    parser = argparse.ArgumentParser(description='Regenerate the Lean reader fixture answers with the pinned Lean and Lake.')
    parser.add_argument('lean', type=Path, help='path to the release bin/lean')
    parser.add_argument('--probes', type=Path, help='optional directory holding the recorded out-{import,deep,forms} probe results')
    parser.add_argument('--case', action='append', help='print only the named fixture answers to stdout')
    args = parser.parse_args()
    source = Path(__file__).parent / 'testdata'
    specs = json.loads((source / 'cases.json').read_text())
    projects = {path.parent.name for path in source.glob('*/Witness.lean')}
    require(projects and projects == set(specs), f'fixture projects and cases.json differ: {projects ^ set(specs)}')
    names = args.case or list(specs)
    require(not set(names) - set(specs), f'unknown fixture: {set(names) - set(specs)}')
    lean = args.lean.absolute()
    lake = lean.with_name('lake')
    probes = {}
    if args.probes:
        for group in ('import', 'deep', 'forms'):
            records = json.loads((args.probes / f'out-{group}' / 'results.json').read_text())
            probes[group] = {record['name']: record for record in records}

    results = {}
    failures = []
    with tempfile.TemporaryDirectory(prefix='lean-reader-oracle-') as scratch:
        scratch = Path(scratch)
        home = scratch / 'home'
        home.mkdir()
        env = {'HOME': str(home), 'TMPDIR': str(scratch), 'PATH': f'{lean.parent}:/usr/bin:/bin'}
        version = subprocess.check_output([lean, '--version'], text=True, env=env)
        pin = (source.parent / 'lean-toolchain').read_text().strip().rsplit('-', 1)[1]
        require(f'commit {pin}' in version, f'expected pinned Lean commit {pin}, got {version.strip()}')
        shutil.copytree(source / 'batteries', scratch / 'batteries', ignore=shutil.ignore_patterns('.lake', 'lake-manifest.json'))
        for case in names:
            project = scratch / case
            shutil.copytree(source / case, project, ignore=shutil.ignore_patterns('.lake', 'lake-manifest.json'))
            try:
                results[case] = read_case(lake, project, env, case, specs[case], probes)
            except (KeyError, ValueError, subprocess.TimeoutExpired) as error:
                failures.append(f'{case}: {error}')
        require(not failures, '\n\n'.join(failures))

    rendered = json.dumps(results, ensure_ascii=False, indent=2, sort_keys=True) + '\n'
    if args.case:
        print(rendered, end='')
    else:
        (source / 'expected.json').write_text(rendered)
        compared = sum('probe' in specs[case] for case in names) if probes else 0
        print(f'Wrote {len(results)} fixture answers. Compared {compared} recorded probes.')


if __name__ == '__main__':
    try:
        main()
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        sys.exit(str(error))
