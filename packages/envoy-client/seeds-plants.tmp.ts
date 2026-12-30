import { availableParallelism } from "node:os";
import { $, Glob } from "bun";

const M = "test/native/session-mail";
const [verb, ...rest] = process.argv.slice(2);

if (verb === "play") {
  const [dir, mode, from, count] = rest as [string, string, string, string];
  const { choose, opening, random } = await import(`${dir}/${M}/service-order-events.ts`);
  const { Order } = await import(`${dir}/${M}/service-order-play.ts`);
  const found: Record<number, string[]> = {};
  for (let seed = Number(from); seed < Number(from) + Number(count); seed += 1) {
    const pick = random(seed);
    const order = new Order(mode);
    let last: unknown;
    let ending: unknown[] = [];
    for (let index = 0; index < 48 + ending.length; index += 1) {
      const state = {
        mode,
        programs: order.callers.length,
        behind: order.behind,
        checkpoints: [...order.checkpoints.keys()],
        last,
      };
      const event =
        index < 48 ? (opening[index] ?? choose(state, pick, index + 2)) : ending[index - 48];
      last = event;
      const { invalid, findings } = await order.step(event);
      if (invalid) throw new Error(`impossible event in ${seed}`);
      if (findings.length > 0) {
        found[seed] = findings.map(({ check }: { check: string }) => check);
        break;
      }
      if (index === 47) ending = order.ending(50);
    }
  }
  console.log(JSON.stringify(found));
} else {
  const [count, ...only] = [verb, ...rest].map(Number);
  const plants: [string, string, string, string][] = await Bun.file("seeds-plants.tmp.json").json();
  const suite = [...new Glob("src/__tests__/native-session-service*.test.ts").scanSync()].sort();
  const rows = [-1, ...(only.length > 0 ? only : plants.keys())];
  const top = process.cwd();
  const plant = async (row: number, judge: string) => {
    const dir = `${top}-row${row}-${judge}`;
    await $`cp -a ${top} ${dir}`.quiet();
    if (judge === "prior")
      for (const f of ["gaps", "lists", "play"])
        await $`cp ${dir}/seeds-prior.tmp/service-order-${f}.ts.txt ${dir}/${M}/service-order-${f}.ts`;
    const [, file, a, b] = plants[row] ?? [];
    if (file === undefined || a === undefined || b === undefined) return dir;
    const at = `${dir}/${M}/${file}`;
    const parts = (await Bun.file(at).text()).split(a);
    if (parts.length !== 2) throw new Error(`site ${parts.length - 1}`);
    await Bun.write(at, parts.join(b));
    return dir;
  };
  const played = async (dir: string, mode: string) => {
    const r =
      await $`timeout 600 bun ${dir}/seeds-plants.tmp.ts play ${dir} ${mode} 5000000 ${count ?? 0}`
        .nothrow()
        .quiet();
    if (r.exitCode !== 0) throw new Error(`play ${r.exitCode} ${String(r.stderr).slice(-200)}`);
    return JSON.parse(String(r.stdout)) as Record<string, string[]>;
  };
  const one = async (row: number) => {
    const name = plants[row]?.[0] ?? "no fault";
    const [now, prior] = [await plant(row, "now"), await plant(row, "prior")];
    try {
      const r = await $`timeout 300 bun test --timeout 60000 ${suite}`.cwd(now).nothrow().quiet();
      const said = String(r.stdout) + String(r.stderr);
      const fails = [...said.matchAll(/^\(fail\) (.*?) \[/gm)].map((m) => m[1]);
      const broken = /^ *\d+ errors?$/m.test(said);
      const judged: string[] = [];
      for (const mode of ["fanout-events", "public"]) {
        const [a, b] = [await played(prior, mode), await played(now, mode)];
        const gone = Object.keys(a).filter((seed) => !(seed in b));
        const more = Object.keys(b).filter((seed) => !(seed in a));
        const list = (seeds: string[], of: Record<string, string[]>) =>
          seeds
            .slice(0, 12)
            .map((seed) => `${seed}:${of[seed]}`)
            .join(" ");
        judged.push(
          `${mode} prior ${Object.keys(a).length} now ${Object.keys(b).length} gone ${gone.length} [${list(gone, a)}] more ${more.length} [${list(more, b)}]`
        );
      }
      const word = broken
        ? "BROKEN"
        : fails.length > 0
          ? "found"
          : r.exitCode === 0
            ? "NOT FOUND"
            : "NO RESULT";
      console.log(
        `${row} ${word} ${fails.length} | ${name} | ${(fails[0] ?? "").slice(0, 80)} | ${judged.join(" | ")}`
      );
    } catch (error) {
      console.log(`${row} ERROR | ${name} | ${String(error).slice(0, 300)}`);
    } finally {
      await $`rm -rf ${now} ${prior}`.quiet();
    }
  };
  const queue = [...rows];
  await Promise.all(
    Array.from({ length: Math.min(14, availableParallelism()) }, async () => {
      for (let row = queue.shift(); row !== undefined; row = queue.shift()) await one(row);
    })
  );
  console.log(
    `rows ${rows.length} of ${plants.length + 1}, ${count} orders in each mode with each judge`
  );
}
