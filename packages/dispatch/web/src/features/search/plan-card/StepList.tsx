import type { ReactNode } from "react";

import { occurrenceKeys } from "../../../lib/occurrence-keys";
import { successText } from "../../../theme/classes";
import { dangerText, textMutedOnSurface } from "../../../theme/shell-classes";
import { issueKeyParts } from "../../refs/issue-key-parts";
import { IssueKey, MarkIcon } from "./plan-parts";
import { type RunStep, stepWords } from "./step-words";

export function StepLabel({ label }: { readonly label: string }): ReactNode {
  return issueKeyParts(label).map((part) =>
    part.issue ? <IssueKey issue={part.text} key={part.at} /> : part.text
  );
}

function StepItem({ step }: { readonly step: RunStep }): ReactNode {
  const failed = step.failed !== undefined;
  return (
    <li className="flex min-w-0 items-start gap-2" data-plan-step-failed={failed ? "" : undefined}>
      {step.kind === "left" ? (
        <span
          aria-hidden="true"
          className={`inline-flex h-5 w-4 shrink-0 items-center justify-center ${textMutedOnSurface}`}
        >
          –
        </span>
      ) : (
        <span
          className={`inline-flex h-5 w-4 shrink-0 items-center justify-center ${failed ? dangerText : successText}`}
        >
          <MarkIcon kind={failed ? "failed" : "done"} />
        </span>
      )}
      <span className="min-w-0 break-words">
        <StepLabel label={stepWords(step)} />
      </span>
    </li>
  );
}

export function StepList({ steps }: { readonly steps: readonly RunStep[] }): ReactNode {
  const keys = occurrenceKeys(steps, (step) => step.label);
  return (
    <ul className="flex flex-col gap-1" data-plan-done-steps="">
      {steps.map((step, at) => (
        <StepItem key={keys[at]} step={step} />
      ))}
    </ul>
  );
}
