import { type KindParts, watchCompactKind } from "@legion/design/compositions";
import { type RefObject, useLayoutEffect, useState } from "react";

import type { HeadPlaces } from "./head-parts";

const ASK_KIND_PARTS: KindParts = {
  glyph: "[data-ask-glyph]",
  issue: "[data-ask-head-issue]",
  key: "[data-ask-issue-key]",
  kind: "[data-ask-kind]",
  word: "[data-ask-kind-word]",
};

export function useCompactKind(
  band: RefObject<HTMLElement | null>,
  controls: HTMLElement | null,
  { actions, issue, kind, mark, replied, status, urgency }: HeadPlaces
): boolean {
  const [compact, setCompact] = useState(false);
  const title = issue?.issue?.title;
  const { assign, dismiss, snooze } = actions;
  useLayoutEffect(() => {
    const line = band.current;
    if (line === null || controls === null) return;
    return watchCompactKind(line, controls, ASK_KIND_PARTS, title, setCompact);
  }, [
    assign !== undefined,
    controls,
    dismiss !== undefined,
    issue === undefined,
    issue?.issue?.issueKey,
    kind?.kind,
    mark !== undefined,
    replied,
    snooze === undefined,
    snooze?.until,
    status?.issue,
    status?.record?.word,
    title,
    urgency.priority?.priority.from,
    urgency.priority?.priority.level,
    urgency.word,
  ]);
  return compact;
}
