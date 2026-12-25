import { closeSync, openSync, writeSync } from "node:fs";
import { parseScriptArgs } from "./args.ts";

const usage = "usage: bun exhaustive-corpus.ts <out.jsonl> <max length> <alphabet...>";
const { positionals } = parseScriptArgs(usage, { allowPositionals: true });
const [output, maxArgument, ...alphabet] = positionals;
const max = Number(maxArgument);
if (
  !output ||
  !Number.isInteger(max) ||
  max < 1 ||
  alphabet.length === 0 ||
  alphabet.some((character) => [...character].length !== 1) ||
  new Set(alphabet).size !== alphabet.length
) {
  console.error(usage);
  process.exit(2);
}

const file = openSync(output, "w");
let chunk: string[] = [];
let id = 0;
for (let length = 1; length <= max; length++) {
  const digits = new Array<number>(length).fill(0);
  for (;;) {
    const text = digits.map((digit) => alphabet[digit]).join("");
    chunk.push(JSON.stringify({ id: `exh-${id++}`, md: `p ${text} q\n` }));
    if (chunk.length === 10000) {
      writeSync(file, `${chunk.join("\n")}\n`);
      chunk = [];
    }
    let position = length - 1;
    while (position >= 0 && digits[position] === alphabet.length - 1) digits[position--] = 0;
    if (position < 0) break;
    const digit = digits[position];
    if (digit === undefined) throw new Error(`Missing digit at position ${position}`);
    digits[position] = digit + 1;
  }
}
if (chunk.length > 0) writeSync(file, `${chunk.join("\n")}\n`);
closeSync(file);
