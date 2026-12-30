const [root, seed, count, steps, seconds, most] = [Bun.argv[2]!, ...Bun.argv.slice(3).map(Number)] as [string, number, number, number, number, number];
const { drawOrder, reduced } = await import(`${root}/list-order-search`);
const end = Date.now() + (seconds || 20) * 1000;
const kinds = new Map<string, { hits: number; orders: Map<string, number> }>();
let at = seed;
let bad = 0;
for (; at < seed + count && Date.now() < end; at += 1) {
  const { order, faults } = drawOrder(at, steps);
  const [fault] = faults;
  if (fault === undefined) continue;
  bad += 1;
  const kind = kinds.get(fault) ?? { hits: 0, orders: new Map() };
  kinds.set(fault, kind);
  kind.hits += 1;
  if (kind.hits > 12) continue;
  kind.orders.set(reduced(order, fault).join(" > "), at);
}
console.log(`played ${at - seed} orders of ${steps}, ${bad} with a fault`);
for (const [fault, { hits, orders }] of [...kinds].sort((a, b) => b[1].hits - a[1].hits)) {
  console.log(`${fault} [${hits} hits]`);
  for (const [order, at] of [...orders].sort((a, b) => a[0].split(" > ").length - b[0].split(" > ").length).slice(0, most || 3)) console.log(`    [${at}] ${order}`);
}
