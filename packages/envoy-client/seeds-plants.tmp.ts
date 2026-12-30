// seeds-plants.tmp.ts FROM COUNT [ROW...] : plays the suite on each planted fault, and random orders in both modes up to the first find
// seeds-plants.tmp.ts play DIR MODE FROM COUNT : the random orders alone
import { availableParallelism } from "node:os";
import { $, Glob } from "bun";

const M = "test/native/session-mail";
const [verb, ...rest] = process.argv.slice(2);
if (verb === "play") {
  const [dir, mode, from, count] = rest as [string, string, string, string];
  const { choose, opening, random } = await import(`${dir}/${M}/service-order-events.ts`);
  const { Order } = await import(`${dir}/${M}/service-order-play.ts`);
  let said = `none in ${count}`;
  for (let seed = Number(from); seed < Number(from) + Number(count) && said.startsWith("none"); seed += 1) {
    const pick = random(seed);
    const order = new Order(mode);
    let last: unknown;
    let ending: unknown[] = [];
    for (let index = 0; index < 48 + ending.length; index += 1) {
      const state = { mode, programs: order.callers.length, behind: order.behind, checkpoints: [...order.checkpoints.keys()], last };
      const event = index < 48 ? (opening[index] ?? choose(state, pick, index + 2)) : ending[index - 48];
      last = event;
      const { invalid, findings } = await order.step(event);
      if (invalid) throw new Error(`impossible event in ${seed}`);
      if (findings.length > 0) {
        said = `${seed} ${[...new Set(findings.map(({ check }: { check: string }) => check))].join("+")}`;
        break;
      }
      if (index === 47) ending = order.ending(50);
    }
  }
  console.log(said);
} else {
  const [from, count, ...only] = [verb, ...rest].map(Number);
  const plants: [string, string, string, string, string][] = await Bun.file("seeds-plants.tmp.json").json();
  const suite = [...new Glob("src/__tests__/native-session-service*.test.ts").scanSync()].sort();
  const queue = [-1, ...(only.length > 0 ? only : plants.keys())];
  const total = queue.length;
  const top = process.cwd();
  const tally: Record<string, number> = {};
  const one = async (row: number) => {
    const [name = "no fault", file, a, b] = plants[row] ?? [];
    const dir = `${top}-row${row}`;
    await $`cp -a ${top} ${dir}`.quiet();
    let word = "SITE";
    let fails: (string | undefined)[] = [];
    let judged: (string | undefined)[] = [];
    const seeds: string[] = [];
    const at = `${dir}/${M}/${file}`;
    const parts = file === undefined ? [] : (await Bun.file(at).text()).split(a ?? "");
    if (file === undefined || parts.length === 2) {
      if (file !== undefined) await Bun.write(at, parts.join(b));
      const r = await $`timeout 300 bun test --timeout 60000 ${suite}`.cwd(dir).nothrow().quiet();
      const said = String(r.stdout) + String(r.stderr);
      fails = [...said.matchAll(/^\(fail\) (.*?) \[/gm)].map((m) => m[1]);
      judged = fails.filter((one) => one?.startsWith("the judge reports"));
      const broken = /^ *\d+ errors?$/m.test(said);
      word = broken ? "BROKEN" : fails.length > 0 ? "found" : r.exitCode !== 0 ? "NO RESULT" : row === -1 ? "passes" : "NOT FOUND";
      for (const mode of ["fanout-events", "public"]) {
        const p = await $`timeout 900 bun ${dir}/seeds-plants.tmp.ts play ${dir} ${mode} ${from ?? 0} ${count ?? 0}`.nothrow().quiet();
        seeds.push(`${mode} ${p.exitCode === 0 ? String(p.stdout).trim() : `ERROR ${p.exitCode} ${String(p.stderr).slice(-160).replace(/\s+/g, " ")}`}`);
      }
      if (row !== -1 && seeds.every((one) => / none in \d+$/.test(one)))
        for (const mode of ["fanout-events", "public"]) {
          const p = await $`timeout 900 bun ${top}/seeds-differ.tmp.ts ${top} ${dir} ${mode} ${from ?? 0} ${Math.min(count ?? 0, 2000)}`.nothrow().quiet();
          seeds.push(`REACH ${mode} ${p.exitCode === 0 ? String(p.stdout).trim() : `ERROR ${p.exitCode} ${String(p.stderr).slice(-160).replace(/\s+/g, " ")}`}`);
        }
    }
    await $`rm -rf ${dir}`.quiet();
    tally[word] = (tally[word] ?? 0) + 1;
    console.log(`${row} ${word} ${fails.length} | ${name} | ${seeds.join(" | ")} | ${(fails.find((one) => !judged.includes(one) && !one?.startsWith("random orders")) ?? fails[0] ?? "").slice(0, 90)}`);
  };
  await Promise.all(
    Array.from({ length: Math.min(28, availableParallelism()) }, async () => {
      for (let row = queue.shift(); row !== undefined; row = queue.shift()) await one(row);
    })
  );
  console.log(`rows ${total}`, JSON.stringify(tally));
}
