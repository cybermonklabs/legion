export type DesignTone = "bad" | "done" | "muted" | "plain" | "still" | "work";

export const TONE_TEXT: Readonly<Record<DesignTone, string>> = {
  bad: "text-danger",
  done: "text-success",
  muted: "text-ink-muted",
  plain: "text-ink-secondary",
  still: "text-attention-text",
  work: "text-link",
};

export const WORK_LINK = "font-semibold text-link no-underline hover:underline";
