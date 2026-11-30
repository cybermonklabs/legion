import type { IssueStatus } from "@legion/contracts/dispatch-tools";
import type { ReactNode } from "react";
import {
  dsStatusDoneText,
  dsStatusIdleText,
  dsStatusMovingText,
  dsStrokePaper,
} from "../../theme/classes";
import { isIssueStatus, statusText } from "../project/board-model";
import { usePrototypeChoice } from "../prototype/prototype-choices";

/** Each set of status icons the prototype carries (`prototype-choices.ts`, `statusIcons`). */
export type StatusIconSet = "glyphs" | "rings" | "track";

/** The colour of a status (the design language's rule 7): yellow while the work moves, green
 *  once it is done, the quiet grey before it starts. */
function statusColour(status: IssueStatus): string {
  if (status === "done") return dsStatusDoneText;
  if (status === "in_progress" || status === "testing" || status === "needs_review") {
    return dsStatusMovingText;
  }
  if (status === "retro") return dsStatusMovingText;
  return dsStatusIdleText;
}

const RING = { cx: 8, cy: 8, fill: "none", r: 6.25, stroke: "currentColor", strokeWidth: 1.5 };
const DASHED = { ...RING, strokeDasharray: "2.45 1.83" };

/** The pie inside a ring: from twelve o'clock, clockwise, `quarters` quarters of it. */
function pie(quarters: 1 | 2 | 3 | 4): ReactNode {
  if (quarters === 4) return <circle cx={8} cy={8} fill="currentColor" r={3.75} />;
  const end = { 1: "11.75 8", 2: "8 11.75", 3: "4.25 8" }[quarters];
  return (
    <path d={`M8 8V4.25A3.75 3.75 0 ${quarters === 3 ? "1" : "0"} 1 ${end}Z`} fill="currentColor" />
  );
}

/** A check on a filled disc: done, in every set. */
function doneMark(): ReactNode {
  return (
    <>
      <circle cx={8} cy={8} fill="currentColor" r={7} />
      <path
        className={dsStrokePaper}
        d="M4.9 8.2l2.1 2.1 4.1-4.6"
        fill="none"
        strokeLinecap="round"
        strokeLinejoin="round"
        strokeWidth={1.6}
      />
    </>
  );
}

/** The rings set, the design's (Linear's convention): a dashed ring before work is taken on, a
 *  ring once it is to do, then a pie that fills a quarter at a time as the work moves. */
function ring(status: IssueStatus): ReactNode {
  switch (status) {
    case "triage":
      return (
        <>
          <circle {...DASHED} />
          <circle cx={8} cy={8} fill="currentColor" r={1.75} />
        </>
      );
    case "icebox":
      return (
        <>
          <circle {...DASHED} />
          <path d="M5 8h6" stroke="currentColor" strokeLinecap="round" strokeWidth={1.5} />
        </>
      );
    case "backlog":
      return <circle {...DASHED} />;
    case "todo":
      return <circle {...RING} />;
    case "in_progress":
      return (
        <>
          <circle {...RING} />
          {pie(1)}
        </>
      );
    case "testing":
      return (
        <>
          <circle {...RING} />
          {pie(2)}
        </>
      );
    case "needs_review":
      return (
        <>
          <circle {...RING} />
          {pie(3)}
        </>
      );
    case "retro":
      return (
        <>
          <circle {...RING} />
          {pie(4)}
        </>
      );
    case "done":
      return doneMark();
  }
}

const LINE = {
  fill: "none",
  stroke: "currentColor",
  strokeLinecap: "round" as const,
  strokeLinejoin: "round" as const,
  strokeWidth: 1.5,
};

/** The glyphs set: one picture of what the status means, so no two need learning apart. */
function glyph(status: IssueStatus): ReactNode {
  switch (status) {
    case "triage":
      // An inbox tray: newly in, not yet sorted.
      return <path {...LINE} d="M2 9.5l1.8-5.5h8.4L14 9.5V13H2zM2 9.5h3.5l1 1.5h3l1-1.5H14" />;
    case "icebox":
      // A snowflake: frozen, set aside.
      return <path {...LINE} d="M8 2v12M2.8 5l10.4 6M2.8 11l10.4-6" />;
    case "backlog":
      // A stack: waiting in the list.
      return <path {...LINE} d="M3 4.5h10M3 8h10M3 11.5h10" />;
    case "todo":
      return <circle {...RING} />;
    case "in_progress":
      // A play mark in a ring: running now.
      return (
        <>
          <circle {...RING} />
          <path d="M6.5 5.4v5.2L10.8 8z" fill="currentColor" />
        </>
      );
    case "testing":
      // A flask: being tested.
      return (
        <path
          {...LINE}
          d="M6 2h4M6.8 2v4L3.2 12.6A1 1 0 0 0 4.1 14h7.8a1 1 0 0 0 .9-1.4L9.2 6V2M5 10h6"
        />
      );
    case "needs_review":
      // An eye: waiting for a reviewer's look.
      return (
        <>
          <path {...LINE} d="M1.8 8S4.2 3.8 8 3.8 14.2 8 14.2 8 11.8 12.2 8 12.2 1.8 8 1.8 8z" />
          <circle cx={8} cy={8} fill="currentColor" r={1.9} />
        </>
      );
    case "retro":
      // A turning-back arrow: looking back on the work.
      return <path {...LINE} d="M3.2 5.2A5.5 5.5 0 1 1 2.6 9M3.2 2.4v2.8H6" />;
    case "done":
      return doneMark();
  }
}

/** The track set: the lifecycle as four steps, each status filling the steps it has reached;
 *  the three statuses before work is taken on draw no step, and say which by their first. */
function track(status: IssueStatus): ReactNode {
  if (status === "done") return doneMark();
  const order: IssueStatus[] = ["todo", "in_progress", "testing", "needs_review", "retro"];
  const reached = order.indexOf(status);
  const dots = [3, 6.33, 9.67, 13].map((cx, index) =>
    reached >= index ? (
      <circle cx={cx} cy={8} fill="currentColor" key={cx} r={1.6} />
    ) : (
      <circle cx={cx} cy={8} fill="none" key={cx} r={1.15} stroke="currentColor" strokeWidth={1} />
    )
  );
  if (status === "triage") {
    return (
      <>
        <path {...LINE} d="M5.9 5.6a2.2 2.2 0 1 1 3.1 2c-.7.3-1 .8-1 1.5V10" />
        <circle cx={8} cy={12.6} fill="currentColor" r={0.95} />
      </>
    );
  }
  if (status === "icebox") {
    return <path {...LINE} d="M8 2.5v11M3.2 5.25l9.6 5.5M3.2 10.75l9.6-5.5" />;
  }
  if (status === "backlog") {
    return <path {...LINE} d="M3 5.5h10M3 10.5h10" />;
  }
  if (status === "retro") {
    return (
      <>
        {dots}
        <path {...LINE} d="M2 12.5h12" />
      </>
    );
  }
  return <>{dots}</>;
}

/**
 * An issue's status as one compact icon with no word beside it (dispatch://INFRA-6758 R2):
 * one icon for each of the nine statuses, no two alike, coloured by the design language's
 * status colours, in the set the reader chose (R3, `prototype-choices.ts`). The status word is
 * its accessible name and its tooltip. Drawn 16 px square, the design's one icon size.
 */
export function StatusIcon({
  className = "",
  set,
  status,
}: {
  className?: string;
  /** A set to draw in place of the reader's choice: the Settings preview of each set. */
  set?: StatusIconSet;
  status: string;
}): ReactNode {
  const [chosen] = usePrototypeChoice("statusIcons");
  const drawn = set ?? chosen;
  const word = statusText(status);
  if (!isIssueStatus(status)) {
    return (
      <span className={`text-xs ${dsStatusIdleText} ${className}`} title={word}>
        {word}
      </span>
    );
  }
  const shape =
    drawn === "glyphs" ? glyph(status) : drawn === "track" ? track(status) : ring(status);
  return (
    <svg
      aria-label={word}
      className={`inline-block size-4 shrink-0 ${statusColour(status)} ${className}`}
      data-status-icon={status}
      data-status-icon-set={drawn}
      data-testid={`status-icon-${drawn}-${status}`}
      role="img"
      viewBox="0 0 16 16"
    >
      <title>{word}</title>
      {shape}
    </svg>
  );
}
