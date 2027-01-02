import { type Paces, played } from "./session-steady/play";
import { knownRound, tooOften } from "./session-steady/rounds";
import { alone, inTurn, sideBySide, textOf } from "./session-steady/setups";

const [shard = "0", shards = "1"] = process.argv.slice(2);
if (![shard, shards].every((text) => /^[0-9]+$/.test(text)) || Number(shard) >= Number(shards))
  throw new Error("usage: [<shard> <shards>]");

const all = [...alone(), ...inTurn(), ...sideBySide()].filter(
  (_setup, index) => index % Number(shards) === Number(shard)
);
const pacesText = (paces: Paces, kinds: readonly (keyof Paces)[]): string =>
  kinds.map((kind) => `${kind} ${paces[kind]}`).join(", ");

const known = new Map<string, number>();
let found = 0;
for (const setup of all) {
  const paces = played(setup);
  const kinds = tooOften(setup, paces);
  if (kinds.length === 0) continue;
  const round = knownRound(setup, paces);
  if (round === undefined) {
    found += 1;
    console.log(`FOUND ${pacesText(paces, kinds)} | ${textOf(setup)}`);
  } else known.set(round.name, (known.get(round.name) ?? 0) + 1);
}
for (const [name, count] of known) console.log(`known, ${count} times: ${name}`);
console.log(`${all.length} plays, ${found} found`);
