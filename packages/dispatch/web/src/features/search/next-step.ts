import { readsAsChange } from "../going/plan-card/change-words";

export type NextStep = "ask" | "do" | "search";

const QUESTION_WORDS: Readonly<Record<string, true>> = {
  are: true,
  can: true,
  could: true,
  did: true,
  do: true,
  does: true,
  has: true,
  have: true,
  how: true,
  "how's": true,
  is: true,
  should: true,
  was: true,
  were: true,
  what: true,
  "what's": true,
  when: true,
  where: true,
  "where's": true,
  which: true,
  who: true,
  "who's": true,
  whom: true,
  whose: true,
  why: true,
  will: true,
  would: true,
};

const REQUESTS: readonly (readonly string[])[] = [
  ["chart"],
  ["compare"],
  ["count"],
  ["describe"],
  ["explain"],
  ["give", "me"],
  ["graph"],
  ["list"],
  ["plot"],
  ["show"],
  ["summarise"],
  ["summarize"],
  ["table", "of"],
  ["tell", "me"],
];

function plainWords(text: string): readonly string[] {
  return text
    .trim()
    .toLowerCase()
    .replaceAll("’", "'")
    .split(/\s+/u)
    .map((word) => word.replace(/^[^\p{L}\p{N}]+|[^\p{L}\p{N}']+$/gu, ""))
    .filter((word) => word !== "");
}

export function nextStep(text: string, keyOrTitle: boolean): NextStep {
  if (keyOrTitle) return "search";
  const words = plainWords(text);
  if (words.length === 0) return "search";
  if (REQUESTS.some((opening) => opening.every((word, at) => words[at] === word))) return "ask";
  if (readsAsChange(text)) return "do";
  if (text.includes("?")) return "ask";
  return words.length > 1 && QUESTION_WORDS[words[0] ?? ""] === true ? "ask" : "search";
}
