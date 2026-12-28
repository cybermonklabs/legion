import ast
from pathlib import Path
from casecap import bun_timeouts_test as old

current = ast.parse(Path('bazel/casecap/bun_timeouts_test.py').read_text())
cls = next(node for node in current.body if isinstance(node, ast.ClassDef) and node.name == 'BunTimeoutTest')
method = next(node for node in cls.body if isinstance(node, ast.FunctionDef) and node.name == 'test_hidden_paths_to_the_wrapper_stay_in_scope')
method.body = method.body[:next(i for i, node in enumerate(method.body) if isinstance(node, ast.For))] + [ast.Return(ast.Name(id='cases', ctx=ast.Load()))]
ctx = vars(old).copy()
exec(compile(ast.fix_missing_locations(ast.Module(body=[method], type_ignores=[])), '<cases>', 'exec'), ctx)
cases = ctx[method.name](None)
suite = old.BunTimeoutTest()
for name in ('import.meta.require', 'createRequire', 'bound createRequire', 'namespace merge', 'property assignment', 'function loads the wrapper'):
    text, source = cases[name]
    provider = 'test/host-tools.ts'
    error, _, _ = suite.check_change({old.FILE: source, provider: text}, {old.FILE: source.replace('30_000', '900_000')}, [(old.FILE, provider)])
    assert 'timeout is UNKNOWN' in error, (name, error)
    print(f'59535108: {name}: rejected', flush=True)
