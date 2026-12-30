// differ.ts RIGHT FAULTY MODE FROM COUNT : the same random orders on both packages, up to the first step whose stores or answers differ
const [right, faulty, mode, from, count] = process.argv.slice(2) as [string, string, string, string, string];
const M = "test/native/session-mail";
const { choose, opening, random } = await import(`${right}/${M}/service-order-events.ts`);
const { Order } = await import(`${right}/${M}/service-order-play.ts`);
const { Order: Faulty } = await import(`${faulty}/${M}/service-order-play.ts`);
const plain = (value: unknown) =>
  JSON.stringify(value, (_, item) =>
    typeof item === "bigint"
      ? `${item}n`
      : item instanceof Map
        ? [...item]
        : item instanceof Uint8Array
          ? new TextDecoder().decode(item)
          : item
  );
const answersOf = (order: InstanceType<typeof Order>) =>
  order.callers.map(({ program }: { program: { answers(): { body: Uint8Array }[] } }) =>
    program.answers().at(-1)?.body
  );
let said = "";
let played = 0;
for (let seed = Number(from); seed < Number(from) + Number(count) && said === ""; seed += 1) {
  played += 1;
  const pick = random(seed);
  const [a, b] = [new Order(mode), new Faulty(mode)];
  let last: unknown;
  for (let index = 0; index < 48 && said === ""; index += 1) {
    const state = { mode, programs: a.callers.length, behind: a.behind, checkpoints: [...a.checkpoints.keys()], last };
    const event = opening[index] ?? choose(state, pick, index + 2);
    last = event;
    await a.step(event);
    const { findings } = await b.step(event);
    const isStore = plain(a.moment) !== plain(b.moment);
    if (isStore || plain(answersOf(a)) !== plain(answersOf(b)))
      said = `${isStore ? "stores" : "answer"} differ at seed ${seed} step ${index + 1} after ${event.kind}${findings.length > 0 ? `, and the judge says ${findings[0].check}` : ""}`;
  }
}
console.log(said === "" ? `never differs in ${played}` : said);
