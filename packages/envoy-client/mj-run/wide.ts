const [kind = "list", from = "1", steps = "160", ms = "900000"] = process.argv.slice(2);
const search: (o: { seed: number; count: number; steps: number }) => ReadonlyMap<string, unknown> =
  kind === "list"
    ? (await import("./test/native/list-order-search")).searchLists
    : (await import("./test/native/mailbox-order-search")).searchMailbox;
const stop = performance.now() + Number(ms);
let played = 0;
for (let seed = Number(from); performance.now() < stop; seed += 10) {
  for (const [fault, order] of search({ seed, count: 10, steps: Number(steps) }))
    console.log(`FIND ${kind} seed ${seed}..${seed + 9} | ${fault}\n   ${JSON.stringify(order)}`);
  played += 10;
}
console.log(`PLAYED ${kind} ${played} of ${steps} steps from ${from}`);
