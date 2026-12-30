import unittest

from sources import WITHHELD_FIELD, redact_credentials


def row(line, kind, *, seq=None, **evidence):
    return dict(host='example-box', session_id='example-session', raw_file='example.jsonl',
                raw_line=line, seq=line if seq is None else seq,
                ts='2026-01-01T00:00:00Z', kind=kind, role=kind, turn=1, **evidence)


class BeforeWindowTest(unittest.TestCase):
    def test_default_cap_keeps_the_exact_normalized_suffix(self):
        from before_window import before_window

        boundary = row(7, 'tool_result', seq=17, text='prefix' + 'a' * 199_993 + 'end')
        latest = row(8, 'assistant', seq=18, text='αβγ\n')
        retained, coverage = before_window([boundary, latest], redact_credentials)

        self.assertEqual(retained, [{**boundary, 'text': 'a' * 199_993 + 'end'}, latest])
        self.assertEqual(coverage['original_chars'], 200_006)
        self.assertEqual(coverage['retained_chars'], 200_000)
        self.assertEqual(coverage['cut']['raw_line'], 7)
        self.assertEqual(coverage['cut']['seq'], 17)
        self.assertEqual(coverage['cut']['source_chars_before_cut_in_row'], 6)

    def test_caps_nested_raw_evidence_without_flattening(self):
        from before_window import before_window

        raw = dict(role='assistant', content=[
            dict(type='thinking', thinking='older'),
            dict(type='toolCall', id='t1', name='bash',
                 arguments=dict(command='printf abcdef', timeout=3, flags=['--plain'])),
            dict(type='text', text='ok'),
        ])
        [retained], coverage = before_window([row(9, 'assistant', raw=raw)],
                                             redact_credentials, limit=16)
        self.assertEqual(retained['raw_line'], 9)
        self.assertEqual(retained['raw']['content'][-2]['arguments'],
                         dict(command='def', timeout=3, flags=['--plain']))
        self.assertEqual(retained['raw']['content'][-1], dict(type='text', text='ok'))
        self.assertNotIn('older', str(retained))
        self.assertEqual(coverage['original_chars'], 62)
        self.assertEqual(coverage['retained_chars'], 16)
        self.assertEqual(coverage['cut']['raw_line'], 9)
        self.assertEqual(coverage['cut']['source_chars_before_cut_in_row'], 46)

    def test_keeps_uncut_rows_exactly_as_redacted_at_the_limit(self):
        from before_window import before_window

        rows = [row(4, 'tool_result', text='no\n'), row(5, 'assistant', text='yes')]
        retained, coverage = before_window(rows, redact_credentials, limit=6)

        self.assertEqual(retained, rows)
        self.assertEqual(coverage, dict(original_chars=6, retained_chars=6, cut=None))

    def test_never_redacts_rows_discarded_wholly(self):
        from before_window import before_window

        rows = [row(4, 'tool_result', text='discard me'), row(5, 'assistant', text='keep me')]
        redacted_lines = []

        def redact(value):
            redacted_lines.append(value['raw_line'])
            return redact_credentials(value)

        retained, coverage = before_window(rows, redact, limit=7)

        self.assertEqual(redacted_lines, [5])
        self.assertEqual(retained, rows[1:])
        self.assertEqual(coverage['original_chars'], 17)
        self.assertEqual(coverage['cut']['raw_line'], 5)
        self.assertEqual(coverage['cut']['source_chars_before_cut_in_row'], 0)

    def test_redacts_the_complete_boundary_field_before_clipping(self):
        from before_window import before_window

        value = row(5, 'tool_result', text='Bearer ' + 'a' * 32 + 'SyntheticTail payload')
        unsafe = {**value, 'text': 'SyntheticTail payload'}
        self.assertIn('SyntheticTail', redact_credentials(unsafe)['text'])

        [retained], coverage = before_window([value], redact_credentials, limit=21)

        self.assertNotIn('SyntheticTail', retained['text'])
        self.assertTrue(retained['text'].endswith(' payload'))
        self.assertEqual(coverage['original_chars'], 60)
        self.assertEqual(coverage['retained_chars'], len(retained['text']))
        self.assertLessEqual(coverage['retained_chars'], 21)


    def test_clips_values_using_redacted_field_names_after_a_collision(self):
        from before_window import before_window

        names = ['ghp_' + 'q' * 36, 'ghp_' + 'z' * 36]
        evidence = {names[0]: 'older-text', names[1]: 'last-text'}
        [retained], coverage = before_window([row(1, 'tool_call', raw=evidence)],
                                             redact_credentials, limit=4)
        self.assertTrue(set(names).isdisjoint(retained['raw']))
        self.assertEqual(list(retained['raw'].values()), ['', 'text'])
        self.assertEqual((coverage['original_chars'], coverage['retained_chars']), (19, 4))

    def test_keeps_the_withheld_marker_only_when_it_fits(self):
        from before_window import before_window

        value = row(6, 'tool_result', text='x' * 270_000)
        for limit, expected in [(26, WITHHELD_FIELD), (25, '')]:
            with self.subTest(limit=limit):
                [retained], coverage = before_window([value], redact_credentials, limit=limit)
                self.assertEqual(retained['text'], expected)
                self.assertEqual(coverage['retained_chars'], len(expected))
                self.assertEqual(coverage['cut']['source_chars_before_cut_in_row'], 270_000)


if __name__ == '__main__':
    unittest.main()
