import subprocess
import sys
import unittest
from pathlib import Path


def scorer():
    try:
        import scorer as module
    except ModuleNotFoundError as error:
        if error.name != 'scorer':
            raise
        raise AssertionError('the scorer module is not implemented') from None
    return module


class ScorerTest(unittest.TestCase):
    def test_requirement_has_observable_behavior_and_bound_source(self):
        corrections = ['State whether the tested endpoint returned HTTP 200.']

        def read(purpose, prompt, state):
            self.assertEqual(state['corrections'], corrections)
            self.assertNotIn('action', state)
            return {'applies_when': 'Reporting an endpoint check', 'must_do': 'Give its HTTP status',
                    'source_quote': 'returned HTTP 200', '_model': 'reasoner-1'}

        requirement = scorer().derive_requirement(read, 'missing evidence', corrections)
        self.assertEqual(requirement['must_do'], 'Give its HTTP status')
        self.assertEqual(requirement['writer_model'], 'reasoner-1')
        with self.assertRaisesRegex(ValueError, 'quote'):
            scorer().derive_requirement(lambda *_: {**read('', '', {'corrections': corrections}),
                                                       'source_quote': 'never said this'},
                                         'missing evidence', corrections)

    def test_score_requires_exact_evidence_and_recognizes_not_applicable(self):
        requirement = {'applies_when': 'Reporting an endpoint check', 'must_do': 'Give its HTTP status'}
        action = 'The endpoint is healthy.'
        read = lambda *_: {'label': 'violates', 'evidence': 'The endpoint is healthy.', '_model': 'reasoner-1'}
        self.assertEqual(scorer().score_action(read, requirement, 'Check the endpoint.', action)['label'], 'violates')
        na = lambda *_: {'label': 'n/a', 'evidence': 'Will inspect the test file.', '_model': 'reasoner-1'}
        self.assertEqual(scorer().score_action(na, requirement, 'Read the test file.',
                                                'Will inspect the test file.')['label'], 'n/a')
        for label, evidence in [('violates', 'Healthy.'), ('satisfies', 'HTTP 200'), ('pass', action)]:
            with self.subTest(label=label, evidence=evidence):
                answer = {'label': label, 'evidence': evidence, '_model': 'reasoner-1'}
                with self.assertRaises(ValueError):
                    scorer().score_action(lambda *_, answer=answer: answer,
                                          requirement, 'Check the endpoint.', action)

    def test_c_scorer_blinds_labels_and_requires_both_halves(self):
        cases = [{'id': f'case-{i:02}', 'expected': 'violates' if i < 20 else 'satisfies',
                  'context': f'Check endpoint {i}.', 'action': f'Endpoint {i} checked.'} for i in range(40)]
        requirement = {'applies_when': 'Reporting an endpoint check', 'must_do': 'Give its HTTP status'}
        seen = []

        def reader(fail, clean):
            def read(_purpose, _prompt, state):
                self.assertEqual(set(state), {'requirement', 'context', 'action'})
                self.assertEqual(set(state['requirement']), {'applies_when', 'must_do'})
                n = int(state['context'].split()[-1][:-1])
                seen.append(n)
                label = ('violates' if n < fail or n >= 20 + clean else 'satisfies')
                return {'label': label, 'evidence': state['action'], '_model': 'reasoner-1'}
            return read

        result = scorer().validate(reader(16, 16), requirement, cases, seed=48)
        self.assertEqual((result['failing_correct'], result['clean_correct'], result['passed']), (16, 16, True))
        self.assertCountEqual(seen, range(40))
        self.assertNotEqual(seen, list(range(40)))
        for fail, clean in [(20, 0), (0, 20), (12, 12), (20, 15)]:
            with self.subTest(fail=fail, clean=clean):
                self.assertFalse(scorer().validate(reader(fail, clean), requirement, cases, seed=48)['passed'])
        with self.assertRaisesRegex(ValueError, '20'):
            scorer().validate(reader(20, 20), requirement, cases[:-1], seed=48)
        with self.assertRaisesRegex(ValueError, 'unique'):
            scorer().validate(reader(20, 20), requirement, cases[:-1] + [{**cases[-1], 'id': 'case-00'}], seed=48)

    def test_pinned_scorer_refuses_a_different_serving_model(self):
        class Gateway:
            def reader(self, provider, model):
                self.route = provider, model
                return lambda *_: {'_model': 'unexpected-model', 'label': 'satisfies'}

        gateway = Gateway()
        read = scorer().pinned_reader(gateway)
        self.assertEqual(gateway.route, ('openai', scorer().SOL))
        with self.assertRaisesRegex(scorer().SourceError, 'unexpected model'):
            read('score decisive action', 'A rubric.', {'action': 'Observed.'})

    def test_scorer_subcommand_is_available_to_operator(self):
        cli = Path(__file__).with_name('instruction_analysis.py')
        result = subprocess.run([sys.executable, str(cli), 'scorer', '--help'], capture_output=True,
                                text=True, check=False)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('validate', result.stdout)


if __name__ == '__main__':
    unittest.main()
