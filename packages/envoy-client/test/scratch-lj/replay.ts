const { playOrder } = await import(`${Bun.argv[2]}/test/native/list-order-search`);
const text = await Bun.file(Bun.argv[3]!).text();
const out = new Map<string, number[]>(); let what = ""; let all = 0;
for (const line of text.split("\n")) {
  if (line.includes("FIND")) { what = line.split("|")[1]?.trim() ?? line; continue; }
  if (!line.includes('"order":')) continue;
  const { seed, order } = JSON.parse(line.trim()); all += 1;
  const { faults, order: played } = playOrder(order);
  const kind = `${what} -> ${faults[0] ?? "clean"}${played.length === order.length ? "" : " (not all steps played)"}`;
  out.set(kind, [...(out.get(kind) ?? []), seed]);
}
console.log(all, "orders of the log");
for (const [kind, seeds] of out) console.log(seeds.length, kind, seeds.length < 5 ? seeds.join(" ") : "");
