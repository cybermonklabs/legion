import type { PartWords } from "./page-words-parts";

export const CURRENT_POINT = "location" as const;

export default {
  add: {
    ANSWER_LINES: {
      statement_twice:
        "The statement's words stand twice in its document, so the comment cannot be placed on it.",
    },
    CONTROL_LABELS: {
      edit_title: "Edit title",
      statement_placeholder: "Your comment on the statement…",
    },
  },
  unasked: [],
  answers: [],
} as const satisfies PartWords;
