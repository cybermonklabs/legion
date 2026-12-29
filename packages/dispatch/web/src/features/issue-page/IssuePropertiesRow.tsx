import { PaletteScope, Select, SelectItem, SelectPopup, SelectTrigger } from "@legion/design/ui";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import type { Artifact, IssueChild, IssueDetails } from "../../api/types";
import { HeaderLabelChip } from "../../components/list/labels";
import { PriorityEditor } from "../../components/list/priority";
import { StatusGlyph } from "../../components/list/status";
import { statusTone } from "../../components/list/status-glyph";
import { approvalPillClassName } from "../../components/Pill";
import {
  pageSegmentBg,
  pageSegmentProgressBg,
  pageWaitingBg,
  pageWaitingChip,
} from "../../theme/classes";
import {
  focusVisibleRing,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  pageSegmentDoneBg,
} from "../../theme/shell-classes";
import { requestedDocument, useWaitingItems } from "../dashboard/useWaitingItems";
import { ApprovalChip } from "../doc/ApprovalChip";
import { waitingOnHuman } from "../inbox/BlockedOnYou";
import { ApprovalSteps } from "../issue/ApprovalSteps";
import { AssigneeControl } from "../issue/AssigneeControl";
import { gatedStepEntries } from "../issue/gated-steps";
import { UnreachableRouteMarker } from "../issue/RouteReach";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { openIssueStatuses, statusLabel, statusText } from "../project/board-model";
import { PAGE_WORDS } from "./NoTooltips";
import { PullRequestLink } from "./PullRequestLink";
import { authorText, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";
import type { IssueHeaderWrites } from "./useIssueHeaderWrites";
import { useWaitingPress, WaitingPressHold } from "./waiting";

export function IssuePropertiesRow({
  documentArtifact,
  isClosed,
  issue,
  onOpenLabels,
  priorityWrite,
  writes,
}: {
  documentArtifact: Artifact | undefined;
  isClosed: boolean;
  issue: IssueDetails;
  onOpenLabels: () => void;
  priorityWrite: IssuePriorityWrite;
  writes: IssueHeaderWrites;
}): ReactNode {
  const status = writes.pendingStatus ?? issue.status;
  const openAsks = (issue.open_asks ?? []).filter((ask) => ask.state === "open");
  const waiting = useWaitingItems(issue.key, { fullIssue: true, trees: true }).items;
  const requested = waiting.flatMap((item) =>
    item.kind === "approval" ? [requestedDocument(item.ask, issue)] : []
  );
  const knowsWhoseTurn = openAsks.every((ask) => ask.waiting_on !== undefined);
  const agentsTurn = openAsks.length - waitingOnHuman(openAsks).length;
  const entries = gatedStepEntries(issue);
  const stepHoldsPrimaryDocument = entries.some(
    (entry) => entry.document?.id === issue.primary_artifact_id
  );
  const approval = documentArtifact?.approval;

  return (
    <div
      className={`flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1.5 border-b px-3.5 pt-1 pb-2.5 text-sm leading-5 min-[761px]:gap-x-3 min-[761px]:px-7 min-[761px]:pt-0.5 min-[761px]:pb-[7px] ${pageLineBorder} ${pageMutedText}`}
      data-testid="issue-state-actions"
    >
      {}
      <WaitingPressHold />
      {}
      <StatusSelect isClosed={isClosed} onPick={writes.pickStatus} status={status} />
      {}
      <PriorityEditor
        disabled={isClosed}
        issueKey={issue.key}
        variant="header"
        write={priorityWrite}
      />
      <AssigneeControl
        assignee={issue.assignee}
        disabled={isClosed}
        issueKey={issue.key}
        variant="header"
      />
      <PullRequestLink pullRequest={issue.pull_request} />
      <ChildrenProgress childIssues={issue.children ?? []} />
      {waiting.length > 0 ? (
        <WaitingCount count={waiting.length} issueKey={issue.key} />
      ) : agentsTurn > 0 && knowsWhoseTurn ? (
        <span
          className={`inline-flex shrink-0 items-center text-xs leading-[22px] font-semibold ${pageQuietText}`}
          data-testid="issue-whose-turn"
          {...pageChrome}
        >
          {}
          <span>
            {PROPERTY_LABELS.waiting_on_agents} (<span {...authorText}>{agentsTurn}</span>)
          </span>
        </span>
      ) : null}
      {}
      {documentArtifact === undefined || stepHoldsPrimaryDocument ? null : approval === undefined ||
        approval.state === "draft" ? (
        <span className={approvalPillClassName("draft", "compact")} {...pageChrome}>
          {CONTROL_LABELS.not_requested}
        </span>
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

function StatusSelect({
  isClosed,
  onPick,
  status,
}: {
  isClosed: boolean;
  onPick: (status: string) => void;
  status: string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  if (open && isClosed) setOpen(false);
  return (
    <PaletteScope name="page">
      <Select
        onOpenChange={setOpen}
        onValueChange={(picked) => {
          if (picked === null || picked === status) return;
          onPick(picked);
        }}
        open={open}
        readOnly={isClosed}
        value={status}
      >
        <SelectTrigger
          aria-disabled={isClosed || undefined}
          aria-label={PROPERTY_LABELS.status}
          render={
            <button
              className={`relative inline-flex min-h-6 shrink-0 cursor-pointer items-center gap-1 rounded-full px-2 text-xs font-semibold inset-ring inset-ring-current any-pointer-coarse:before:absolute any-pointer-coarse:before:inset-x-0 any-pointer-coarse:before:inset-y-[calc(50%-22px)] refused:cursor-not-allowed ${statusTone(status)}`}
              data-list-form="outline"
              data-list-part="status"
              type="button"
            />
          }
        >
          <StatusGlyph decorative status={status} />
          <span className={isClosed ? "opacity-50" : undefined}>{statusText(status)}</span>
        </SelectTrigger>
        <SelectPopup align="start" aria-label={PROPERTY_LABELS.status}>
          {openIssueStatuses.map((choice) => (
            <SelectItem key={choice} value={choice}>
              {statusLabel(choice)}
            </SelectItem>
          ))}
        </SelectPopup>
      </Select>
    </PaletteScope>
  );
}

function WaitingCount({ count, issueKey }: { count: number; issueKey: string }): ReactNode {
  const press = useWaitingPress(issueKey);
  return (
    <button
      className={`inline-flex shrink-0 items-center gap-1.5 rounded-full border px-2.5 text-xs leading-[22px] font-semibold ${pageWaitingChip} ${focusVisibleRing}`}
      data-testid="issue-whose-turn"
      onClick={press}
      type="button"
      {...pageChrome}
    >
      <span aria-hidden="true" className={`size-2 shrink-0 rounded-full ${pageWaitingBg}`} />
      {}
      <span>
        {PROPERTY_LABELS.waiting_on_you} (<span {...authorText}>{count}</span>)
      </span>
    </button>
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
    <span className="inline-flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1.5 min-[761px]:contents">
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
        <span aria-hidden="true" className="inline-flex w-12 shrink-0 gap-0.5 min-[761px]:w-16">
          {childIssues.length > MOST_SEGMENTS ? (
            <span
              className={`relative block h-2 flex-1 overflow-hidden rounded-sm ${pageSegmentBg}`}
            >
              <span
                className={`absolute inset-y-0 left-0 block ${pageSegmentDoneBg}`}
                style={{ width: `${(100 * done) / childIssues.length}%` }}
              />
            </span>
          ) : (
            childIssues.map((child, index) => (
              <span
                className={`block h-2 flex-1 rounded-sm ${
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
        className={`shrink-0 text-xs leading-5 ${pageMutedText}`}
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
