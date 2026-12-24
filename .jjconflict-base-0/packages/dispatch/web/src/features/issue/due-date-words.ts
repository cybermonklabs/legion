export const DUE_DATE_REFUSAL_WORDS = Object.freeze({
  input: "Dispatch takes a due date only as a day of the calendar.",
} as const);

export type DueDateRefusalWords = keyof typeof DUE_DATE_REFUSAL_WORDS;
