import { MAX_ISSUE_ADVANCES } from "@legion/contracts/dispatch-api-constants";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useMemo, useState } from "react";
import { Link } from "react-router-dom";

import { apiErrorMessage, issuePatchRequest } from "../../api/client";
import { prioritiesQuery } from "../../api/queries";
import type { Issue, PriorityRow } from "../../api/types";
import { CappedGroup } from "../../components/CappedGroup";
import { dsGhostControl, dsGhostControlStart, dsHeight } from "../../components/design-controls";
import { MultiSelect } from "../../components/MultiSelect";
import { type PageWords, usePageWords, withoutEllipsis } from "../../components/tooltips";
import { pageFailedText } from "../../theme/classes";
import { dangerText, pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { useSidebarRefusal } from "../issue/IssueSidebar";
import { SHARED_CONTROL_LABELS } from "../issue/shared-page-words";
import { stoppedWriteNote } from "../writes/keyed-write";
import { endedStopped, useKeyedWrite } from "../writes/useKeyedWrite";
import { PriorityChip } from "./PriorityChip";
import { priorityName } from "./priorities-model";
import { priorityPath } from "./priority-routes";

function priorityPlaces(
  rows: readonly PriorityRow[]
): ReadonlyMap<string, { readonly place: number; readonly title: string }> {
  return new Map(rows.map((row, index) => [row.id, { place: index + 1, title: row.title }]));
}

export function addPriorityControlName(issueKey: string): string {
  return `Add a priority to ${issueKey}`;
}

export function priorityTriggerName(issueKey: string, adds: boolean): string {
  return adds ? addPriorityControlName(issueKey) : "Edit priorities";
}

export function savingPriorityTriggerName(
  issueKey: string,
  words: Pick<PageWords, "ANSWER_LINES" | "CONTROL_LABELS">
): string {
  return `${withoutEllipsis(words.ANSWER_LINES.saving_priorities)} ${words.CONTROL_LABELS.control_name_of} ${issueKey}`;
}

const PRIORITY_TRIGGER_AFTER_CHIP =
  "max-md:[[data-layout-group=advances]:has(>a:last-child)+&]:-ml-3 max-md:[[data-layout-group=advances]:has(>a:last-child)+&]:justify-start max-md:[[data-layout-group=advances]:has(>a:last-child)+&]:pl-2";

interface Draft {
  readonly ids: string[];
  readonly from: readonly string[];
  readonly revision: number;
}

export function IssuePriorityLine({
  disabled,
  inRow = false,
  issue,
  listMax,
}: {
  disabled: boolean;
  inRow?: boolean;
  issue: Pick<Issue, "advances" | "advances_revision" | "key">;
  listMax?: number;
}): ReactNode {
  const page = usePageWords();
  const inDetails = page !== null && inRow;
  const advances = issue.advances ?? [];
  const own = advances.filter((entry) => !entry.inherited).map((entry) => entry.id);
  const [draft, setDraft] = useState<Draft | null>(null);
  const [inputError, setInputError] = useState<string | null>(null);
  const open = draft !== null;
  const queryClient = useQueryClient();
  const priorities = useQuery({
    ...prioritiesQuery(),
    enabled: open || advances.length > 0,
  });
  const rows = useMemo(() => priorities.data?.priorities ?? [], [priorities.data]);
  const places = useMemo(() => priorityPlaces(rows), [rows]);
  const labelOf = (id: string) => {
    const known = places.get(id);
    return priorityName(id, known?.place, known?.title);
  };
  const write = useKeyedWrite({
    inline: true,
    label: () => `Advances of ${issue.key}`,
    target: () => `issue:${issue.key}`,
    request: (input: { advances: string[]; advances_revision: number }) =>
      issuePatchRequest(issue.key, input),
    onSettled: () => {
      const rereads = [
        queryClient.invalidateQueries({ queryKey: ["issue"] }),
        queryClient.invalidateQueries({ queryKey: ["priorities"] }),
      ];
      if (page === null) return;
      return Promise.all(rereads);
    },
  });
  const saving = write.isPending;

  const live = rows
    .map((row) => row.id)
    .filter((id) => !advances.some((entry) => entry.inherited && entry.id === id));
  const options = [...live, ...own.filter((id) => !live.includes(id))];

  const setOpen = (next: boolean) => {
    if (next) {
      if (disabled || saving) return;
      setDraft({ from: own, ids: [...own], revision: issue.advances_revision });
      setInputError(null);
      return;
    }
    if (draft === null) return;
    setDraft(null);
    setInputError(null);
    if (
      draft.ids.length !== draft.from.length ||
      draft.ids.some((id) => !draft.from.includes(id))
    ) {
      write.mutate({ advances: draft.ids, advances_revision: draft.revision });
    }
  };
  const changeDraft = (next: string[]) => {
    if (next.length > MAX_ISSUE_ADVANCES) {
      setInputError(
        page?.STATE_LINES.advances_at_cap ??
          `An issue advances at most ${MAX_ISSUE_ADVANCES} priorities.`
      );
      return;
    }
    setDraft((current) => (current === null ? current : { ...current, ids: next }));
    setInputError(null);
  };

  const failed = page === null ? dangerText : pageFailedText;
  const notSaved =
    page?.ANSWER_LINES.priorities_not_saved ?? "Could not save what this issue advances.";
  const stopped = endedStopped(write);
  const saveFailure = stopped
    ? stoppedWriteNote("what this issue advances", "saved", {
        anew: "It is read again, and adding or removing a priority sends a new write.",
      })
    : apiErrorMessage(write.error, notSaved);
  const failureIsPageWords = stopped || saveFailure === notSaved;
  useSidebarRefusal(write.error !== null && !stopped ? saveFailure : null);
  const addWords = inRow && advances.length === 0 ? SHARED_CONTROL_LABELS.add_priority : null;
  const savingWords = page !== null && saving ? page : null;
  const triggerName =
    savingWords === null
      ? priorityTriggerName(issue.key, addWords !== null)
      : savingPriorityTriggerName(issue.key, savingWords);

  const picker = (
    <MultiSelect
      ariaDisabled={saving}
      chevron={false}
      disabled={disabled}
      emptyMessage={
        priorities.isPending
          ? (page?.ANSWER_LINES.loading_priorities ?? "Loading priorities…")
          : "No priority to choose."
      }
      error={inputError}
      label="Priorities"
      onChange={changeDraft}
      onOpenChange={setOpen}
      open={open}
      optionLabel={labelOf}
      options={options}
      searchLabel={page?.CONTROL_LABELS.priority_to_advance ?? "Priority to advance"}
      selected={draft?.ids ?? own}
      triggerAriaLabel={triggerName}
      triggerClassName={
        page === null
          ? `${addWords === null ? `${dsGhostControl} w-7 justify-center px-0 pointer-coarse:w-9` : dsGhostControlStart} max-md:relative ${PRIORITY_TRIGGER_AFTER_CHIP}`
          : `ds-control inline-flex ${dsHeight} shrink-0 items-center rounded-md px-2 text-sm whitespace-nowrap outline-none ${addWords === null ? "" : "-ml-2 "}${pageMutedText} not-refused:hover:bg-page-mark not-refused:hover:text-page-ink refused:cursor-not-allowed`
      }
    >
      {page === null ? (
        <span>{addWords ?? "+"}</span>
      ) : (
        <span {...page.pageChrome}>
          {savingWords === null ? (addWords ?? "+") : savingWords.ANSWER_LINES.saving_priorities}
        </span>
      )}
    </MultiSelect>
  );
  const refusals = (
    <>
      {priorities.isError ? (
        <span
          className={`${page === null ? "max-w-full [overflow-wrap:anywhere] " : ""}text-xs ${failed}`}
          role="alert"
          {...page?.pageChrome}
        >
          {page?.ANSWER_LINES.priorities_unreadable ?? "Could not load the priorities."}
        </span>
      ) : null}
      {write.error === null ? null : (
        <span
          className={`max-w-full [overflow-wrap:anywhere] text-xs ${failed}`}
          role="alert"
          {...(failureIsPageWords ? page?.pageChrome : page?.authorText)}
        >
          {saveFailure}
        </span>
      )}
    </>
  );

  if (page === null)
    return (
      // biome-ignore lint/a11y/useSemanticElements: the chips are links and a picker's trigger, which no form's fieldset holds; the group names them for a screen reader, since no word on the row does.
      <div
        aria-label="Advances"
        className="flex max-w-full flex-wrap items-center gap-1 max-md:gap-x-3"
        data-testid="issue-advances"
        role="group"
      >
        <CappedGroup className="contents" label="priorities" max={listMax} name="advances">
          {advances.map((entry) => {
            const known = places.get(entry.id);
            return (
              <PriorityChip
                id={entry.id}
                inherited={entry.inherited}
                key={entry.id}
                place={known?.place}
                title={known?.title}
              />
            );
          })}
        </CappedGroup>
        {picker}
        {refusals}
      </div>
    );
  const pageEntries = advances.map((entry) => (
    <span className="flex min-w-0 items-center gap-1" key={entry.id}>
      <Link
        className={`dispatch-inline-link min-w-0 [overflow-wrap:anywhere] underline ${pageInkText}`}
        to={priorityPath(entry.id)}
        {...page.authorText}
      >
        {labelOf(entry.id)}
      </Link>
      {entry.inherited ? (
        <span className={`shrink-0 text-xs ${pageQuietText}`} {...page.pageChrome}>
          {page.CONTROL_LABELS.advances_inherited}
        </span>
      ) : null}
    </span>
  ));
  return (
    <div
      className={`flex min-w-0 flex-wrap items-center gap-2 text-sm ${inDetails ? pageInkText : pageMutedText}`}
      data-testid={inDetails ? undefined : "issue-advances"}
    >
      {advances.length === 0 || inDetails ? null : (
        <span className="font-medium" {...page.pageChrome}>
          {page.PROPERTY_LABELS.advances}
        </span>
      )}
      {listMax === undefined ? pageEntries : (
        <CappedGroup className="contents" label="priorities" max={listMax} name="advances">
          {pageEntries}
        </CappedGroup>
      )}
      {picker}
      {refusals}
    </div>
  );
}
