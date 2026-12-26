import { githubAddressURL, parseGitHubAddress } from "@legion/contracts/github-addresses";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useMemo, useState } from "react";

import { projectLabelsQuery } from "../../api/queries";
import type { ExternalLink } from "../../api/types";
import { CappedGroup } from "../../components/CappedGroup";
import { MultiSelect } from "../../components/MultiSelect";
import { type PageWords, usePageWords, withoutEllipsis } from "../../components/tooltips";
import { pageLabelChip, pagePaperBg, surfaceMutedStrongBg } from "../../theme/classes";
import {
  pageLineBorder,
  pageMutedText,
  secondaryButtonBorder,
  secondaryButtonDisabledText,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";

const maxLabelLength = 40;
const maxLabels = 20;

function labelKey(label: string): string {
  return label.toLowerCase();
}

function uniqueLabels(labels: readonly string[]): string[] {
  const result: string[] = [];
  const seen = new Set<string>();
  for (const rawLabel of labels) {
    const label = rawLabel.trim();
    if (label === "" || seen.has(labelKey(label))) continue;
    seen.add(labelKey(label));
    result.push(label);
  }
  return result;
}

function includesLabel(labels: readonly string[], label: string): boolean {
  return labels.some((current) => labelKey(current) === labelKey(label));
}

function ownRepoLabelKey(
  labels: readonly string[],
  externalLinks: readonly ExternalLink[]
): string | undefined {
  const repoKeys = new Set(
    externalLinks.flatMap((link) => {
      const address = parseGitHubAddress(link.url);
      return address?.kind === "issue" && githubAddressURL(address) === link.url
        ? [labelKey(`repo:${address.owner}/${address.name}`)]
        : [];
    })
  );
  return labels.map(labelKey).find((key) => repoKeys.has(key));
}

function labelsMatch(left: readonly string[], right: readonly string[]): boolean {
  const leftKeys = new Set<string>();
  const rightKeys = new Set<string>();
  for (const label of left) leftKeys.add(labelKey(label));
  for (const label of right) rightKeys.add(labelKey(label));
  if (leftKeys.size !== rightKeys.size) return false;
  for (const label of leftKeys) {
    if (!rightKeys.has(label)) return false;
  }
  return true;
}

function saveLabels(draft: readonly string[], labels: readonly string[]): string[] {
  return [
    ...labels.filter((label) => includesLabel(draft, label)),
    ...draft.filter((label) => !includesLabel(labels, label)),
  ];
}

const editLabelsName = "Edit labels";

export function labelsControlName(
  issueKey: string | undefined,
  inside: {
    readonly labels: readonly string[];
    readonly saving: boolean;
    readonly words: Pick<PageWords, "ANSWER_LINES" | "CONTROL_LABELS">;
  } | null
): string {
  if (inside === null) return editLabelsName;
  const { words } = inside;
  if (inside.saving) {
    const said = withoutEllipsis(words.ANSWER_LINES.saving_labels);
    return issueKey === undefined
      ? said
      : `${said} ${words.CONTROL_LABELS.control_name_of} ${issueKey}`;
  }
  if (inside.labels.length > 0) return editLabelsName;
  return issueKey === undefined
    ? words.CONTROL_LABELS.add_label
    : `${words.CONTROL_LABELS.add_label} ${words.CONTROL_LABELS.control_name_to} ${issueKey}`;
}

export interface IssueLabelsProps {
  readonly chipClassName?: string;
  readonly disabled: boolean;
  readonly externalLinks: readonly ExternalLink[];
  readonly issueKey?: string;
  readonly labels: readonly string[];
  readonly onSave: (labels: string[]) => Promise<unknown>;
  readonly project: string;
  readonly saving: boolean;
  readonly variant?: "default" | "rail";
}

export function IssueLabels({
  chipClassName,
  disabled,
  externalLinks,
  issueKey,
  labels,
  onSave,
  project,
  saving,
  variant = "default",
}: IssueLabelsProps): ReactNode {
  const page = usePageWords();
  const [open, setOpen] = useState(false);
  const [draft, setDraft] = useState<string[]>([]);
  const [inputError, setInputError] = useState<string | null>(null);
  const projectLabels = useQuery({ ...projectLabelsQuery(project), enabled: open });
  const ownLabelKey = ownRepoLabelKey(labels, externalLinks);
  const options = useMemo(
    () =>
      uniqueLabels([...draft, ...labels, ...(projectLabels.data ?? [])])
        .filter((label) => label.length <= maxLabelLength || labelKey(label) === ownLabelKey)
        .sort((left, right) => {
          const selectedOrder =
            Number(includesLabel(draft, right)) - Number(includesLabel(draft, left));
          return selectedOrder === 0 ? left.localeCompare(right) : selectedOrder;
        }),
    [draft, labels, ownLabelKey, projectLabels.data]
  );
  const displayLabels = open ? draft : labels;
  const triggerName = labelsControlName(
    issueKey,
    page === null ? null : { labels: displayLabels, saving, words: page }
  );

  const setOpenState = useCallback(
    (next: boolean) => {
      if (next) {
        if (disabled || saving) return;
        setDraft([...labels]);
        setInputError(null);
        setOpen(true);
        return;
      }
      if (!open) return;
      const nextLabels = saveLabels(draft, labels);
      setOpen(false);
      setInputError(null);
      if (!labelsMatch(nextLabels, labels)) {
        void onSave(nextLabels).catch(() => undefined);
      }
    },
    [disabled, draft, labels, onSave, open, saving]
  );
  const changeDraft = (next: string[]) => {
    if (next.filter((label) => labelKey(label) !== ownLabelKey).length > maxLabels) {
      setInputError(`An issue can have at most ${maxLabels} labels.`);
      return;
    }
    setDraft(next);
    setInputError(null);
  };
  const createLabel = (value: string) => {
    const label = value.trim();
    if (label.length === 0 || label.length > maxLabelLength) {
      setInputError(`Labels must be 1–${maxLabelLength} characters.`);
      return;
    }
    if (includesLabel(draft, label)) {
      setInputError(null);
      return;
    }
    changeDraft([...draft, label]);
  };
  const chips = displayLabels.map((label) => (
    <span
      className={
        page === null
          ? chipClassName === undefined
            ? `inline-flex min-h-11 max-w-full items-center rounded-full px-3 py-1 text-xs font-medium [overflow-wrap:anywhere] sm:min-h-7 sm:px-2 ${surfaceMutedStrongBg} ${textSecondaryOnSurface}`
            : `inline-flex shrink-0 items-center whitespace-nowrap ${chipClassName}`
          : chipClassName === undefined
            ? `inline-flex min-h-11 max-w-full items-center rounded-full px-3 py-1 text-xs font-medium [overflow-wrap:anywhere] sm:min-h-7 sm:px-2 ${pageLabelChip}`
            : `inline-flex max-w-full items-center [overflow-wrap:anywhere] ${chipClassName}`
      }
      key={label}
      {...page?.authorText}
    >
      {label}
    </span>
  ));

  return (
    <>
      <div
        className={
          variant === "rail"
            ? "relative flex min-w-0 flex-wrap items-center gap-1"
            : "relative mt-2 flex flex-wrap items-center gap-2"
        }
        data-testid="issue-labels"
      >
        {page === null ? (
          <CappedGroup className="contents" label="labels" name="labels">
            {chips}
          </CappedGroup>
        ) : (
          chips
        )}
        <MultiSelect
          ariaDisabled={saving}
          disabled={disabled}
          emptyMessage="No labels yet."
          error={inputError ?? (projectLabels.isError ? "Could not load project labels." : null)}
          label="Labels"
          onChange={changeDraft}
          onCreate={createLabel}
          onOpenChange={setOpenState}
          onQueryChange={() => setInputError(null)}
          open={open}
          options={options}
          searchLabel="Search or create label"
          selected={draft}
          triggerAriaLabel={triggerName}
          triggerClassName={`min-h-11 shrink-0 rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2 ${
            page === null
              ? `${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText}`
              : `${pageLineBorder} ${pagePaperBg} ${pageMutedText} refused:text-page-quiet`
          }`}
        >
          {page === null ? (
            saving ? (
              "Saving labels…"
            ) : displayLabels.length === 0 ? (
              "Labels"
            ) : (
              "+"
            )
          ) : (
            <span {...page.pageChrome}>
              {}
              {saving
                ? page.ANSWER_LINES.saving_labels
                : displayLabels.length === 0
                  ? page.CONTROL_LABELS.add_label
                  : "+"}
            </span>
          )}
        </MultiSelect>
      </div>
      {}
    </>
  );
}
