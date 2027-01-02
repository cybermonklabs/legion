// Keep the grammar and seed fixed so failures have stable rows in the upstream fixture.
export type ConfiguredCase = [pattern: string, flags: string, command: string];

const atoms = [
  "[\\x41-\\x5a]",
  "[\\cA-\\cZ]",
  "[\\0-\\x1f]",
  "[\\t-\\r]",
  "[^\\x00-\\x7f]",
  "[😀-😂]",
  "[\\u2028\\u2029]",
  "[\\n\\r]",
  "[^\\n]",
  "\\f",
  "\\v",
  "[\\f\\v]",
  "\\u00a0",
  "\\ufeff",
  "[a-a]",
  "[\\x7f-\\uffff]",
  "[\\]]",
  "[\\\\]",
  "[\\^a]",
  "[a^]",
  "\\]",
  "[[]",
  "[a-z0-9_]",
  "\\cj",
  "\\c@",
  "a",
  "b",
  "c",
  ".",
  "\\d",
  "\\D",
  "\\s",
  "\\S",
  "\\w",
  "\\W",
  "\\.",
  "\\-",
  "\\0",
  "\\x41",
  "\\u0062",
  "\\cJ",
  "\\t",
  "\\n",
  "\\r",
  "\\b",
  "\\B",
  "^",
  "$",
  "[ab]",
  "[^a]",
  "[a-c]",
  "[\\d]",
  "[-a]",
  "[a-]",
  "[]",
  "[^]",
  "[\\b]",
  "[.]",
  "[\\-a]",
  "[a\\-c]",
  "[\\s\\S]",
  "[^\\s]",
  "[\\cJ]",
  "[\\x41-\\x43]",
  "[\\0]",
  "[😀]",
  "😀",
  "é",
  "\\u2028",
  " ",
  "x",
  "-",
  "{",
  "}",
  "]",
  "\\/",
  "\\$",
  "\\^",
  "\\(",
  "\\[",
  "\\{",
  "\\*",
  "\\a",
  "\\e",
  "\\z",
  "\\Z",
  "\\A",
  "\\G",
  "\\p",
  "\\8",
  "\\9",
  "\\07",
  "\\101",
];
const quantifiers = [
  "*",
  "+",
  "?",
  "*?",
  "+?",
  "??",
  "{2}",
  "{1,}",
  "{0,2}",
  "{2,3}?",
  "{,2}",
  "{1",
];
const groups = ["(?:", "(", "(?=", "(?!", "(?<=", "(?<!"];
const alphabet = [
  "\u2029",
  "\f",
  "\u0085",
  "\u00a0",
  "\ufeff",
  "\u007f",
  "Z",
  "^",
  "]",
  "[",
  "\\",
  "😂",
  "a",
  "b",
  "c",
  "A",
  "1",
  " ",
  "\n",
  "\r",
  "\u2028",
  "-",
  ".",
  "é",
  "😀",
  "x",
  "\t",
  "\v",
  "/",
  "$",
  "\u0000",
];
const flags = ["", "", "", "m", "s", "y", "ms", "g", "my", "sy", "i", "im", "is"];

export function* configuredSample(): Generator<ConfiguredCase> {
  let seed = 1;
  function random(n: number): number {
    seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
    return Math.floor((seed / 2 ** 32) * n);
  }
  function pick(xs: string[]): string {
    const item = xs[random(xs.length)];
    if (item === undefined) throw new Error("Cannot sample an empty list");
    return item;
  }
  function sequence(depth: number): string {
    let pattern = "";
    const length = 1 + random(4);
    for (let i = 0; i < length; i++) {
      const kind = random(10);
      if (kind >= 6 && kind < 8 && depth < 2) {
        pattern += `${pick(groups)}${sequence(depth + 1)})`;
      } else if (kind === 8 || (depth >= 2 && kind >= 6 && kind < 8)) {
        pattern += "|";
      } else {
        pattern += pick(atoms);
      }
      if (random(3) === 0) pattern += pick(quantifiers);
    }
    return pattern;
  }
  for (let i = 0; i < 2048; i++) {
    const pattern = sequence(0);
    const selectedFlags = pick(flags);
    const length = 1 + random(6);
    let command = "";
    for (let j = 0; j < length; j++) command += pick(alphabet);
    yield [pattern, selectedFlags, command];
  }
}
