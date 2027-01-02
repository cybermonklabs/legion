import type { ReactNode } from "react";

import { MarkdownBody, sourceTableKey } from "../../refs/MarkdownBody";
import { WHOLE_TEXT } from "../../refs/task-comments";
import type { StepTaskRows } from "../../steps/steps-model";
import {
  Item,
  NothingYet,
  PAIR,
  PAIR_SECOND,
  StepItem,
  useView,
  type ViewStep,
  WaitLine,
  Words,
} from "./view-parts";
import { VIEW_WORDS } from "./view-words";

function StepState({ runs }: { readonly runs: StepTaskRows }): ReactNode {
  const newest = runs.rows.at(-1);
  if (newest === undefined) return null;
  const passed = runs.planned.filter((step) => step.state === "passed").length;
  const words =
    newest.state === "other"
      ? newest.result
      : newest.state === "passed" && passed < runs.planned.length
        ? VIEW_WORDS.passedOf(passed, runs.planned.length)
        : VIEW_WORDS.states[newest.state];
  return (
    <div
      className={`mt-1 text-xs ${newest.state === "failed" ? "text-page-failed" : "text-page-muted"}`}
      data-view-step-state=""
    >
      {words}
    </div>
  );
}

function Step({ step }: { readonly step: ViewStep }): ReactNode {
  const tableKey =
    step.source === undefined ? undefined : `${sourceTableKey(step.source)}:step:${step.id}`;
  return (
    <StepItem step={step}>
      <div className="min-w-0 text-sm leading-prose [overflow-wrap:anywhere] text-page-ink">
        <MarkdownBody
          markdown={step.text}
          source={step.source}
          tableKey={tableKey}
          taskComments={WHOLE_TEXT}
          tree={step.tree}
        />
      </div>
      {step.runs === undefined ? null : <StepState runs={step.runs} />}
    </StepItem>
  );
}

export function PlanView(): ReactNode {
  const { planEntries, tree } = useView();
  return planEntries.map((entry) => {
    const row = tree.rows.get(entry.requirement);
    if (row === undefined) return null;
    return (
      <div className={PAIR} data-view-requirement={row.id} key={row.id}>
        <Item row={row}>
          <Words row={row} tone="text-page-muted" />
          <WaitLine row={row} />
        </Item>
        <div className={PAIR_SECOND}>
          {entry.steps.length === 0 ? (
            <NothingYet data-view-no-step="" of="step" words={VIEW_WORDS.noStep} />
          ) : (
            entry.steps.map((step) => <Step key={step.id} step={step} />)
          )}
        </div>
      </div>
    );
  });
}
