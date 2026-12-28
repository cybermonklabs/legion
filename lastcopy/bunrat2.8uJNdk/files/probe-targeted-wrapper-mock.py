import sys
from pathlib import Path

sys.path.insert(0, str(Path.cwd()))
from casecap import bun_timeouts_test as t

suite = t.BunTimeoutTest()
caller = "test/caller.test.ts"
source = 'import { mock, test } from "bun:test";\nimport { skipWithout } from "./control.test";\nskipWithout("jj");\ntest("caller", () => {});\n'
base = {t.FILE: t.GATE + 'export function skipWithout(s: string) { return Boolean(s); }\n', caller: source}
for specifier in ("node:fs", "./control.test"):
    changed = {caller: source + f'mock.module("{specifier}", () => ({{}}));\n'}
    err, _, walked = suite.check_change(base, changed, [(t.FILE, caller)])
    assert walked
    if specifier == "node:fs":
        assert not err, err
        print("unrelated module mock: allowed")
    else:
        assert "a file that mocks a module of its command changed: test/caller.test.ts" in err, err
        print("wrapper provider mock: refused")
