const [root, out, plant = ""] = Bun.argv.slice(2) as [string, string, string?];
const { ListLibrary } = await import(`${root}/list-order-library`);
const { drawOrder } = await import(`${root}/list-order-search`);
const proto = ListLibrary.prototype as any;
const cut: Record<string, (news: any) => any> = {
  "gone elsewhere is silent": (news) => ({ ...news, takenOff: news.takenOff.filter((one: any) => one.reason !== "changed_elsewhere") }),
  "back is silent, no answers": (news) => ({ ...news, takenOn: [], answered: [] }),
  "mark and list are dropped": ({ listWasAsked, list, ...news }) => (news.takenOn.length > 0 || listWasAsked ? news : { ...news, ...(list ? { list } : {}) }),
};
if (plant !== "") {
  const old = Object.getOwnPropertyDescriptor(proto, "saves")!.get!;
  const known = new WeakMap<object, object>();
  Object.defineProperty(proto, "saves", { get() {
    return old.call(this).map((entry: any) => {
      if (!known.has(entry)) known.set(entry, { ...entry, news: cut[plant]!(entry.news) });
      return known.get(entry);
    });
  } });
}
const lines: string[] = [];
for (const [seed, count, steps] of [[1, 1000, 40], [50_000, 700, 80], [70_000, 300, 160]] as const)
  for (let at = seed; at < seed + count; at += 1) {
    const { order, faults } = drawOrder(at, steps);
    lines.push(JSON.stringify([at, steps, order, faults]));
  }
await Bun.write(out, `${lines.join("\n")}\n`);
const kinds = new Set(lines.flatMap((line) => JSON.parse(line)[3]));
console.log(plant || "nothing planted", lines.length, "seeds,", lines.filter((line) => !line.endsWith("[]]")).length, "with a fault,", kinds.size, "statements");
