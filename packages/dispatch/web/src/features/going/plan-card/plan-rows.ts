import { NO_VALUE_WORD, PROPERTY_LABELS } from "../../issue-page/property-labels";
import { laneLabel, statusText } from "../../project/board-model";
import type { ChangePlan, PlanRow } from "./run-api";

export type Part =
  | { readonly kind: "text"; readonly text: string }
  | { readonly kind: "none"; readonly text: string }
  | { readonly kind: "label"; readonly name: string }
  | { readonly kind: "issue"; readonly key: string; readonly title: string | undefined }
  | {
      readonly kind: "new";
      readonly key: string | undefined;
      readonly row: number;
      readonly title: string;
    };

export interface ValueChange {
  readonly after: readonly Part[];
  readonly before: readonly Part[];
  readonly field: string;
  readonly label: string;
}

export interface RowView {
  readonly changes: readonly ValueChange[];
  readonly needs: readonly number[];
  readonly newTitle: string | undefined;
  readonly row: number;
  readonly sentence: readonly Part[];
}

export type TitleEdits = Readonly<Record<number, string>>;

type Values = Readonly<Record<string, unknown>>;

const NEW_ISSUE = /^\$(\d+)$/u;

const FIELD_LABELS: Readonly<Record<string, string>> = {
  advances: PROPERTY_LABELS.advances,
  assignee: PROPERTY_LABELS.assignee,
  blocked_by: PROPERTY_LABELS.blocked_by,
  claim: PROPERTY_LABELS.claim,
  components: PROPERTY_LABELS.components,
  due_date: PROPERTY_LABELS.due_date,
  external_links: PROPERTY_LABELS.external_links,
  labels: PROPERTY_LABELS.labels,
  parent: PROPERTY_LABELS.parent,
  priority: PROPERTY_LABELS.priority,
  repo: PROPERTY_LABELS.repository,
  route: PROPERTY_LABELS.route,
  status: PROPERTY_LABELS.status,
  title: PROPERTY_LABELS.title,
};

const NEW_ISSUE_FIELDS = [
  "parent",
  "blocked_by",
  "labels",
  "priority",
  "assignee",
  "due_date",
  "repo",
  "components",
  "advances",
] as const;

const LIST_FIELDS: Readonly<Record<string, "issue" | "label">> = {
  advances: "label",
  blocked_by: "issue",
  components: "label",
  labels: "label",
};

function valuesOf(value: unknown): Values {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Values)
    : {};
}

function words(value: unknown): readonly string[] {
  return Array.isArray(value)
    ? value.filter((item): item is string => typeof item === "string")
    : [];
}

function partText(part: Part): string {
  switch (part.kind) {
    case "text":
    case "none":
      return part.text;
    case "label":
      return part.name;
    case "issue":
      return part.title === undefined ? part.key : `“${part.title}” ${part.key}`;
    case "new":
      return part.key === undefined ? `“${part.title}” (new)` : `“${part.title}” ${part.key}`;
  }
}

export function partsText(parts: readonly Part[]): string {
  return parts.map(partText).join(" ");
}

function plural(count: number, one: string): string {
  return `${count} ${one}${count === 1 ? "" : "s"}`;
}

function targetOf(row: PlanRow): string {
  return row.class === "create_plain" ? `$${row.row}` : (row.issue ?? row.item);
}

export function planCount(rows: readonly PlanRow[]): string {
  const issues = new Set(rows.map(targetOf)).size;
  return `${plural(rows.length, "change")} on ${plural(issues, "issue")}`;
}

class RowReader {
  constructor(
    private readonly plan: Pick<ChangePlan, "rows" | "titles">,
    private readonly edits: TitleEdits
  ) {}

  newTitle(row: PlanRow): string {
    const title = valuesOf(row.after).title;
    return this.edits[row.row] ?? (typeof title === "string" ? title : "");
  }

  issue(reference: string): Part {
    const symbolic = NEW_ISSUE.exec(reference);
    const earlier = symbolic === null ? undefined : this.plan.rows?.[Number(symbolic[1])];
    if (earlier !== undefined) {
      return { key: earlier.created, kind: "new", row: earlier.row, title: this.newTitle(earlier) };
    }
    return { key: reference, kind: "issue", title: this.plan.titles?.[reference] };
  }

  value(field: string, value: unknown): readonly Part[] {
    if (value === null || value === undefined) {
      const none =
        field === "priority"
          ? laneLabel(null)
          : field === "assignee"
            ? "Unassigned"
            : NO_VALUE_WORD;
      return [{ kind: "none", text: none }];
    }
    switch (field) {
      case "status":
        return typeof value === "string" ? [{ kind: "text", text: statusText(value) }] : [];
      case "priority":
        return typeof value === "number" && [0, 1, 2, 3].includes(value)
          ? [{ kind: "text", text: laneLabel(value as 0 | 1 | 2 | 3) }]
          : [];
      case "parent":
        return typeof value === "string" ? [this.issue(value)] : [];
      case "claim": {
        const holder = typeof value === "string" ? value : valuesOf(value).id;
        return typeof holder === "string" ? [{ kind: "text", text: holder }] : [];
      }
      default:
        return typeof value === "string" ? [{ kind: "text", text: value }] : [];
    }
  }

  listParts(field: string, items: readonly string[]): readonly Part[] {
    return LIST_FIELDS[field] === "issue"
      ? items.map((item) => this.issue(item))
      : items.map((name) => ({ kind: "label", name }));
  }

  change(field: string, before: Values | null, after: Values): ValueChange | undefined {
    const label = FIELD_LABELS[field];
    if (label === undefined) return undefined;
    if (LIST_FIELDS[field] !== undefined) {
      const was = words(before?.[field]);
      const now = words(after[field]);
      return {
        after: this.listParts(
          field,
          now.filter((item) => !was.includes(item))
        ),
        before: this.listParts(
          field,
          was.filter((item) => !now.includes(item))
        ),
        field,
        label,
      };
    }
    const shownAfter = this.value(field, after[field]);
    if (shownAfter.length === 0) return undefined;
    return {
      after: shownAfter,
      before: before === null ? [] : this.value(field, before[field]),
      field,
      label,
    };
  }
}

function fieldVerb(change: ValueChange): string {
  const adds = change.after.length > 0;
  const removes = change.before.length > 0;
  const cleared = change.after[0]?.kind === "none";
  switch (change.field) {
    case "parent":
      return "Move";
    case "priority":
      return "Set the priority of";
    case "status":
      return "Set the status of";
    case "assignee":
      return cleared ? "Unassign" : "Assign";
    case "labels":
      if (adds && removes) return "Change the labels of";
      if (adds) return "Label";
      return change.before.length > 1 ? "Remove labels from" : "Remove a label from";
    case "blocked_by":
      if (adds && removes) return "Change what blocks";
      return adds ? "Block" : "Unblock";
    case "due_date":
      return cleared ? "Clear the due date of" : "Set the due date of";
    case "title":
      return "Rename";
    case "route":
      return "Change where messages go for";
    default:
      return `Change the ${change.label.toLowerCase()} of`;
  }
}

function text(words: string): Part {
  return { kind: "text", text: words };
}

export function rowView(
  row: PlanRow,
  plan: Pick<ChangePlan, "rows" | "titles">,
  edits: TitleEdits
): RowView {
  const reader = new RowReader(plan, edits);
  const after = valuesOf(row.after);
  const before = row.before === null ? null : valuesOf(row.before);
  const base = { needs: row.needs ?? [], newTitle: undefined, row: row.row };
  const subject = reader.issue(row.issue ?? row.item);
  switch (row.class) {
    case "create_plain": {
      const changes = NEW_ISSUE_FIELDS.filter(
        (field) => after[field] !== undefined && (row.created === undefined || field !== "parent")
      )
        .map((field) => reader.change(field, null, after))
        .filter((change): change is ValueChange => change !== undefined && change.after.length > 0);
      if (row.created === undefined && row.state === "waiting") {
        return {
          ...base,
          changes,
          newTitle: reader.newTitle(row),
          sentence: [text("File a new issue in"), text(row.item)],
        };
      }
      if (row.created === undefined) {
        return {
          ...base,
          changes,
          sentence: [
            text(row.state === "done" ? "Filed" : "File"),
            text(`“${reader.newTitle(row)}”`),
            text(`in ${row.item}`),
          ],
        };
      }
      const parent = typeof after.parent === "string" ? after.parent : undefined;
      return {
        ...base,
        changes,
        sentence: [
          text("Filed"),
          { key: row.created, kind: "new", row: row.row, title: reader.newTitle(row) },
          text(parent === undefined ? `in ${row.item}` : `in ${row.item}, under`),
          ...(parent === undefined ? [] : [reader.issue(parent)]),
        ],
      };
    }
    case "claim": {
      const change = {
        after: reader.value("claim", row.after),
        before: reader.value("claim", row.before),
        field: "claim",
        label: PROPERTY_LABELS.claim,
      };
      return {
        ...base,
        changes: [change],
        sentence: [text(row.after === null ? "Release" : "Claim"), subject],
      };
    }
    case "link": {
      const verb = after.following === false ? "Stop following an ask on" : "Follow an ask on";
      return {
        ...base,
        changes: [],
        sentence:
          row.issue === undefined ? [text(verb.replace(/ on$/u, ""))] : [text(verb), subject],
      };
    }
    case "document":
      return { ...base, changes: [], sentence: [text("Edit a document of"), subject] };
    default: {
      const fields = row.fields ?? Object.keys(after);
      const changes = fields
        .map((field) => reader.change(field, before, after))
        .filter((change): change is ValueChange => change !== undefined);
      const [only] = changes;
      const verb = changes.length === 1 && only !== undefined ? fieldVerb(only) : "Change";
      return { ...base, changes, sentence: [text(verb), subject] };
    }
  }
}
