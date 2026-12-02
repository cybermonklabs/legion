import { type ReactNode, useState } from "react";

import { MultiSelect } from "../../components/MultiSelect";
import {
  borderDefault,
  dangerText,
  focusVisibleRing,
  surfaceMutedBg,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { INBOX_FILTER_FIELDS, type InboxFilterField } from "../refs/page-routes";
import {
  INBOX_PRIORITY_VALUES,
  INBOX_TYPE_VALUES,
  INBOX_URGENCY_VALUES,
  NO_FILTER_VALUE,
} from "../refs/routes";
import { AssigneeFilter } from "./AssigneeFilter";
import {
  DIMENSION_LABELS,
  dimensionValue,
  dimensionValueLabel,
  filterCounts,
  inFieldFilter,
} from "./grouping";
import type { InboxListRow } from "./list-row";
import { MARK_ALL_REFUSED_TEXT, MARK_ALL_STOPPED_TEXT, type MarkAllRead } from "./mark-all";
import { EVERYONE_FILTER_VALUE, inAssigneeFilter, UNASSIGNED_FILTER_VALUE } from "./sections";
import { ViewMenu, type ViewMenuProps } from "./ViewMenu";

/** The bar's popovers, each of which opens alone: one of the five filter fields, the assignee
 *  picker beside them, or the **View** menu. */
export type InboxPopover = InboxFilterField | "assignee" | "view";

/** The chrome **Filter** and **Mark all read** share. The **View** trigger's is deliberately
 *  its own: it carries no focus ring, since its panel takes the focus. */
const BAR_BUTTON_CLASS = `min-h-11 rounded-lg border px-3 py-2 text-sm font-semibold outline-none focus-visible:ring-2 ${focusVisibleRing} ${borderDefault} ${surfaceMutedBg} ${textSecondaryOnCanvas}`;

/** The chosen values of every field the address carries as a comma list. */
export type InboxFilters = Partial<Record<InboxFilterField, readonly string[]>>;

/** One removable thing the reader narrowed the list by. */
interface FilterToken {
  key: string;
  label: string;
  remove: () => void;
}

/** The values a field offers, in the order its popover lists them. Project is the one field
 *  whose vocabulary is the workspace's, so it is read off the rows themselves. */
function fieldOptions(
  field: InboxFilterField,
  rows: readonly InboxListRow[],
  viewer: string,
  chosen: readonly string[]
): string[] {
  let listed: readonly string[];
  if (field === "priority") listed = INBOX_PRIORITY_VALUES;
  else if (field === "urgency") listed = INBOX_URGENCY_VALUES;
  else if (field === "type") listed = INBOX_TYPE_VALUES;
  else {
    const keys = new Set<string>();
    for (const row of rows) {
      const value = dimensionValue(row, "project", viewer);
      if (value !== NO_FILTER_VALUE) keys.add(value);
    }
    listed = [...keys].sort((left, right) => left.localeCompare(right)).concat(NO_FILTER_VALUE);
  }
  // A value the address carries that this list has no row for is still a row of the popover,
  // so the reader can always see what they are filtering by and switch it off.
  return [...listed, ...chosen.filter((value) => !listed.includes(value))];
}

/** `filters` with `field` holding `chosen`, and no entry for the field where `chosen` is empty. */
function withField(
  filters: InboxFilters,
  field: InboxFilterField,
  chosen: readonly string[]
): InboxFilters {
  const next: InboxFilters = { ...filters };
  if (chosen.length === 0) delete next[field];
  else next[field] = chosen;
  return next;
}

/**
 * The tokens of whatever the reader narrowed the list by, each one the way to remove it, and
 * **Clear filters**: the `?agent=` chip, a token per value of the five fields, and the assignee
 * tokens. Nothing while the list is not narrowed. Beneath the bar's controls (`InboxBar`'s
 * `tokens`), and on a phone under the page's one bar rather than inside its options, so a
 * narrowed list always says it is narrowed.
 */
export function InboxFilterTokens({
  agentToken,
  assignees,
  filters,
  onAssigneesChange,
  onClearAll,
  onFiltersChange,
}: {
  /** The `?agent=` chip, as the Inbox draws it (an `AgentName` whose control clears the
   *  filter, with the agent's live link beside it): one of the tokens, and the only one this
   *  does not build for itself, because naming an agent is `AgentName`'s job. */
  agentToken: ReactNode;
  /** `?assignee=` as the address carries it: undefined is the default, the reader alone. */
  assignees: readonly string[] | undefined;
  filters: InboxFilters;
  onAssigneesChange: (next: readonly string[] | undefined) => void;
  /** Clears the agent with its section, the filter fields and the assignee in one change of the
   *  address: changes made one after another would each start from the address before the
   *  others. */
  onClearAll: () => void;
  onFiltersChange: (next: InboxFilters) => void;
}): ReactNode {
  const tokens: FilterToken[] = [];
  for (const field of INBOX_FILTER_FIELDS) {
    const chosen = filters[field] ?? [];
    for (const value of chosen) {
      tokens.push({
        key: `${field}:${value}`,
        label: `${DIMENSION_LABELS[field]}: ${dimensionValueLabel(field, value)}`,
        remove: () =>
          onFiltersChange(
            withField(
              filters,
              field,
              chosen.filter((current) => current !== value)
            )
          ),
      });
    }
  }
  if (assignees !== undefined) {
    if (assignees.length === 0) {
      tokens.push({
        key: `assignee:${EVERYONE_FILTER_VALUE}`,
        label: "Assignee: everyone",
        remove: () => onAssigneesChange(undefined),
      });
    }
    for (const value of assignees) {
      tokens.push({
        key: `assignee:${value}`,
        label: `Assignee: ${value === UNASSIGNED_FILTER_VALUE ? "Unassigned" : value}`,
        remove: () => {
          const kept = assignees.filter((current) => current !== value);
          onAssigneesChange(kept.length === 0 ? undefined : kept);
        },
      });
    }
  }
  if (agentToken === undefined && tokens.length === 0) return null;
  return (
    <div className="flex flex-wrap items-center gap-2" data-inbox-filter-tokens="">
      {agentToken}
      {tokens.map((token) => (
        <button
          aria-label={`Remove filter ${token.label}`}
          className={`inline-flex min-h-11 shrink-0 items-center gap-1 rounded-full border px-3 text-xs font-medium outline-none focus-visible:ring-2 ${focusVisibleRing} ${borderDefault} ${surfaceMutedBg} ${textSecondaryOnCanvas}`}
          data-inbox-filter-token={token.key}
          key={token.key}
          onClick={token.remove}
          type="button"
        >
          {token.label}
          <span aria-hidden="true">×</span>
        </button>
      ))}
      <button
        className={`min-h-11 rounded-lg px-2 text-xs font-medium outline-none focus-visible:ring-2 ${focusVisibleRing} ${textSecondaryOnCanvas}`}
        data-inbox-clear-filters=""
        onClick={onClearAll}
        type="button"
      >
        Clear filters
      </button>
    </div>
  );
}

/**
 * The one bar above the Inbox's list: **Filter** at the left, **View** at the right end, and
 * beneath them `tokens`, the tokens of whatever the reader narrowed the list by
 * (`InboxFilterTokens`). It is a sibling of the scrolling list rather than an item in it, so it
 * stays put while the list moves.
 *
 * `lead` and `trail` are what the page puts on that same row beside the bar's own controls: at
 * the Inbox's middle widths the head is one row, so the search box comes in as `lead`, before
 * **Filter**, and the Blocked control and the link to the answers page as `trail`, after it
 * (spec R2 v12, c-fixes row 27). The row never wraps there: every control on it is 44 px tall,
 * and a wrap would push the list past the 128 px the card and the first row stand within.
 *
 * **Filter** opens the five fields the Inbox filters by - priority, urgency, type, project and
 * assignee - each a searchable multi-select whose rows carry how many rows that value holds.
 * Every field's counts are taken under the OTHER four fields' filters, so a value the narrowed
 * list has something for never reads 0 and ticking one never empties the list by surprise.
 */
export function InboxBar({
  filters,
  lead,
  markAll,
  onAssigneesChange,
  onFiltersChange,
  onPopoverOpenChange,
  rows,
  selection,
  tokens,
  trail,
  view,
  viewer,
}: {
  filters: InboxFilters;
  /** What stands on the bar's row before **Filter**, and nothing where the page draws it on a
   *  row of its own: the search box at the Inbox's middle widths. */
  lead?: ReactNode;
  /** The list's own **Mark all read** (`mark-all.ts`): the bar offers it while there is an
   *  unread Reply or Agent row to mark, and says so when a press was refused or stopped. */
  markAll: MarkAllRead;
  onAssigneesChange: (next: readonly string[] | undefined) => void;
  onFiltersChange: (next: InboxFilters) => void;
  /** Which of the bar's popovers is open, or undefined for none. The Inbox's Escape binding
   *  stands down while one is - one press closes the popover rather than also clearing what
   *  the reader marked - and the **View** menu's own number is not read until it has been
   *  opened. */
  onPopoverOpenChange: (open: InboxPopover | undefined) => void;
  /** Every row the list could hold before these five fields narrow it: what the counts count. */
  rows: readonly InboxListRow[];
  /** Who the list is for, as the assignee filter resolves it (the reader alone by default). */
  selection: readonly string[];
  /** What stands beneath the controls: the filter tokens, or nothing where the page draws them
   *  elsewhere. */
  tokens: ReactNode;
  /** What stands on the bar's row after its own controls and before **View**, and nothing
   *  where the page draws those elsewhere: at the Inbox's middle widths the Blocked control
   *  and the link to the answers page. */
  trail?: ReactNode;
  /** Everything the **View** menu shows and changes, which the bar only hands on. */
  view: Omit<ViewMenuProps, "onOpenChange" | "open">;
  viewer: string;
}): ReactNode {
  const [fieldsOpen, setFieldsOpen] = useState(false);
  /** Which single popover is open: one of the five fields, the View menu, or none. */
  const [openControl, setOpenControl] = useState<InboxPopover | undefined>(undefined);
  const openPopover = (name: InboxPopover, open: boolean) => {
    setOpenControl(open ? name : undefined);
    onPopoverOpenChange(open ? name : undefined);
  };

  /** Whether a row survives every filter but `field`'s own, which is what that field counts
   *  against: a reader opening Priority is told what each priority holds inside the list they
   *  have already narrowed. */
  const matchesOthers = (row: InboxListRow, field: InboxFilterField | "assignee"): boolean =>
    INBOX_FILTER_FIELDS.every(
      (other) => other === field || inFieldFilter(row, other, filters[other], viewer)
    ) &&
    (field === "assignee" || inAssigneeFilter(row, selection, viewer));

  const chooseField = (field: InboxFilterField, chosen: readonly string[]) =>
    onFiltersChange(withField(filters, field, chosen));

  return (
    <div className="space-y-2" data-inbox-bar="">
      <div className="flex flex-wrap items-center gap-2">
        {lead}
        <button
          aria-expanded={fieldsOpen}
          className={BAR_BUTTON_CLASS}
          data-inbox-filter=""
          onClick={() => setFieldsOpen((open) => !open)}
          type="button"
        >
          Filter
        </button>
        {/* Between **Filter** and **View**, and only while the list holds an unread Reply or
            Agent row. It asks nothing first: the rows go, and a refusal brings them back. */}
        {markAll.offered ? (
          <button
            className={BAR_BUTTON_CLASS}
            data-inbox-mark-all=""
            onClick={markAll.markAll}
            type="button"
          >
            Mark all read
          </button>
        ) : null}
        {markAll.failure === "refused" ? (
          <p className={`text-sm ${dangerText}`} data-inbox-mark-all-refused="" role="alert">
            {MARK_ALL_REFUSED_TEXT}
          </p>
        ) : markAll.failure === "stopped" ? (
          // A press the reader stopped may have marked the rows: no refusal, and the list is read
          // again rather than brought back.
          <p className={`text-sm ${dangerText}`} data-inbox-mark-all-stopped="" role="alert">
            {MARK_ALL_STOPPED_TEXT}
          </p>
        ) : null}
        {trail}
        {/* The right end of the row. */}
        <div className="ml-auto">
          <ViewMenu
            {...view}
            onOpenChange={(open) => openPopover("view", open)}
            open={openControl === "view"}
          />
        </div>
      </div>
      {fieldsOpen ? (
        <div className="flex flex-wrap items-center gap-2" data-inbox-filter-fields="">
          {INBOX_FILTER_FIELDS.map((field) => {
            const chosen = filters[field] ?? [];
            const counts = filterCounts(rows, field, (row) => matchesOthers(row, field), viewer);
            return (
              <MultiSelect
                // Main's look, which draws no chevron, until a piece of INFRA-3135 converts this
                // page.
                chevron={false}
                // Main's keys on the trigger, until a piece of INFRA-3135 converts this page.
                triggerKeys="page"
                emptyMessage={`No matching ${DIMENSION_LABELS[field].toLowerCase()}.`}
                key={field}
                label={DIMENSION_LABELS[field]}
                onChange={(next) => chooseField(field, next)}
                onOpenChange={(open) => openPopover(field, open)}
                open={openControl === field}
                optionDetail={(value) => `${counts.get(value) ?? 0}`}
                optionDetailLabel={(value) => `${counts.get(value) ?? 0} rows`}
                optionLabel={(value) => dimensionValueLabel(field, value)}
                options={fieldOptions(field, rows, viewer, chosen)}
                searchLabel={`Search ${DIMENSION_LABELS[field].toLowerCase()}`}
                selected={chosen}
                triggerAriaLabel={`Filter by ${DIMENSION_LABELS[field].toLowerCase()}`}
              />
            );
          })}
          <AssigneeFilter
            counts={filterCounts(rows, "assignee", (row) => matchesOthers(row, "assignee"), viewer)}
            onChange={(next) => onAssigneesChange(next)}
            onOpenChange={(open) => openPopover("assignee", open)}
            open={openControl === "assignee"}
            selected={selection}
            viewer={viewer}
          />
        </div>
      ) : null}
      {tokens}
    </div>
  );
}
