const { playOrder } = await import(`${Bun.argv[2]}/test/native/list-order-search`);
const text = await Bun.file(Bun.argv[3]!).text();
for (const [, seed, order] of text.matchAll(/^\s+\[(\d+)\] (.+)$/gm)) {
  const steps = order!.trim().split(" > "); const { order: played, faults } = playOrder(steps);
  console.log(seed, `${played.length} of ${steps.length} steps`, faults[0] ?? "clean");
}
