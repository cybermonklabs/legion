import { type KindParts, watchCompactKind, wordsWidth } from "@legion/design/compositions";
import { type RefObject, useLayoutEffect, useState } from "react";

import { type HeadPlaces, KIND_WORDS } from "./head-parts";

function wide(element: Element | null | undefined): number {
  return element?.getBoundingClientRect().width ?? 0;
}

function columnGap(element: Element): number {
  return Number.parseFloat(getComputedStyle(element).columnGap) || 0;
}

export function widestKind(kind: Element, word: Element): number {
  const words = Object.values(KIND_WORDS).map((one) => wordsWidth(word, one) ?? 0);
  return wide(kind.querySelector("[data-ask-glyph]")) + columnGap(kind) + Math.max(...words);
}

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
  // biome-ignore lint/correctness/useExhaustiveDependencies: each value here that the effect does not read is a trigger: a commit that changes it draws, removes or rewords a part of the head, and the effect reads the parts' widths from the head as that commit left it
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
