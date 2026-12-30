import { availableParallelism } from "node:os";
import { $, Glob } from "bun";

const plants: [string, string, string, string][] = await Bun.file("seeds-plants.tmp.json").json();
const suite = [...new Glob("src/__tests__/native-session-service*.test.ts").scanSync()].sort();
const only = process.argv.slice(2).map(Number);
const queue = [-1, ...(only.length > 0 ? only : plants.keys())];
const total = queue.length;
const top = process.cwd();
const count: Record<string, number> = {};
const one = async (row: number) => {
  const [name = "no fault", file, a, b] = plants[row] ?? [];
  const dir = `${top}-row${row}`;
  await $`cp -a ${top} ${dir}`.quiet();
  let word = "SITE";
  let fails: (string | undefined)[] = [];
  const at = `${dir}/test/native/session-mail/${file}`;
  const parts = file === undefined ? [] : (await Bun.file(at).text()).split(a ?? "");
  if (file === undefined || parts.length === 2) {
    if (file !== undefined) await Bun.write(at, parts.join(b));
    const r = await $`timeout 300 bun test --timeout 60000 ${suite}`.cwd(dir).nothrow().quiet();
    const said = String(r.stdout) + String(r.stderr);
    fails = [...said.matchAll(/^\(fail\) (.*?) \[/gm)].map((m) => m[1]);
    const broken = /^ *\d+ errors?$/m.test(said);
    word = broken ? "BROKEN" : fails.length > 0 ? "found" : r.exitCode !== 0 ? "NO RESULT" : row === -1 ? "passes" : "NOT FOUND";
  }
  await $`rm -rf ${dir}`.quiet();
  count[word] = (count[word] ?? 0) + 1;
  console.log(`${row} ${word} ${fails.length} | ${name} | ${(fails[0] ?? "").slice(0, 90)}`);
};
await Promise.all(
  Array.from({ length: Math.min(14, availableParallelism()) }, async () => {
    for (let row = queue.shift(); row !== undefined; row = queue.shift()) await one(row);
  })
);
console.log(`rows ${total}`, JSON.stringify(count));
