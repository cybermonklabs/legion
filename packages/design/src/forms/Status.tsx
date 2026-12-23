import type { ReactNode } from "react";
import type { StatusDomain, StatusValue } from "./types";

export const STATUS_DOMAINS = [
  "issue",
  "check",
  "ask",
  "pull-request",
  "agent",
  "approval",
] as const satisfies readonly StatusDomain[];

interface StatusMark {
  readonly word: string;
  readonly tone: string;
  readonly shape: ReactNode;
}

const RING = <circle cx="8" cy="8" r="6.25" />;
const DASHED_RING = <circle cx="8" cy="8" r="6.25" strokeDasharray="2.45 1.83" />;

// The issue rings advance by one quarter at each stage, then use a check on a filled disc.
const MARKS: Readonly<Record<StatusDomain, Readonly<Record<string, StatusMark>>>> = {
  issue: {
    triage: {
      word: "Triage",
      tone: "text-issue-ring-idle",
      shape: (
        <>
          {DASHED_RING}
          <circle cx="8" cy="8" r="1.75" fill="currentColor" stroke="none" />
        </>
      ),
    },
    icebox: {
      word: "Icebox",
      tone: "text-issue-ring-idle",
      shape: (
        <>
          {DASHED_RING}
          <path d="M5 8h6" />
        </>
      ),
    },
    backlog: { word: "Backlog", tone: "text-issue-ring-idle", shape: DASHED_RING },
    todo: { word: "Todo", tone: "text-issue-ring-idle", shape: RING },
    in_progress: {
      word: "In progress",
      tone: "text-issue-ring-active",
      shape: (
        <>
          {RING}
          <path d="M8 8V4.25A3.75 3.75 0 0 1 11.75 8Z" fill="currentColor" stroke="none" />
        </>
      ),
    },
    testing: {
      word: "Testing",
      tone: "text-issue-ring-active",
      shape: (
        <>
          {RING}
          <path d="M8 8V4.25A3.75 3.75 0 0 1 8 11.75Z" fill="currentColor" stroke="none" />
        </>
      ),
    },
    needs_review: {
      word: "Needs review",
      tone: "text-issue-ring-active",
      shape: (
        <>
          {RING}
          <path d="M8 8V4.25A3.75 3.75 0 1 1 4.25 8Z" fill="currentColor" stroke="none" />
        </>
      ),
    },
    retro: {
      word: "Retro",
      tone: "text-issue-ring-active",
      shape: (
        <>
          {RING}
          <circle cx="8" cy="8" r="3.75" fill="currentColor" stroke="none" />
        </>
      ),
    },
    done: {
      word: "Done",
      tone: "text-issue-ring-done",
      shape: (
        <>
          <circle cx="8" cy="8" r="7" fill="currentColor" stroke="none" />
          <path
            className="stroke-issue-ring-check"
            d="M4.9 8.2l2.1 2.1 4.1-4.6"
            strokeWidth="1.6"
          />
        </>
      ),
    },
  },
  check: {
    passed: { word: "Passed", tone: "text-success", shape: <path d="m3 8 3.5 3.5L13 4" /> },
    failed: { word: "Failed", tone: "text-danger", shape: <path d="m4 4 8 8M12 4l-8 8" /> },
    "no-result": {
      word: "No result",
      tone: "text-text-muted",
      shape: <circle cx="8" cy="8" r="5.5" />,
    },
    older: {
      word: "Out of date",
      tone: "text-progress",
      shape: <path d="M3.5 4.5A5.5 5.5 0 1 1 2.5 8M2 2v3.5h3.5M8 4.5V8l2.5 1.5" />,
    },
    retracted: {
      word: "Retracted",
      tone: "text-text-muted",
      shape: (
        <>
          <circle cx="8" cy="8" r="5.5" />
          <path d="m4 12 8-8" />
        </>
      ),
    },
    unmarked: {
      word: "Cannot tell",
      tone: "text-attention",
      shape: (
        <>
          <circle cx="8" cy="8" r="5.5" />
          <path d="M6.5 6a1.5 1.5 0 0 1 3 0c0 1-1.5 1-1.5 2.5M8 10.5v.1" />
        </>
      ),
    },
    unreadable: {
      word: "Could not read",
      tone: "text-danger",
      shape: <path d="m8 2 6 11H2L8 2ZM8 6v3M8 11v.1" />,
    },
  },
  agent: {
    running: {
      word: "Running",
      tone: "text-progress",
      shape: (
        <>
          <circle cx="8" cy="8" r="6" fill="currentColor" stroke="none" />
          <circle cx="8" cy="8" r="3.5" stroke="var(--color-bg)" />
        </>
      ),
    },
    not_running: {
      word: "Not running",
      tone: "text-text-muted",
      shape: <circle cx="8" cy="8" r="5.5" />,
    },
    unresponsive: {
      word: "Unresponsive",
      tone: "text-danger",
      shape: <path d="m8 2 6 11H2L8 2ZM8 6v3M8 11v.1" />,
    },
    unknown: {
      word: "Running state unknown",
      tone: "text-text-muted",
      shape: (
        <>
          <rect x="2.5" y="2.5" width="11" height="11" rx="1" strokeDasharray="2 2" />
          <path d="M6.5 6a1.5 1.5 0 0 1 3 0c0 1-1.5 1-1.5 2.5M8 10.5v.1" />
        </>
      ),
    },
  },
  "pull-request": {
    open: {
      word: "Open",
      tone: "text-accent",
      shape: (
        <>
          <circle cx="4" cy="3" r="1.5" />
          <circle cx="4" cy="13" r="1.5" />
          <circle cx="12" cy="13" r="1.5" />
          <path d="M4 4.5v7M12 11.5V6a3 3 0 0 0-3-3H8m2-2L8 3l2 2" />
        </>
      ),
    },
    draft: {
      word: "Draft",
      tone: "text-text-muted",
      shape: (
        <>
          <circle cx="4" cy="3" r="1.5" />
          <circle cx="4" cy="13" r="1.5" />
          <circle cx="12" cy="13" r="1.5" />
          <path d="M4 4.5v7M12 11.5V6a3 3 0 0 0-3-3H8" strokeDasharray="1 2" />
        </>
      ),
    },
    merged: {
      word: "Merged",
      tone: "text-merged",
      shape: (
        <>
          <circle cx="4" cy="3" r="1.5" />
          <circle cx="4" cy="13" r="1.5" />
          <circle cx="12" cy="13" r="1.5" />
          <path d="M4 4.5v7M12 11.5V10a3 3 0 0 0-3-3H7a3 3 0 0 1-3-3" />
        </>
      ),
    },
    closed: {
      word: "Closed",
      tone: "text-danger",
      shape: (
        <>
          <circle cx="4" cy="3" r="1.5" />
          <circle cx="4" cy="13" r="1.5" />
          <path d="M4 4.5v7m5-9 4 4m0-4-4 4M9 10l4 3" />
        </>
      ),
    },
  },
  ask: {
    open: {
      word: "Open",
      tone: "text-attention",
      shape: (
        <>
          <path d="M12 11a5.5 5.5 0 1 0-8 1l-1 2 4-1" />
          <circle cx="8" cy="7.5" r="1.5" fill="currentColor" stroke="none" />
        </>
      ),
    },
    answered: {
      word: "Answered",
      tone: "text-success",
      shape: <path d="m1.5 8 3 3L10 5m-3 5 1 1 6-6" />,
    },
    resolved: {
      word: "Resolved",
      tone: "text-success",
      shape: (
        <>
          <path
            d="m8 1.5 2 1.3 2.4.3.5 2.4L14.5 8l-1.6 2.5-.5 2.4-2.4.3L8 14.5l-2-1.3-2.4-.3-.5-2.4L1.5 8l1.6-2.5.5-2.4L6 2.8Z"
            fill="currentColor"
            stroke="none"
          />
          <path d="m5 8 2 2 4-4" stroke="var(--color-bg)" />
        </>
      ),
    },
    retracted: {
      word: "Retracted",
      tone: "text-text-muted",
      shape: (
        <>
          <circle cx="8" cy="8" r="5" />
          <path d="M1.5 8h13" />
        </>
      ),
    },
    superseded: {
      word: "Superseded",
      tone: "text-text-muted",
      shape: <path d="M6 3a5 5 0 1 0 5.5 8M7 6h7m-3-3 3 3-3 3" />,
    },
  },
  approval: {
    pending: {
      word: "Pending",
      tone: "text-attention",
      shape: <path d="M4 2h8M4 14h8M5 2v3l6 6v3M11 2v3l-6 6v3" />,
    },
    approved: {
      word: "Approved",
      tone: "text-success",
      shape: <path d="m8 1.5 5 2V8c0 3-5 6.5-5 6.5S3 11 3 8V3.5l5-2Zm-2.5 6L7.5 10 11 6" />,
    },
    changes_requested: {
      word: "Changes requested",
      tone: "text-danger",
      shape: <path d="m8 1.5 5 2V8c0 3-5 6.5-5 6.5S3 11 3 8V3.5l5-2Zm-2 5 4 4m0-4-4 4" />,
    },
    superseded: {
      word: "Superseded",
      tone: "text-text-muted",
      shape: <path d="m8 1.5 5 2V8c0 3-5 6.5-5 6.5S3 11 3 8V3.5l5-2Zm-2.5 9 5-5" />,
    },
  },
};

const UNKNOWN_MARK = (
  <path d="m8 1.5 6.5 6.5L8 14.5 1.5 8 8 1.5ZM6.5 6a1.5 1.5 0 0 1 3 0c0 1-1.5 1-1.5 2.5M8 10.5v.1" />
);

export interface StatusProps {
  readonly value: StatusValue;
  readonly className?: string;
}

/** The status is a named 16 px mark, with no visible word beside it. */
export function Status({ value, className }: StatusProps) {
  const states = MARKS[value.domain];
  const mark = Object.hasOwn(states, value.state) ? states[value.state] : undefined;
  const fallbackTone = value.domain === "issue" ? "text-issue-ring-idle" : "text-text-muted";
  return (
    <svg
      aria-label={mark?.word ?? value.word ?? value.state}
      className={`inline-block size-4 shrink-0 align-middle ${mark?.tone ?? fallbackTone} ${className ?? ""}`}
      data-status-glyph={value.state}
      fill="none"
      role="img"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth="1.5"
      viewBox="0 0 16 16"
    >
      {mark?.shape ?? (value.domain === "issue" ? RING : UNKNOWN_MARK)}
    </svg>
  );
}
