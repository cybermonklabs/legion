import type { PartWords } from "./page-words-parts";

export default {
  add: {
    VERIFICATION_WORDS: {
      check_many: "checks",
      check_one: "check",
    },
    STATE_LINES: {
      statements_unreadable: "Could not load the statements.",
      spec_results_unreadable: "Could not load the results.",
    },
    CONTROL_LABELS: {
      in_short_how: "How it gets done",
      in_short_shown: "What you will be shown",
    },
    GAP_LINES: {
      serves_nothing: "This check names no statement it serves.",
    },
    GAP_WORDS: {
      serves_nothing: "No statement",
    },
  },
  unasked: [],
  answers: [],
} as const satisfies PartWords;
