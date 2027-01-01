import { TextButton } from "@legion/design/ui";
import { type ReactNode, useId } from "react";
import { Link } from "react-router-dom";

import { ChevronIcon } from "../../../components/DisclosureToggle";
import { LabelPill } from "../../../components/Pill";
import { TruncatedText } from "../../../components/TruncatedText";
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
        className={`flex max-w-full flex-col text-sm font-medium md:w-fit md:flex-row md:gap-x-3 ${textSecondaryOnCanvas}`}
      >
        <Link
          className={`flex min-h-11 max-w-[calc(100%-2.75rem)] items-end self-start font-semibold md:max-w-80 md:items-center ${linkText} ${linkHoverText}`}
          id={nameId}
          to={buildMachinePath(machine.machine)}
        >
          <TruncatedText title={machine.machine}>{machine.machine}</TruncatedText>
        </Link>
        <TextButton
          aria-expanded={expanded}
          aria-labelledby={`${nameId} ${countsId}`}
          onClick={onToggle}
          tone="inherit"
          wrap
        >
          <span className="flex min-h-11 items-start gap-1 md:items-center">
            <span className="flex min-h-6 flex-wrap items-center gap-1" id={countsId}>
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
            <span
              className={`absolute end-0 bottom-full flex size-11 items-end justify-end md:static md:size-auto ${disclosureButtonText}`}
            >
              <span className="flex h-5 items-center">
                <ChevronIcon expanded={expanded} />
              </span>
            </span>
          </span>
        </TextButton>
      </div>
    </div>
  );
}
