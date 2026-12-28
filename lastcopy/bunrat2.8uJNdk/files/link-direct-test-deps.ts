import { cpSync, existsSync, lstatSync, mkdirSync, readdirSync, unlinkSync } from 'node:fs';
import { basename, dirname, join } from 'node:path';

const [lockPath, cache, modules] = process.argv.slice(2);
const lock = Bun.JSON5.parse(await Bun.file(lockPath).text());
const queue = ['jose', 'openid-client', 'uuid', 'nats', 'entities', '@toon-format/toon', 'zod'];
const seen = new Set();
while (queue.length) {
  const name = queue.pop()!;
  if (seen.has(name)) continue;
  seen.add(name);
  const [resolved, , metadata] = lock.packages[name];
  const dest = join(modules, name);
  if (existsSync(dest) && lstatSync(dest).isSymbolicLink()) unlinkSync(dest);
  if (!existsSync(dest)) {
    const scope = dirname(resolved);
    const patched = Boolean(lock.patchedDependencies?.[resolved]);
    const entries = readdirSync(join(cache, scope)).filter(entry =>
      entry.startsWith(`${basename(resolved)}@@@`) && entry.includes('_patch_hash=') === patched);
    if (entries.length !== 1) throw new Error(`Expected one cached ${resolved}, found ${entries}`);
    mkdirSync(dirname(dest), { recursive: true });
    cpSync(join(cache, scope, entries[0]), dest, { recursive: true });
  }
  queue.push(...Object.keys(metadata.dependencies ?? {}));
}
console.log(`Prepared locked packages: ${[...seen].sort().join(', ')}`);
