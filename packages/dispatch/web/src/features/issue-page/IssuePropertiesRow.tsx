import { type ReactNode, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import type { IssueDetails } from "../../api/types";
import { HeaderLabelChip } from "../../components/list/labels";
import { PriorityEditor } from "../../components/list/priority";
import { StatusGlyph } from "../../components/list/status";
import { pageWaitingChip } from "../../theme/classes";
import {
  focusVisibleRing,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import { HeaderPullRequest } from "../issue/HeaderPullRequest";
import { UnreachableRouteMarker } from "../issue/RouteReach";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { useWhoseTurn } from "../issue/useWhoseTurn";
import { issueStatuses, openIssueStatuses, statusLabel } from "../project/board-model";
import { PAGE_WORDS } from "./NoTooltips";
import { authorText, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";
import type { IssueHeaderWrites } from "./useIssueHeaderWrites";
import { useWaitingPress, WaitingPressHold } from "./waiting";

export function IssuePropertiesRow({
  onRevealCode,
  isClosed,
  issue,
  showPullRequest,
  priorityWrite,
  writes,
}: {
  onRevealCode?: () => void;
  isClosed: boolean;
  issue: IssueDetails;
  showPullRequest: boolean;
  priorityWrite: IssuePriorityWrite;
  writes: IssueHeaderWrites;
}): ReactNode {
  const selectableStatuses = isClosed ? issueStatuses : openIssueStatuses;
  const status = writes.pendingStatus ?? issue.status;
  const { agentsTurn, waitingOnYou } = useWhoseTurn(issue, false, true);

  return (
    <div
      className={`flex min-w-0 flex-wrap items-center gap-3 border-b px-4 py-2 text-sm leading-5 min-[761px]:px-6 ${pageLineBorder} ${pageMutedText}`}
      data-testid="issue-state-actions"
    >
      {}
      <WaitingPressHold />
      {}
      <span className={`ds-control relative inline-flex size-7 items-center justify-center rounded-md focus-within:ring-2 pointer-coarse:size-9 ${focusVisibleRing}`}>
        <StatusGlyph status={status} />
        <select
          aria-label={PROPERTY_LABELS.status}
          className="absolute inset-0 size-full cursor-pointer opacity-0 disabled:cursor-not-allowed"
          disabled={isClosed}
          onChange={(event) => writes.pickStatus(event.target.value)}
          value={status}
        >
          {selectableStatuses.map((choice) => (
            <option key={choice} value={choice}>
              {statusLabel(choice)}
            </option>
          ))}
        </select>
      </span>
      {}
      <PriorityEditor
        disabled={isClosed}
        issueKey={issue.key}
        variant="design"
        write={priorityWrite}
      />
      {showPullRequest ? <HeaderPullRequest issue={issue} onRevealSidebar={onRevealCode} /> : null}
      {waitingOnYou !== null && waitingOnYou > 0 ? (
        <WaitingCount count={waitingOnYou} issueKey={issue.key} />
      ) : agentsTurn > 0 ? (
        <span className={`shrink-0 text-xs font-semibold ${pageQuietText}`} data-testid="issue-whose-turn">
          {PROPERTY_LABELS.waiting_on_agents} · {agentsTurn}
        </span>
      ) : null}
      {writes.drafts.route === (issue.route ?? "") ? (
        <UnreachableRouteMarker issue={issue} showRoute />
      ) : null}
    </div>
  );
}

function WaitingCount({ count, issueKey }: { count: number; issueKey: string }): ReactNode {
  const press = useWaitingPress(issueKey);
  return (
    <button
      className={`ds-control inline-flex h-7 shrink-0 items-center gap-2 rounded-md px-2 text-xs font-semibold hover:underline pointer-coarse:h-9 ${pageWaitingChip} ${focusVisibleRing}`}
      data-testid="issue-whose-turn"
      onClick={press}
      type="button"
      {...pageChrome}
    >
      <span aria-hidden="true" className="size-2 shrink-0 rounded-full bg-current" />
      <span>{PROPERTY_LABELS.waiting_on_you} · <span {...authorText}>{count}</span></span>
    </button>
  );
}


export function HeaderLabels({
  labels,
  onOpenAll,
}: {
  labels: readonly string[];
  onOpenAll: () => void;
}): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  const count = useRef<HTMLButtonElement>(null);
  const key = labels.join("\n");
  const [fit, setFit] = useState<KeyedLabelsFit | null>(null);
  const drawn = fit?.key === key ? fit : null;
  const measuring = drawn === null && typeof ResizeObserver !== "undefined";
  const owed = useRef<string | null>(null);
  const sizes = useRef<ResizeObserver | null>(null);
  const hasLabels = labels.length > 0;
  useLayoutEffect(() => {
    const element = box.current;
    if (!hasLabels || element === null || typeof ResizeObserver === "undefined") return;
    const root = document.documentElement;
    let width = Number.NaN;
    let fitting = 0;
    let rereadingOwed = false;
    let frameRereading = false;
    let frameFit: KeyedLabelsFit | null = null;
    let frameEnds: readonly number[] = [];
    let frameCountPlace: CountPlace | undefined;
    const clearFrameFit = () => {
      frameFit = null;
      frameEnds = [];
      frameCountPlace = undefined;
      frameRereading = false;
    };
    const drawFit = (next: KeyedLabelsFit) => {
      frameFit = next;
      flushSync(() => setFit(next));
    };
    const observer = new ResizeObserver((entries) => {
      const reading = owed.current;
      if (reading === null) {
        if (frameFit === null) {
          const now = element.getBoundingClientRect().width;
          if (now === width) return;
          width = now;
          setFit(null);
          return;
        }
        const entry = entries.find((entry) => entry.target === element);
        if (entry === undefined) return;
        const now = entry.borderBoxSize[0]?.inlineSize ?? entry.contentRect.width;
        width = now;
        let shown = within(frameEnds, now);
        if (frameRereading) {
          while (shown < frameFit.shown) {
            drawFit({ ...frameFit, shown });
            width = measured("check", () => element.getBoundingClientRect().width);
            shown = within(frameEnds, width);
          }
          return;
        }
        const countStays =
          frameCountPlace === undefined ||
          measured("check", () => {
            const counter = count.current?.getBoundingClientRect();
            return (
              counter !== undefined &&
              countPlaceOf(element.getBoundingClientRect(), counter) === frameCountPlace
            );
          });
        if (shown >= frameFit.shown && countStays) return;
        rereadingOwed = true;
        frameFit = null;
        flushSync(() => setFit(null));
        return;
      }
      owed.current = null;
      frameRereading = rereadingOwed;
      rereadingOwed = false;
      observer.unobserve(root);
      const read = measured("reading", () => fitOf(element, count.current));
      width = read.width;
      frameEnds = read.ends;
      frameCountPlace = read.countPlace;
      cancelAnimationFrame(fitting);
      fitting = requestAnimationFrame(clearFrameFit);
      drawFit({ ...read.fit, key: reading });
      observer.unobserve(element);
      observer.observe(element);
    });
    sizes.current = observer;
    observer.observe(element);
    const fonts = "fonts" in document ? document.fonts : undefined;
    const readAgain = () => setFit(null);
    fonts?.addEventListener("loadingdone", readAgain);
    return () => {
      sizes.current = null;
      cancelAnimationFrame(fitting);
      observer.disconnect();
      fonts?.removeEventListener("loadingdone", readAgain);
    };
  }, [hasLabels]);
  useLayoutEffect(() => {
    const observer = sizes.current;
    if (drawn !== null || observer === null) return;
    owed.current = key;
    observer.observe(document.documentElement);
  });
  if (labels.length === 0) return null;
  const left = labels.length - (drawn?.shown ?? 0);
  return (
    <>
      {}
      <div
        className={`flex h-[20px] min-w-0 flex-[1_1_0] flex-wrap gap-1.5 overflow-hidden ${measuring ? "invisible" : ""}`}
        data-testid="issue-header-labels"
        ref={box}
        style={drawn?.boxMinWidth === undefined ? undefined : { minWidth: drawn.boxMinWidth }}
      >
        <span aria-hidden="true" className="-mr-1.5 h-[20px] w-0 shrink-0" />
        {labels.slice(0, drawn?.shown ?? labels.length).map((label) => (
          <HeaderLabelChip key={label} label={label} words={PAGE_WORDS} />
        ))}
      </div>
      {left === 0 ? null : (
        <button
          className={`inline-flex min-h-6 shrink-0 items-center text-xs leading-5 font-semibold tabular-nums underline underline-offset-[3px] ${pageInkText} ${focusVisibleRing} ${measuring ? "invisible" : ""}`}
          data-testid="issue-labels-left"
          onClick={onOpenAll}
          ref={count}
          style={drawn?.countWidth === undefined ? undefined : { minWidth: drawn.countWidth }}
          type="button"
          {...pageChrome}
        >
          {}
          <span>
            +<span {...authorText}>{left}</span>{" "}
            {left === 1 ? CONTROL_LABELS.labels_left_one : CONTROL_LABELS.labels_left_many}
          </span>
        </button>
      )}
    </>
  );
}

interface LabelsFit {
  readonly boxMinWidth?: string;
  readonly countWidth?: number;
  readonly shown: number;
}

type KeyedLabelsFit = LabelsFit & { readonly key: string };

export const LABELS_MEASURE = "issue-header-labels";

const FIT_SLACK = 0.001;

function missesFirstLine(chip: DOMRect, outer: DOMRect): boolean {
  return chip.top > outer.top + 0.5 || chip.right > outer.right + FIT_SLACK;
}

function within(ends: readonly number[], room: number): number {
  const over = ends.findIndex((end) => end > room + FIT_SLACK);
  return over === -1 ? ends.length : over;
}

function measured<T>(detail: "reading" | "check", read: () => T): T {
  const start = `${LABELS_MEASURE}:start`;
  performance.mark(start);
  try {
    return read();
  } finally {
    performance.measure(LABELS_MEASURE, { start, detail });
    performance.clearMarks(start);
  }
}

type CountPlace = "beside" | "under";

function countPlaceOf(box: DOMRect, count: DOMRect): CountPlace {
  return count.top < box.bottom ? "beside" : "under";
}

function fitOf(
  box: HTMLElement,
  count: HTMLElement | null
): {
  readonly fit: LabelsFit;
  readonly width: number;
  readonly ends: readonly number[];
  readonly countPlace?: CountPlace;
} {
  const outer = box.getBoundingClientRect();
  const chips = Array.from(box.querySelectorAll<HTMLElement>("[data-header-label]"), (chip) =>
    chip.getBoundingClientRect()
  );
  const counter = count?.getBoundingClientRect();
  const gap = pixels(getComputedStyle(box).columnGap);
  const width = outer.width;
  const ends: number[] = [];
  let top = 0;
  let start = 0;
  let from = 0;
  for (const chip of chips) {
    const last = ends.at(-1);
    if (last === undefined || Math.abs(chip.top - top) >= 0.5) {
      top = chip.top;
      start = chip.left;
      from = last === undefined ? 0 : last + gap;
    }
    ends.push(from + chip.right - start);
  }
  if (counter === undefined) return { fit: { shown: chips.length }, width, ends };
  const beside = countPlaceOf(outer, counter) === "beside";
  const line = box.parentElement;
  if (within(ends, beside ? counter.right - outer.left : width) === ends.length) {
    return { fit: { shown: chips.length }, width, ends };
  }
  const wrapped = chips.findIndex((chip) => missesFirstLine(chip, outer));
  let shown = wrapped === -1 ? chips.length : wrapped;
  let boxMinWidth: string | undefined;
  let countPlace: CountPlace = beside ? "beside" : "under";
  if (shown === 0 && !beside && line !== null) {
    const least = Math.ceil(ends[0] ?? 0);
    const style = getComputedStyle(line);
    const across =
      line.getBoundingClientRect().width -
      pixels(style.paddingLeft) -
      pixels(style.paddingRight) -
      pixels(style.borderLeftWidth) -
      pixels(style.borderRightWidth);
    const after = pixels(style.columnGap) + counter.width;
    const movedBeside = Math.min(least, across) + after <= across + FIT_SLACK;
    const room = movedBeside ? across - after : across;
    countPlace = movedBeside ? "beside" : "under";
    shown = within(ends, room);
    boxMinWidth = `min(${least}px, 100%)`;
  }
  return {
    fit: { boxMinWidth, countWidth: counter.width, shown },
    width,
    ends,
    countPlace: shown === chips.length ? undefined : countPlace,
  };
}

function pixels(value: string): number {
  const read = Number.parseFloat(value);
  return Number.isFinite(read) ? read : 0;
}
