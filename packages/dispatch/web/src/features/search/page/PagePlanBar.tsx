import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { textPrimaryOnSurface } from "../../../theme/classes";
import {
  borderDefault,
  surfaceBg,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../../theme/shell-classes";
import type { ValueEdits } from "../plan-card/call-values";
import { ApproveControls, Spinner } from "../plan-card/plan-parts";
import { inReview, isTicked, type Ticks } from "../plan-card/plan-review";
import { planCount, type RowEdits } from "../plan-card/plan-rows";
import { APPROVAL_KEPT, resultWords, undoneWords } from "../plan-card/result-words";
import type { ChangePlan, UndoAnswer } from "../plan-card/run-api";
import { StepList } from "../plan-card/StepList";
import type { RunStep } from "../plan-card/step-words";
import type { RunPhase } from "../plan-card/useRun";
import { drawnWords } from "./going-words";

export interface PageBarModel {
  readonly approve: () => void;
  readonly busy: string | undefined;
  readonly drawn: number;
  readonly edits: RowEdits;
  readonly left: readonly RunStep[];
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
  readonly waitsForChanges: boolean;
}

function WaitingWords({ model }: { readonly model: PageBarModel }): ReactNode {
  const rows = (model.plan.rows ?? []).filter(inReview);
  const ticked = rows.filter((row) => isTicked(model.ticks, row.row));
  return (
    <span className="flex min-w-0 flex-col">
      <span className={`text-sm font-semibold ${textPrimaryOnSurface}`}>
        {planCount(ticked)} planned
      </span>
      <span className={`text-xs ${textMutedOnSurface}`} data-testid="going-page-bar-drawn">
        {drawnWords(model.drawn, ticked.length)}
      </span>
    </span>
  );
}

export function PagePlanBar({ model }: { readonly model: PageBarModel }): ReactNode {
  let words: ReactNode;
  let actions: ReactNode = null;
  switch (model.phase) {
    case "review":
      words = <WaitingWords model={model} />;
      actions = <ApproveControls model={model} rows={model.plan.rows ?? []} />;
      break;
    case "landing":
      words = model.waitsForChanges ? (
        <span className={`text-sm ${textSecondaryOnSurface}`}>{APPROVAL_KEPT}</span>
      ) : (
        <span className={`flex items-center gap-2 text-sm ${textSecondaryOnSurface}`}>
          <Spinner />
          Making the changes…
        </span>
      );
      break;
    default:
      words = (
        <span className={`text-sm ${textPrimaryOnSurface}`}>
          {model.undone === undefined
            ? resultWords(model.plan)
            : undoneWords(model.plan.rows ?? [], model.plan, model.undone)}
        </span>
      );
      actions =
        model.undo === undefined || model.undone !== undefined ? null : (
          <Button onClick={model.undo} variant="secondary">
            Undo
          </Button>
        );
  }
  return (
    <section
      aria-label="Planned changes"
      className={`pointer-events-auto flex max-w-[min(48rem,calc(100vw-2rem))] flex-wrap items-center gap-x-4 gap-y-2 rounded-lg border px-4 py-3 shadow-xl ${borderDefault} ${surfaceBg}`}
      data-phase={model.phase}
      data-testid="going-page-bar"
      onKeyDown={(event) => {
        if (event.key !== "Enter" || !(event.target instanceof HTMLElement)) return;
        if (!event.target.hasAttribute("data-plan-approve")) return;
        event.preventDefault();
        model.onOpen();
      }}
    >
      {words}
      {model.left.length === 0 ? null : (
        <div className={`min-w-0 basis-full text-sm ${textSecondaryOnSurface}`}>
          <StepList steps={model.left} />
        </div>
      )}
      <span
        className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2"
        data-testid="going-page-bar-actions"
      >
        {actions}
        <Button onClick={model.onOpen} variant="secondary">
          Conversation
        </Button>
      </span>
    </section>
  );
}
