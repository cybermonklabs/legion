import type { ReactNode } from "react";

import { GLYPH_NAMES } from "./page-words";

const ASK_CLOSED = "M3 3 l10 10 M13 3 l-10 10";

const GLYPH_PATHS: Readonly<Record<string, string>> = {
  ask: "M8 1 L15 8 L8 15 L1 8 Z",
  callout: "M2 3 h12 v8 h-5 l-3 4 v-4 h-4 Z",
  check: "M2 8 l4 5 l8 -11",
  "child-issue": "M3 2 v8 a3 3 0 0 0 3 3 h7 M10 10 l3 3 l-3 3",
  comment: "M2 3 h12 v8 h-7 l-5 4 Z",
  /** A component, a part of the software: a box with two pins on top. */
  component: "M2 5 h12 v9 h -12 Z M5 2 v3 M11 2 v3",
  /** A conclusion, what a change found: a seal with two ribbons. */
  conclusion: "M8 1 a5 5 0 1 0 0.01 0 Z M5.5 10 l -1.5 5 l4 -2 l4 2 l -1.5 -5",
  decision: "M8 1 L15 5 v6 L8 15 L1 11 V5 Z",
  document: "M3 1 h7 l3 3 v11 h-10 Z",
  handoff: "M1 8 h10 M8 4 l4 4 l-4 4 M14 2 v12",
  image: "M2 3 h12 v10 h-12 Z M2 11 l4 -4 l3 3 l2 -2 l3 3",
  issue: "M8 1 a7 7 0 1 0 0.01 0 Z",
  message: "M1 4 h14 v8 h-14 Z M1 4 l7 5 l7 -5",
  "plan-role": "M2 2 h12 v12 h-12 Z M8 4.5 a1.5 1.5 0 1 0 0.01 0 Z M5 12 a3 2.5 0 0 1 6 0",
  "plan-task": "M2 2 h12 v12 h-12 Z M5 8 h6",
  reading: "M1 3 h5 l2 2 l2 -2 h5 v10 h-5 l-2 2 l-2 -2 h-5 Z M8 5 v10",
  requirement: "M3 1 h10 v14 l-5 -4 l-5 4 Z",
  result: "M8 2 l2 4 l4 1 l-3 3 l1 4 l-4 -2 l-4 2 l1 -4 l-3 -3 l4 -1 Z",
  "author-agent": "M3 5 h10 v9 h-10 Z M8 5 v-3 M6 9 v1 M10 9 v1",
  "author-person": "M8 1.5 a2.5 2.5 0 1 0 0.01 0 Z M3 15 v-2 a5 4 0 0 1 10 0 v2 Z",
  "author-unknown": "M5 6 a3 3 0 1 1 3 3 v2 M8 13.5 v1",
  "ask-answered": "M2 9 l4 4 l8 -10",
  "ask-open": "M8 2 a6 6 0 1 0 0.01 0 Z M8 6 v3 M8 11.5 v0.5",
  "ask-declined": ASK_CLOSED,
  "ask-document-deleted": ASK_CLOSED,
  "ask-resolved": ASK_CLOSED,
  "ask-retracted": ASK_CLOSED,
  "ask-withdrawn": ASK_CLOSED,
  "check-failed": "M4 4 l8 8 M12 4 l-8 8",
  "check-no-result": "M2 8 h12",
  "check-older": "M8 2 a6 6 0 1 0 0.01 0 Z M8 5 v3 l2 2",
  "check-passed": "M2 9 l4 4 l8 -10",
  "check-retracted": "M3 9 l3 3 l7 -9 M2 14 l12 -12",
  "check-unmarked": "M8 2 a6 6 0 1 0 0.01 0 Z M5 8 h6",
  "check-unreadable": "M2 3 h12 v10 h-12 Z M2 13 l12 -10",
  "decision-change-requested": "M8 1 L15 5 v6 L8 15 L1 11 V5 Z M5 11 l6 -6 M9.5 4.5 l2 2",
  "decision-kept": "M8 1 L15 5 v6 L8 15 L1 11 V5 Z M5 8 l2 2 l4 -4",
  "decision-replaced": "M2 11 h12 M4 4 l8 4 l-8 4 Z",
  "decision-waiting-review": "M1 8 a7 4 0 0 0 14 0 a7 4 0 0 0 -14 0 Z M8 6 v4",
  "statement-no-check": "M3 1 h10 v14 l-5 -4 l-5 4 Z M1 14 l14 -12",
  "statement-met": "M3 1 h10 v14 l-5 -4 l-5 4 Z M5.5 6 l2 2 l3.5 -4",
  "statement-not-met": "M3 1 h10 v14 l-5 -4 l-5 4 Z M6 5 l4 4 M10 5 l-4 4",
  "statement-unknown":
    "M3 1 h10 v14 l-5 -4 l-5 4 Z M6.5 5.6 a1.6 1.6 0 1 1 1.6 1.7 v0.9 M8.1 10.6 v0.7",
};

export function NodeGlyph({ className, token }: { className?: string; token: string }): ReactNode {
  return (
    <svg
      aria-label={GLYPH_NAMES[token]}
      className={className ?? "h-4 w-4 shrink-0"}
      data-glyph={token}
      fill="none"
      role="img"
      stroke="currentColor"
      strokeWidth="1.5"
      viewBox="0 0 16 16"
    >
      <path d={GLYPH_PATHS[token] ?? "M2 8 h12"} />
    </svg>
  );
}
