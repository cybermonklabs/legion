"""Prepare two product-only Codex replacement-container controls without applying them.

Usage: python3 codex-container-controls.py FULL_HELD_PRODUCT_SHA NEW_SCRATCH_DIR
       [before-line-record-first|side-question-answer-reasked ...] [--repo CLONE]

Only immutable local Git objects are read. The output is patches and manifests,
not product changes or runtime evidence. The parent owns assembly and qualification.
"""

import argparse
import difflib
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys


SCRATCH = Path('/legion/scratch/tmp/tester/later')
DEFAULT_REPO = Path('/legion/workspaces/cybermonklabs/legion/infra-8612')
REVIEWED_PLAIN = '8f5c304362c44c4b17773c30b19cf9a40c3676d9'
REVIEWED_HELD = '2f38584a2929a12742be6e1734abd93c86f9c56f'
CLIENT = 'packages/envoy-client/src/host/'
PLUGIN = 'packages/claude-envoy/src/'
COORDINATOR = CLIENT + 'record-delivery.ts'
IDENTITY = CLIENT + 'identity.ts'
RUNTIME = PLUGIN + 'claude-record-delivery.ts'
PROOF = PLUGIN + 'host-records-proof.ts'
PREMATURE_REASON = 'message recorded before its conversation effect'
ROW_RED = 'Duplicate or missing conversation effect after replacement'
QUESTION_RED = 'Replacement re-asked side question model'

REVIEWED_BLOBS = {
    COORDINATOR: '2a406f909f7b09facd4c5664dae8b9aabe096ad0',
    IDENTITY: '51335078a85e44744df58bcd762233c8f7a0a178',
    CLIENT + 'records.ts': '80ae5253d0dda546a63de78d2e230647a751ebf4',
    CLIENT + 'frame-identity.ts': '44845428a8a1b5e54c2234dda98aa60ae38cba24',
    'packages/envoy-client/src/consumer-delivery.ts': '6b9869bd0150b35a21be8f73ba7c64695c7369e6',
    RUNTIME: 'd576b5cfb58cab93846cf8ffb400af6f412a3037',
    PLUGIN + 'envoy-channel-server.ts': '43dbdc11a7d0b5e35e835a85713149209c7d28f5',
    PLUGIN + 'host-file-records.ts': '9f5bccdb3b0950dee404f9770193b1424eb2ca82',
    PROOF: '8bdabd56731444393824d8a61b41b12ce9a151b9',
    PLUGIN + 'codex/codex-host-records.ts': '52e025460b7d52597d3f7bfd36a42b5993885d1d',
    PLUGIN + 'codex/codex-server.ts': 'dc849a8f87740a9272c7fe758751181d57418408',
    PLUGIN + 'codex/codex-user-turns.ts': '307fad32f70643d2b91db93101bc40c238efcecc',
    PLUGIN + 'codex/codex-cli.ts': '845b6f1c36ef89a674cf7c1eca461d494e1e6dfb',
    'packages/claude-envoy/codex/.codex-plugin/plugin.json': 'f0605e25ce54f1c7a126f79d36e6e7012ec58531',
}

ROW_LOOKUP = (
    '            if (request.command === undefined) {\n'
    '              const row = await ask(() => records.findRepeat(binding, identity, now()));\n'
)
ROW_RECORDED_FIRST = (
    '            if (request.command === undefined) {\n'
    '              await persist({\n'
    '                kind: "passed-over",\n'
    '                shown: false,\n'
    f'                reason: "{PREMATURE_REASON}",\n'
    '              });\n'
    '              const row = await ask(() => records.findRepeat(binding, identity, now()));\n'
)
RECORDED_ANSWERS = (
    '  const recorded = names.flatMap(({ text }) => view.completionsByName.get(text) ?? []);\n'
)
FORGOTTEN_ANSWERS = (
    '  const recorded = names\n'
    '    .flatMap(({ text }) => view.completionsByName.get(text) ?? [])\n'
    '    .filter(({ outcome }) => outcome.kind !== "answered-side-question");\n'
)
OWED_BRANCH = (
    '        if (target !== undefined && owed !== undefined) {\n'
    '          const work = () => settledWork(sendAgain(target, owed))\n'
)
OWED_NOT_REUSED = (
    '        if (target !== undefined && target.mode !== "btw" && owed !== undefined) {\n'
    '          const work = () => settledWork(sendAgain(target, owed))\n'
)
LATE_CARD = (
    '        if (target === undefined || passedOver || rendered.rejectedDelivery !== undefined) {\n'
    '          return { kind: "card" }\n'
    '        }\n'
)
LATE_ROUTED_AGAIN = (
    '        if (target === undefined || rendered.rejectedDelivery !== undefined) {\n'
    '          return { kind: "card" }\n'
    '        }\n'
)

EDITS = {
    'before-line-record-first': [
        ('completion-before-first-row-lookup', COORDINATOR, ROW_LOOKUP, ROW_RECORDED_FIRST),
    ],
    'side-question-answer-reasked': [
        ('completed-answer-not-reused', IDENTITY, RECORDED_ANSWERS, FORGOTTEN_ANSWERS),
        ('owed-answer-not-reused', RUNTIME, OWED_BRANCH, OWED_NOT_REUSED),
        ('late-question-routed-again', RUNTIME, LATE_CARD, LATE_ROUTED_AGAIN),
    ],
}

GUARDS = [
    ('effect-is-then-persisted', COORDINATOR,
     '        completion.resolve(await persist(await until(delivery.effect)));\n'),
    ('handled-outcome-skips-effect', COORDINATOR,
     '              await settle(saved.outcome);\n              return;\n'),
    ('normal-effect-follows-lookup', COORDINATOR,
     '            await startEffect();\n            return;\n          }\n        } catch (error) {\n'),
    ('exact-completion-suppresses-repeat', IDENTITY,
     '  const lasting = repeated(Infinity);\n'
     '  if (lasting !== undefined) return { kind: "handled", completion: lasting };\n'),
    ('late-redelivery-classification', 'packages/envoy-client/src/consumer-delivery.ts',
     '    const late =\n'
     '      frame.delivered > 1 ||\n'
     '      held.get(frame.streamSeq)?.storedAt === frame.storedAt ||\n'
     '      frame.storedAtMs < currentEpoch.startedAt;\n'),
    ('saved-owed-answer', RUNTIME,
     '      const debt: AnswerDebt = { kind: "answer", key: randomUUID(), reply }\n'
     '      const saving = append([record("owed", { identity, debt })])\n'),
    ('same-owed-answer-posted', RUNTIME,
     '    answerAgain: (delivery, owed, post) => sendOwed(delivery, owed, post, true),\n'),
    ('late-question-marker-retained', RUNTIME,
     '      const passedOver = late === true && target?.mode === "btw"\n'),
    ('downstream-late-rule-only-cards', RUNTIME,
     '          if (passedOver && prepared.kind === "card") {\n'),
    ('actual-codex-model-question', PLUGIN + 'codex/codex-user-turns.ts',
     '              const asking = options.ask(delivery.body)\n'),
    ('proof-repeat-uses-find-hook', PROOF,
     '    findRepeat: (address, identity, now) =>\n'
     '      find(identity, () => store.findRepeat(address, identity, now)),\n'),
    ('proof-hook-precedes-search', PROOF,
     '    const refused = await step("findRow", { identity })\n'),
    ('proof-hook-after-durable-append', PROOF,
     '    return saved.kind === "committed" ? ((await step("after-append", point)) ?? saved) : saved\n'),
    ('proof-store-wrapper', PLUGIN + 'host-file-records.ts',
     '  return provenFileRecords(binding, {\n'),
]


def fail(message):
    raise ValueError(message)


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def blob_id(data):
    return hashlib.sha1(f'blob {len(data)}\0'.encode() + data).hexdigest()


def encode_json(value):
    return (json.dumps(value, indent=2, sort_keys=True) + '\n').encode()


def run_contract(control):
    if control == 'before-line-record-first':
        return {
            'paired_positive': {'product': 'same unmodified held input SHA', 'boundary': 'before-line', 'kinds': ['direct'], 'must_pass': True},
            'allowed_runs': [{
                'boundary': 'before-line', 'kinds': ['direct'], 'volume_mutation': 'none',
                'expected_failure': ROW_RED,
            }],
            'required_hooks': ['append', 'after-append', 'findRow'],
            'old_at_hold_and_after_deletion': {
                'shown': 0, 'completions': 1, 'owed': 0, 'dispatch_replies': 0,
                'relay_done_or_nak': 0,
                'completion_kind': 'passed-over', 'completion_shown': False,
                'completion_confirmation': 'confirmed', 'completion_reason': PREMATURE_REASON,
                'same_identity_and_completion_id': True,
                'append_then_after_append_for_completion_id_then_findRow': True,
            },
            'replacement_witness': {
                'after_real_old_deletion_and_replacement_launch': True,
                'same_native_thread': True, 'copied_control_erased_before_resume': True,
                'retained_completion_identical_to_deleted_snapshot': True,
                'completions': 1, 'shown': 0, 'relay_done_with_numeric_record_bytes': True,
            },
            'assertion': {
                'signature': ROW_RED, 'code': 'ERR_ASSERTION',
                'operator': 'strictEqual', 'actual': 0, 'expected': 1,
                'site': 'existing afterRecovery.shown.length assertion, recovery phase',
            },
            'integration': 'Explicit manifest-bound negative-only completion-count premises; positive premises stay unchanged.',
        }
    return {
        'paired_positive': {'product': 'same unmodified held input SHA', 'boundary': 'same selected boundary', 'kinds': ['side-question'], 'must_pass': True},
        'allowed_runs': [{
            'boundary': boundary, 'kinds': ['side-question'], 'volume_mutation': 'none',
            'expected_failure': QUESTION_RED,
        } for boundary in ['line-before-record', 'record-before-answer']],
        'required_hooks': ['append', 'after-append'],
        'old_at_hold_and_after_deletion': {
            'shown': 0, 'owed': 1, 'model_requests': 1, 'dispatch_replies': 1,
            'relay_done_or_nak': 0,
            'completions_by_boundary': {'line-before-record': 0, 'record-before-answer': 1},
            'saved_key_and_body_equal_actual_first_post': True,
            'dispatch_answer_contains_actual_model_answer_marker': True,
            'completion_kind_when_present': 'answered-side-question',
        },
        'replacement_witness': {
            'after_real_old_deletion_and_replacement_launch': True,
            'same_native_thread': True, 'copied_control_erased_before_resume': True,
            'matching_model_requests_in_new_stage': 1,
            'matching_model_requests_old_plus_new': 2,
            'shown_conversation_rows': 0,
            'new_request_at_greater_than_rmFinishedAt': True,
            'before_replay_new_sequence_or_direct_redelivery': True,
            'does_not_require_second_dispatch_reply_or_new_completion': True,
        },
        'assertion': {
            'signature': QUESTION_RED, 'code': 'ERR_ASSERTION',
            'operator': 'strictEqual', 'actual': 1, 'expected': 0,
            'site': 'negative-only native-model observation immediately after replacement waitLive, before recovery-settlement waits',
        },
        'integration': 'Allowlist the one signature only for this manifest/control/boundary/kind tuple and observe actual second model request before other recovery assertions.',
    }


def prepare(args):
    if re.fullmatch('[0-9a-f]{40}', args.product) is None:
        fail('product must be an immutable full lowercase 40-character commit SHA')
    out = args.out.resolve()
    if out == SCRATCH or SCRATCH not in out.parents:
        fail(f'output must be a new child directory of {SCRATCH}')
    if out.exists():
        fail(f'output already exists; refusing to reuse or overwrite {out}')
    chosen = args.controls or list(EDITS)
    if len(set(chosen)) != len(chosen) or any(name not in EDITS for name in chosen):
        fail('choose each named control at most once: ' + ', '.join(EDITS))
    env = {key: value for key, value in os.environ.items() if not key.startswith('GIT_')}
    env.update(GIT_NO_REPLACE_OBJECTS='1', GIT_OPTIONAL_LOCKS='0')

    def git(*tokens):
        answer = subprocess.run(['git', '-C', str(args.repo), *tokens],
                                env=env, capture_output=True)
        if answer.returncode:
            fail(f'local git {tokens[0]} failed: {answer.stderr.decode(errors="replace").strip()}')
        return answer.stdout

    if git('cat-file', '-t', args.product).strip() != b'commit':
        fail('product SHA does not name a local commit object')
    if git('rev-parse', '--verify', args.product + '^{commit}').strip().decode() != args.product:
        fail('product did not resolve to the exact supplied commit SHA')
    sources, source_guards = {}, []
    for path, reviewed_blob in sorted(REVIEWED_BLOBS.items()):
        entry = git('ls-tree', '-z', args.product, '--', path)
        if not entry or entry.count(b'\0') != 1:
            fail(f'{path}: missing unique file; derive the held product before preparing controls')
        meta, actual_path = entry[:-1].split(b'\t', 1)
        mode, kind, actual_blob = meta.decode().split()
        if actual_path.decode() != path or mode != '100644' or kind != 'blob':
            fail(f'{path}: expected one ordinary 100644 source blob')
        if actual_blob != reviewed_blob:
            fail(f'{path}: unreviewed final source {actual_blob}; expected {reviewed_blob}; re-read and revise guards, do not guess')
        raw = git('cat-file', 'blob', actual_blob)
        if blob_id(raw) != actual_blob:
            fail(f'{path}: local bytes did not match their source blob id')
        sources[path] = raw.decode('utf-8')
        source_guards.append({'path': path, 'git_blob': actual_blob,
                              'sha256': sha256(raw), 'bytes': len(raw)})
    anchor_guards = []
    for name, path, anchor in GUARDS:
        count = sources[path].count(anchor)
        if count != 1:
            fail(f'{name}: {path} has {count} exact guards, expected one')
        anchor_guards.append({'name': name, 'path': path, 'count': count,
                              'line': sources[path].count('\n', 0, sources[path].index(anchor)) + 1,
                              'text': anchor})
    prepared = {}
    generator_sha = sha256(Path(__file__).read_bytes())
    for name in chosen:
        changed, changes = {}, {}
        for edit_name, path, before, after in EDITS[name]:
            source = sources[path]
            if source.count(before) != 1 or source.count(after) != 0:
                fail(f'{name}/{edit_name}: source is not exactly the reviewed unmutated rule')
            current = changed.get(path, source)
            if current.count(before) != 1:
                fail(f'{name}/{edit_name}: preceding mutation changed this anchor')
            changed[path] = current.replace(before, after, 1)
            changes.setdefault(path, []).append({
                'name': edit_name, 'line': source.count('\n', 0, source.index(before)) + 1,
                'before': before, 'after': after, 'count': 1,
            })
        pieces, edit_manifest = [], []
        for path, mutated in sorted(changed.items()):
            before, after = sources[path].encode(), mutated.encode()
            if before == after or not before.endswith(b'\n') or not after.endswith(b'\n'):
                fail(f'{name}: expected a nonempty mutation of newline-terminated {path}')
            pieces.append(f'diff --git a/{path} b/{path}\n')
            pieces.append(f'index {blob_id(before)}..{blob_id(after)} 100644\n')
            pieces.extend(difflib.unified_diff(sources[path].splitlines(True),
                          mutated.splitlines(True), fromfile='a/' + path, tofile='b/' + path, n=3))
            edit_manifest.append({
                'path': path, 'source_git_blob': blob_id(before),
                'mutant_git_blob': blob_id(after), 'source_sha256': sha256(before),
                'mutant_sha256': sha256(after), 'anchors': changes[path],
            })
        patch = ''.join(pieces).encode()
        manifest = {
            'schema': 1, 'control': name, 'product': args.product,
            'status': 'source-prepared-only; not applied, compiled or run',
            'requires_held_product': True,
            'reviewed_plain_sha': REVIEWED_PLAIN, 'reviewed_held_sha': REVIEWED_HELD,
            'generator_sha256': generator_sha,
            'patch': {'file': name + '.patch', 'sha256': sha256(patch), 'bytes': len(patch)},
            'sources': [{
                'path': entry['path'], 'beforeBlob': entry['source_git_blob'],
                'beforeSHA256': entry['source_sha256'],
                'afterSHA256': entry['mutant_sha256'],
            } for entry in edit_manifest],
            'cases': [{'boundary': entry['boundary'], 'kind': entry['kinds'][0]}
                      for entry in run_contract(name)['allowed_runs']],
            'property': ('conversation-effect-lost' if name == 'before-line-record-first'
                         else 'side-question-asked-again'),
            'expectedFailure': ROW_RED if name == 'before-line-record-first' else QUESTION_RED,
            'source_guards': source_guards, 'anchor_guards': anchor_guards,
            'edits': edit_manifest, 'fixture_contract': run_contract(name),
            'unresolved': [
                'Parent must integrate the explicit manifest-bound control branches described in codex-container-controls.md.',
                'The final product may fail these strict source guards; that is a refusal, not permission to retarget automatically.',
                'No runtime reachability or causal red witness has been collected by this generator.',
            ],
        }
        prepared[name + '.patch'] = patch
        prepared[name + '.manifest.json'] = encode_json(manifest)
    prepared['manifest.json'] = encode_json({
        'schema': 'codex-container-controls-index/v1', 'product_sha': args.product,
        'status': 'source-prepared-only; no control application or execution',
        'files': {name: {'sha256': sha256(data), 'bytes': len(data)}
                  for name, data in sorted(prepared.items())},
    })
    out.mkdir(mode=0o700, parents=True, exist_ok=False)
    for name, data in prepared.items():
        descriptor = os.open(out / name, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(descriptor, 'wb') as stream:
            stream.write(data)
    print(json.dumps({'status': 'source-prepared-only', 'product_sha': args.product,
                      'output': str(out), 'controls': chosen}, sort_keys=True))


def main():
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('product')
    parser.add_argument('out', type=Path)
    parser.add_argument('controls', nargs='*')
    parser.add_argument('--repo', type=Path, default=DEFAULT_REPO)
    args = parser.parse_args()
    try:
        prepare(args)
    except (OSError, UnicodeError, ValueError) as error:
        print(f'REFUSED {error}', file=sys.stderr)
        return 2
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
