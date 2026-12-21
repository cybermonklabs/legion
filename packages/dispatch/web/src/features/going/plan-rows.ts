import type { paths } from "@legion/contracts/dispatch-api-v2";
import {
  inheritedPriorityWords,
  issuePriorityOf,
  type PriorityView,
} from "../issue/issue-priority";
import { NO_VALUE_WORD, PROPERTY_LABELS } from "../issue-page/property-labels";
import { laneLabel, statusText } from "../project/board-model";

export type Plan =
  paths["/api/v2/going-runs/{id}/plan"]["get"]["responses"][200]["content"]["application/json"];
export type PlanRow = NonNullable<Plan["rows"]>[number];

type IssuePatch =
  paths["/api/v2/issues/{key}"]["patch"]["requestBody"]["content"]["application/json"];
type EditableField =
  | "assignee"
  | "due_date"
  | "labels"
  | "parent"
  | "priority"
  | "repo"
  | "route"
  | "status"
  | "title";
export type RowEdits = Readonly<Pick<IssuePatch, EditableField>>;

export interface PlanDraft {
  readonly edits: ReadonlyMap<number, RowEdits>;
  readonly plan: Plan["plan"];
  readonly run: Plan["run"];
  readonly unticked: ReadonlySet<number>;
}

// The server numbers rows in plan order; every need names an earlier row. Traverse in the
// direction that visits the next dependent (or prerequisite) after reaching it.
export function toggledDraft(draft: PlanDraft, rows: readonly PlanRow[], row: number): PlanDraft {
  const unticked = new Set(draft.unticked);
  const affected = new Set([row]);
  if (unticked.has(row)) {
    for (let index = rows.length - 1; index >= 0; index--) {
      const candidate = rows[index];
      if (candidate !== undefined && affected.has(candidate.row)) {
        for (const need of candidate.needs ?? []) affected.add(need);
      }
    }
    for (const affectedRow of affected) unticked.delete(affectedRow);
  } else {
    for (const candidate of rows) {
      if (candidate.needs?.some((need) => affected.has(need))) affected.add(candidate.row);
    }
    for (const affectedRow of affected) unticked.add(affectedRow);
  }
  return { ...draft, unticked };
}

export function editedDraft<Field extends EditableField>(
  draft: PlanDraft,
  row: number,
  field: Field,
  value: Exclude<RowEdits[Field], undefined>
): PlanDraft {
  const edits = new Map(draft.edits);
  edits.set(row, { ...edits.get(row), [field]: value });
  return { ...draft, edits };
}

const EMPTY_FIELDS: Readonly<Record<string, unknown>> = {};

function objectOf(value: unknown): Readonly<Record<string, unknown>> {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : EMPTY_FIELDS;
}

function textOf(value: unknown): string {
  return typeof value === "string" ? value : "";
}

const NEW_ISSUE_FIELDS = [
  "title",
  "project",
  "parent",
  "priority",
  "labels",
  "blocked_by",
  "advances",
  "assignee",
  "components",
  "repo",
  "due_date",
];
const NEW_ISSUE_REF = /^\$(\d+)$/u;

export function newIssueTitles(
  rows: readonly PlanRow[],
  draft: PlanDraft | undefined
): ReadonlyMap<number, string> {
  const titles = new Map<number, string>();
  for (const row of rows) {
    if (row.class !== "create_plain") continue;
    const title = draft?.edits.get(row.row)?.title ?? objectOf(row.after).title;
    if (typeof title === "string") titles.set(row.row, title);
  }
  return titles;
}

function issueWords(value: string, newIssues: ReadonlyMap<number, string> | undefined): string {
  if (newIssues === undefined) return value;
  const match = NEW_ISSUE_REF.exec(value);
  const title = match === null ? undefined : newIssues.get(Number(match[1]));
  return title === undefined ? value : `${title} (new)`;
}

const FIELD_WORDS: Readonly<Partial<Record<string, string>>> = {
  ...PROPERTY_LABELS,
  following: "Following",
  project: "Project",
  rank: "Place on the board",
  repo: PROPERTY_LABELS.repository,
};

function priorityWords({ level, from }: PriorityView): string {
  return level === null || from === null ? laneLabel(level) : inheritedPriorityWords(level, from);
}

function valueWords(
  field: string,
  value: unknown,
  newIssues?: ReadonlyMap<number, string>
): string {
  if (field === "claim") {
    if (value === undefined || value === null) return "Nobody";
    const holder = objectOf(value);
    return holder.kind === "session" ? "an agent session" : textOf(holder.id);
  }
  if (value === undefined || value === null || value === "") return NO_VALUE_WORD;
  if (field === "rank") {
    // The read holds an opaque rank; only the proposed placement names its neighbours.
    if (typeof value === "string") return "Current position";
    const { after, before } = objectOf(value);
    const places: string[] = [];
    if (typeof after === "string") places.push(`after ${issueWords(after, newIssues)}`);
    if (typeof before === "string") places.push(`before ${issueWords(before, newIssues)}`);
    return places.join(", ") || "Alone on the board";
  }
  if (typeof value === "string") {
    return field === "status" ? statusText(value) : issueWords(value, newIssues);
  }
  if (typeof value === "boolean") return value ? "Yes" : "No";
  if (typeof value === "number") return String(value);
  const record = objectOf(value);
  if (field === "components" && record.mode === "inherit") return "Inherited from the issue above";
  const items: readonly unknown[] | undefined = Array.isArray(value)
    ? value
    : Array.isArray(record.ids)
      ? record.ids
      : undefined;
  if (items === undefined || items.length === 0) return NO_VALUE_WORD;
  if (field === "advances") return `${items.length} ${items.length === 1 ? "priority" : "priorities"}`;
  return (
    items
      .map((item) =>
        typeof item === "string" ? issueWords(item, newIssues) : textOf(objectOf(item).url)
      )
      .filter(Boolean)
      .join(", ") || NO_VALUE_WORD
  );
}

export interface RowChange {
  readonly field: string;
  readonly label: string;
  readonly now: unknown;
  readonly next: unknown;
  readonly nowWords: string;
  readonly nextWords: string;
  readonly edited: boolean;
  readonly priorityNow?: PriorityView;
  readonly priorityNext?: PriorityView;
}

export function rowChanges(
  row: PlanRow,
  edits: RowEdits | undefined,
  newIssues: ReadonlyMap<number, string>
): RowChange[] {
  const before = objectOf(row.before);
  const after = objectOf(row.after);
  const changed = objectOf(edits);
  const creates = row.class === "create_plain";
  const fields = creates ? NEW_ISSUE_FIELDS : (row.fields ?? []);
  const changes: RowChange[] = [];
  // The server has already projected compound changes (such as labels_add) into the full
  // after value. A draft replaces only the named field, not that projection or the observation.
  for (const field of fields) {
    const edited = Object.hasOwn(changed, field);
    const claim = field === "claim" && row.class === "claim";
    const now = claim ? row.before : before[field];
    let next = after[field];
    if (edited) next = changed[field];
    else if (claim) next = row.after;
    else if (creates && field === "project") next = row.item;
    if (creates && next === undefined) continue;
    const namesNewIssue =
      field === "parent" ||
      field === "rank" ||
      (field === "blocked_by" && row.tool !== "dispatch_issue_blocker_remove");
    const priority = field === "priority";
    const priorityNow = priority && !creates ? issuePriorityOf(before) : undefined;
    const priorityNext = priority
      ? edited
        ? issuePriorityOf({ priority: next })
        : issuePriorityOf(after)
      : undefined;
    const name = field.replaceAll("_", " ");
    changes.push({
      field,
      label: FIELD_WORDS[field] ?? name.charAt(0).toUpperCase() + name.slice(1),
      now,
      next,
      nowWords: priorityNow === undefined ? valueWords(field, now) : priorityWords(priorityNow),
      nextWords:
        priorityNext === undefined
          ? valueWords(field, next, namesNewIssue ? newIssues : undefined)
          : priorityWords(priorityNext),
      edited,
      ...(priorityNow === undefined ? {} : { priorityNow }),
      ...(priorityNext === undefined ? {} : { priorityNext }),
    });
  }
  return changes;
}

interface ChangePiece {
  readonly removed: string;
  readonly added: string;
}

export interface DocumentChange {
  readonly sentences: string;
  readonly pieces: readonly ChangePiece[];
}

// A text row's projection needs only its tool and arguments. The first plan store does not
// emit text rows; the document adapter will supply the rest of the row when it lands.
export function documentChange(
  row: Pick<PlanRow, "tool" | "arguments">,
  planSummary: Plan["summary"]
): DocumentChange | undefined {
  if (row.tool !== "dispatch_doc_edit") return undefined;
  const { ops, summary } = objectOf(row.arguments);
  if (!Array.isArray(ops)) return undefined;
  return {
    sentences: typeof summary === "string" && summary.trim() !== "" ? summary : planSummary,
    pieces: ops.map((op: unknown) => {
      const { find, markdown, with: replacement } = objectOf(op);
      return { removed: textOf(find), added: textOf(replacement ?? markdown) };
    }),
  };
}
