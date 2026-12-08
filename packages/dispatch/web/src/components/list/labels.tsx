import { createContext, type ReactNode, useContext } from "react";

import type { IssueSummary } from "../../api/types";
import { pageLabelChip, surfaceMutedStrongBg } from "../../theme/classes";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import { CappedGroup, type CappedGroupOpenState, type OpenedGroups } from "../CappedGroup";
import { LabelPill } from "../Pill";
import { TruncatedText } from "../TruncatedText";
import { type PageWords, usePageWords } from "../tooltips";

/** Which issues' labels the reader opened past their "+N", by issue key (`useOpenedGroups`). The
 *  table or the board holds it, not the labels: the table draws only the rows in its window, so a
 *  row that scrolls out unmounts its cell, and the board draws a card again when it moves between
 *  columns or lanes; labels a reader opened would fold again either way. */
export const OpenedLabelsContext = createContext<OpenedGroups | undefined>(undefined);

/** An issue's labels as a list row or a card reads them, one group: a list as long as the issue's
 *  data, so the first ten, then "+N", wrapping inside the group. A label with no break in it
 *  shortens to an ellipsis inside its own pill, with the whole label as its title. Which issues'
 *  labels are open is the `OpenedLabelsContext` holder's, where there is one. Read-only: the
 *  issue page's labels, which a reader edits, are `features/issue/IssueLabels.tsx`. */
export function LabelsGroup({
  className,
  issue,
}: {
  /** The group's own box: a flex row that wraps, bounded by its host. */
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
      data-list-part="labels"
      data-list-form="group"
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

/** The preview's labels, each keeping its pill and its key with no group box. */
export function LabelsInline({ labels }: { labels: readonly string[] }): ReactNode {
  return labels.map((label) => (
    <LabelPill data-list-part="labels" data-list-form="inline" key={label}>
      {label}
    </LabelPill>
  ));
}

/** The issue editor's two chip shapes; a host chooses a shape, never its own classes. */
export type LabelChipShape = "default" | "details";

const detailsChip = `rounded-md border px-[7px] text-xs leading-[18px] font-medium ${pageLabelChip}`;

/** The editor's chips, capped outside the page and uncapped inside it, before its picker. */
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

/** One chip in the header's measured labels line; the header keeps the fit calculation. */
export function HeaderLabelChip({
  label,
  words,
}: {
  label: string;
  words: Pick<PageWords, "authorText">;
}): ReactNode {
  return (
    <span
      className={`inline-flex shrink-0 items-center rounded-md border px-[7px] text-xs leading-[18px] font-medium whitespace-nowrap ${pageLabelChip}`}
      data-header-label=""
      data-list-part="labels"
      data-list-form="header"
      {...words.authorText}
    >
      {label}
    </span>
  );
}
