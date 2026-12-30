// cause.ts <dir> <red> <green[,green]> <statement[,statement]|any> <seed,count,steps>...: seeds whose order is red on one copy with that statement, and clean on each green one
const [dir, red, greens, wanted, ...draws] = process.argv.slice(2) as string[];
const load = async (name: string) => (await import(`${dir}/${name}/test/native/mailbox-order-search.ts`)) as any;
const { faultsOf, internals } = await load(red!);
const clean = await Promise.all(greens!.split(",").map(load));
const want = wanted === "any" ? undefined : wanted!.split(",");
const hit = (order: string[]): string | undefined => {
  const fault = faultsOf(order).find((one: string) => want === undefined || want.includes(one.slice(0, one.indexOf(":"))));
  return fault !== undefined && clean.every((one: any) => one.faultsOf(order).length === 0) ? fault : undefined;
};
const until = Date.now() + Number(process.env.MJ_MS ?? 240_000);
let played = 0, hits = 0, redAlso = 0;
let best: any;
for (const draw of draws) {
  const [seed, count, steps] = draw.split(",").map(Number) as [number, number, number];
  for (let at = seed; at < seed + count && Date.now() < until && hits < 4; at += 1) {
    played += 1;
    let { order, first } = internals.drawn(at, steps);
    if (first === undefined) continue;
    if (hit(order) === undefined) { redAlso += 1; continue; }
    for (let i = 0; i < order.length; ) {
      const shorter = order.filter((_e, index) => index !== i);
      if (hit(shorter) !== undefined) { order = shorter; i = 0; } else i += 1;
    }
    hits += 1;
    if (best === undefined || order.length < best.order.length) best = { seed: at, steps, order, fault: hit(order) };
  }
  if (hits >= 3) break;
}
console.log(best === undefined ? `MISSED played=${played} other finds=${redAlso}` : `FOUND hits=${hits}/${played} seed=${best.seed} steps=${best.steps} len=${best.order.length} ${best.fault}\n      ${best.order.join(" > ")}`);
