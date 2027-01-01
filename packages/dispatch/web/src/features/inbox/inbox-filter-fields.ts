import {
  EVERYONE_FILTER_VALUE,
  listHoldsAsksOf,
  UNASSIGNED_FILTER_VALUE,
} from "../../api/inbox-one-read";
import type { MenuField } from "../../components/field-menu";
import { INBOX_FILTER_FIELDS, type InboxFilterField } from "../refs/page-routes";
import {
  buildReferencePath,
  INBOX_ANSWERED_BY,
  INBOX_FILTER_VOCABULARY,
  type InboxAnsweredBy,
  NO_FILTER_VALUE,
} from "../refs/routes";
import { answeredBy as answeredByOf, inAnsweredByFilter } from "./done";
import { DONE_WORDS } from "./done-words";
import {
  DIMENSION_LABELS,
  dimensionValue,
  dimensionValueLabel,
  filterCounts,
  type InboxFilters,
  inFieldFilter,
} from "./grouping";
import type { InboxListRow } from "./list-row";
import { inAssigneeFilter } from "./sections";
import type { RowsRead } from "./useInboxThreadRows";

type Narrowing = InboxFilterField | "assignee" | "answered-by";

const EVERY_ROW_READ: RowsRead = { failed: false, more: false, reading: false };

const RESERVED_LOGINS: readonly string[] = [UNASSIGNED_FILTER_VALUE, EVERYONE_FILTER_VALUE];

export function fieldOptions(
  field: InboxFilterField,
  rows: readonly InboxListRow[],
  viewer: string,
  chosen: readonly string[]
): string[] {
  const vocabulary = INBOX_FILTER_VOCABULARY[field];
  let listed: readonly string[];
  if (vocabulary !== undefined) listed = vocabulary;
  else {
    const keys = new Set<string>();
    for (const row of rows) {
      const value = dimensionValue(row, field, viewer);
      if (value !== NO_FILTER_VALUE) keys.add(value);
    }
    listed = [...keys].sort((left, right) => left.localeCompare(right)).concat(NO_FILTER_VALUE);
  }
  return [...listed, ...chosen.filter((value) => !listed.includes(value))];
}

function assigneeWords(selection: readonly string[], viewer: string): string {
  const [only] = selection;
  if (only === undefined) return "Everyone";
  if (selection.length === 1) {
    if (only === viewer) return "You";
    return only === UNASSIGNED_FILTER_VALUE ? "Unassigned" : only;
  }
  return selection.includes(viewer) ? `You +${selection.length - 1}` : `${selection.length} people`;
}

export interface InboxAgentNarrowing {
  readonly id: string;
  readonly remove: () => void;
  readonly title: string;
}

export interface InboxFilterInputs {
  readonly agent: InboxAgentNarrowing | undefined;
  readonly answeredByChosen: readonly InboxAnsweredBy[];
  readonly answersCounted: boolean;
  readonly candidates: readonly InboxListRow[];
  readonly chooseAnsweredBy: (next: readonly string[]) => void;
  readonly chooseAssignees: (assignees: readonly string[] | undefined) => void;
  readonly chooseField: (field: InboxFilterField, chosen: readonly string[]) => void;
  readonly counted: boolean;
  readonly done: boolean;
  readonly filters: InboxFilters;
  readonly rowsRead: RowsRead;
  readonly selection: readonly string[];
  readonly viewer: string;
  readonly waitingOn: string;
}

export function inboxFilterCount({
  agent,
  answeredByChosen,
  assignees,
  filters,
}: {
  readonly agent: string | undefined;
  readonly answeredByChosen: readonly InboxAnsweredBy[];
  readonly assignees: readonly string[] | undefined;
  readonly filters: InboxFilters;
}): number {
  const fields = INBOX_FILTER_FIELDS.reduce((sum, field) => sum + (filters[field]?.length ?? 0), 0);
  const people = assignees === undefined ? 0 : Math.max(1, assignees.length);
  return (agent === undefined ? 0 : 1) + fields + answeredByChosen.length + people;
}

export function inboxFilterFields({
  agent,
  answeredByChosen,
  answersCounted,
  candidates,
  chooseAnsweredBy,
  chooseAssignees,
  chooseField,
  counted,
  done,
  filters,
  rowsRead,
  selection,
  viewer,
  waitingOn,
}: InboxFilterInputs): MenuField[] {
  const matchesOtherFields = (row: InboxListRow, field: Narrowing): boolean =>
    INBOX_FILTER_FIELDS.every(
      (other) => other === field || inFieldFilter(row, other, filters[other], viewer)
    ) &&
    (field === "assignee" || inAssigneeFilter(row, selection, viewer)) &&
    (field === "answered-by" || inAnsweredByFilter(row, answeredByChosen));
  const fields: MenuField[] = [];
  if (agent !== undefined) {
    fields.push(
      {
        id: "agent",
        kind: "remove",
        label: "Agent",
        name: `Remove Asks from ${agent.title} filter`,
        onRemove: agent.remove,
        value: agent.title,
      },
      {
        id: "agent-live",
        kind: "link",
        label: "",
        name: `Open live conversation with ${agent.title}`,
        to: buildReferencePath({ kind: "agent-session", session: agent.id }),
        value: "Live conversation",
      }
    );
  }
  for (const field of INBOX_FILTER_FIELDS) {
    const chosen = filters[field] ?? [];
    const counts = filterCounts(candidates, field, (row) => matchesOtherFields(row, field), viewer);
    const label = DIMENSION_LABELS[field];
    const noun = label.toLowerCase();
    const read = INBOX_FILTER_VOCABULARY[field] === undefined ? rowsRead : EVERY_ROW_READ;
    fields.push({
      emptyMessage: `No matching ${noun}.`,
      error: read.failed ? `Could not load every row, so a ${noun} may be missing.` : null,
      id: field,
      kind: "many",
      label,
      loadingMessage: read.reading
        ? `Loading ${noun}s…`
        : read.more
          ? `More rows to read, so a ${noun} may be missing.`
          : undefined,
      name: `Filter by ${noun}`,
      onChange: (next) => chooseField(field, next),
      optionDetail: (value) => (counted ? `${counts.get(value) ?? 0}` : undefined),
      optionDetailLabel: (value) => (counted ? `${counts.get(value) ?? 0} rows` : undefined),
      optionLabel: (value) => dimensionValueLabel(field, value),
      options: fieldOptions(field, candidates, viewer, chosen),
      searchLabel: field === "project" ? `Search ${noun}` : undefined,
      selected: chosen,
    });
  }
  const assigneeCounts = filterCounts(
    candidates,
    "assignee",
    (row) => matchesOtherFields(row, "assignee"),
    viewer
  );
  const countsAssignee = (value: string): boolean =>
    done || listHoldsAsksOf(waitingOn, value, viewer);
  const everyone = selection.length === 0;
  fields.push({
    emptyMessage: "No matching person.",
    id: "assignee",
    kind: "many",
    label: "Assignee",
    name: "Filter by assignee",
    // Everyone, always the first row, gives the state of Clear assignee when it is chosen over
    // people or over the reader's own list; unchecking it goes back to the reader's own list.
    onChange: (next) => {
      if (!everyone && next.includes(EVERYONE_FILTER_VALUE)) chooseAssignees([]);
      else {
        chooseAssignees(
          next.length === 0 ? undefined : next.filter((value) => value !== EVERYONE_FILTER_VALUE)
        );
      }
    },
    onClear: () => chooseAssignees([]),
    optionDetail: (value) => {
      if (value === EVERYONE_FILTER_VALUE) return undefined;
      const you = value === viewer;
      if (!counted || !countsAssignee(value)) return you ? "you" : undefined;
      return `${you ? "you · " : ""}${assigneeCounts.get(value) ?? 0}`;
    },
    optionDetailLabel: (value) => {
      if (value === EVERYONE_FILTER_VALUE || !counted || !countsAssignee(value)) return undefined;
      return `${value === viewer ? "you, " : ""}${assigneeCounts.get(value) ?? 0} rows`;
    },
    optionLabel: (value) =>
      value === UNASSIGNED_FILTER_VALUE
        ? "Unassigned"
        : value === EVERYONE_FILTER_VALUE
          ? "Everyone"
          : value,
    options: [],
    people: (logins) => {
      const listed = [
        UNASSIGNED_FILTER_VALUE,
        ...logins.filter((login) => !RESERVED_LOGINS.includes(login)),
      ];
      return [
        EVERYONE_FILTER_VALUE,
        ...listed,
        ...selection.filter((value) => !listed.includes(value)),
      ];
    },
    searchLabel: "Search people",
    selected: everyone ? [EVERYONE_FILTER_VALUE] : selection,
    value: assigneeWords(selection, viewer),
  });
  if (done) {
    const answeredByCounts = new Map<string, number>();
    for (const row of candidates) {
      if (row.kind !== "answered" || !matchesOtherFields(row, "answered-by")) continue;
      const by = answeredByOf(row.answered);
      if (by !== undefined) answeredByCounts.set(by, (answeredByCounts.get(by) ?? 0) + 1);
    }
    const words = (value: string) =>
      value === "agent" ? DONE_WORDS.answeredBy.agent : DONE_WORDS.answeredBy.you;
    fields.push({
      emptyMessage: "No matching choice.",
      id: "answered-by",
      kind: "many",
      label: DONE_WORDS.answeredBy.label,
      name: `Filter by ${DONE_WORDS.answeredBy.label.toLowerCase()}`,
      onChange: (next) => chooseAnsweredBy(next),
      optionDetail: (value) => (answersCounted ? `${answeredByCounts.get(value) ?? 0}` : undefined),
      optionDetailLabel: (value) =>
        answersCounted ? `${answeredByCounts.get(value) ?? 0} rows` : undefined,
      optionLabel: words,
      options: [...INBOX_ANSWERED_BY],
      selected: answeredByChosen,
    });
  }
  return fields;
}
