import { Button, Checkbox, Field, Input, Kbd } from "@legion/design/ui";
import type { KeyboardEvent, ReactNode, Ref } from "react";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import {
  badgeLow,
  calloutSuccessBg,
  diffAddedBg,
  diffAddedText,
  diffRemovedBg,
  diffRemovedText,
  inlineWarningText,
  successText,
  textPrimaryOnSurface,
} from "../../../theme/classes";
import {
  borderDefault,
  calloutDangerBg,
  dangerText,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../../theme/shell-classes";
import { issueKeyPattern } from "../../refs/page-routes";
import { ReferenceLink } from "../../refs/ReferenceLink";
import { approveHeld, approveWords, isTicked, type Ticks } from "./plan-review";
import {
  type Part,
  partsText,
  planCount,
  rowView,
  type TitleEdits,
  type ValueChange,
} from "./plan-rows";
import type { ChangePlan, PlanRow, UndoAnswer } from "./run-api";

export type RunPhase =
  | "working"
  | "review"
  | "landing"
  | "result"
  | "rejected"
  | "question"
  | "failure";

export type RunBusy = "approve" | "reject" | "undo" | "follow";

export interface RunAction {
  readonly label: string;
  readonly run: () => void;
}

export interface RunModel {
  readonly busy: RunBusy | undefined;
  readonly changed: ReadonlySet<number>;
  readonly edits: TitleEdits;
  readonly ended: boolean;
  readonly failure: { readonly action: RunAction | undefined; readonly text: string } | undefined;
  readonly note: string | undefined;
  readonly phase: RunPhase;
  readonly plan: ChangePlan | undefined;
  readonly reply: string | undefined;
  readonly status: string;
  readonly steps: readonly string[];
  readonly ticks: Ticks;
  readonly undo: UndoAnswer | undefined;
  readonly undoable: boolean;
  readonly words: string;
  readonly approve: () => void;
  readonly editTitle: (row: number, title: string) => void;
  readonly reject: () => void;
  readonly toBox: () => void;
  readonly toggle: (row: number, tick: boolean) => void;
  readonly undoRun: () => void;
}

export const PLAN_TICK_ATTRIBUTE = "data-plan-tick";

const LEFT_OUT = /^Left out:/u;

const ISSUE_KEY = new RegExp(`\\b(${issueKeyPattern})\\b`, "gu");

function IssueKey({ issue, tone }: { readonly issue: string; readonly tone?: string }): ReactNode {
  return (
    <ReferenceLink
      className={`whitespace-nowrap font-mono text-xs underline ${tone ?? textMutedOnSurfaceMuted}`}
      label={issue}
      reference={`dispatch://${issue}`}
    />
  );
}

const MARK_PATHS = { done: "m3 8 3 3 7-7", failed: "m4 4 8 8m0-8-8 8" } as const;

function MarkIcon({ kind }: { readonly kind: keyof typeof MARK_PATHS }): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="size-3.5"
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth={2}
      viewBox="0 0 16 16"
    >
      <path d={MARK_PATHS[kind]} />
    </svg>
  );
}

function StepLabel({ label }: { readonly label: string }): ReactNode {
  const pieces = label.split(ISSUE_KEY);
  return pieces.map((piece, at) => (at % 2 === 1 ? <IssueKey issue={piece} key={at} /> : piece));
}

function PartView({ part, tone }: { readonly part: Part; readonly tone?: string }): ReactNode {
  switch (part.kind) {
    case "text":
    case "none":
      return <span className={tone}>{part.text}</span>;
    case "label":
      return (
        <span
          className={`inline-block rounded-full px-2 text-xs font-medium ${badgeLow.bg} ${badgeLow.text}`}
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

function Parts({
  parts,
  tone,
}: {
  readonly parts: readonly Part[];
  readonly tone?: string;
}): ReactNode {
  return parts.map((part, at) => (
    <span key={at}>
      {at === 0 ? null : " "}
      <PartView part={part} tone={tone} />
    </span>
  ));
}

function ChangeLine({ change }: { readonly change: ValueChange }): ReactNode {
  return (
    <span className="inline-flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1">
      <span className={textMutedOnSurfaceMuted}>{change.label}</span>
      {change.before.length === 0 ? null : (
        <span
          className={`box-decoration-clone rounded-sm px-0.5 line-through ${diffRemovedBg} ${diffRemovedText}`}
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
        <span className={`box-decoration-clone rounded-sm px-0.5 ${diffAddedBg} ${diffAddedText}`}>
          <Parts parts={change.after} tone={diffAddedText} />
        </span>
      )}
    </span>
  );
}

const MARKS: Readonly<
  Record<string, { readonly glyph: ReactNode; readonly tone: string; readonly words: string }>
> = {
  done: { glyph: <MarkIcon kind="done" />, tone: successText, words: "Done" },
  failed: { glyph: <MarkIcon kind="failed" />, tone: dangerText, words: "Failed" },
  "not-done": { glyph: "–", tone: textMutedOnSurface, words: "Not done" },
  pending: { glyph: "…", tone: textMutedOnSurface, words: "Waiting" },
  skipped: { glyph: "–", tone: textMutedOnSurface, words: "Skipped" },
};

function markOf(row: PlanRow, ended: boolean): string {
  if (row.state === "approved") return ended ? "not-done" : "pending";
  return row.state;
}

function RowMark({ row, ended }: { readonly ended: boolean; readonly row: PlanRow }): ReactNode {
  const mark = MARKS[markOf(row, ended)] ?? MARKS.pending;
  if (mark === undefined) return null;
  return (
    <span className={`inline-flex h-5 w-4 shrink-0 items-center justify-center ${mark.tone}`}>
      <span aria-hidden="true">{mark.glyph}</span>
      <span className="sr-only">{mark.words}</span>
    </span>
  );
}

function undoMessages(
  undo: UndoAnswer | undefined,
  plan: ChangePlan,
  row: number
): readonly string[] {
  return (undo?.lines ?? [])
    .filter((line) => line.plan === plan.plan && line.row === row)
    .flatMap((line) =>
      (line.fields ?? []).filter((field) => !field.ok).map((field) => field.message)
    );
}

function PlanRowItem({
  model,
  plan,
  row,
}: {
  readonly model: RunModel;
  readonly plan: ChangePlan;
  readonly row: PlanRow;
}): ReactNode {
  const view = rowView(row, plan, model.edits);
  const reviewing = model.phase === "review" && row.state === "waiting";
  const sentence = partsText(view.sentence);
  const failed = row.state === "failed";
  const notUndone = undoMessages(model.undo, plan, row.row);
  return (
    <li
      className={`flex min-w-0 flex-col gap-1 border-b px-3 py-2 text-sm last:border-b-0 ${borderDefault} ${failed ? calloutDangerBg : ""}`}
      data-plan-row={row.row}
    >
      <div className="flex min-w-0 items-start gap-2">
        {reviewing ? (
          <span className="shrink-0">
            <Checkbox
              aria-label={sentence}
              checked={isTicked(model.ticks, row.row)}
              data-plan-tick={row.row}
              label={`${row.row + 1}.`}
              onCheckedChange={(checked) => model.toggle(row.row, checked)}
            />
          </span>
        ) : (
          <>
            <RowMark ended={model.ended} row={row} />
            <span className={`shrink-0 ${textMutedOnSurfaceMuted}`}>{row.row + 1}.</span>
          </>
        )}
        <p
          className={`min-w-0 flex-1 break-words ${reviewing ? "pt-1.5 md:pt-1" : ""} ${textPrimaryOnSurface}`}
        >
          <Parts parts={view.sentence} />
          {view.needs.map((need) => (
            <span
              className={`ml-2 inline-block rounded-full px-2 text-xs ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`}
              key={need}
            >
              after {need + 1}
            </span>
          ))}
          {model.changed.has(row.row) ? (
            <span
              className={`ml-2 inline-block rounded-full px-2 text-xs font-medium ${surfaceMutedBg} ${inlineWarningText}`}
            >
              Changed since the plan
            </span>
          ) : null}
        </p>
      </div>
      {reviewing && view.newTitle !== undefined ? (
        <div className="pl-6">
          <Field label="Title">
            <Input
              onChange={(event) => model.editTitle(row.row, event.target.value)}
              value={view.newTitle}
            />
          </Field>
        </div>
      ) : null}
      {view.changes.length === 0 ? null : (
        <div className="flex min-w-0 flex-wrap gap-x-4 gap-y-1 pl-6 text-xs">
          {view.changes.map((change) => (
            <ChangeLine change={change} key={change.field} />
          ))}
        </div>
      )}
      {row.reason === undefined || row.state === "waiting" ? null : (
        <p className={`pl-6 text-xs ${failed ? dangerText : textMutedOnSurfaceMuted}`}>
          {row.reason}
        </p>
      )}
      {notUndone.map((message) => (
        <p className={`pl-6 text-xs ${dangerText}`} key={message}>
          {message}
        </p>
      ))}
    </li>
  );
}

function madeWords(rows: readonly PlanRow[]): string {
  const made = rows.filter((row) => row.state === "done").length;
  const asked = rows.filter(
    (row) => row.state !== "waiting" && (row.state !== "skipped" || row.reason !== undefined)
  ).length;
  const noun = asked === 1 ? "change" : "changes";
  return made === asked ? `Made ${made} ${noun}` : `Made ${made} of ${asked} ${noun}`;
}

export function resultWords(plan: ChangePlan): string {
  return madeWords(plan.rows ?? []);
}

function PlanList({
  model,
  plan,
}: {
  readonly model: RunModel;
  readonly plan: ChangePlan;
}): ReactNode {
  const rows = plan.rows ?? [];
  const onKeyDown = (event: KeyboardEvent<HTMLElement>) => {
    if (inputMethodKey(event)) return;
    const ticks = [
      ...event.currentTarget.querySelectorAll<HTMLElement>(`[${PLAN_TICK_ATTRIBUTE}]`),
    ];
    const at = event.target instanceof HTMLElement ? ticks.indexOf(event.target) : -1;
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      model.toBox();
    } else if ((event.key === "ArrowDown" || event.key === "ArrowUp") && at !== -1) {
      event.preventDefault();
      const next = ticks[(at + (event.key === "ArrowDown" ? 1 : -1) + ticks.length) % ticks.length];
      next?.focus();
    } else if (event.key === "Enter" && (at !== -1 || event.target instanceof HTMLInputElement)) {
      event.preventDefault();
      if (!event.repeat) model.approve();
    }
  };
  const header =
    model.phase === "review"
      ? "Plan"
      : model.phase === "rejected"
        ? "Plan · rejected"
        : model.undo === undefined
          ? "Plan · approved"
          : "Plan · undone";
  return (
    <section
      aria-label="Plan"
      className={`rounded-md border ${borderDefault}`}
      onKeyDown={onKeyDown}
    >
      <header
        className={`flex min-w-0 flex-wrap items-center justify-between gap-x-4 gap-y-1 rounded-t-md border-b px-3 py-2 text-xs ${borderDefault} ${surfaceMutedBg}`}
      >
        <span className={`font-semibold ${textSecondaryOnSurface}`}>{header}</span>
        <span className={textMutedOnSurfaceMuted}>{planCount(rows)}</span>
      </header>
      <ol className="min-w-0">
        {rows.map((row) => (
          <PlanRowItem key={row.row} model={model} plan={plan} row={row} />
        ))}
      </ol>
      {model.phase === "review" ? <ReviewActions model={model} rows={rows} /> : null}
    </section>
  );
}

function ReviewActions({
  model,
  rows,
}: {
  readonly model: RunModel;
  readonly rows: readonly PlanRow[];
}): ReactNode {
  const busy = model.busy !== undefined;
  return (
    <div
      className={`sticky -bottom-3 z-10 flex flex-wrap items-center gap-2 rounded-b-md border-t px-3 py-2 ${borderDefault} ${surfaceBg}`}
    >
      <Button
        onClick={model.approve}
        pending={busy && model.busy === "approve"}
        refused={
          busy && model.busy !== "approve"
            ? "Dispatch is answering."
            : approveHeld(rows, model.ticks, model.edits)
        }
        variant="primary"
      >
        {approveWords(rows, model.ticks)}
      </Button>
      <span className="hidden pointer-fine:inline-flex">
        <Kbd>Enter</Kbd>
      </span>
      <Button
        onClick={model.reject}
        pending={model.busy === "reject"}
        refused={busy && model.busy !== "reject" ? "Dispatch is answering." : undefined}
        variant="secondary"
      >
        Reject
      </Button>
    </div>
  );
}

function ResultSummary({
  model,
  plan,
}: {
  readonly model: RunModel;
  readonly plan: ChangePlan;
}): ReactNode {
  return (
    <div
      className={`sticky -bottom-3 z-10 flex min-w-0 flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2 text-sm ${borderDefault} ${model.undo === undefined ? surfaceBg : calloutSuccessBg}`}
    >
      <span className={textPrimaryOnSurface}>
        {model.undo === undefined ? resultWords(plan) : "Undone"}
      </span>
      {model.undoable && model.undo === undefined ? (
        <Button onClick={model.undoRun} pending={model.busy === "undo"} variant="secondary">
          Undo
        </Button>
      ) : null}
    </div>
  );
}

export function RunView({
  model,
  viewRef,
}: {
  readonly model: RunModel;
  readonly viewRef: Ref<HTMLDivElement>;
}): ReactNode {
  const { plan, phase } = model;
  return (
    <div
      className="flex max-h-[60vh] min-h-20 min-w-0 flex-1 flex-col gap-3 overflow-y-auto p-3"
      data-testid="plan-run"
      ref={viewRef}
    >
      <p className={`shrink-0 truncate text-sm ${textMutedOnSurface}`} title={model.words}>
        {model.words}
      </p>
      {model.steps.length === 0 ? null : (
        <ul className={`flex flex-col gap-1 text-sm ${textSecondaryOnSurface}`}>
          {model.steps.map((step, at) => (
            <li className="flex min-w-0 items-start gap-2" key={at}>
              {LEFT_OUT.test(step) ? (
                <span
                  aria-hidden="true"
                  className={`inline-flex h-5 w-3.5 shrink-0 items-center justify-center ${textMutedOnSurface}`}
                >
                  –
                </span>
              ) : (
                <span className={`inline-flex h-5 shrink-0 items-center ${successText}`}>
                  <MarkIcon kind="done" />
                </span>
              )}
              <span className="min-w-0 break-words">
                <StepLabel label={step} />
              </span>
            </li>
          ))}
        </ul>
      )}
      {phase === "working" ? <p className={`text-sm ${textMutedOnSurface}`}>Working…</p> : null}
      {plan === undefined ||
      phase === "working" ||
      phase === "question" ||
      phase === "failure" ? null : (
        <PlanList model={model} plan={plan} />
      )}
      {phase === "result" && plan !== undefined ? (
        <ResultSummary model={model} plan={plan} />
      ) : null}
      {phase === "rejected" ? (
        <p className={`text-sm ${textSecondaryOnSurface}`}>Nothing changed.</p>
      ) : null}
      {phase === "question" && model.reply !== undefined ? (
        <p className={`text-sm ${textPrimaryOnSurface}`}>{model.reply}</p>
      ) : null}
      {phase === "failure" && model.failure !== undefined ? (
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <p className={`min-w-0 text-sm ${textPrimaryOnSurface}`}>{model.failure.text}</p>
          {model.failure.action === undefined ? null : (
            <Button onClick={model.failure.action.run} variant="secondary">
              {model.failure.action.label}
            </Button>
          )}
        </div>
      ) : null}
      {model.note === undefined ? null : <p className={`text-sm ${dangerText}`}>{model.note}</p>}
      <p aria-live="polite" className="sr-only" role="status">
        {model.status}
      </p>
    </div>
  );
}
