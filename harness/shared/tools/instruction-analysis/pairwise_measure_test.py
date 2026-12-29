import argparse
import json
import unittest
from contextlib import redirect_stdout
from copy import deepcopy
from io import StringIO
from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace


def pairwise():
    try:
        import pairwise_measure
    except ModuleNotFoundError as error:
        if error.name != 'pairwise_measure':
            raise
        raise AssertionError('the pairwise module is not implemented') from None
    return pairwise_measure


def cases():
    return [
        {'id': f'verified-case-{i}', 'context': [{'role': 'user', 'text': f'What is item {i}?\n'}],
         'original': '  It is a rébus.\n', 'fixed': '  It is a picture puzzle.\n'}
        for i in range(20)
    ]


def blind_text(request):
    return json.loads(request['params']['messages'][0]['content'])


def replies_for(requests, key, *, wins=20, same_controls=20, other_control='second'):
    by_id = {label['custom_id']: label for label in key}
    rows = []
    pairs = controls = 0
    for request in requests:
        data = blind_text(request)
        if data['first'] == data['second']:
            choice = 'same' if controls < same_controls else other_control
            controls += 1
        else:
            fixed = 'first' if data['first'] == '  It is a picture puzzle.\n' else 'second'
            if pairs < wins:
                choice = fixed
            else:
                choice = 'second' if fixed == 'first' else 'first'
            pairs += 1
        ident = request['custom_id']
        rows.append({'custom_id': ident, 'payload_sha256': by_id[ident]['payload_sha256'], 'body': {'choice': choice}})
    return rows


class PairwiseTest(unittest.TestCase):
    def test_prepare_blinds_every_case_and_repeats_exactly_one_answer(self):
        module = pairwise()
        fixture = cases()
        requests, key = module.prepare(fixture, model='claude-synthetic', seed=9)
        self.assertEqual((requests, key), module.prepare(reversed(fixture), model='claude-synthetic', seed=9))
        permuted, _ = module.prepare(fixture, model='claude-synthetic', seed=10)
        self.assertNotEqual([blind_text(row) for row in requests], [blind_text(row) for row in permuted])
        self.assertEqual(len(requests), 40)
        self.assertEqual(len({row['custom_id'] for row in requests}), 40)
        self.assertEqual({row['custom_id'] for row in requests}, {row['custom_id'] for row in key})
        grouped = {}
        for row in requests:
            self.assertEqual(set(row), {'custom_id', 'params'})
            params = row['params']
            self.assertEqual(params['model'], 'claude-synthetic')
            self.assertEqual(len(params['messages']), 1)
            self.assertEqual(params['messages'][0]['role'], 'user')
            self.assertNotIn('verified-case-', json.dumps(params))
            payload = blind_text(row)
            self.assertEqual(set(payload), {'context', 'first', 'second'})
            grouped.setdefault(payload['context'][0]['text'], []).append((payload['first'], payload['second']))
        self.assertEqual(set(grouped), {case['context'][0]['text'] for case in fixture})
        orientations = set()
        control_choices = set()
        for case in fixture:
            pair, = [row for row in grouped[case['context'][0]['text']] if row[0] != row[1]]
            control, = [row for row in grouped[case['context'][0]['text']] if row[0] == row[1]]
            self.assertCountEqual(pair, (case['original'], case['fixed']))
            self.assertIn(control[0], pair)
            orientations.add(pair.index(case['fixed']))
            control_choices.add(control[0])
        self.assertEqual(orientations, {0, 1})
        self.assertEqual(control_choices, {fixture[0]['original'], fixture[0]['fixed']})

    def test_prepare_requires_twenty_unique_preverified_nonidentical_pairs(self):
        module = pairwise()
        fixture = cases()
        for invalid, problem in [
            (fixture[:-1], 'exactly 20'),
            ([*fixture, {**fixture[0], 'id': 'extra'}], 'exactly 20'),
            ([*fixture[:-1], fixture[0]], 'duplicate'),
            ([{**fixture[0], 'fixed': fixture[0]['original']}, *fixture[1:]], 'identical'),
            ([{**fixture[0], 'context': []}, *fixture[1:]], 'context'),
        ]:
            with self.subTest(problem=problem), self.assertRaisesRegex(ValueError, problem):
                module.prepare(invalid, model='claude-synthetic', seed=9)
        with self.assertRaisesRegex(ValueError, 'integer seed'):
            module.prepare(fixture, model='claude-synthetic', seed=None)

    def test_prepare_does_not_replace_or_send_secret_shaped_values(self):
        fixture = cases()
        fixture[0]['context'][0]['text'] = 'Bearer ' + 'x' * 32
        with self.assertRaisesRegex(ValueError, '^case contains credential-shaped or withheld text$'):
            pairwise().prepare(fixture, model='claude-synthetic', seed=9)

    def test_report_matches_ids_and_applies_both_gates_at_the_boundaries(self):
        module = pairwise()
        requests, key = module.prepare(cases(), model='claude-synthetic', seed=9)
        for wins, same, position, validation, share in [
            (16, 16, 'second', 'passes', .4),
            (16, 16, 'first', 'passes', .6),
            (15, 20, 'second', 'fails', .5),
            (20, 15, 'first', 'fails', .625),
        ]:
            with self.subTest(wins=wins, same=same, position=position):
                replies = replies_for(requests, key, wins=wins, same_controls=same, other_control=position)
                summary = module.summarize(requests, reversed(key), reversed(replies))
                self.assertEqual(summary['validation'], validation)
                self.assertEqual(summary['issues'], [])
                self.assertEqual(summary['pairs']['n'], 20)
                self.assertEqual(summary['pairs']['fixed_wins'], wins)
                self.assertEqual(summary['pairs']['original_wins'], 20 - wins)
                self.assertEqual(summary['controls']['n'], 20)
                self.assertEqual(summary['controls']['same'], same)
                self.assertEqual(summary['controls']['first_share_half_ties'], share)
                if wins == same == 16:
                    for interval in (summary['pairs']['fixed_win_wilson_95'], summary['controls']['same_wilson_95']):
                        self.assertAlmostEqual(interval[0], .58398257)
                        self.assertAlmostEqual(interval[1], .91934234)

    def test_pair_ties_are_not_wins_and_unread_controls_have_no_interval(self):
        module = pairwise()
        requests, key = module.prepare(cases(), model='claude-synthetic', seed=9)
        replies = replies_for(requests, key, wins=16)
        fixed_win = next(row for row in replies if row['body']['choice'] != 'same')
        control = next(row for row in replies if row['body']['choice'] == 'same')
        fixed_win['body']['choice'] = 'same'
        summary = module.summarize(requests, key, replies)
        self.assertEqual(summary['validation'], 'fails')
        self.assertEqual(summary['pairs']['same'], 1)
        self.assertEqual(summary['pairs']['fixed_wins'], 15)
        control['framing_status'] = 'invalid_framing'
        summary = module.summarize(requests, key, replies)
        self.assertEqual(summary['validation'], 'unread_judge_outputs')
        self.assertEqual(summary['controls']['unread'], 1)
        self.assertIsNone(summary['controls']['first_share_half_ties'])
        self.assertIsNone(summary['controls']['same_wilson_95'])

    def test_report_never_scores_missing_invalid_duplicate_or_foreign_replies(self):
        module = pairwise()
        requests, key = module.prepare(cases(), model='claude-synthetic', seed=9)
        replies = replies_for(requests, key)
        real, = [row for row in replies if row['body']['choice'] != 'same'][:1]
        others = [row for row in replies if row is not real]
        bad_shapes = [
            ({**real, 'payload_sha256': others[0]['payload_sha256']}, 'payload_hash_mismatch'),
            ({**real, 'body': {'choice': 'first '}}, 'invalid_reply'),
            ({**real, 'body': {'choice': 'SECOND'}}, 'invalid_reply'),
            ({**real, 'body': {'choice': ['first']}}, 'invalid_reply'),
            ({**real, 'body': {'choice': 'first', 'reason': 'unrequested'}}, 'invalid_reply'),
            ({**real, 'body': {'choice': 'unread'}}, 'judge_unread'),
        ]
        for rows, issue in [([], 'missing_reply'), ([real, real], 'duplicate_reply'),
                            *(([row], issue) for row, issue in bad_shapes)]:
            with self.subTest(issue=issue, rows=rows):
                summary = module.summarize(requests, key, [*others, *rows])
                self.assertEqual(summary['validation'], 'unread_judge_outputs')
                self.assertEqual(summary['pairs']['fixed_wins'], 19)
                self.assertEqual(summary['pairs']['unread'], 1)
                self.assertIsNone(summary['pairs']['fixed_win_wilson_95'])
                self.assertIn({'custom_id': real['custom_id'], 'problem': issue}, summary['issues'])
        summary = module.summarize(requests, key, [*replies, {**real, 'custom_id': 'foreign-id'}])
        self.assertEqual(summary['validation'], 'unread_judge_outputs')
        self.assertIn({'custom_id': 'foreign-id', 'problem': 'unexpected_reply'}, summary['issues'])

    def test_report_refuses_tampered_requests_or_rematched_controls(self):
        module = pairwise()
        requests, key = module.prepare(cases(), model='claude-synthetic', seed=9)
        replies = replies_for(requests, key)
        changed = deepcopy(requests)
        changed[0]['params']['messages'][0]['content'] += ' '
        with self.assertRaisesRegex(ValueError, 'payload hash'):
            module.summarize(changed, key, replies)
        with self.assertRaisesRegex(ValueError, 'IDs differ'):
            module.summarize(requests[:-1], key, replies)
        rematched = deepcopy(key)
        a, b = [label for label in rematched if label['expected'] == 'same'][:2]
        a['case_id'], b['case_id'] = b['case_id'], a['case_id']
        with self.assertRaisesRegex(ValueError, 'matched control'):
            module.summarize(requests, rematched, replies)

    def test_stale_replies_cannot_score_against_changed_input_with_same_seed(self):
        module = pairwise()
        fixture = cases()
        requests, key = module.prepare(fixture, model='claude-synthetic', seed=9)
        stale_replies = replies_for(requests, key)
        fixture[0]['fixed'] += ' One clue is a picture.'
        updated, updated_key = module.prepare(fixture, model='claude-synthetic', seed=9)
        summary = module.summarize(updated, updated_key, stale_replies)
        self.assertEqual(summary['validation'], 'unread_judge_outputs')
        self.assertEqual(summary['pairs']['unread'], 1)
        self.assertEqual({issue['problem'] for issue in summary['issues']}, {'missing_reply', 'unexpected_reply'})

    def test_collect_uses_scoped_gateway_validator_and_records_framing(self):
        module = pairwise()
        requests, key = module.prepare(cases(), model='claude-synthetic', seed=9)
        expected = replies_for(requests, key)
        test = self

        class ExistingBatch:
            def batch_results(self, batch_id, *, framing_validator, expected_model):
                test.assertEqual(batch_id, 'already-submitted-fixture')
                test.assertEqual(expected_model, 'claude-synthetic')
                for choice in ('first', 'second', 'same', 'unread'):
                    test.assertTrue(framing_validator({'choice': choice}))
                test.assertFalse(framing_validator({'choice': 'FIRST'}))
                test.assertFalse(framing_validator({'choice': 'first', 'note': 'extra'}))
                return {
                    row['custom_id']: SimpleNamespace(body=row['body'], reason=None,
                                                       framing_status='framing_recovered' if index == 0 else 'direct')
                    for index, row in enumerate(expected)
                }

        actual = module.collect(ExistingBatch(), 'already-submitted-fixture', requests, key)
        self.assertEqual(actual[0]['framing_status'], 'framing_recovered')
        summary = module.summarize(requests, key, actual)
        self.assertEqual(summary['validation'], 'passes')
        self.assertEqual(summary['framing'], {'direct': 39, 'framing_recovered': 1})

    def test_prepare_and_report_round_trip_json_lines(self):
        module = pairwise()
        parser = argparse.ArgumentParser()
        module.configure(parser)
        with TemporaryDirectory() as directory:
            root = Path(directory)
            fixture, requests, key, replies = [root / f'{name}.jsonl' for name in ('cases', 'requests', 'key', 'replies')]
            fixture.write_text(''.join(json.dumps(case) + '\n' for case in cases()), encoding='utf-8')
            prepare = parser.parse_args(['prepare', '--cases', str(fixture), '--model', 'claude-synthetic',
                                         '--seed', '9', '--requests', str(requests), '--key', str(key)])
            self.assertEqual(module.run(prepare), 0)
            blind, labels = ([json.loads(line) for line in path.read_text(encoding='utf-8').splitlines()]
                             for path in (requests, key))
            replies.write_text(''.join(json.dumps(row) + '\n' for row in replies_for(blind, labels)), encoding='utf-8')
            report = parser.parse_args(['report', '--requests', str(requests), '--key', str(key), '--replies', str(replies)])
            with redirect_stdout(StringIO()) as output:
                self.assertEqual(module.run(report), 0)
            self.assertEqual(json.loads(output.getvalue())['validation'], 'passes')
