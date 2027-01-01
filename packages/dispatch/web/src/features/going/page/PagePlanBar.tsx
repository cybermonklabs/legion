import { Button } from "@legion/design/ui";
import { type ReactNode, useId } from "react";

import { inlineWarningText, textPrimaryOnSurface } from "../../../theme/classes";
import {
  borderDefault,
  surfaceBg,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../../theme/shell-classes";
import type { ValueEdits } from "../plan-card/call-values";
import type { RunPhase } from "../plan-card/PlanCard";
import { Spinner } from "../plan-card/plan-parts";
import {
  approveHeld,
  approveWords,
  inReview,
  isTicked,
  type Ticks,
} from "../plan-card/plan-review";
import { planCount, type RowEdits } from "../plan-card/plan-rows";
import { PRESSED_EARLY, resultWords, undoneWords } from "../plan-card/result-words";
import type { ChangePlan, UndoAnswer } from "../plan-card/run-api";
import { drawnWords } from "./going-words";

export interface PageBarModel {
  readonly approve: () => void;
  readonly busy: string | undefined;
  readonly drawn: number;
  readonly edits: RowEdits;
  readonly onOpen: () => void;
  readonly phase: RunPhase;
  readonly plan: ChangePlan;
  readonly pressedEarly: boolean;
  readonly readable: boolean;
  readonly reject: () => void;
  readonly undo: (() => void) | undefined;
  readonly undone: UndoAnswer | undefined;
  readonly ticks: Ticks;
  readonly values: ValueEdits;
}

function Waiting({ model }: { readonly model: PageBarModel }): ReactNode {
  const rows = (model.plan.rows ?? []).filter(inReview);
  const ticked = rows.filter((row) => isTicked(model.ticks, row.row));
  const busy = model.busy !== undefined;
  const earlyId = useId();
  const refused =
    busy && model.busy !== "approve"
      ? "Dispatch is answering."
      : (approveHeld(rows, model.ticks, model.edits, model.values) ??
        (model.readable
          ? undefined
          : model.pressedEarly
            ? { id: earlyId, words: PRESSED_EARLY }
            : "Read the plan first."));
  return (
    <>
      <span className="flex min-w-0 flex-col">
        <span className={`text-sm font-semibold ${textPrimaryOnSurface}`}>
          {planCount(ticked)} planned
        </span>
        <span className={`text-xs ${textMutedOnSurface}`} data-testid="going-page-bar-drawn">
          {drawnWords(model.drawn, ticked.length)}
        </span>
      </span>
      <Button
        onClick={model.approve}
        onClickCapture={refused === undefined ? undefined : model.approve}
        pending={busy && model.busy === "approve"}
        refused={refused}
        variant="primary"
      >
        {approveWords(rows, model.ticks)}
      </Button>
      <Button
        onClick={model.reject}
        pending={model.busy === "reject"}
        refused={busy && model.busy !== "reject" ? "Dispatch is answering." : undefined}
        variant="secondary"
      >
        Discard
      </Button>
      <span aria-live="polite" className={`min-w-0 text-xs ${inlineWarningText}`} id={earlyId}>
        {model.pressedEarly ? PRESSED_EARLY : null}
      </span>
    </>
  );
}

export function PagePlanBar({ model }: { readonly model: PageBarModel }): ReactNode {
  let body: ReactNode;
  switch (model.phase) {
    case "review":
      body = <Waiting model={model} />;
      break;
    case "landing":
      body = (
        <span className={`flex items-center gap-2 text-sm ${textSecondaryOnSurface}`}>
          <Spinner />
          Making the changes…
        </span>
      );
      break;
    default:
      body = (
        <>
          <span className={`text-sm ${textPrimaryOnSurface}`}>
            {model.undone === undefined
              ? resultWords(model.plan)
              : undoneWords(model.plan.rows ?? [], model.plan, model.undone)}
          </span>
          {model.undo === undefined || model.undone !== undefined ? null : (
            <Button onClick={model.undo} variant="secondary">
              Undo
            </Button>
          )}
        </>
      );
  }
  return (
    <section
      aria-label="Planned changes"
      className={`pointer-events-auto flex max-w-[min(44rem,calc(100vw-2rem))] flex-wrap items-center gap-3 rounded-lg border px-4 py-2.5 shadow-xl ${borderDefault} ${surfaceBg}`}
      data-phase={model.phase}
      data-testid="going-page-bar"
    >
      {body}
      <Button onClick={model.onOpen} variant="secondary">
        Conversation
      </Button>
    </section>
  );
}
