import type { IssueSummary } from "@legion/contracts";
import { createContext, type ReactNode, useContext } from "react";
import { pageLabelChip, surfaceMutedStrongBg } from "../../theme/classes";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import { CappedGroup, type CappedGroupOpenState, type OpenedGroups } from "../CappedGroup";
import { LabelPill } from "../Pill";
import { TruncatedText } from "../TruncatedText";
import { type PageWords, usePageWords } from "../tooltips";

export const OpenedLabelsContext = createContext<OpenedGroups | undefined>(undefined);

export function LabelsGroup({
  className,
  issue,
  max,
}: {
  className: string;
  issue: Pick<IssueSummary, "key" | "labels">;
  max?: number;
}): ReactNode {
  const held = useContext(OpenedLabelsContext);
  const labels = issue.labels ?? [];
  if (labels.length === 0) return null;
  const openState: CappedGroupOpenState = held === undefined ? {} : held.stateFor(issue.key);
  return (
    <CappedGroup
      className={`${className} [&>span]:min-w-0 [&>span]:max-w-full`}
      data-list-part="labels"
      data-list-form="group"
      label="labels"
      max={max}
      name="labels"
      title={max === undefined ? undefined : labels.join(", ")}
      {...openState}
    >
      {labels.map((label) => (
        <LabelPill key={label}>
          <TruncatedText className="min-w-0" title={max === undefined ? label : undefined}>
            {label}
          </TruncatedText>
        </LabelPill>
      ))}
    </CappedGroup>
  );
}

export function LabelsInline({ labels }: { labels: readonly string[] }): ReactNode {
  return labels.map((label) => (
    <LabelPill data-list-part="labels" data-list-form="inline" key={label}>
      {label}
    </LabelPill>
  ));
}

export type LabelChipShape = "default" | "details";

const detailsChip = `min-h-5 rounded-md border px-1 text-xs font-medium ${pageLabelChip}`;

export function EditorLabels({
  chip = "default",
  labels,
}: {
  chip?: LabelChipShape;
  labels: readonly string[];
}): ReactNode {
  const page = usePageWords();
  const chips = labels.map((label) => (
    <span
      className={
        page === null
          ? chip === "default"
            ? `inline-flex min-h-11 max-w-full items-center rounded-full px-3 py-1 text-xs font-medium [overflow-wrap:anywhere] sm:min-h-7 sm:px-2 ${surfaceMutedStrongBg} ${textSecondaryOnSurface}`
            : `inline-flex shrink-0 items-center whitespace-nowrap ${detailsChip}`
          : chip === "default"
            ? `inline-flex min-h-11 max-w-full items-center rounded-full px-3 py-1 text-xs font-medium [overflow-wrap:anywhere] sm:min-h-7 sm:px-2 ${pageLabelChip}`
            : `inline-flex max-w-full items-center [overflow-wrap:anywhere] ${detailsChip}`
      }
      data-list-part="labels"
      data-list-form={chip === "details" ? "details" : "editor"}
      key={label}
      {...page?.authorText}
    >
      {label}
    </span>
  ));
  return page === null ? (
    <CappedGroup className="contents" label="labels" name="labels">
      {chips}
    </CappedGroup>
  ) : (
    chips
  );
}

export function HeaderLabelChip({
  label,
  words,
}: {
  label: string;
  words: Pick<PageWords, "authorText">;
}): ReactNode {
  return (
    <span
      className={`inline-flex shrink-0 items-center whitespace-nowrap ${detailsChip}`}
      data-header-label=""
      data-list-part="labels"
      data-list-form="header"
      {...words.authorText}
    >
      {label}
    </span>
  );
}
