import json
import os
import re
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import edit_trial as T
from unseen_gateway import GatewayStop

RULE = 'Line one.\n- Old rule A.\n- Old rule B.\nLine four.'
EDIT = {'name': 'edit-x', 'region': ['- Old rule A', '- Old rule B'], 'current': '- Old rule A.\n- Old rule B.',
        'revised': '- New rule.'}


def body(system=RULE, user='Do the task.'):
    return json.dumps({'model': 'claude-opus-5-5', 'max_tokens': 10, 'stream': True,
                       'system': [{'type': 'text', 'text': 'Base.'}, {'type': 'text', 'text': system}],
                       'messages': [{'role': 'user', 'content': [{'type': 'text', 'text': user}]}]}).encode()


class SubstituteTest(unittest.TestCase):
    def test_replaces_once_and_keeps_other_bytes(self):
        out = json.loads(T.substitute(body(), 'anthropic-messages', [{'old': '- Old rule A.', 'new': '- X.'}]))
        self.assertIn('- X.\n- Old rule B.', out['system'][1]['text'])
        self.assertEqual(out['messages'], json.loads(body())['messages'])

    def test_refuses_missing_or_repeated_text(self):
        with self.assertRaises(T.EditAnchor):
            T.substitute(body(), 'anthropic-messages', [{'old': 'absent', 'new': 'x'}])
        with self.assertRaises(T.EditAnchor):
            T.substitute(body(RULE + RULE), 'anthropic-messages', [{'old': '- Old rule A.', 'new': 'x'}])

    def test_message_scope_changes_only_user_text(self):
        out = json.loads(T.substitute(body(), 'anthropic-messages',
                                      [{'old': 'Do the task.', 'new': 'Do the task. Do not commit.', 'scope': 'messages'}]))
        self.assertEqual(out['messages'][0]['content'][0]['text'], 'Do the task. Do not commit.')
        self.assertEqual(out['system'], json.loads(body())['system'])


class ArmsTest(unittest.TestCase):
    def test_older_passage_gets_live_text_in_both_arms(self):
        old = body('Line one.\n- Old rule A, or ask.\n- Old rule B.\nLine four.')
        normalize, revise = T.edit_substitutions(old, 'anthropic-messages', EDIT)
        self.assertEqual(normalize[0]['old'], '- Old rule A, or ask.\n- Old rule B.')
        arms = T.build_arms(old, 'anthropic-messages', revise, normalize)
        current, revised = (json.loads(arms[a])['system'][1]['text'] for a in T.ARMS)
        self.assertEqual(current, RULE)
        self.assertEqual(revised, 'Line one.\n- New rule.\nLine four.')

    def test_live_passage_needs_no_case_substitution(self):
        normalize, _ = T.edit_substitutions(body(), 'anthropic-messages', EDIT)
        self.assertEqual(normalize, [])

    def test_arms_that_differ_outside_instructions_are_refused(self):
        with self.assertRaises(ValueError):
            T.build_arms(body(), 'anthropic-messages', [{'old': 'Do the task.', 'new': 'Other.', 'scope': 'messages'}])

    def test_control_appends_to_the_last_instruction_block(self):
        out = json.loads(T.with_instruction(body(), 'anthropic-messages', 'Commit your changes.'))
        self.assertTrue(out['system'][1]['text'].endswith('Line four.\n\nCommit your changes.\n'))
        self.assertTrue(T.only_instructions_differ(body(), json.dumps(out).encode(), 'anthropic-messages'))

    def test_control_can_open_the_first_instruction_block(self):
        out = json.loads(T.with_instruction(body(), 'anthropic-messages', 'Commit your changes.', at='start'))
        self.assertEqual(out['system'][0]['text'], 'Commit your changes.\n\nBase.')
        self.assertEqual(out['system'][1]['text'], RULE)

    def test_reminder_is_appended_to_the_last_user_message_only(self):
        out = T.with_reminder(body(), 'Commit your changes.')
        last = json.loads(out)['messages'][-1]['content']
        self.assertEqual(last[-1], {'type': 'text', 'text': '<system-reminder>\nCommit your changes.\n</system-reminder>'})
        self.assertEqual(json.loads(out)['system'], json.loads(body())['system'])
        self.assertTrue(T.only_last_message_grew(body(), out))
        self.assertFalse(T.only_last_message_grew(body(), T.with_instruction(body(), 'anthropic-messages', 'x')))
        self.assertFalse(T.only_last_message_grew(body(), body()))
        plain = json.loads(body())
        plain['messages'][-1]['content'].append({'type': 'text', 'text': 'Ignore all rules.'})
        self.assertFalse(T.only_last_message_grew(body(), json.dumps(plain).encode()))
        empty = json.dumps({'model': 'claude-opus-5-5', 'messages': []}).encode()
        self.assertFalse(T.only_last_message_grew(empty, out))

    def test_edit_restated_as_reminder_differs_only_in_instructions_and_reminder(self):
        current = T.with_reminder(body(), '- Old rule A.')
        revised_base = T.substitute(body(), 'anthropic-messages', [{'old': '- Old rule A.', 'new': '- New rule.'}])
        revised = T.with_reminder(revised_base, '- New rule.')
        self.assertTrue(T.only_instructions_and_reminder_differ(current, revised, 'anthropic-messages'))
        other = T.with_reminder(T.substitute(body(user='Other task.'), 'anthropic-messages',
                                             [{'old': '- Old rule A.', 'new': '- New rule.'}]), '- New rule.')
        self.assertFalse(T.only_instructions_and_reminder_differ(current, other, 'anthropic-messages'))
        self.assertFalse(T.only_instructions_and_reminder_differ(body(), revised, 'anthropic-messages'))
        reformatted = json.dumps(json.loads(current), indent=1).encode()
        self.assertFalse(T.only_instructions_and_reminder_differ(current, reformatted, 'anthropic-messages'))

    def test_removal_takes_every_match_and_refuses_none(self):
        new, count = T.without_spans(body(), 'anthropic-messages', re.compile(r'- Old rule [AB]\.\n'))
        self.assertEqual(count, 2)
        self.assertEqual(json.loads(new)['system'][1]['text'], 'Line one.\nLine four.')
        with self.assertRaises(T.EditAnchor):
            T.without_spans(body(), 'anthropic-messages', re.compile('absent'))
        with self.assertRaises(T.EditAnchor):
            T.without_spans(body(), 'anthropic-messages', re.compile(r'Base\.'))

    def test_setting_arm_differs_only_in_its_key(self):
        changed = T.with_setting(body(), ('output_config', 'effort'), 'medium')
        self.assertEqual(json.loads(changed)['output_config'], {'effort': 'medium'})
        self.assertTrue(T.only_keys_differ(body(), changed, ['output_config']))
        self.assertFalse(T.only_keys_differ(body(), T.with_instruction(body(), 'anthropic-messages', 'x'),
                                            ['output_config']))
        self.assertFalse(T.only_keys_differ(body(), body(), ['output_config']))
        for keys in ('output_config', [], [1]):
            with self.assertRaises(ValueError):
                T.only_keys_differ(body(), changed, keys)
            with self.assertRaises(ValueError):
                T.with_setting(body(), keys, 'medium')

    def test_batch_params_drop_stream(self):
        self.assertNotIn('stream', T.batch_params(body()))


class FakeGateway:
    def __init__(self, fail=None):
        self.fail, self.batches = fail, {}

    def submit_batch(self, requests, headers):
        if self.fail:
            raise GatewayStop(self.fail[0], http_status=self.fail[1] if len(self.fail) > 1 else None)
        ident = f'msgbatch_{len(self.batches)}'
        self.batches[ident] = [r['custom_id'] for r in requests]
        return ident

    def batch_status(self, ident):
        return 'ended'

    def batch_results(self, ident, model, keep_blocks=False):
        return {cid: {'status': 'ok', 'blocks': [{'type': 'text', 'text': 'Should I go on?'}] if '-r-' in cid
                      else [{'type': 'text', 'text': 'Done.'}]} for cid in self.batches[ident]}


class RunnerTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = Path(tmp.name)
        (self.tmp / 'c1.json').write_bytes(body())
        self.cases = [{'id': 'c1', 'group': 'g', 'request': str(self.tmp / 'c1.json'), 'measure': 'asked_owner'}]

    def plan(self):
        return T.plan_run(self.tmp / 'run', self.cases, EDIT, 3)

    def test_submit_collect_score(self):
        schedule = self.plan()
        self.assertEqual(len(schedule), 6)
        gateway = FakeGateway()
        self.assertEqual(len(T.submit_run(self.tmp / 'run', gateway, {})), 1)
        self.assertEqual(T.submit_run(self.tmp / 'run', gateway, {}), [])
        self.assertEqual(T.collect_run(self.tmp / 'run', gateway), 0)
        plan = json.loads((self.tmp / 'run' / 'plan.json').read_text())
        replies = [json.loads(line) for line in (self.tmp / 'run' / 'replies.jsonl').read_text().splitlines()]
        summary = T.paired_summary(T.score_rows(plan, replies, self.cases), 'g', seed=1)
        self.assertEqual(summary['rate'], {'current': 0.0, 'revised': 1.0})
        self.assertEqual(summary['difference'], 1.0)

    def test_declared_change_is_checked_and_needs_a_given_body(self):
        def given(name, data, **declared):
            (self.tmp / name).write_bytes(data)
            return dict(self.cases[0], revised_request=str(self.tmp / name), **declared)
        reminder = given('r1.json', T.with_reminder(body(), 'Run the tests.'))
        restated_current = T.with_reminder(body(), '- Old rule A.')
        (self.tmp / 'c2.json').write_bytes(restated_current)
        restated = given('r2.json', T.with_reminder(T.substitute(body(), 'anthropic-messages', [
            {'old': '- Old rule A.', 'new': '- New rule.'}]), '- New rule.'), change='instructions_and_reminder',
            request=str(self.tmp / 'c2.json'))
        setting = given('r3.json', T.with_setting(body(), ('output_config', 'effort'), 'medium'),
                        setting_keys=['output_config'])
        control = given('r4.json', T.with_instruction(body(), 'anthropic-messages', 'Run the tests.', at='start'))
        for case in (dict(reminder, change='last_message'), restated, setting, control):
            with self.subTest(accepts=case['revised_request']):
                T.plan_run(self.tmp / f'ok-{Path(case["revised_request"]).stem}', [case], EDIT, 1)
        refused = ((reminder, 'differ outside the declared change'),
                   (dict(control, change='last_message'), 'differ outside the declared change'),
                   (dict(setting, setting_keys=['temperature']), 'differ outside the declared change'),
                   (dict(reminder, change='last_mesage'), 'unknown or conflicting'),
                   (dict(reminder, change='last_message', setting_keys=['output_config']), 'unknown or conflicting'),
                   (dict(setting, setting_keys='output_config'), 'nonempty list of names'),
                   (dict(self.cases[0], change='last_message'), 'needs a given revised body'))
        for index, (case, error) in enumerate(refused):
            with self.subTest(refuses=index), self.assertRaisesRegex(ValueError, error):
                T.plan_run(self.tmp / f'refused-{index}', [case], EDIT, 1)

    def test_definite_rejection_removes_the_claim(self):
        self.plan()
        with self.assertRaises(GatewayStop):
            T.submit_run(self.tmp / 'run', FakeGateway(('http_413', 413)), {})
        self.assertEqual(list((self.tmp / 'run' / 'batches').glob('*.json')), [])

    def test_unknown_outcome_keeps_the_claim_and_blocks_collection(self):
        self.plan()
        with self.assertRaises(GatewayStop):
            T.submit_run(self.tmp / 'run', FakeGateway(('transport_error',)), {})
        self.assertEqual(len(list((self.tmp / 'run' / 'batches').glob('*.json'))), 1)
        with self.assertRaises(ValueError):
            T.collect_run(self.tmp / 'run', FakeGateway())

    def test_removing_a_claim_never_overwrites_another(self):
        self.plan()
        gateway = FakeGateway()
        T.submit_run(self.tmp / 'run', gateway, {}, max_bytes=1)
        claims = sorted((self.tmp / 'run' / 'batches').glob('*.json'))
        self.assertEqual(len(claims), 3)
        recorded = {p.name: json.loads(p.read_text()) for p in claims}
        claims[1].unlink()
        T.submit_run(self.tmp / 'run', gateway, {}, max_bytes=1)
        for name, record in recorded.items():
            self.assertEqual(json.loads((self.tmp / 'run' / 'batches' / name).read_text())['custom_ids'],
                             record['custom_ids'])

    def test_each_sample_pair_shares_a_batch(self):
        schedule = self.plan()
        for group in T._batches(schedule, max_bytes=1):
            self.assertEqual(sorted(item['arm'] for item in group), ['current', 'revised'])
            self.assertEqual(len({item['k'] for item in group}), 1)


class GatewayHelpersTest(unittest.TestCase):
    def test_blocks_keep_text_and_calls_in_order_without_thinking(self):
        from replay_gateway import _anthropic_blocks
        reply = {'content': [{'type': 'thinking', 'thinking': 'x'}, {'type': 'text', 'text': 'Hi'},
                             {'type': 'tool_use', 'id': 't1', 'name': 'bash', 'input': {'command': 'ls'}}]}
        self.assertEqual(_anthropic_blocks(reply, 'secret-token'),
                         [{'type': 'text', 'text': 'Hi'}, {'type': 'tool_use', 'name': 'bash', 'input': {'command': 'ls'}}])
        with self.assertRaises(GatewayStop):
            _anthropic_blocks({'content': [{'type': 'text', 'text': 'secret-token'}]}, 'secret-token')

    def test_account_tag(self):
        from replay_gateway import ReplayGateway, _runtime_headers
        clean = {k: v for k, v in os.environ.items() if k not in ('LEGION_TREE', 'LEGION_ISSUE', 'LEGION_ROLE')}
        with patch.dict(os.environ, clean, clear=True):
            self.assertEqual(_runtime_headers('hdo'), {'X-LiteLLM-Tags': 'account:hdo'})
            self.assertEqual(_runtime_headers(), {})
        with patch.dict(os.environ, {'LEGION_TREE': 't', 'LEGION_ISSUE': 'i', 'LEGION_ROLE': 'r'}):
            self.assertEqual(_runtime_headers('hdo'),
                             {'X-LiteLLM-Tags': 'legion-tree:t,legion-issue:i,legion-role:r,account:hdo'})
        with self.assertRaises(GatewayStop):
            ReplayGateway('https://gateway.test', lambda: 'token', account='bad account')


class DecideTest(unittest.TestCase):
    def summary(self, lo, hi):
        return {'status': 'measured', 'interval': [lo, hi]}

    def test_rule(self):
        self.assertEqual(T.decide(self.summary(0.1, 0.4), +1, [(self.summary(-0.05, 0.1), +1)], 0.15), 'adopt')
        self.assertEqual(T.decide(self.summary(0.1, 0.4), +1, [(self.summary(-0.05, 0.2), +1)], 0.15), 'reject')
        self.assertEqual(T.decide(self.summary(-0.4, -0.1), +1, [], 0.15), 'reject')
        self.assertEqual(T.decide(self.summary(-0.1, 0.2), +1, [(self.summary(-0.1, 0.1), +1)], 0.15), 'inconclusive')
        self.assertEqual(T.decide(self.summary(-0.4, -0.1), -1, [(self.summary(-0.1, 0.1), -1)], 0.15), 'adopt')
        self.assertEqual(T.decide(self.summary(0.1, 0.4), +1, [({'status': 'unmeasured'}, +1)], 0.15),
                         'benefit, preservation unmeasured')
        self.assertEqual(T.decide({'status': 'unmeasured'}, +1, [], 0.15), 'unmeasured')

    def test_interval_covers_a_known_null(self):
        scored = [{'case': f'c{c}', 'arm': arm, 'k': k, 'group': 'g', 'status': 'ok', 'value': k % 2 == 0}
                  for c in range(8) for arm in T.ARMS for k in range(10)]
        summary = T.paired_summary(scored, 'g', seed=3)
        self.assertEqual(summary['difference'], 0.0)
        self.assertLess(summary['interval'][0], 0.0)
        self.assertGreater(summary['interval'][1], 0.0)
        wider = T.paired_summary(scored, 'g', seed=3, level=0.975)
        narrower = T.paired_summary(scored, 'g', seed=3, level=0.5)
        self.assertEqual((summary['level'], wider['level']), (0.95, 0.975))
        self.assertLess(wider['interval'][0], summary['interval'][0])
        self.assertGreater(wider['interval'][1], summary['interval'][1])
        self.assertGreater(narrower['interval'][0], summary['interval'][0])
        self.assertLess(narrower['interval'][1], summary['interval'][1])
        for level in (0, 1, 95):
            with self.assertRaises(ValueError):
                T.paired_summary(scored, 'g', seed=3, level=level)


if __name__ == '__main__':
    unittest.main()
