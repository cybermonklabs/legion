import type { ReactNode } from "react";
import { issueRing } from "./issue-ring";

type Marks = Readonly<Record<`data-${string}`, string>>;

export interface StatusMark {
  readonly word: string;
  readonly tone: string;
  readonly shape: ReactNode;
}

export function StatusIcon({
  className,
  marks,
  shape,
  state,
  tone,
  word,
}: StatusMark & {
  readonly className?: string | undefined;
  readonly marks?: Marks | undefined;
  readonly state: string;
}) {
  return (
    <svg
      {...marks}
      aria-label={word}
      className={`inline-block size-4 shrink-0 align-middle ${tone} ${className ?? ""}`}
      data-status-glyph={state}
      fill="none"
      role="img"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth="1.5"
      viewBox="0 0 16 16"
    >
      {shape}
    </svg>
  );
}

const ISSUE_MARKS: Readonly<Record<string, StatusMark>> = {
  triage: { word: "Triage", tone: "text-issue-ring-idle", shape: issueRing("triage") },
  icebox: { word: "Icebox", tone: "text-issue-ring-idle", shape: issueRing("icebox") },
  backlog: { word: "Backlog", tone: "text-issue-ring-idle", shape: issueRing("backlog") },
  todo: { word: "Todo", tone: "text-issue-ring-idle", shape: issueRing("todo") },
  in_progress: {
    word: "In progress",
    tone: "text-issue-ring-active",
    shape: issueRing("in_progress"),
  },
  testing: { word: "Testing", tone: "text-issue-ring-active", shape: issueRing("testing") },
  needs_review: {
    word: "Needs review",
    tone: "text-issue-ring-active",
    shape: issueRing("needs_review"),
  },
  retro: { word: "Retro", tone: "text-issue-ring-active", shape: issueRing("retro") },
  done: { word: "Done", tone: "text-issue-ring-done", shape: issueRing("done") },
};

export interface IssueStatusProps {
  readonly state: string;
  readonly word?: string | undefined;
  readonly className?: string | undefined;
  readonly marks?: Marks | undefined;
}

export function IssueStatus({ className, marks, state, word }: IssueStatusProps) {
  const mark = Object.hasOwn(ISSUE_MARKS, state) ? ISSUE_MARKS[state] : undefined;
  return (
    <StatusIcon
      className={className}
      marks={marks}
      shape={mark?.shape ?? issueRing(state)}
      state={state}
      tone={mark?.tone ?? "text-issue-ring-idle"}
      word={mark?.word ?? word ?? state}
    />
  );
}
