import { deliveryMode, MODE_LABELS } from "../../conversation/delivery";
import { inheritedPriorityWords } from "../../issue/issue-priority";
import { DELIVERY_STATE_WORDS } from "../../issue-page/page-words";
import { NO_VALUE_WORD, PROPERTY_LABELS } from "../../issue-page/property-labels";
import { laneLabel, statusText } from "../../project/board-model";
import { issueKeyPattern } from "../../refs/page-routes";
import {
  editedValue,
  inputText,
  isProse,
  stable,
  type ValueEdits,
  type ValueInput,
  valueInput,
  valueName,
  valueProblem,
  valueTitle,
} from "./call-values";
import { type RowEdits, shownAfter } from "./plan-edits";
import type { ChangePlan, PlanRow, PlanValue } from "./run-api";

export type { RowEdits } from "./plan-edits";

export type PartMark = "added" | "removed";

export type Part = (
  | { readonly kind: "text"; readonly text: string }
  | { readonly kind: "none"; readonly text: string }
  | { readonly kind: "label"; readonly name: string }
  | { readonly kind: "item"; readonly text: string }
  | { readonly kind: "issue"; readonly key: string; readonly title: string | undefined }
  | {
      readonly kind: "new";
      readonly key: string | undefined;
      readonly row: number;
      readonly title: string;
    }
) & { readonly mark?: PartMark };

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

export interface ValueChoice {
  readonly key: string;
  readonly value: unknown;
  readonly words: string;
}

export interface ValueView {
  readonly before: readonly Part[];
  readonly choices: readonly ValueChoice[];
  readonly chosen: string | undefined;
  readonly head: boolean;
  readonly input: ValueInput | undefined;
  readonly label: string;
  readonly name: string;
  readonly now: unknown;
  readonly parts: readonly Part[];
  readonly problem: string | undefined;
  readonly prose: boolean;
  readonly text: string;
  readonly where: PlanValue["in"];
}

export interface RowView {
  readonly also: string | undefined;
  readonly body: RowBody | undefined;
  readonly changes: readonly ValueChange[];
  readonly chips: readonly ValueChange[];
  readonly diff: readonly DiffLine[];
  readonly kept: boolean;
  readonly needs: readonly number[];
  readonly newIssue:
    | {
        readonly assigneeDefault: boolean;
        readonly parent: readonly Part[];
        readonly project: string;
        readonly title: string;
      }
    | undefined;
  readonly quote: string | undefined;
  readonly row: number;
  readonly sentence: readonly Part[];
  readonly spec: string | undefined;
  readonly summary: string | undefined;
  readonly values: readonly ValueView[];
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
    case "item":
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

function plainWords(value: unknown): string {
  if (value === null || value === undefined) return NO_VALUE_WORD;
  if (typeof value === "boolean") return value ? "Yes" : "No";
  if (Array.isArray(value)) {
    return value.length === 0 ? NO_VALUE_WORD : value.map(plainWords).join(", ");
  }
  if (typeof value === "object") {
    const members = Object.entries(value).map(
      ([name, inner]) => `${valueName(name)} ${plainWords(inner)}`
    );
    return members.length === 0 ? NO_VALUE_WORD : `(${members.join(", ")})`;
  }
  return String(value);
}

const ISSUE_KEY = new RegExp(`^${issueKeyPattern}$`, "u");

function plural(count: number, one: string): string {
  return `${count} ${one}${count === 1 ? "" : "s"}`;
}

function targetOf(row: PlanRow): string | undefined {
  if (row.class === "create_plain") return `$${row.row}`;
  return row.class === "call" ? row.issue : (row.issue ?? row.item);
}

export function planCount(rows: readonly PlanRow[]): string {
  const targets = rows.map(targetOf);
  const changes = plural(rows.length, "change");
  return targets.includes(undefined)
    ? changes
    : `${changes} on ${plural(new Set(targets).size, "issue")}`;
}

const NO_ITEMS: Part = { kind: "none", text: NO_VALUE_WORD };

function isMessage(row: PlanRow): boolean {
  return row.leaves === "sent";
}

function isMove(row: PlanRow): boolean {
  return row.class === "field" && row.fields?.length === 1 && row.fields[0] === "parent";
}

function changedPart(rows: readonly PlanRow[], filed: boolean): string {
  const verb = rows.every(isMove) ? "move" : "change";
  const targets = rows.map((row) => row.issue ?? row.item);
  const keys = new Set(targets);
  if (!targets.every((target) => target !== undefined && ISSUE_KEY.test(target))) {
    return `make ${plural(rows.length, "change")}`;
  }
  const [only] = keys;
  if (keys.size === 1 && only !== undefined) return `${verb} ${only}`;
  return filed ? `${verb} ${keys.size}` : `${verb} ${plural(keys.size, "issue")}`;
}

export function planTitle(rows: readonly PlanRow[]): string {
  const filed = rows.filter((row) => row.class === "create_plain").length;
  const sent = rows.filter(isMessage).length;
  const changed = rows.filter((row) => row.class !== "create_plain" && !isMessage(row));
  const parts = [
    ...(filed === 0 ? [] : [`file ${plural(filed, "issue")}`]),
    ...(changed.length === 0 ? [] : [changedPart(changed, filed > 0)]),
    ...(sent === 0 ? [] : [`send ${plural(sent, "message")}`]),
  ];
  const last = parts.pop();
  if (last === undefined) return "Plan";
  const said = parts.length === 0 ? last : `${parts.join(", ")} and ${last}`;
  return `${said.charAt(0).toUpperCase()}${said.slice(1)}`;
}

const LEAD_SENTENCES = 3;

export function specLead(spec: string): string {
  const prose = spec
    .split(/\n\s*\n/u)
    .map((paragraph) => paragraph.trim())
    .filter((paragraph) => paragraph !== "" && !/^(?:#|[-*+] |\d+\. |>|```)/u.test(paragraph))
    .join(" ")
    .replace(/\s+/gu, " ");
  return prose
    .split(/(?<=[.!?])\s+/u)
    .slice(0, LEAD_SENTENCES)
    .join(" ");
}

const CLOSED_STATES: Readonly<Record<string, true>> = { closed: true, withdrawn: true };

export function endsSomething(row: PlanRow, view: RowView): boolean {
  if (valuesOf(row.arguments).method === "DELETE") return true;
  const after = valuesOf(row.after);
  const before = valuesOf(row.before);
  if (after.status === "done" && before.status !== "done") return true;
  if (row.class === "text" && typeof after.state === "string" && CLOSED_STATES[after.state]) {
    return true;
  }
  return view.changes.some(
    (change) =>
      markedCount(change.before, "removed") > 0 && markedCount(change.after, "added") === 0
  );
}

function inheritedLevel(
  before: Values
): { readonly from: string; readonly level: 0 | 1 | 2 | 3 } | undefined {
  const level = before.resolved_priority;
  const from = before.priority_from;
  if (before.priority !== null && before.priority !== undefined) return undefined;
  if (level !== 0 && level !== 1 && level !== 2 && level !== 3) return undefined;
  return typeof from === "string" ? { from, level } : undefined;
}

class RowReader {
  constructor(
    private readonly plan: Pick<ChangePlan, "rows" | "titles">,
    private readonly edits: RowEdits,
    private readonly valueEdits: ValueEdits = {}
  ) {}

  newTitle(row: PlanRow): string {
    const edited = this.edits[row.row]?.title ?? this.valueEdits[row.row]?.title;
    if (typeof edited === "string") return edited;
    const title = valuesOf(row.after).title;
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
    const inherited = field === "priority" ? inheritedLevel(before) : undefined;
    if (inherited !== undefined) {
      return [{ kind: "text", text: inheritedPriorityWords(inherited.level, inherited.from) }];
    }
    return this.value(field, before[field]);
  }

  valueAfter(field: string, before: Values | null, after: Values): readonly Part[] {
    const inherited = field === "priority" && before !== null ? inheritedLevel(before) : undefined;
    if (inherited !== undefined && after.priority === inherited.level) {
      return [{ kind: "text", text: `${laneLabel(inherited.level)}, set here` }];
    }
    return this.value(field, after[field]);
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
      if (before === null) {
        return { after: this.listParts(field, now), before: [], field, label };
      }
      const side = (items: readonly string[], other: readonly string[], mark: PartMark) =>
        items.length === 0
          ? [NO_ITEMS]
          : this.listParts(field, items).map((part, at) =>
              other.includes(items[at] ?? "") ? part : { ...part, mark }
            );
      return {
        after: side(now, was, "added"),
        before: side(was, now, "removed"),
        field,
        label,
      };
    }
    const shownAfter = this.valueAfter(field, before, after);
    if (shownAfter.length === 0) return undefined;
    return {
      after: shownAfter,
      before: before === null ? [] : this.valueBefore(field, before),
      field,
      label,
    };
  }

  reference(value: string): Part | undefined {
    const symbolic = NEW_ISSUE.exec(value);
    if (symbolic === null) {
      return this.plan.titles?.[value] === undefined ? undefined : this.issue(value);
    }
    const at = Number(symbolic[1]);
    const earlier = this.plan.rows?.[at];
    return earlier === undefined || (earlier.created === undefined && this.newTitle(earlier) === "")
      ? text(`what change ${at + 1} makes`)
      : this.issue(value);
  }

  callParts(name: string, value: unknown): readonly Part[] {
    const none: Part = { kind: "none", text: NO_VALUE_WORD };
    if (Array.isArray(value)) {
      if (value.length === 0) return [none];
      if (LIST_FIELDS[name] !== undefined && value.every((item) => typeof item === "string")) {
        return this.listParts(name, value);
      }
      return value.map(
        (item): Part =>
          (typeof item === "string" ? this.reference(item) : undefined) ?? {
            kind: "item",
            text: plainWords(item),
          }
      );
    }
    if (typeof value === "object" && value !== null) {
      const members = Object.entries(value);
      if (members.length === 0) return [none];
      return members.map(([member, inner], at) =>
        text(`${valueName(member)} ${plainWords(inner)}${at < members.length - 1 ? "," : ""}`)
      );
    }
    const named = typeof value === "string" ? this.reference(value) : undefined;
    if (named !== undefined) return [named];
    const known = FIELD_LABELS[name] === undefined ? [] : this.value(name, value);
    if (known.length > 0) return known;
    return value === null || value === undefined ? [none] : [text(plainWords(value))];
  }

  valueView(row: PlanRow, value: PlanValue, typed: unknown, before: Values | null): ValueView {
    const input = valueInput(row, value);
    const edit = input === undefined ? undefined : typed;
    const now = editedValue(value, edit);
    const prose = isProse(value);
    const was = before?.[value.name];
    const changed =
      !prose &&
      value.in === "body" &&
      before !== null &&
      value.name in before &&
      stable(was) !== stable(now);
    const choices = (value.allowed ?? []).map((option) => ({
      key: stable(option),
      value: option,
      words: partsText(this.callParts(value.name, option)),
    }));
    const pathIssue = value.in === "path" && typeof now === "string" && ISSUE_KEY.test(now);
    return {
      before: changed ? this.callParts(value.name, was) : [],
      choices,
      chosen: choices.find((choice) => choice.key === stable(now))?.key,
      head: value.head === true,
      input,
      label: FIELD_LABELS[value.name] ?? valueTitle(value),
      name: value.name,
      now,
      parts:
        value.shown !== undefined && edit === undefined
          ? [text(value.shown)]
          : pathIssue
            ? [this.issue(now)]
            : this.callParts(value.name, now),
      problem: valueProblem(row, value, edit),
      prose,
      text: inputText(value, edit),
      where: value.in,
    };
  }
}

function markedCount(parts: readonly Part[], mark: PartMark): number {
  return parts.filter((part) => part.mark === mark).length;
}

function fieldVerb(change: ValueChange): string {
  const marks = markedCount(change.after, "added") + markedCount(change.before, "removed") > 0;
  const removed = marks ? markedCount(change.before, "removed") : change.before.length;
  const adds = marks ? markedCount(change.after, "added") > 0 : change.after.length > 0;
  const removes = removed > 0;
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
      return removed > 1 ? "Remove labels from" : "Remove a label from";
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

interface CallDocument {
  readonly diff: readonly DiffLine[];
  readonly hidden: readonly string[];
  readonly suggested: boolean;
  readonly summary: string | undefined;
}

function blockDiff(was: unknown, now: unknown): readonly DiffLine[] {
  const old = typeof was === "string" && was !== "" ? was.split("\n") : [];
  const made = typeof now === "string" && now !== "" ? now.split("\n") : [];
  let head = 0;
  while (head < old.length && head < made.length && old[head] === made[head]) head++;
  let tail = 0;
  while (
    tail < old.length - head &&
    tail < made.length - head &&
    old[old.length - 1 - tail] === made[made.length - 1 - tail]
  )
    tail++;
  const lines = (texts: readonly string[], kind: DiffLine["kind"]): readonly DiffLine[] =>
    texts.map((text) => ({ kind, text }));
  return [
    ...lines(old.slice(0, head), "same"),
    ...lines(old.slice(head, old.length - tail), "removed"),
    ...lines(made.slice(head, made.length - tail), "added"),
    ...lines(old.slice(old.length - tail), "same"),
  ];
}

function blockText(edits: unknown): ReadonlyMap<unknown, unknown> {
  return new Map(
    (Array.isArray(edits) ? edits : []).map((edit: unknown) => {
      const { block, markdown } = valuesOf(edit);
      return [block, markdown];
    })
  );
}

function callDocument(after: Values, was: Values): CallDocument | undefined {
  if (Array.isArray(after.edits) && typeof after.version === "number") {
    const old = blockText(was.edits);
    return {
      diff: after.edits.flatMap((edit: unknown, at: number) => {
        const { block, markdown } = valuesOf(edit);
        const gap: readonly DiffLine[] = at === 0 ? [] : [{ kind: "same", text: "…" }];
        return [...gap, ...blockDiff(old.get(block), markdown)];
      }),
      hidden: ["edits", "version", "delete_count"],
      suggested: false,
      summary: undefined,
    };
  }
  const anchor = valuesOf(after.anchor);
  const suggested = valuesOf(after.suggestion).replace_with;
  if (typeof suggested === "string" && typeof anchor.quote === "string") {
    return {
      diff: [...linesOf(anchor.quote, "removed"), ...linesOf(suggested, "added")],
      hidden: ["anchor", "body", "suggestion"],
      suggested: true,
      summary: textOf(after.body),
    };
  }
  const summary = textOf(after.summary);
  if (!Array.isArray(after.ops) || summary === undefined) return undefined;
  return {
    diff: after.ops.flatMap((op: unknown, at: number) => {
      const { find, markdown, with: now } = valuesOf(op);
      const gap: readonly DiffLine[] = at === 0 ? [] : [{ kind: "same", text: "…" }];
      return [...gap, ...linesOf(find, "removed"), ...linesOf(now ?? markdown, "added")];
    }),
    hidden: ["ops", "summary"],
    suggested: false,
    summary,
  };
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

export type LastingAt = "waiting" | "done" | "kept";

export function lastingWords(row: PlanRow, at: LastingAt): string {
  if (row.leaves === "stays") return "Stays after Undo";
  if (isMessage(row)) {
    return at === "waiting" ? "Cannot be undone once sent" : deliveredWords(row.delivered ?? []);
  }
  return at === "kept" ? "Not undone" : "Cannot be undone";
}

type Delivered = NonNullable<PlanRow["delivered"]>[number];

const DELIVERY_NOT_KNOWN = "Delivery not known";

function outcomeWords(outcome: Delivered["outcome"]): string {
  switch (outcome) {
    case "posted":
      return "Posted";
    case "unknown":
      return DELIVERY_NOT_KNOWN;
    default:
      return DELIVERY_STATE_WORDS[outcome];
  }
}

function deliveredWords(delivered: readonly Delivered[]): string {
  const [only, ...more] = delivered;
  if (only === undefined || (more.length === 0 && only.outcome === "unknown")) {
    return DELIVERY_NOT_KNOWN;
  }
  if (more.length === 0) {
    return only.outcome === "failed"
      ? DELIVERY_STATE_WORDS.failed
      : `${outcomeWords(only.outcome)}, not undone`;
  }
  const said = delivered
    .map(
      ({ count, outcome }) =>
        `${outcomeWords(outcome).toLowerCase()} ${outcome === "unknown" ? "for" : "to"} ${count}`
    )
    .join(", ");
  return `${said.charAt(0).toUpperCase()}${said.slice(1)}`;
}

function callHead(says: string | undefined, values: readonly PlanValue[]): string | undefined {
  const said = says?.trim() ?? "";
  const [first] = values.filter((value) => value.head !== true);
  if (first === undefined && values.length > 0) return said;
  if (first === undefined) return said;
  const lead = `${first.label ?? valueName(first.name)} `;
  const at = said.indexOf(": ");
  if (at > 0 && said.startsWith(lead, at + 2)) return said.slice(0, at);
  return said === "" || said.startsWith(lead) ? "" : undefined;
}

const REVIEW_WAIT_WORDS: Readonly<Record<string, string>> = {
  agent_session: "an agent session holds this issue or would be told of the change",
  always_waits: "changes of this kind always wait",
  another_holder: "another holder has this issue's claim",
  needs: "it needs a change that waits",
  not_asked: "your words did not ask for this change",
  text: "it writes new text for you to read",
  unsure: "the review was not sure of it",
};

export function reviewWaitWords(review: NonNullable<PlanRow["review"]>): string | undefined {
  if (review.reason === "needs" && review.needs_row !== undefined) {
    return `it needs change ${review.needs_row + 1}, which waits`;
  }
  return REVIEW_WAIT_WORDS[review.reason];
}

export function rowView(
  row: PlanRow,
  plan: Pick<ChangePlan, "rows" | "titles">,
  edits: RowEdits,
  valueEdits: ValueEdits = {}
): RowView {
  return { ...classView(row, plan, edits, valueEdits), kept: cannotUndo(row) };
}

function namesAssignee(call: unknown): boolean {
  if (typeof call !== "object" || call === null || !("body" in call)) return true;
  const { body } = call;
  return typeof body !== "object" || body === null || "assignee" in body;
}

function classView(
  row: PlanRow,
  plan: Pick<ChangePlan, "rows" | "titles">,
  edits: RowEdits,
  valueEdits: ValueEdits
): RowView {
  const reader = new RowReader(plan, edits, valueEdits);
  const after = shownAfter(row, edits[row.row]);
  const before = row.before === null ? null : valuesOf(row.before);
  const base: Omit<RowView, "sentence"> = {
    also: textOf(row.also),
    body: undefined,
    changes: [],
    chips: [],
    diff: [],
    kept: false,
    needs: row.needs ?? [],
    newIssue: undefined,
    quote: undefined,
    row: row.row,
    spec: undefined,
    summary: undefined,
    values: [],
  };
  const subject = reader.issue(row.issue ?? row.item);
  switch (row.class) {
    case "call": {
      const values = row.values ?? [];
      const head = callHead(row.says, values);
      const headed = head !== undefined && values.some((value) => value.head === true);
      const target =
        head === undefined || headed || row.issue !== undefined
          ? undefined
          : values.find((value) => value.in === "path" && value.shown !== undefined);
      const named =
        head === undefined || headed
          ? []
          : row.issue !== undefined
            ? [reader.issue(row.issue)]
            : target?.shown !== undefined
              ? [text(target.shown)]
              : [];
      const edited = valueEdits[row.row] ?? {};
      const document = callDocument(after, valuesOf(row.was));
      const hidden =
        document === undefined || (document.suggested && document.summary === undefined)
          ? []
          : document.hidden;
      const verb =
        head !== undefined && document?.suggested === true
          ? row.issue === undefined
            ? "Suggest a change in"
            : "Suggest a change in a document of"
          : undefined;
      return {
        ...base,
        diff: document?.diff ?? [],
        kept: row.undoable === false,
        sentence: [
          text(verb ?? (head === undefined ? (row.says ?? "") : head || "Change")),
          ...named,
        ],
        summary: document?.summary,
        values: values
          .filter(
            (value) =>
              value !== target &&
              !(value.in === "body" && hidden.includes(value.name)) &&
              (row.issue === undefined ||
                named.length === 0 ||
                value.in !== "path" ||
                value.value !== row.issue)
          )
          .map((value) => reader.valueView(row, value, edited[value.name], before)),
      };
    }
    case "create_plain": {
      const chips = NEW_ISSUE_FIELDS.filter(
        (field) => field !== "parent" && after[field] !== undefined
      )
        .map((field) => reader.change(field, null, after))
        .filter((change): change is ValueChange => change !== undefined && change.after.length > 0);
      const parent = typeof after.parent === "string" ? [reader.issue(after.parent)] : [];
      const under = parent.length === 0 ? [] : [text(`in ${row.item}, under`), ...parent];
      const where = under.length === 0 ? [text(`in ${row.item}`)] : under;
      const typed = edits[row.row]?.spec;
      const made = { ...base, chips, spec: typeof typed === "string" ? typed : textOf(after.spec) };
      if (row.created === undefined && row.state === "waiting") {
        return {
          ...made,
          newIssue: {
            assigneeDefault: !namesAssignee(row.arguments),
            parent,
            project: row.item,
            title: reader.newTitle(row),
          },
          sentence: [text("File a new issue in"), text(row.item)],
        };
      }
      if (row.created === undefined) {
        return {
          ...made,
          sentence: [
            text(row.state === "done" ? "Filed" : "File"),
            text(`“${reader.newTitle(row)}”`),
            ...where,
          ],
        };
      }
      return {
        ...made,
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
