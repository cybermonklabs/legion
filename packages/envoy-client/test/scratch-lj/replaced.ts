const [root, seed, steps, seconds] = [Bun.argv[2]!, ...Bun.argv.slice(3).map(Number)] as [string, number, number, number];
const { drawOrder, reduced } = await import(`${root}/test/native/list-order-search`);
const end = Date.now() + seconds * 1000; const kinds = new Map<string, number[]>(); let at = seed; let short: readonly string[] | undefined; let from = 0;
for (; Date.now() < end; at += 1) { const { order, faults } = drawOrder(at, steps); if (faults.length === 0) continue; kinds.set(faults[0], [...(kinds.get(faults[0]) ?? []), at]); if (/has replaced/.test(faults[0])) { const next = reduced(order, faults[0]); if (short === undefined || next.length < short.length) { short = next; from = at; } } }
console.log(`${at - seed} orders of ${steps} from ${seed}`); for (const [k, v] of kinds) console.log(`  ${v.length} x ${k}: ${v.slice(0, 12).join(" ")}`); console.log(from, short?.length, short?.join(" > "));
