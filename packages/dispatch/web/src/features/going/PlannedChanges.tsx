import type { ReactNode } from "react";

import { selectedCardBorder, textPrimaryOnSurface } from "../../theme/classes";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import { TimedWords } from "../refs/dispatch-time";
import { PlanRows, type PlanRowsProps } from "./PlanRows";

export function PlannedChanges(props: PlanRowsProps): ReactNode {
  const { plan, rows } = props;
  if (rows.length === 0) return null;
  return (
    <section
      aria-label="Planned changes"
      className={`space-y-2 rounded-lg border-2 border-dashed p-3 ${selectedCardBorder}`}
      data-plan={plan.plan}
      data-testid="going-plan-on-page"
    >
      <h2 className={`text-sm font-semibold ${textPrimaryOnSurface}`}>Planned changes</h2>
      {plan.summary === "" ? null : (
        <p className={`text-sm ${textSecondaryOnSurface}`}>
          <TimedWords text={plan.summary} />
        </p>
      )}
      <PlanRows {...props} />
    </section>
  );
}
