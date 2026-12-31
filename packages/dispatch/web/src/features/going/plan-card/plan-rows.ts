import { deliveryMode, MODE_LABELS } from "../../conversation/delivery";
import { inheritedPriorityWords } from "../../issue/issue-priority";
import { NO_VALUE_WORD, PROPERTY_LABELS } from "../../issue-page/property-labels";
import { laneLabel, statusText } from "../../project/board-model";
import { type RowEdits, shownAfter } from "./plan-edits";
import type { ChangePlan, PlanRow } from "./run-api";

export type { RowEdits } from "./plan-edits";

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

export interface DiffLine {
  readonly kind: "added" | "removed" | "same";
  readonly text: string;
}

export interface RowBody {
  readonly label: string;
  readonly text: string;
}

export interface RowView {
  readonly body: RowBody | undefined;
  readonly changes: readonly ValueChange[];
  readonly chips: readonly ValueChange[];
  readonly diff: readonly DiffLine[];
  readonly kept: boolean;
  readonly needs: readonly number[];
  readonly newIssue:
    | { readonly parent: readonly Part[]; readonly project: string; readonly title: string }
    | undefined;
  readonly quote: string | undefined;
  readonly row: number;
  readonly sentence: readonly Part[];
  readonly summary: string | undefined;
}

type Values = Readonly<Record<string, unknown>>;

const NEW_ISSUE = /^\$(\d+)$/u;

const COMPONENT_MODES: Readonly<Record<string, string>> = {
  inherit: "Inherited",
  none: "None",
};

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
  rank: "Order",
  repo: PROPERTY_LABELS.repository,
  route: PROPERTY_LABELS.route,
  status: PROPERTY_LABELS.status,
  title: PROPERTY_LABELS.title,
};

export function fieldLabel(field: string): string {
  return FIELD_LABELS[field] ?? field;
}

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

const LIST_FIELDS: Readonly<Record<string, "issue" | "label" | "link">> = {
  advances: "label",
  blocked_by: "issue",
  components: "label",
  external_links: "link",
  labels: "label",
};

function valuesOf(value: unknown): Values {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Values)
    : {};
}

function words(value: unknown): readonly string[] {
  const items: unknown = Array.isArray(value) ? value : valuesOf(value).ids;
  if (!Array.isArray(items)) return [];
  return items
    .map((item: unknown) => (typeof item === "string" ? item : valuesOf(item).url))
    .filter((item): item is string => typeof item === "string");
}

function listed(field: string, before: Values | null, after: Values): boolean {
  if (field !== "components") return true;
  return [before?.[field], after[field]].every(
    (side) => side === undefined || side === null || valuesOf(side).mode === "explicit"
  );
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
    private readonly edits: RowEdits
  ) {}

  newTitle(row: PlanRow): string {
    const title = this.edits[row.row]?.title ?? valuesOf(row.after).title;
    return typeof title === "string" ? title : "";
  }

  body(row: PlanRow, label: string): RowBody | undefined {
    const body = valuesOf(row.after).body;
    return typeof body === "string"
      ? { label, text: this.edits[row.row]?.body ?? body }
      : undefined;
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
      case "components": {
        const { mode, reason } = valuesOf(value);
        const ids = words(value);
        if (mode === "explicit" && ids.length > 0) return [{ kind: "text", text: ids.join(", ") }];
        if (typeof mode !== "string" || !(mode in COMPONENT_MODES)) return [];
        const named = COMPONENT_MODES[mode] ?? mode;
        return [
          {
            kind: "text",
            text:
              mode === "none" && typeof reason === "string" && reason !== ""
                ? `${named} — ${reason}`
                : named,
          },
        ];
      }
      case "rank": {
        const { after: below, before: above } = valuesOf(value);
        const over = typeof above === "string" ? [text("Above"), this.issue(above)] : [];
        if (typeof below !== "string") return over;
        return [...over, text(over.length === 0 ? "Below" : "and below"), this.issue(below)];
      }
      default:
        return typeof value === "string" ? [{ kind: "text", text: value }] : [];
    }
  }

  valueBefore(field: string, before: Values): readonly Part[] {
    const level = before.resolved_priority;
    const from = before.priority_from;
    if (
      field === "priority" &&
      (before.priority === null || before.priority === undefined) &&
      typeof level === "number" &&
      [0, 1, 2, 3].includes(level) &&
      typeof from === "string"
    ) {
      return [{ kind: "text", text: inheritedPriorityWords(level as 0 | 1 | 2 | 3, from) }];
    }
    return this.value(field, before[field]);
  }

  listParts(field: string, items: readonly string[]): readonly Part[] {
    switch (LIST_FIELDS[field]) {
      case "issue":
        return items.map((item) => this.issue(item));
      case "link":
        return items.map((url) => ({ kind: "text", text: url }));
      default:
        return items.map((name) => ({ kind: "label", name }));
    }
  }

  change(field: string, before: Values | null, after: Values): ValueChange | undefined {
    const label = FIELD_LABELS[field];
    if (label === undefined) return undefined;
    if (LIST_FIELDS[field] !== undefined && listed(field, before, after)) {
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
      before: before === null ? [] : this.valueBefore(field, before),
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
    case "rank":
      return "Reorder";
    case "external_links":
      return adds ? "Link" : "Remove links from";
    default:
      return `Change the ${change.label.toLowerCase()} of`;
  }
}

function text(words: string): Part {
  return { kind: "text", text: words };
}

const TEXT_ROWS: Readonly<Record<string, { readonly label: string; readonly verb: string }>> = {
  answer: { label: "The answer", verb: "Answer the ask on" },
  comment: { label: "The comment", verb: "Comment on" },
  reply: { label: "The reply", verb: "Reply to a comment on" },
};

const STATE_VERBS: Readonly<Record<string, string>> = {
  answered: "Answer",
  closed: "Close",
  open: "Reopen",
  resolved: "Resolve",
  withdrawn: "Withdraw",
};

function stateWord(state: string): string {
  const spaced = state.replaceAll("_", " ");
  return `${spaced.charAt(0).toUpperCase()}${spaced.slice(1)}`;
}

function itemNoun(row: PlanRow): string {
  if (row.tool.includes("comment")) return "a comment";
  return row.tool.includes("ask") ? "an ask" : "an item";
}

function textOf(value: unknown): string | undefined {
  return typeof value === "string" && value.trim() !== "" ? value : undefined;
}

function linesOf(words: unknown, kind: DiffLine["kind"]): readonly DiffLine[] {
  return typeof words === "string" && words !== ""
    ? words.split("\n").map((line) => ({ kind, text: line }))
    : [];
}

export function documentDiff(after: Values): readonly DiffLine[] {
  if (Array.isArray(after.edits)) {
    return after.edits.flatMap((edit: unknown, at: number) => {
      const { after: now, before: was } = valuesOf(edit);
      const gap: readonly DiffLine[] = at === 0 ? [] : [{ kind: "same", text: "…" }];
      return [...gap, ...linesOf(was, "removed"), ...linesOf(now, "added")];
    });
  }
  if (typeof after.diff !== "string") return [];
  const lines: DiffLine[] = [];
  for (const line of after.diff.split("\n")) {
    if (line.startsWith("+++") || line.startsWith("---") || line.startsWith("\\")) continue;
    if (line.startsWith("@@")) {
      if (lines.length > 0) lines.push({ kind: "same", text: "…" });
    } else if (line.startsWith("+")) lines.push({ kind: "added", text: line.slice(1) });
    else if (line.startsWith("-")) lines.push({ kind: "removed", text: line.slice(1) });
    else if (line !== "") lines.push({ kind: "same", text: line.slice(1) });
  }
  return lines;
}

function deliveryChip(value: unknown): readonly ValueChange[] {
  const mode = typeof value === "string" ? deliveryMode(value) : undefined;
  return mode === undefined
    ? []
    : [{ after: [text(MODE_LABELS[mode])], before: [], field: "delivery", label: "Delivery" }];
}

export function cannotUndo(row: PlanRow): boolean {
  return row.undoable === undefined ? row.class === "send" : !row.undoable;
}

export function rowView(
  row: PlanRow,
  plan: Pick<ChangePlan, "rows" | "titles">,
  edits: RowEdits
): RowView {
  return { ...classView(row, plan, edits), kept: cannotUndo(row) };
}

function classView(
  row: PlanRow,
  plan: Pick<ChangePlan, "rows" | "titles">,
  edits: RowEdits
): RowView {
  const reader = new RowReader(plan, edits);
  const after = shownAfter(row, edits[row.row]);
  const before = row.before === null ? null : valuesOf(row.before);
  const base: Omit<RowView, "sentence"> = {
    body: undefined,
    changes: [],
    chips: [],
    diff: [],
    kept: false,
    needs: row.needs ?? [],
    newIssue: undefined,
    quote: undefined,
    row: row.row,
    summary: undefined,
  };
  const subject = reader.issue(row.issue ?? row.item);
  switch (row.class) {
    case "create_plain": {
      const chips = NEW_ISSUE_FIELDS.filter(
        (field) => field !== "parent" && after[field] !== undefined
      )
        .map((field) => reader.change(field, null, after))
        .filter((change): change is ValueChange => change !== undefined && change.after.length > 0);
      const parent = typeof after.parent === "string" ? [reader.issue(after.parent)] : [];
      const under = parent.length === 0 ? [] : [text(`in ${row.item}, under`), ...parent];
      const where = under.length === 0 ? [text(`in ${row.item}`)] : under;
      if (row.created === undefined && row.state === "waiting") {
        return {
          ...base,
          chips,
          newIssue: { parent, project: row.item, title: reader.newTitle(row) },
          sentence: [text("File a new issue in"), text(row.item)],
        };
      }
      if (row.created === undefined) {
        return {
          ...base,
          chips,
          sentence: [
            text(row.state === "done" ? "Filed" : "File"),
            text(`“${reader.newTitle(row)}”`),
            ...where,
          ],
        };
      }
      return {
        ...base,
        chips,
        sentence: [
          text("Filed"),
          { key: row.created, kind: "new", row: row.row, title: reader.newTitle(row) },
          ...where,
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
        sentence:
          row.issue === undefined ? [text(verb.replace(/ on$/u, ""))] : [text(verb), subject],
      };
    }
    case "document": {
      const title = textOf(after.title);
      return {
        ...base,
        diff: documentDiff(after),
        sentence: [text(title === undefined ? "Edit a document of" : `${title} on`), subject],
        summary: textOf(after.summary),
      };
    }
    case "send":
      return {
        ...base,
        body: reader.body(row, "The message"),
        chips: deliveryChip(after.delivery),
        sentence: [text(`Send a message to ${textOf(after.to) ?? "an agent"} on`), subject],
      };
    case "text": {
      const field = row.fields?.[0] ?? "";
      const known = TEXT_ROWS[field];
      if (known !== undefined) {
        const options = field === "answer" ? words(after.options) : [];
        return {
          ...base,
          body: reader.body(row, known.label),
          chips: options.map((option) => ({
            after: [text(option)],
            before: [],
            field: "option",
            label: "Chose",
          })),
          quote: field === "answer" ? textOf(before?.question) : undefined,
          sentence: [text(known.verb), subject],
        };
      }
      if (field === "ask") {
        const to = textOf(after.to);
        return {
          ...base,
          body: reader.body(row, "The question"),
          sentence: [text(to === undefined ? "Ask on" : `Ask ${to} on`), subject],
        };
      }
      const was = textOf(before?.state);
      const now = textOf(after.state);
      const verb = now === undefined ? undefined : STATE_VERBS[now];
      return {
        ...base,
        body: reader.body(row, "The words"),
        changes:
          was === undefined || now === undefined || was === now
            ? []
            : [
                {
                  after: [text(stateWord(now))],
                  before: [text(stateWord(was))],
                  field: "state",
                  label: "State",
                },
              ],
        sentence: [text(verb === undefined ? "Post on" : `${verb} ${itemNoun(row)} on`), subject],
      };
    }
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
