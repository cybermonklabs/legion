import type { Artifact, IssueChild, IssueDetails } from "@legion/contracts";
import { MD_CLEARANCE_FOR_28, PaletteScope, TextButton } from "@legion/design/ui";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { HeaderLabelChip } from "../../components/list/labels";
import { pageSegmentBg, pageSegmentProgressBg } from "../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageSegmentDoneBg,
} from "../../theme/shell-classes";
import { requestedDocument, useWaitingItems } from "../dashboard/useWaitingItems";
import { ApprovalChip, ApprovalText, approvalRequested } from "../doc/ApprovalChip";
import { ApprovalSteps } from "../issue/ApprovalSteps";
import { AssigneeControl } from "../issue/AssigneeControl";
import { gatedStepEntries } from "../issue/gated-steps";
import { UnreachableRouteMarker } from "../issue/RouteReach";
import { PAGE_WORDS } from "./NoTooltips";
import { authorText, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import type { IssueHeaderWrites } from "./useIssueHeaderWrites";

export function IssuePropertiesRow({
  documentArtifact,
  children: lead,
  isClosed,
  issue,
  onOpenLabels,
  writes,
}: {
  documentArtifact: Artifact | undefined;
  isClosed: boolean;
  issue: IssueDetails;
  children: ReactNode;
  onOpenLabels: () => void;
  writes: IssueHeaderWrites;
}): ReactNode {
  const waiting = useWaitingItems(issue.key, { trees: true }).items;
  const requested = waiting.flatMap((item) =>
    item.kind === "approval" ? [requestedDocument(item.ask, issue)] : []
  );
  const entries = gatedStepEntries(issue);
  const stepHoldsPrimaryDocument = entries.some(
    (entry) => entry.document?.id === issue.primary_artifact_id
  );

  return (
    <div
      className={`flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 border-b px-3 py-1 text-sm any-pointer-coarse:gap-y-2 min-[761px]:gap-x-3 min-[761px]:px-6 ${MD_CLEARANCE_FOR_28} md:any-pointer-coarse:pt-2 md:any-pointer-coarse:pb-4 ${pageLineBorder} ${pageMutedText}`}
      data-testid="issue-state-actions"
    >
      {lead}
      <AssigneeControl
        assignee={issue.assignee}
        disabled={isClosed}
        issueKey={issue.key}
        variant="header"
      />
      <ChildrenProgress childIssues={issue.children ?? []} />
      {}
      {documentArtifact === undefined || stepHoldsPrimaryDocument ? null : !approvalRequested(
          documentArtifact.approval
        ) ? (
        <ApprovalText size="page" wrap />
      ) : (
        <ApprovalChip
          artifact={documentArtifact}
          keepActionsTogether
          layout="contents"
          showActions={requested.includes(documentArtifact.id)}
          size="compact"
          variant="header"
        />
      )}
      {entries.length === 0 ? null : (
        <ApprovalSteps
          actionsOn={requested}
          entries={entries}
          layout="contents"
          primaryArtifactId={issue.primary_artifact_id}
          reasons={false}
          size="compact"
        />
      )}
      {}
      {writes.drafts.route === (issue.route ?? "") ? (
        <UnreachableRouteMarker issue={issue} showRoute />
      ) : null}
      <HeaderLabels labels={issue.labels ?? []} onOpenAll={onOpenLabels} />
    </div>
  );
}

const MOST_SEGMENTS = 12;

function ChildrenProgress({ childIssues }: { childIssues: readonly IssueChild[] }): ReactNode {
  if (childIssues.length === 0) return null;
  const done = childIssues.filter((child) => child.status === "done").length;
  const subtree = childIssues.reduce(
    (sum, child) => ({
      done: sum.done + child.subtree_done,
      total: sum.total + child.subtree_total,
    }),
    { done: 0, total: 0 }
  );
  const moving = childIssues.filter(
    (child) =>
      child.status === "in_progress" ||
      child.status === "testing" ||
      child.status === "needs_review"
  ).length;
  const childrenName = [
    done,
    CONTROL_LABELS.count_of,
    childIssues.length,
    CONTROL_LABELS.children.toLowerCase(),
    CONTROL_LABELS.count_done,
  ].join(" ");
  const subtreeName = [
    subtree.done,
    CONTROL_LABELS.count_of,
    subtree.total,
    CONTROL_LABELS.count_of,
    CONTROL_LABELS.whole_tree.toLowerCase(),
    CONTROL_LABELS.count_done,
  ].join(" ");
  return (
    <span className="inline-flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 min-[761px]:contents any-pointer-coarse:-my-1">
      {}
      <span
        aria-label={childrenName}
        className={`inline-flex shrink-0 items-center gap-2 font-medium ${pageInkText}`}
        data-testid="issue-progress-children"
        role="img"
        {...pageChrome}
      >
        <span>
          {CONTROL_LABELS.children} <span {...authorText}>{done}</span> {CONTROL_LABELS.count_of}{" "}
          <span {...authorText}>{childIssues.length}</span>
        </span>
        <span aria-hidden="true" className="inline-flex w-12 shrink-0 gap-px min-[761px]:w-16">
          {childIssues.length > MOST_SEGMENTS ? (
            <span
              className={`relative block h-2 flex-1 overflow-hidden rounded-full ${pageSegmentBg}`}
            >
              <span
                className={`absolute inset-y-0 left-0 block ${pageSegmentDoneBg}`}
                style={{ width: `${(100 * done) / childIssues.length}%` }}
              />
            </span>
          ) : (
            childIssues.map((child, index) => (
              <span
                className={`block h-2 flex-1 rounded-full ${
                  index < done
                    ? pageSegmentDoneBg
                    : index < done + moving
                      ? pageSegmentProgressBg
                      : pageSegmentBg
                }`}
                key={child.key}
              />
            ))
          )}
        </span>
      </span>
      <span
        aria-label={subtreeName}
        className={`shrink-0 text-xs ${pageMutedText}`}
        data-testid="issue-progress-subtree"
        role="img"
        {...pageChrome}
      >
        {CONTROL_LABELS.whole_tree} <span {...authorText}>{subtree.done}</span>{" "}
        {CONTROL_LABELS.count_of} <span {...authorText}>{subtree.total}</span>
      </span>
    </span>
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
  const count = useRef<HTMLSpanElement>(null);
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
    // A render here would observe the root inside the observer's delivery, and the browser
    // defers that with a loop error, so this adds by hand the classes the reset will draw.
    const readAgain = () => {
      element.classList.add("opacity-0", "pointer-events-none");
      count.current?.classList.add("opacity-0", "pointer-events-none");
      setFit(null);
    };
    const observer = new ResizeObserver((entries) => {
      const reading = owed.current;
      if (reading === null) {
        if (frameFit === null) {
          const now = element.getBoundingClientRect().width;
          if (now === width) return;
          width = now;
          readAgain();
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
        readAgain();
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
        className={`flex h-5 min-w-0 flex-[1_1_0] flex-wrap gap-1 overflow-hidden ${measuring ? "opacity-0 pointer-events-none" : ""}`}
        data-testid="issue-header-labels"
        ref={box}
        style={drawn?.boxMinWidth === undefined ? undefined : { minWidth: drawn.boxMinWidth }}
      >
        <span aria-hidden="true" className="-mr-1 h-5 w-0 shrink-0" />
        {labels.slice(0, drawn?.shown ?? labels.length).map((label) => (
          <HeaderLabelChip key={label} label={label} words={PAGE_WORDS} />
        ))}
      </div>
      {left === 0 ? null : (
        <span
          className={`inline-flex min-h-6 shrink-0 text-xs font-semibold tabular-nums any-pointer-coarse:my-2 md:any-pointer-coarse:my-1 ${pageInkText} ${measuring ? "opacity-0 pointer-events-none" : ""}`}
          data-testid="issue-labels-left"
          ref={count}
          style={drawn?.countWidth === undefined ? undefined : { minWidth: drawn.countWidth }}
        >
          <PaletteScope name="page">
            <TextButton onClick={onOpenAll} tone="inherit" wrap {...pageChrome}>
              {}
              <span className="underline underline-offset-[3px]">
                +<span {...authorText}>{left}</span>{" "}
                {left === 1 ? CONTROL_LABELS.labels_left_one : CONTROL_LABELS.labels_left_many}
              </span>
            </TextButton>
          </PaletteScope>
        </span>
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
