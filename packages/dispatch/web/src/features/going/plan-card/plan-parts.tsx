import { Button } from "@legion/design/ui";
import { type ReactNode, useId } from "react";

import { occurrenceKeys } from "../../../lib/occurrence-keys";
import {
  badgeLow,
  diffAddedBg,
  diffAddedText,
  diffRemovedBg,
  diffRemovedText,
  inlineWarningText,
} from "../../../theme/classes";
import {
  borderDefault,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../../theme/shell-classes";
import { ReferenceLink } from "../../refs/ReferenceLink";
import type { ValueEdits } from "./call-values";
import { approveRefusal, approveWords, type Ticks } from "./plan-review";
import type { DiffLine, Part, PartMark, RowEdits, RowView, ValueChange } from "./plan-rows";
import { PRESSED_EARLY } from "./result-words";
import type { PlanRow } from "./run-api";

export const CHIP = "inline-flex max-w-full items-center gap-1 rounded-full px-2 text-xs";

export const QUIET_CHIP = `${CHIP} ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`;

export function IssueKey({
  issue,
  tone,
}: {
  readonly issue: string;
  readonly tone?: string;
}): ReactNode {
  return (
    <ReferenceLink
      className={`dispatch-inline-link whitespace-nowrap font-mono text-xs underline ${tone ?? textMutedOnSurfaceMuted}`}
      label={issue}
      reference={`dispatch://${issue}`}
    />
  );
}

export const MARK_PATHS = {
  done: "m3 8 3 3 7-7",
  failed: "m4 4 8 8m0-8-8 8",
  undone: "M6 4 3 7l3 3M3 7h6.5a3.5 3.5 0 0 1 0 7H8",
  waiting: "M8 3.5a4.5 4.5 0 1 1 0 9 4.5 4.5 0 0 1 0-9Z",
} as const;

export function MarkIcon({ kind }: { readonly kind: keyof typeof MARK_PATHS }): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="size-3.5"
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth={kind === "waiting" ? 1.5 : 2}
      viewBox="0 0 16 16"
    >
      <path d={MARK_PATHS[kind]} />
    </svg>
  );
}

export function Spinner(): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="size-3.5 motion-safe:animate-spin"
      data-plan-spinner=""
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeWidth={2}
      viewBox="0 0 16 16"
    >
      <path d="M8 2.5a5.5 5.5 0 1 0 5.5 5.5" />
    </svg>
  );
}

const MARKED: Readonly<Record<PartMark, string>> = {
  added: `${diffAddedBg} ${diffAddedText}`,
  removed: `line-through ${diffRemovedBg} ${diffRemovedText}`,
};

const MARK_WORDS: Readonly<Record<PartMark, string>> = {
  added: " (added)",
  removed: " (removed)",
};

function PartWords({ part, tone }: { readonly part: Part; readonly tone?: string }): ReactNode {
  switch (part.kind) {
    case "text":
    case "none":
      return <span className={tone}>{part.text}</span>;
    case "item":
      return <span className={QUIET_CHIP}>{part.text}</span>;
    case "label":
      return (
        <span
          className={`${CHIP} font-medium ${part.mark === undefined ? `${badgeLow.bg} ${badgeLow.text}` : MARKED[part.mark]}`}
        >
          {part.name}
        </span>
      );
    case "issue":
      return (
        <span className={tone}>
          {part.title === undefined ? null : <>“{part.title}” </>}
          <IssueKey issue={part.key} tone={tone} />
        </span>
      );
    case "new":
      return (
        <span className={tone}>
          “{part.title}”{" "}
          {part.key === undefined ? (
            <span className={tone ?? textMutedOnSurfaceMuted}>(new)</span>
          ) : (
            <IssueKey issue={part.key} tone={tone} />
          )}
        </span>
      );
  }
}

export function PartView({
  part,
  tone,
}: {
  readonly part: Part;
  readonly tone?: string;
}): ReactNode {
  if (part.mark === undefined) return <PartWords part={part} tone={tone} />;
  return (
    <span
      className={part.kind === "label" ? undefined : `rounded-xs px-1 ${MARKED[part.mark]}`}
      data-plan-part-mark={part.mark}
    >
      <PartWords part={part} tone={part.kind === "label" ? tone : undefined} />
      <span className="sr-only">{MARK_WORDS[part.mark]}</span>
    </span>
  );
}

function partIdentity(part: Part): string {
  switch (part.kind) {
    case "text":
    case "none":
    case "item":
      return `${part.kind}\n${part.text}`;
    case "label":
      return `label\n${part.name}`;
    case "issue":
      return `issue\n${part.key}`;
    case "new":
      return `new\n${part.row}`;
  }
}

export function Parts({
  parts,
  tone,
}: {
  readonly parts: readonly Part[];
  readonly tone?: string;
}): ReactNode {
  const keys = occurrenceKeys(parts, partIdentity);
  return parts.map((part, at) => (
    <span key={keys[at]}>
      {at === 0 ? null : " "}
      <PartView part={part} tone={tone} />
    </span>
  ));
}

function listChange(change: ValueChange): boolean {
  return [...change.before, ...change.after].some((part) => part.mark !== undefined);
}

export function ChangeLine({ change }: { readonly change: ValueChange }): ReactNode {
  if (listChange(change)) {
    return (
      <span className="inline-flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1">
        <span className={textMutedOnSurfaceMuted}>{change.label}</span>
        <span>
          <Parts parts={change.before} />
        </span>
        <span aria-hidden="true" className={textMutedOnSurfaceMuted}>
          →
        </span>
        <span>
          <Parts parts={change.after} />
        </span>
      </span>
    );
  }
  return (
    <span className="inline-flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1">
      <span className={textMutedOnSurfaceMuted}>{change.label}</span>
      {change.before.length === 0 ? null : (
        <span
          className={`box-decoration-clone rounded-xs px-1 line-through ${diffRemovedBg} ${diffRemovedText}`}
        >
          <Parts parts={change.before} tone={diffRemovedText} />
        </span>
      )}
      {change.before.length === 0 || change.after.length === 0 ? null : (
        <span aria-hidden="true" className={textMutedOnSurfaceMuted}>
          →
        </span>
      )}
      {change.after.length === 0 ? null : (
        <span className={`box-decoration-clone rounded-xs px-1 ${diffAddedBg} ${diffAddedText}`}>
          <Parts parts={change.after} tone={diffAddedText} />
        </span>
      )}
    </span>
  );
}

const BARE_CHIPS: Readonly<Record<string, true>> = { assignee: true, priority: true };

export function Chip({ change }: { readonly change: ValueChange }): ReactNode {
  if (change.field === "labels") return <Parts parts={change.after} />;
  const bare = BARE_CHIPS[change.field] === true;
  return (
    <span className={QUIET_CHIP}>
      <span className={bare ? "sr-only" : undefined}>{`${change.label}: `}</span>
      <Parts parts={change.after} />
    </span>
  );
}

function DiffRow({ line }: { readonly line: DiffLine }): ReactNode {
  const words = line.text === "" ? " " : line.text;
  switch (line.kind) {
    case "added":
      return (
        <ins className={`block px-2 py-1 no-underline ${diffAddedBg} ${diffAddedText}`}>
          {words}
        </ins>
      );
    case "removed":
      return <del className={`block px-2 py-1 ${diffRemovedBg} ${diffRemovedText}`}>{words}</del>;
    case "same":
      return <span className={`block px-2 py-1 ${textMutedOnSurface}`}>{words}</span>;
  }
}

export function DocumentChange({ view }: { readonly view: RowView }): ReactNode {
  const added = view.diff.filter((line) => line.kind === "added").length;
  const removed = view.diff.filter((line) => line.kind === "removed").length;
  const keys = occurrenceKeys(view.diff, (line) => `${line.kind}\n${line.text}`);
  return (
    <>
      {view.summary === undefined ? null : (
        <p className={`break-words text-sm leading-prose ${textSecondaryOnSurface}`}>
          {view.summary}
        </p>
      )}
      {view.diff.length === 0 ? null : (
        <details className="min-w-0 text-sm">
          <summary className={`cursor-pointer text-xs underline ${textMutedOnSurface}`}>
            Show the change: {removed} {removed === 1 ? "line" : "lines"} out, {added}{" "}
            {added === 1 ? "line" : "lines"} in
          </summary>
          <div
            className={`mt-1 flex min-w-0 flex-col overflow-hidden whitespace-pre-wrap break-words rounded-md border leading-prose ${borderDefault}`}
            data-plan-diff=""
          >
            {view.diff.map((line, at) => (
              <DiffRow key={keys[at]} line={line} />
            ))}
          </div>
        </details>
      )}
    </>
  );
}

export interface ApproveModel {
  readonly approve: () => void;
  readonly busy: string | undefined;
  readonly edits: RowEdits;
  readonly enterApproves?: boolean;
  readonly pressedEarly: boolean;
  readonly readable: boolean;
  readonly reading?: boolean;
  readonly reject: () => void;
  readonly ticks: Ticks;
  readonly values: ValueEdits;
}

export function ApproveControls({
  model,
  rows,
}: {
  readonly model: ApproveModel;
  readonly rows: readonly PlanRow[];
}): ReactNode {
  const earlyId = useId();
  const busy = model.busy !== undefined;
  const refused = approveRefusal(rows, {
    busy: model.busy,
    early: model.pressedEarly ? { id: earlyId, words: PRESSED_EARLY } : undefined,
    edits: model.edits,
    readable: model.readable,
    reading: model.reading === true,
    ticks: model.ticks,
    values: model.values,
  });
  return (
    <>
      <Button
        data-plan-approve=""
        enterKey={model.enterApproves}
        onClick={model.approve}
        onClickCapture={refused === undefined ? undefined : model.approve}
        pending={busy && model.busy === "approve"}
        refused={refused}
        variant="primary"
      >
        {approveWords(rows, model.ticks)}
      </Button>
      <Button
        data-plan-reject=""
        onClick={model.reject}
        pending={model.busy === "reject"}
        refused={busy && model.busy !== "reject" ? "Dispatch is answering." : undefined}
        variant="secondary"
      >
        Discard
      </Button>
      <span
        aria-live="polite"
        className={`min-w-0 text-xs empty:absolute ${inlineWarningText}`}
        data-plan-early=""
        id={earlyId}
      >
        {model.pressedEarly ? PRESSED_EARLY : null}
      </span>
    </>
  );
}
