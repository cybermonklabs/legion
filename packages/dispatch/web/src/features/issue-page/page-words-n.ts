import { freeze } from "./page-structure";
import type { PartWords } from "./page-words-parts";

export const PULL_REQUEST_STATE_WORDS = freeze({
  closed: "Closed",
  merged: "Merged",
  open: "Open",
} as const);

export default {
  add: {},
  unasked: [PULL_REQUEST_STATE_WORDS],
  answers: [],
} as const satisfies PartWords;
