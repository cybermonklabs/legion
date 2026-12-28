import importlib
import sys
import time
import unittest
from pathlib import Path

sys.path.insert(0, str(Path.cwd()))
from casecap import bun_timeouts

path = Path(bun_timeouts.__file__)
source = path.read_text()
mutations = {
    "skip sibling scope": ("scope.update(members & candidates)", "pass", "test_scope_walk_skips_go_and_checks_command_mocks_after_source_changes"),
    "skip imported mockers": ("tree.closure(paths) & mockers", "paths & mockers", "test_scope_walk_skips_go_and_checks_command_mocks_after_source_changes"),
    "skip mock invalidation": ("mock_changes=mock_changes[path].items()", "mock_changes=()", "test_scope_walk_skips_go_and_checks_command_mocks_after_source_changes"),
    "always walk Go-only changes": ("if scope is not None and not any(MODULE_INPUT.search(path) for path in changed):", "if False:", "test_scope_walk_skips_go_and_checks_command_mocks_after_source_changes"),
    "ignore jsconfig remaps": ('for name in ("tsconfig.json", "jsconfig.json")', 'for name in ("tsconfig.json",)', "test_config_paths_can_shadow_a_workspace_export"),
}
passed = True
for name, (old, new, test) in mutations.items():
    if len(sys.argv) > 1 and name not in sys.argv[1:]:
        continue
    assert source.count(old) == 1
    exec(compile(source.replace(old, new), str(path), "exec"), bun_timeouts.__dict__)
    from casecap import bun_timeouts_test
    BunTimeoutTest = importlib.reload(bun_timeouts_test).BunTimeoutTest
    start = time.monotonic()
    result = unittest.TextTestRunner().run(unittest.TestSuite([BunTimeoutTest(test)]))
    print(f"{name}: failures={len(result.failures)}, errors={len(result.errors)}, wall={time.monotonic() - start:.3f}s", flush=True)
    passed &= bool(result.failures and not result.errors)
sys.exit(not passed)
