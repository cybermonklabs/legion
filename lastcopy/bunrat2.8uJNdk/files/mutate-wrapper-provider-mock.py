import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path.cwd()))
from casecap import bun_timeouts, bun_timeouts_test

path = Path(bun_timeouts.__file__)
source = path.read_text()
start = source.index('        for mocker, (replaced, virtual) in sorted(mock_changes):', source.index('def opaque_reason('))
end = source.index('        exports = set(call["wrapperExports"])', start)
exec(compile(source[:start] + source[end:], str(path), 'exec'), bun_timeouts.__dict__)
name = 'test_a_mock_of_the_wrapper_module_keeps_its_callers_in_scope'
result = unittest.TextTestRunner().run(unittest.TestSuite([bun_timeouts_test.BunTimeoutTest(name)]))
assert not result.errors and len(result.failures) == 1, 'mock branch removal was not caught by an assertion'
assert "'test/host-tools.ts:' not found in ''" in result.failures[0][1], result.failures
print('Control caught removal of the wrapper-provider mock check.')
