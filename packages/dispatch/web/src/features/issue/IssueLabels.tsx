import { githubAddressURL, parseGitHubAddress } from "@legion/contracts/github-addresses";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useMemo, useState } from "react";

import { projectIssuesQuery } from "../../api/queries";
import type { ExternalLink } from "../../api/types";
import { CappedGroup } from "../../components/CappedGroup";
import { dsGhostControl, dsGhostControlStart } from "../../components/design-controls";
import { MultiSelect } from "../../components/MultiSelect";
import { type PageWords, usePageWords, withoutEllipsis } from "../../components/tooltips";
import { pageLabelChip, surfaceMutedStrongBg } from "../../theme/classes";
import {
  pageMutedText,
  secondaryButtonDisabledText,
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

/** The key of the issue's own `repo:` label, when it holds one: the label equal to `repo:` and
 *  the `<owner>/<repo>` of one of its links that is a GitHub issue address exactly as an import
 *  records it, `githubAddressURL` of what `parseGitHubAddress` reads, which Dispatch wrote when
 *  it imported the issue through the default project. The server keeps that label, whatever its
 *  length, when a replacement sends it back, and counts it toward no limit (R14), and it exempts
 *  that label alone (`ownRepoLabel` in `packages/envoy/internal/dispatch/api/issue_patch.go`),
 *  so the web reads the link as it does: beside a pull request, or beside an issue address
 *  spelled another way (`http:`, a trailing slash, a query, a fragment, the host in capitals), a
 *  `repo:` label is an ordinary label to both. Every such label, and every other `repo:` label, a
 *  person's or another issue's, is held to 20 labels and 40 characters, so the web counts what
 *  the server counts, and a save it allows is not refused. The server's pattern also takes links
 *  no import records, which this refuses, so beside one the web counts a label the server does
 *  not: the number 0, a number with a leading zero, a number past `Number.MAX_SAFE_INTEGER`, a
 *  `.` or `..` half, which `new URL` resolves away, and an owner or a name of other characters
 *  than a GitHub address holds. */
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

/** The issue's labels go back as the issue spells them, so its own `repo:` label is sent back
 *  unchanged, which is when the server keeps it. */
function saveLabels(draft: readonly string[], labels: readonly string[]): string[] {
  return [
    ...labels.filter((label) => includesLabel(draft, label)),
    ...draft.filter((label) => !includesLabel(labels, label)),
  ];
}

/** `main`'s name for the labels control: the name it answers to in every state outside
 *  `NoTooltips`, and inside while the control draws a label (`displayLabels`: the open popover's
 *  draft, else the issue's labels) and no save is in flight. The new page's `l` is listed under
 *  it (`slots/sidebar.tsx`). */
export const EDIT_LABELS_NAME = "Edit labels";

/** The name the labels control answers to, which the new issue page's add menu, its `l` key and
 *  its rows find it by inside `NoTooltips` rather than drawing a second one. `inside` is
 *  required: the control's state inside `NoTooltips`, or `null` outside it, where the name is
 *  `main`'s "Edit labels" in every state. Inside it carries the labels the control draws,
 *  whether a save is in flight, and the page's words (`ANSWER_LINES` and `CONTROL_LABELS`). With
 *  no label the name is the words the control draws, then the list's `control_name_to` and the
 *  issue's key ("Add a label to CORE-1", as the priority's is "Add a priority to CORE-1"), so a
 *  voice user saying what they read presses it (WCAG 2.5.3); with no key it is those words
 *  alone. With a label it is `main`'s "Edit labels". While a save is in flight the control draws
 *  `saving_labels` ("Saving labels…") whatever it holds, so the name is those words with their
 *  trailing ellipsis dropped, then the list's `control_name_of` and the issue's key ("Saving
 *  labels of CORE-1"), or those words alone with no key. The words are the page's list's, passed
 *  in rather than imported: the page names the control outside React from the list it imports,
 *  and this file imports nothing of that list (`components/tooltips.tsx`). */
export function labelsControlName(
  issueKey: string | undefined,
  inside: {
    readonly labels: readonly string[];
    readonly saving: boolean;
    readonly words: Pick<PageWords, "ANSWER_LINES" | "CONTROL_LABELS">;
  } | null
): string {
  if (inside === null) return EDIT_LABELS_NAME;
  const { words } = inside;
  if (inside.saving) {
    const said = withoutEllipsis(words.ANSWER_LINES.saving_labels);
    return issueKey === undefined
      ? said
      : `${said} ${words.CONTROL_LABELS.control_name_of} ${issueKey}`;
  }
  if (inside.labels.length > 0) return EDIT_LABELS_NAME;
  return issueKey === undefined
    ? words.CONTROL_LABELS.add_label
    : `${words.CONTROL_LABELS.add_label} ${words.CONTROL_LABELS.control_name_to} ${issueKey}`;
}

export interface IssueLabelsProps {
  /** The shape of each label's chip, for a host that draws labels in a shape of its own (the
   *  new issue page's Details draws the prototype's `.lchip`). Given, the labels wrap. */
  readonly chipClassName?: string;
  readonly disabled: boolean;
  /** The issue's external links, which name its own `repo:` label (`ownRepoLabelKey`). */
  readonly externalLinks: readonly ExternalLink[];
  /** The issue's key, `labelsControlName`'s first argument, which ends the control's name inside
   *  `NoTooltips` while the control draws no label (`displayLabels`: the open popover's draft,
   *  else `labels`) or a save is in flight. Outside `NoTooltips` it changes nothing. */
  readonly issueKey?: string;
  readonly labels: readonly string[];
  /** How many chips show before "+N": the layout rule's 10, and 3 where the sidebar's host
   *  reads a phone's width (the design's 11.2). */
  readonly max?: number;
  readonly onSave: (labels: string[]) => Promise<unknown>;
  readonly project: string;
  readonly saving: boolean;
  readonly variant?: "default" | "rail";
}

/** The issue header's labels: the current chips and the shared `MultiSelect`, which stages a
 *  draft while open and saves the final draft once, when it closes. Its groups, in this order:
 *  the chips with their "+N" (at most `max` before it), then the control that edits them.
 *  Inside `NoTooltips` (`components/tooltips.tsx`) it says the new issue page's words with
 *  their marks. */
export function IssueLabels({
  chipClassName,
  disabled,
  externalLinks,
  issueKey,
  labels,
  max,
  onSave,
  project,
  saving,
  variant = "default",
}: IssueLabelsProps): ReactNode {
  const page = usePageWords();
  const [open, setOpen] = useState(false);
  const [draft, setDraft] = useState<string[]>([]);
  const [inputError, setInputError] = useState<string | null>(null);
  // The same list the project's issues table and IssueBoard load for this project, so opening
  // the popover on a page that already has it fetches nothing.
  const issues = useQuery({ ...projectIssuesQuery(project, []), enabled: open });
  const ownLabelKey = ownRepoLabelKey(labels, externalLinks);
  // Every label over 40 characters but the issue's own `repo:` label, another issue's long
  // `repo:` label among them, is left out of the options: the server would refuse it.
  const options = useMemo(
    () =>
      uniqueLabels([
        ...draft,
        ...labels,
        ...(issues.data ?? []).flatMap((issue) => issue.labels ?? []),
      ])
        .filter((label) => label.length <= maxLabelLength || labelKey(label) === ownLabelKey)
        .sort((left, right) => {
          const selectedOrder =
            Number(includesLabel(draft, right)) - Number(includesLabel(draft, left));
          return selectedOrder === 0 ? left.localeCompare(right) : selectedOrder;
        }),
    [draft, issues.data, labels, ownLabelKey]
  );
  const displayLabels = open ? draft : labels;
  // Inside `NoTooltips` the control's name begins with the words it draws: "Add a label" with no
  // label (below), as the priority's "Add a priority to CORE-1" does, and "Saving labels…" while it
  // saves, so a voice user says what they read (WCAG 2.5.3 Label in Name).
  // `labelsControlName` builds that name, and the page finds the control by it. Given `null`
  // everywhere outside, it is `main`'s name.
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
        {/* The chips are capped on every surface: the sidebar holds them on both issue pages
            now, and the design caps each of its lists (11.2). */}
        <CappedGroup className="contents" label="labels" max={max} name="labels">
          {chips}
        </CappedGroup>
        <MultiSelect
          // Not disabled while it saves what the close committed: a disabled button cannot hold
          // focus, so Escape's return to the trigger would be undone by the save's own render.
          // `setOpenState` is what refuses to reopen until the save has landed, and `aria-disabled`
          // is how the reader is told it is busy without focus being taken away.
          ariaDisabled={saving}
          disabled={disabled}
          emptyMessage="No labels yet."
          error={inputError}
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
          // Inside `NoTooltips` each colour is one of the new issue page's: a label above is
          // its label chip (the prototype's `.lchip`), and this trigger its secondary control,
          // the page's muted words with no fill until the pointer is on it. A ghost control,
          // never an outlined button standing alone among the group's ghosts, and where it
          // starts the line - with no label before it - it hangs its own padding outside it
          // (the design's Part 5, 21.2 rules 1 and 3; the triage's items 28 and 30).
          triggerClassName={`${displayLabels.length === 0 ? dsGhostControlStart : dsGhostControl} text-xs whitespace-nowrap ${
            page === null
              ? `${secondaryButtonText} ${secondaryButtonDisabledText}`
              : `${pageMutedText} refused:text-page-quiet`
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
              {/* With no label the control says what it does, as the priority's says "Add a
                  priority": its row of Details already names the property, so the property's
                  name here drew "Labels" twice. */}
              {saving
                ? page.ANSWER_LINES.saving_labels
                : displayLabels.length === 0
                  ? page.CONTROL_LABELS.add_label
                  : "+"}
            </span>
          )}
        </MultiSelect>
      </div>
      {/* A refused save shows in the shell's pending-writes indicator, with every other write's
          (`PendingWritesIndicator`), and the popover's draft is gone with its close. */}
    </>
  );
}
