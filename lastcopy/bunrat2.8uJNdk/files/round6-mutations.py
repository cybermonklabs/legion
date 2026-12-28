import sys
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest.mock import patch

sys.path.insert(0, str(Path.cwd()))
from casecap import bun_timeouts as checker
from casecap.bun_timeouts_test import BunTimeoutTest

source = (checker.CHECKER / "bun-timeout-ast.cjs").read_text()
mutations = (
    ("ignore array bindings", 'unread.set(name, "a Bun registration is used as a value, so its timeout is UNKNOWN");',
     'void name;', "test_bun_bindings_are_read_or_refused"),
    ("ignore arbitrary loader registration", "else transformsModules = true;", "else void node;",
     "test_scope_walk_skips_go_and_checks_command_mocks_after_source_changes"),
)
caught = 0
for name, old, new, test in mutations:
    assert source.count(old) == 1, name
    with TemporaryDirectory(dir=Path(__file__).parent) as temp:
        path = Path(temp)
        (path / "bun-timeout-ast.cjs").write_text(source.replace(old, new))
        with patch.object(checker, "CHECKER", path):
            result = unittest.TextTestRunner().run(unittest.TestSuite([BunTimeoutTest(test)]))
        if not result.errors and result.failures:
            caught += 1
        print(f"{name}: failures={len(result.failures)}, errors={len(result.errors)}", flush=True)
assert caught == len(mutations), caught
