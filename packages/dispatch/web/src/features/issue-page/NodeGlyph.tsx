import { isSignName, Sign } from "@legion/design/forms";
import type { ReactNode } from "react";

import { STATE_GLYPH_PATHS } from "../../lib/check-state-glyphs";
import { GLYPH_NAMES } from "./page-words";

const ASK_CLOSED = "M3 3 l10 10 M13 3 l-10 10";

const STATE_PATHS: Readonly<Record<string, string>> = {
  "ask-answered": "M2 9 l4 4 l8 -10",
  "ask-open": "M8 2 a6 6 0 1 0 0.01 0 Z M8 6 v3 M8 11.5 v0.5",
  "ask-declined": ASK_CLOSED,
  "ask-document-deleted": ASK_CLOSED,
  "ask-resolved": ASK_CLOSED,
  "ask-retracted": ASK_CLOSED,
  "ask-withdrawn": ASK_CLOSED,
  ...STATE_GLYPH_PATHS,
  "decision-change-requested": "M8 1 L15 5 v6 L8 15 L1 11 V5 Z M5 11 l6 -6 M9.5 4.5 l2 2",
  "decision-kept": "M8 1 L15 5 v6 L8 15 L1 11 V5 Z M5 8 l2 2 l4 -4",
  "decision-replaced": "M2 11 h12 M4 4 l8 4 l-8 4 Z",
  "decision-waiting-review": "M1 8 a7 4 0 0 0 14 0 a7 4 0 0 0 -14 0 Z M8 6 v4",
};

export function NodeGlyph({
  className,
  token,
  unnamed = false,
}: {
  className?: string;
  token: string;
  /** The glyph's meaning is printed beside it, and it gets no name of its own. */
  unnamed?: boolean | undefined;
}): ReactNode {
  const named = token === "ask" ? "question" : token;
  return (
    <Sign
      className={className ?? "h-4 w-4 shrink-0"}
      data-glyph={token}
      name={unnamed ? undefined : GLYPH_NAMES[token]}
      sign={isSignName(named) ? named : { path: STATE_PATHS[token] ?? "M2 8 h12" }}
    />
  );
}
