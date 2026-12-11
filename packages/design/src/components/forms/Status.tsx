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

interface FormStatusDescriptor {
  readonly word: string;
  readonly className: string;
  readonly mark: string;
  readonly shape: ReactNode;
}

const statusForms: Readonly<Record<StatusDomain, Readonly<Record<string, FormStatusDescriptor>>>> =
  {
    issue: {
      triage: {
        word: "Triage",
        className: "text-text-muted",
        mark: "issue-triage",
        shape: <circle cx="8" cy="8" r="5.5" strokeDasharray="0.1 2.3" />,
      },
      icebox: {
        word: "Icebox",
        className: "text-text-muted",
        mark: "issue-icebox",
        shape: (
          <>
            <circle cx="8" cy="8" r="5.5" />
            <path d="M4.5 8h7M6 6.5v3M10 6.5v3" />
          </>
        ),
      },
      backlog: {
        word: "Backlog",
        className: "text-text-muted",
        mark: "issue-backlog",
        shape: <circle cx="8" cy="8" r="5.5" strokeDasharray="3 2" />,
      },
      todo: {
        word: "Todo",
        className: "text-text",
        mark: "issue-todo",
        shape: <circle cx="8" cy="8" r="5.5" />,
      },
      in_progress: {
        word: "In progress",
        className: "text-progress",
        mark: "issue-in-progress",
        shape: (
          <>
            <circle cx="8" cy="8" r="5.5" />
            <path d="M8 2.5a5.5 5.5 0 0 1 0 11Z" fill="currentColor" stroke="none" />
          </>
        ),
      },
      testing: {
        word: "Testing",
        className: "text-progress",
        mark: "issue-testing",
        shape: (
          <>
            <path d="M8 2.5A5.5 5.5 0 1 1 2.5 8" />
            <circle cx="8" cy="8" r="1.5" fill="currentColor" stroke="none" />
          </>
        ),
      },
      needs_review: {
        word: "Needs review",
        className: "text-attention",
        mark: "issue-needs-review",
        shape: (
          <>
            <circle cx="8" cy="8" r="5.5" />
            <path d="M4.5 8s1.5-2 3.5-2 3.5 2 3.5 2-1.5 2-3.5 2-3.5-2-3.5-2Z" />
            <circle cx="8" cy="8" r="0.5" fill="currentColor" />
          </>
        ),
      },
      retro: {
        word: "Retro",
        className: "text-accent",
        mark: "issue-retro",
        shape: (
          <>
            <circle cx="8" cy="8" r="5.5" />
            <path d="m6.5 5-2 2 2 2M4.5 7h4a2 2 0 0 1 0 4" />
          </>
        ),
      },
      done: {
        word: "Done",
        className: "text-success",
        mark: "issue-done",
        shape: (
          <>
            <circle cx="8" cy="8" r="5.5" />
            <path d="m5 8 2 2 4-4" />
          </>
        ),
      },
    },
    check: {
      passed: {
        word: "Passed",
        className: "text-success",
        mark: "check-passed",
        shape: <path d="m3 8 3.5 3.5L13 4" />,
      },
      failed: {
        word: "Failed",
        className: "text-danger",
        mark: "check-failed",
        shape: <path d="m4 4 8 8M12 4l-8 8" />,
      },
      "no-result": {
        word: "No result",
        className: "text-text-muted",
        mark: "check-no-result",
        shape: <circle cx="8" cy="8" r="5.5" />,
      },
      older: {
        word: "Out of date",
        className: "text-progress",
        mark: "check-older",
        shape: (
          <>
            <path d="M3.5 4.5A5.5 5.5 0 1 1 2.5 8M2 2v3.5h3.5" />
            <path d="M8 4.5V8l2.5 1.5" />
          </>
        ),
      },
      retracted: {
        word: "Retracted",
        className: "text-text-muted",
        mark: "check-retracted",
        shape: (
          <>
            <circle cx="8" cy="8" r="5.5" />
            <path d="m4 12 8-8" />
          </>
        ),
      },
      unmarked: {
        word: "Cannot tell",
        className: "text-attention",
        mark: "check-unmarked",
        shape: (
          <>
            <circle cx="8" cy="8" r="5.5" />
            <path d="M6.5 6a1.5 1.5 0 0 1 3 0c0 1-1.5 1-1.5 2.5M8 10.5v.1" />
          </>
        ),
      },
      unreadable: {
        word: "Could not read",
        className: "text-danger",
        mark: "check-unreadable",
        shape: (
          <>
            <path d="m8 2 6 11H2L8 2ZM8 6v3M8 11v.1" />
          </>
        ),
      },
    },
    agent: {
      running: {
        word: "Running",
        className: "text-progress",
        mark: "agent-running",
        shape: (
          <>
            <circle cx="8" cy="8" r="6" fill="currentColor" stroke="none" />
            <circle cx="8" cy="8" r="3.5" stroke="var(--color-bg)" />
          </>
        ),
      },
      not_running: {
        word: "Not running",
        className: "text-text-muted",
        mark: "agent-not-running",
        shape: <circle cx="8" cy="8" r="5.5" />,
      },
      unresponsive: {
        word: "Unresponsive",
        className: "text-danger",
        mark: "agent-unresponsive",
        shape: <path d="m8 2 6 11H2L8 2ZM8 6v3M8 11v.1" />,
      },
      unknown: {
        word: "Running state unknown",
        className: "text-text-muted",
        mark: "agent-unknown",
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
        className: "text-accent",
        mark: "pull-request-open",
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
        className: "text-text-muted",
        mark: "pull-request-draft",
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
        className: "text-merged",
        mark: "pull-request-merged",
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
        className: "text-danger",
        mark: "pull-request-closed",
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
        className: "text-attention",
        mark: "ask-open",
        shape: (
          <>
            <path d="M12 11a5.5 5.5 0 1 0-8 1l-1 2 4-1" />
            <circle cx="8" cy="7.5" r="1.5" fill="currentColor" stroke="none" />
          </>
        ),
      },
      answered: {
        word: "Answered",
        className: "text-success",
        mark: "ask-answered",
        shape: <path d="m1.5 8 3 3L10 5m-3 5 1 1 6-6" />,
      },
      resolved: {
        word: "Resolved",
        className: "text-success",
        mark: "ask-resolved",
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
        className: "text-text-muted",
        mark: "ask-retracted",
        shape: (
          <>
            <circle cx="8" cy="8" r="5" />
            <path d="M1.5 8h13" />
          </>
        ),
      },
      superseded: {
        word: "Superseded",
        className: "text-text-muted",
        mark: "ask-superseded",
        shape: (
          <>
            <path d="M6 3a5 5 0 1 0 5.5 8M7 6h7m-3-3 3 3-3 3" />
          </>
        ),
      },
    },
    approval: {
      pending: {
        word: "Pending",
        className: "text-attention",
        mark: "approval-pending",
        shape: <path d="M4 2h8M4 14h8M5 2v3l6 6v3M11 2v3l-6 6v3" />,
      },
      approved: {
        word: "Approved",
        className: "text-success",
        mark: "approval-approved",
        shape: <path d="m8 1.5 5 2V8c0 3-5 6.5-5 6.5S3 11 3 8V3.5l5-2Zm-2.5 6L7.5 10 11 6" />,
      },
      changes_requested: {
        word: "Changes requested",
        className: "text-danger",
        mark: "approval-changes-requested",
        shape: <path d="m8 1.5 5 2V8c0 3-5 6.5-5 6.5S3 11 3 8V3.5l5-2Zm-2 5 4 4m0-4-4 4" />,
      },
      superseded: {
        word: "Superseded",
        className: "text-text-muted",
        mark: "approval-superseded",
        shape: <path d="m8 1.5 5 2V8c0 3-5 6.5-5 6.5S3 11 3 8V3.5l5-2Zm-2.5 9 5-5" />,
      },
    },
  };

/** Known states keep their form; an unknown state keeps the host's own word. */
export function statusDescriptor(value: StatusValue): FormStatusDescriptor {
  const states = statusForms[value.domain];
  if (Object.hasOwn(states, value.state)) return states[value.state];
  return {
    word: value.word ?? value.state,
    className: "text-text-muted",
    mark: "unknown-status",
    shape: (
      <>
        <path d="m8 1.5 6.5 6.5L8 14.5 1.5 8 8 1.5Z" />
        <path d="M6.5 6a1.5 1.5 0 0 1 3 0c0 1-1.5 1-1.5 2.5M8 10.5v.1" />
      </>
    ),
  };
}

export interface StatusProps {
  value: StatusValue;
  compact?: boolean;
  className?: string;
}

/** A state mark followed by its word, or one named mark when the host supplies compact space. */
export function Status({ value, compact = false, className }: StatusProps) {
  const descriptor = statusDescriptor(value);
  const markProps = {
    className: `size-4 shrink-0 ${descriptor.className}`,
    viewBox: "0 0 16 16",
    fill: "none",
    stroke: "currentColor",
    strokeWidth: "1.5",
    strokeLinecap: "round" as const,
    strokeLinejoin: "round" as const,
    "data-status-mark": descriptor.mark,
  };
  return (
    <span
      className={["inline-flex items-center gap-1 type-meta", descriptor.className, className]
        .filter(Boolean)
        .join(" ")}
    >
      {compact ? (
        <svg {...markProps} role="img" aria-label={descriptor.word}>
          {descriptor.shape}
        </svg>
      ) : (
        <svg {...markProps} aria-hidden="true">
          {descriptor.shape}
        </svg>
      )}
      {!compact && <span>{descriptor.word}</span>}
    </span>
  );
}
