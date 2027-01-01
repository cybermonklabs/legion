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
import type { RunPhase } from "../plan-card/PlanCard";
import { ApproveControls, Spinner } from "../plan-card/plan-parts";
import { inReview, isTicked, type Ticks } from "../plan-card/plan-review";
import { planCount, type RowEdits } from "../plan-card/plan-rows";
import { APPROVAL_KEPT, resultWords, undoneWords } from "../plan-card/result-words";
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
  readonly waitsForChanges: boolean;
}

function Waiting({ model }: { readonly model: PageBarModel }): ReactNode {
  const rows = (model.plan.rows ?? []).filter(inReview);
  const ticked = rows.filter((row) => isTicked(model.ticks, row.row));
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
      <ApproveControls model={model} rows={model.plan.rows ?? []} />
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
      body = model.waitsForChanges ? (
        <span className={`text-sm ${textSecondaryOnSurface}`}>{APPROVAL_KEPT}</span>
      ) : (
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
      onKeyDown={(event) => {
        if (event.key !== "Enter" || !(event.target instanceof HTMLElement)) return;
        if (!event.target.hasAttribute("data-plan-approve")) return;
        event.preventDefault();
        model.onOpen();
      }}
    >
      {body}
      <Button onClick={model.onOpen} variant="secondary">
        Conversation
      </Button>
    </section>
  );
}
