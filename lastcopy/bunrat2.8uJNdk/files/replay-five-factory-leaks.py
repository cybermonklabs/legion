from casecap import bun_timeouts_test as t

suite = t.BunTimeoutTest()
provider = 'test/host-tools.ts'
for name, export, load, registration in (
    ('leakyGate', 'export function leakyGate() { return hostGate(); }', 'import { leakyGate } from "./host-tools";', 'leakyGate().test'),
    ('leakyTest', 'export function leakyTest() { return hostGate().test; }', 'import { leakyTest } from "./host-tools";', 'leakyTest()'),
    ('gate alias', 'export const gate = hostGate;', 'import { gate } from "./host-tools";', 'gate().test'),
    ('tools object', 'export const tools = { hostGate };', 'import { tools } from "./host-tools";', 'tools.hostGate().test'),
    ('destructured factory', 'export function leakyGate() { return hostGate(); }', 'import { leakyGate } from "./host-tools";\nconst { test } = leakyGate();', 'test'),
):
    before = load + f'\n{registration}("a", () => {{}}, 30_000);\n'
    for scenario, changed in (
        ('raise', before.replace('30_000', '900_000')),
        ('new', before + f'{registration}("b", () => {{}}, 900_000);\n'),
    ):
        err, _, _ = suite.check_change({t.FILE: before, provider: t.GATE + '\n' + export}, {t.FILE: changed}, [(t.FILE, provider)])
        assert 'timeout is UNKNOWN' in err or 'rose from 30000 to 900000' in err, (name, scenario, err)
        print(f'{name} {scenario}: refused', flush=True)
