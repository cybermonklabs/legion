import { kindTakesCompact, wordsWidth } from "@legion/design/compositions";
import { type RefObject, useLayoutEffect, useState } from "react";

import { type HeadPlaces, KIND_WORDS } from "./head-parts";

function wide(element: Element | null | undefined): number {
  return element?.getBoundingClientRect().width ?? 0;
}

function columnGap(element: Element): number {
  return Number.parseFloat(getComputedStyle(element).columnGap) || 0;
}

const OUT_OF_FLOW = new Set(["absolute", "fixed"]);

function besideTheTitle(issue: Element, title: Element): number {
  const others = [...issue.children].filter(
    (part) =>
      !part.contains(title) && wide(part) > 0 && !OUT_OF_FLOW.has(getComputedStyle(part).position)
  );
  return others.reduce((room, part) => room + wide(part) + columnGap(issue), 0);
}

function partsWidth(line: Element): number {
  const parts = [...line.children].map(wide).filter((width) => width > 0);
  return (
    parts.reduce((sum, width) => sum + width, 0) + Math.max(0, parts.length - 1) * columnGap(line)
  );
}

export function widestKind(kind: Element, word: Element): number {
  const words = Object.values(KIND_WORDS).map((one) => wordsWidth(word, one) ?? 0);
  return wide(kind.querySelector("[data-ask-glyph]")) + columnGap(kind) + Math.max(...words);
}

const KEY_ROOM = "INFRA-0000\u00a0";

function stepsTakeCompact(
  band: HTMLElement,
  steps: Element,
  kind: Element,
  word: Element
): boolean {
  const style = getComputedStyle(band);
  const key =
    band.querySelector("[data-ask-issue-key]") ??
    band.querySelector("[data-ask-head-issue] a") ??
    word;
  return kindTakesCompact({
    controls: wide(steps),
    headGap: columnGap(band),
    key:
      (wordsWidth(key, KEY_ROOM) ?? 0) +
      (Number.parseFloat(getComputedStyle(key).paddingRight) || 0),
    kind: widestKind(kind, word),
    outer: band.clientWidth,
    sameLine: true,
    showIssue: true,
    width:
      band.clientWidth -
      (Number.parseFloat(style.paddingLeft) || 0) -
      (Number.parseFloat(style.paddingRight) || 0),
  });
}

function takesCompact(band: HTMLElement, controls: HTMLElement, title?: string): boolean {
  const kind = band.querySelector("[data-ask-kind]");
  const word = kind?.querySelector("[data-ask-kind-word]");
  if (kind == null || word == null) return false;
  const steps = band.querySelector("[data-pane-head-steps]");
  if (steps?.getAttribute("data-pane-head-steps") === "steps") {
    return stepsTakeCompact(band, steps, kind, word);
  }
  const style = getComputedStyle(band);
  const words = document.createRange();
  words.selectNodeContents(word);
  const issue = band.querySelector("[data-ask-head-issue]");
  const key = issue?.querySelector("[data-ask-issue-key]");
  const drawnTitle = issue?.querySelector("[data-card-issue-title]");
  const besideControls =
    issue === null &&
    kind.getBoundingClientRect().top < controls.getBoundingClientRect().bottom &&
    controls.getBoundingClientRect().top < kind.getBoundingClientRect().bottom;
  const beside = [besideControls ? partsWidth(controls) : 0, wide(steps)].filter(
    (width) => width > 0
  );
  return kindTakesCompact({
    controls:
      beside.reduce((sum, width) => sum + width, 0) +
      Math.max(0, beside.length - 1) * columnGap(band),
    headGap: columnGap(band),
    key:
      issue == null || key == null || drawnTitle == null
        ? undefined
        : wide(key) + besideTheTitle(issue, drawnTitle),
    kind:
      wide(kind.querySelector("[data-ask-glyph]")) +
      columnGap(kind) +
      words.getBoundingClientRect().width,
    outer: band.clientWidth,
    sameLine: beside.length > 0,
    showIssue: issue !== null,
    title: drawnTitle == null || !title ? undefined : wordsWidth(drawnTitle, title),
    width:
      band.clientWidth -
      (Number.parseFloat(style.paddingLeft) || 0) -
      (Number.parseFloat(style.paddingRight) || 0),
  });
}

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
    const measure = () => {
      if (line.clientWidth > 0) setCompact(takesCompact(line, controls, title));
    };
    measure();
    const observer =
      typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    for (const part of [
      line,
      controls,
      ...controls.children,
      ...line.querySelectorAll("[data-ask-head-issue] > *"),
      ...line.querySelectorAll("[data-pane-head-steps]"),
    ])
      observer?.observe(part);
    document.fonts?.addEventListener("loadingdone", measure);
    return () => {
      observer?.disconnect();
      document.fonts?.removeEventListener("loadingdone", measure);
    };
  }, [
    assign !== undefined,
    controls,
    dismiss !== undefined,
    issue === undefined,
    issue?.issue?.issueKey,
    kind?.kind,
    mark !== undefined,
    replied,
    snooze?.kind,
    snooze?.kind === "ready" ? snooze.until : null,
    status?.issue,
    status?.record?.word,
    title,
    urgency.priority?.priority.from,
    urgency.priority?.priority.level,
    urgency.word,
  ]);
  return compact;
}
