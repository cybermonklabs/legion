import { createContext, type ReactNode, useContext } from "react";

import type { IssueSummary } from "../../api/types";
import {
  CappedGroup,
  type CappedGroupOpenState,
  type OpenedGroups,
} from "../../components/CappedGroup";
import { LabelPill } from "../../components/Pill";
import { TruncatedText } from "../../components/TruncatedText";

export const OpenedLabelsContext = createContext<OpenedGroups | undefined>(undefined);

export function LabelsGroup({
  className,
  issue,
}: {
  className: string;
  issue: Pick<IssueSummary, "key" | "labels">;
}): ReactNode {
  const held = useContext(OpenedLabelsContext);
  const labels = issue.labels ?? [];
  if (labels.length === 0) return null;
  const openState: CappedGroupOpenState = held === undefined ? {} : held.stateFor(issue.key);
  return (
    <CappedGroup
      className={`${className} [&>span]:min-w-0 [&>span]:max-w-full`}
      label="labels"
      name="labels"
      {...openState}
    >
      {labels.map((label) => (
        <LabelPill key={label}>
          <TruncatedText className="min-w-0" title={label}>
            {label}
          </TruncatedText>
        </LabelPill>
      ))}
    </CappedGroup>
  );
}
