import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import { DisclosureButton } from "@legion/design/ui";
import { type ReactNode, useId } from "react";
import { Link } from "react-router-dom";

import { LabelPill } from "../../../components/Pill";
import { TruncatedText } from "../../../components/TruncatedText";
import { textMutedOnCanvas } from "../../../theme/classes";
import { linkHoverText, linkText, textSecondaryOnCanvas } from "../../../theme/shell-classes";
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
        className={`flex max-w-full flex-col text-sm font-medium md:w-fit md:flex-row md:gap-x-3 ${textSecondaryOnCanvas}`}
      >
        <Link
          className={`flex min-h-11 max-w-full items-end self-start font-semibold md:max-w-80 md:items-center ${linkText} ${linkHoverText}`}
          id={nameId}
          to={buildMachinePath(machine.machine)}
        >
          <TruncatedText title={machine.machine}>{machine.machine}</TruncatedText>
        </Link>
        <div className="flex min-h-11 items-center">
          <DisclosureButton
            aria-labelledby={`${nameId} ${countsId}`}
            dense
            onClick={onToggle}
            open={expanded}
          >
            <span className="flex min-h-6 flex-wrap items-center gap-1" id={countsId}>
              <span className={`tabular-nums ${textMutedOnCanvas}`}>
                {sessionCountSentence(machine)}
                {matching === undefined ? "" : ` · ${matching} matching`}
              </span>
              {needsYou === 0 ? null : (
                <LabelPill>
                  {needsYou} {DISPATCH_NAMES.waiting_on_you.toLowerCase()}
                </LabelPill>
              )}
            </span>
          </DisclosureButton>
        </div>
      </div>
    </div>
  );
}
