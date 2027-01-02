import type { PartWords } from "./page-words-parts";

export default {
  add: {
    FILTER_SIGNAL_WORDS: {
      new_replies: "with new replies to you",
    },
  },
  unasked: [],
  answers: [],
} as const satisfies PartWords;
