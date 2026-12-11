#!/usr/bin/env bash
# The retained expression/matrix library's independent regression cases. CI selection itself is
# the configured planner's contract; this harness runs no modelled workflow steps or router CLI.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import json
from pathlib import Path
import sys
import unittest
import yaml

sys.path.insert(0, sys.argv[1])
from workflow_expressions import (Evaluator, Refused, Unknown, evaluated_env, input_enabled,
                                  interpolate, matrix_rows, resolved_matrix)


class Expressions(unittest.TestCase):
    def test_real_go_event_environment(self):
        action = yaml.safe_load((Path(sys.argv[1]).parent / "actions/bazel-test/action.yml").read_text())
        step = next(step for step in action["runs"]["steps"]
                    if step.get("name") == "Keep each Go test target's test2json events")
        evaluator = Evaluator({"runner": {"temp": "/runner/temp"},
                               "inputs": {"job": "daemon-go", "unit": "legs", "leg": "2"}})
        self.assertEqual(evaluated_env(step, evaluator),
                         {"LEG": "2", "OUT": "/runner/temp/bazel-test/daemon-go-legs-2", "UNIT": "legs"})

    def test_interpolation_preserves_native_types(self):
        evaluator = Evaluator({})
        for expression, expected in [("${{ false }}", False), ("${{ 2.5 }}", 2.5),
                                     ("${{ null }}", None), ("${{ fromJSON('[1,2]') }}", [1, 2]),
                                     ('''${{ fromJSON('{"legs":[1,2]}') }}''', {"legs": [1, 2]})]:
            self.assertEqual(interpolate(expression, evaluator), expected)
        self.assertEqual(interpolate("${{ false }}${{ 0 }}${{ null }}", evaluator), "false0")
        self.assertEqual(interpolate("before-${{ 'a}}''b' }}-${{ true }}-after", evaluator), "before-a}}'b-true-after")
        self.assertEqual(interpolate("literal }} text", evaluator), "literal }} text")
        self.assertEqual(interpolate("${{ 'left}}''${{right' }}", evaluator), "left}}'${{right")
        with self.assertRaises(Refused):
            interpolate("prefix-${{ 'not closed }}", evaluator)

    def test_format_and_primitive_comparison(self):
        evaluator = Evaluator({"github": {"event_name": "schedule"}})
        self.assertEqual(evaluator.evaluate("format('{{{0}}}-{1}-{0}', github.event_name, 2)"),
                         "{schedule}-2-schedule")
        self.assertTrue(evaluator.evaluate("'TRUE' == 'true'"))
        self.assertTrue(evaluator.evaluate("'1' == 1"))
        self.assertFalse(evaluator.evaluate("fromJSON('[]') == fromJSON('[]')"))
        for expression in ("format('{0}-{1}', github.event_name)", "format('{', 1)", "fromJSON('not-json')"):
            with self.assertRaises(Refused):
                evaluator.evaluate(expression)

    def test_matrix_and_cache_switch_values(self):
        evaluator = Evaluator({"matrix": {"job": "lint", "leg": 2}})
        self.assertEqual(interpolate("${{ matrix.job }}-${{ matrix.leg }}", evaluator), "lint-2")
        self.assertEqual([input_enabled(value) for value in
                          (False, "false", "FALSE", True, "true", "", None, " false ")],
                         [False, False, False, True, True, True, True, True])
        self.assertTrue(input_enabled())
        rows = matrix_rows({"os": ["linux", "mac"], "leg": [1, 2]},
                           excludes=[{"os": "mac", "leg": 2}])
        self.assertEqual(rows, [{"os": "linux", "leg": 1}, {"os": "linux", "leg": 2},
                                {"os": "mac", "leg": 1}])

    def test_unresolved_matrix_is_not_empty_selection(self):
        rows, unresolved = resolved_matrix({"leg": "${{ inputs.unknown }}"}, Evaluator({"inputs": {"unknown": Unknown("runtime")}}))
        self.assertTrue(unresolved)
        self.assertTrue(rows)
        self.assertTrue(any(isinstance(value, Unknown) for row in rows for value in row.values()))
        with self.assertRaises(Refused):
            Evaluator({}).evaluate("unmodelled.context")


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
