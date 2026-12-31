const CHANGE_VERBS: Readonly<Record<string, true>> = {
  add: true,
  assign: true,
  block: true,
  bump: true,
  change: true,
  claim: true,
  clear: true,
  close: true,
  create: true,
  file: true,
  finish: true,
  give: true,
  hand: true,
  label: true,
  lower: true,
  make: true,
  mark: true,
  move: true,
  prioritise: true,
  prioritize: true,
  put: true,
  raise: true,
  release: true,
  remove: true,
  rename: true,
  reopen: true,
  set: true,
  split: true,
  start: true,
  tag: true,
  unassign: true,
  unblock: true,
};

const OBJECT_POINTERS: Readonly<Record<string, true>> = {
  it: true,
  its: true,
  them: true,
  these: true,
  this: true,
};

const SUBJECT_POINTERS: Readonly<Record<string, true>> = {
  it: true,
  these: true,
  this: true,
};

const DETERMINERS: Readonly<Record<string, true>> = {
  a: true,
  an: true,
  each: true,
  eight: true,
  eleven: true,
  every: true,
  everyone: true,
  everything: true,
  five: true,
  four: true,
  her: true,
  his: true,
  my: true,
  nine: true,
  one: true,
  our: true,
  seven: true,
  six: true,
  ten: true,
  the: true,
  their: true,
  three: true,
  twelve: true,
  two: true,
  your: true,
};

const QUANTIFIERS: Readonly<Record<string, true>> = {
  all: true,
  both: true,
};

const STATES: Readonly<Record<string, true>> = {
  are: true,
  belongs: true,
  blocks: true,
  depends: true,
  "doesn't": true,
  doesnt: true,
  goes: true,
  is: true,
  "isn't": true,
  isnt: true,
  needs: true,
  waits: true,
};

const ISSUE_KEY = /^[a-z][a-z0-9]*-\d+$/u;
const PRIORITY = /^p[0-3]$/u;
const COUNT = /^\d+$/u;

const OPENINGS: readonly (readonly string[])[] = [["please"], ["can", "you"], ["could", "you"]];

function bare(word: string): string {
  return word
    .toLowerCase()
    .replaceAll("’", "'")
    .replace(/^[^\p{L}\p{N}]+|[^\p{L}\p{N}]+$/gu, "");
}

function withoutOpenings(words: readonly string[]): readonly string[] {
  let rest = words;
  for (;;) {
    const opening = OPENINGS.find((parts) => parts.every((part, at) => rest[at] === part));
    if (opening === undefined) return rest;
    rest = rest.slice(opening.length);
  }
}

function objectFollows(words: readonly string[], verb: number): boolean {
  let at = verb + 1;
  while (QUANTIFIERS[words[at] ?? ""] === true) at += 1;
  const object = words[at];
  if (object === undefined) return false;
  if (ISSUE_KEY.test(object) || OBJECT_POINTERS[object] === true) return true;
  const determiner = DETERMINERS[object] === true || COUNT.test(object) || object.endsWith("'s");
  return determiner && words[at + 1] !== undefined;
}

function changeClause(words: readonly string[], from: number): boolean {
  return words.some(
    (word, at) => at >= from && CHANGE_VERBS[word] === true && objectFollows(words, at)
  );
}

function statement(words: readonly string[], subject: number): boolean {
  return (
    (STATES[words[subject] ?? ""] === true && words.length > subject + 1) ||
    changeClause(words, subject)
  );
}

export function readsAsChange(text: string): boolean {
  const words = withoutOpenings(
    text
      .trim()
      .split(/\s+/u)
      .map(bare)
      .filter((word) => word !== "")
  );
  const [first, second] = words;
  if (first === undefined || second === undefined) return false;
  if (first === "open") return (second === "a" || second === "an") && words.length > 2;
  if (first === "blocked" || first === "blocks") return words.some((word) => ISSUE_KEY.test(word));
  if (CHANGE_VERBS[first] === true) return objectFollows(words, 0);
  if (first === "it's") return true;
  if (SUBJECT_POINTERS[first] === true) return statement(words, 1);
  if (PRIORITY.test(first)) {
    return words.some((word) => ISSUE_KEY.test(word) || OBJECT_POINTERS[word] === true);
  }
  let subject = 0;
  while (ISSUE_KEY.test(words[subject] ?? "") || (subject > 0 && words[subject] === "and")) {
    subject += 1;
  }
  return subject > 0 && statement(words, subject);
}
