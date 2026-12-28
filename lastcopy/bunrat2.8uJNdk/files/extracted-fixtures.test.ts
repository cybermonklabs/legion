import { expect, test } from 'bun:test';
import { lstatSync, readlinkSync } from 'node:fs';
import { join } from 'node:path';
import { hostToolsBin } from '/work/src/legion-wt/bun-ratchet-import-scope/packages/test-fixtures/src/host-tools-bin.ts';
import { untilTrue } from '/work/src/legion-wt/bun-ratchet-import-scope/scripts/e2e/lib/until-true.ts';
import { ownGroup, untilRunning } from '/work/src/legion-wt/bun-ratchet-import-scope/scripts/e2e/lib/own-group.ts';
import { untilGone } from '/work/src/legion-wt/bun-ratchet-import-scope/scripts/e2e/lib/row-waits.ts';
import { hostToolsBin as compatibilityBin } from '/work/src/legion-wt/bun-ratchet-import-scope/packages/test-fixtures/src/host-tools.ts';

const bin = hostToolsBin('fixture-separation-', { bun: process.execPath, missing: null });
test('temporary tool bin links the selected executable', () => {
  expect(readlinkSync(join(bin, 'bun'))).toBe(process.execPath);
  expect(() => lstatSync(join(bin, 'missing'))).toThrow();
  expect(compatibilityBin).toBe(hostToolsBin);
});
test('predicate wait accepts success and reports an expired deadline', async () => {
  await expect(untilTrue('ready', performance.now(), () => true)).resolves.toBeUndefined();
  await expect(untilTrue('missing', performance.now(), () => 'not ready')).rejects.toThrow(/for missing: not ready/);
});
test('process helpers see a live program and reap their own child', async () => {
  await untilRunning(process.pid, process.execPath, performance.now() + 1_000);
  const child = Bun.spawn(ownGroup(['/bin/true']));
  expect(await child.exited).toBe(0);
  await untilGone(child.pid, 'child', performance.now() + 1_000);
});
