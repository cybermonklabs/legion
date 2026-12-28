const CHANGE_VERBS: Readonly<Record<string, true>> = {
  add: true,
  assign: true,
  block: true,
  change: true,
  claim: true,
  clear: true,
  close: true,
  create: true,
  file: true,
  finish: true,
  give: true,
  label: true,
  lower: true,
  make: true,
  mark: true,
  move: true,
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

const POINTERS: Readonly<Record<string, true>> = {
  it: true,
  "it's": true,
  these: true,
  this: true,
};

const STATES: Readonly<Record<string, true>> = {
  belongs: true,
  blocks: true,
  depends: true,
  "doesn't": true,
  goes: true,
  is: true,
  "isn't": true,
  needs: true,
  waits: true,
};

const ISSUE_KEY = /^[a-z][a-z0-9]*-\d+$/u;
const PRIORITY = /^p[0-3]$/u;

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

export function readsAsChange(text: string): boolean {
  const words = withoutOpenings(
    text
      .trim()
      .split(/\s+/u)
      .map(bare)
      .filter((word) => word !== "")
  );
  const [verb, next] = words;
  if (verb === undefined || next === undefined) return false;
  if (verb === "open") return (next === "a" || next === "an") && words.length > 2;
  if (verb === "blocked" || verb === "blocks") return words.some((word) => ISSUE_KEY.test(word));
  if (ISSUE_KEY.test(verb)) return STATES[next] === true && words.length > 2;
  return CHANGE_VERBS[verb] === true || POINTERS[verb] === true || PRIORITY.test(verb);
}
