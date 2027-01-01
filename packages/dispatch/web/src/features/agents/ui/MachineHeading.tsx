import { TextButton } from "@legion/design/ui";
import { type ReactNode, useId } from "react";
import { Link } from "react-router-dom";

import { ChevronIcon } from "../../../components/DisclosureToggle";
import { LabelPill } from "../../../components/Pill";
import { textMutedOnCanvas } from "../../../theme/classes";
import {
  disclosureButtonText,
  linkHoverText,
  linkText,
  textSecondaryOnCanvas,
} from "../../../theme/shell-classes";
import { type MachineSummary, sessionCountSentence } from "../../machines/machine-model";
import { buildMachinePath } from "../../refs/routes";

export function MachineHeading({
  expanded,
  machine,
  matching,
  needsYou,
  onToggle,
  section,
}: {
  expanded: boolean;
  machine: MachineSummary;
  matching: number | undefined;
  needsYou: number;
  onToggle: () => void;
  section: string;
}): ReactNode {
  const nameId = useId();
  const countsId = useId();
  return (
    <div data-agent-fold={section} data-testid="agents-machine-heading">
      <div
        className={`flex w-fit max-w-full flex-wrap items-center gap-x-3 text-sm font-medium ${textSecondaryOnCanvas}`}
      >
        <Link
          className={`inline-flex min-h-11 min-w-0 max-w-full items-center font-semibold ${linkText} ${linkHoverText}`}
          id={nameId}
          to={buildMachinePath(machine.machine)}
        >
          <span className="min-w-0 wrap-anywhere">{machine.machine}</span>
        </Link>
        <TextButton
          aria-expanded={expanded}
          aria-labelledby={`${nameId} ${countsId}`}
          onClick={onToggle}
          tone="inherit"
          wrap
        >
          <span className="flex min-h-11 items-center gap-1">
            <span className="flex flex-wrap items-center gap-1" id={countsId}>
              <span className={`tabular-nums ${textMutedOnCanvas}`}>
                {sessionCountSentence(machine)}
                {matching === undefined ? "" : ` · ${matching} matching`}
              </span>
              {needsYou === 0 ? null : (
                <LabelPill>
                  {needsYou} {needsYou === 1 ? "needs" : "need"} you
                </LabelPill>
              )}
            </span>
            <span className={disclosureButtonText}>
              <ChevronIcon expanded={expanded} />
            </span>
          </span>
        </TextButton>
      </div>
    </div>
  );
}
