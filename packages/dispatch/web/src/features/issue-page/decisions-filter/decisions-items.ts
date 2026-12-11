import type {
  Actor,
  AskWithTrees,
  DecisionLink,
  DisplayTree,
  DecisionEntry as ReadDecision,
} from "../../../api/types";
import { compareTimestamps } from "../../../lib/timestamps";
import type { ChangeComment } from "../decision-review";
import type { TreeAsk, TreeNode } from "../issue-tree";
import { outlineKind } from "../outline/node-kind-tables";
import type { OutlineNode, OutlineSource, OutlineTuple } from "../outline/outline-source";
import { withoutDirectiveLines } from "../RowText";
import { deciderOf } from "../tree-drafts";
import {
  type AskEntry,
  type DecisionsEntry,
  type DecisionsParts,
  decisionsParts,
} from "./decisions-parts";

export const DECISIONS_PAGE_SIZE = 20;

/** A part's loaded entries are paged independently. A wire remaining count includes context and
 * other parts, so it cannot replace this exact per-part count. Paging never folds an entry. */
export function decisionsWindow<T>(entries: readonly T[], shown = DECISIONS_PAGE_SIZE) {
  const end = Math.min(entries.length, Math.max(DECISIONS_PAGE_SIZE, shown));
  return { entries: entries.slice(0, end), left: entries.length - end, shown: end };
}

export function entryIsWaiting(entry: DecisionsEntry): boolean {
  if (entry.life === "overtaken" || entry.life === "gone") return false;
  if (entry.kind === "ask") return entry.node.question && entry.node.waiting;
  return (
    entry.shapes.length > 0 &&
    entry.decision?.decided_by?.kind !== "person" &&
    entry.standing === "waiting_review"
  );
}

export interface DecisionsItemsModel {
  readonly parts: DecisionsParts;
  readonly waiting: {
    readonly open_questions: number;
    readonly review: number;
    readonly total: number;
  };
  readonly restated: ReadonlyMap<string, string>;
}

/** Decisions over the canonical answer alone. No hook or independent decisions read participates.
 * The existing grouping rule also serves legacy entries; original nodes and review packets stay
 * beside that renderer adapter. A restating decision never reaches either the list or its count. */
export function projectDecisionsItems(source: OutlineSource, reader?: string): DecisionsItemsModel {
  const issue = source.pages[0]?.issue ?? "";
  const nodes = new Map<string, TreeNode>();
  const records: ReadDecision[] = [];
  const asks: TreeAsk[] = [];
  const references = new Map<string, string>();
  const tuplesByFrom = new Map<string, OutlineTuple[]>();
  for (const tuple of source.tuples) {
    const held = tuplesByFrom.get(tuple.from.id);
    if (held === undefined) tuplesByFrom.set(tuple.from.id, [tuple]);
    else held.push(tuple);
  }
  for (const node of source.nodes.values()) {
    if (source.noRowNodes.has(node.id)) continue;
    const kind = outlineKind(node);
    if (
      kind !== "ask" &&
      kind !== "decision" &&
      kind !== "requirement" &&
      kind !== "criterion" &&
      kind !== "reading"
    )
      continue;
    const record =
      kind === "decision" || kind === "ask"
        ? decisionRecord(node, source, tuplesByFrom.get(node.id) ?? [])
        : undefined;
    const actor =
      kind === "ask" || record?.decided_by === null || record?.decided_by === undefined
        ? actorOf(node.author[0])
        : deciderOf(record.decided_by);
    const document = fields(node.document);
    const slug = string(document.slug);
    const blockId = string(node.block_id);
    const reference =
      record?.ref ??
      (slug !== undefined && blockId !== undefined
        ? `dispatch://${issue}/${slug === "spec" ? "spec" : `artifact/${slug}`}#b-${blockId}`
        : `dispatch://${node.id}`);
    const question = kind === "ask" ? questionRecord(node, issue) : undefined;
    if (question !== undefined) asks.push(question);
    if (record !== undefined) records.push(record);
    const tree: TreeNode = {
      alsoUnder: [],
      children: [],
      chips: [],
      facts: [],
      gaps: [],
      held: 0,
      id: node.id,
      type: kind === "criterion" ? "requirement" : kind,
      text: withoutDirectiveLines(node.text),
      reference,
      author: actor,
      at: node.made_at ?? undefined,
      question: question?.state === "open",
      replaced: record?.replaced ?? false,
      transcluded: false,
      waiting:
        kind === "ask"
          ? question?.waiting_on === "person" &&
            question.waiting_on_person === reader &&
            reader !== undefined
          : record?.waiting_review === true,
      ...(kind === "ask" ? { state: question?.state as TreeNode["state"] } : {}),
      ...(question?.answer == null
        ? {}
        : {
            answer: {
              at: question.answer.at,
              by: { id: question.answer.user, kind: "user" as const },
              selected: question.answer.selected ?? [],
              text: question.answer.text ?? "",
            },
          }),
      ...(node.text_tree === undefined ? {} : { tree: node.text_tree as DisplayTree }),
      ...(kind === "ask"
        ? { source: { id: node.id, issue, kind: "ask" as const } }
        : typeof document.artifact_id === "string"
          ? { source: { id: document.artifact_id, issue, kind: "artifact" as const } }
          : {}),
    };
    nodes.set(node.id, tree);
    references.set(reference, node.id);
    references.set(`dispatch://${node.id}`, node.id);
  }
  const root: TreeNode = {
    alsoUnder: [],
    children: [...nodes.values()],
    chips: [],
    facts: [],
    gaps: [],
    held: nodes.size,
    id: issue,
    type: "issue",
    text: "",
    question: false,
    replaced: false,
    transcluded: false,
    waiting: false,
  };
  const changes = new Map<string, ChangeComment>();
  const recordsById = new Map(records.map((record) => [record.node.id, record]));
  for (const tuple of source.tuples) {
    if (tuple.kind !== "anchored_to") continue;
    const comment = source.nodes.get(tuple.from.id);
    const decision = recordsById.get(tuple.to.id);
    const author = actorOf(comment?.author[0]);
    if (
      comment?.kind !== "comment" ||
      comment.made_at === null ||
      author?.kind !== "user" ||
      decision === undefined
    )
      continue;
    const data = fields(comment.comment);
    if (data.deleted_at != null || comment.deleted_at != null) continue;
    const since = [decision.changed_at, decision.kept?.kept_at].filter(
      (at): at is string => typeof at === "string"
    );
    if (!since.every((at) => compareTimestamps(comment.made_at as string, at) > 0)) continue;
    const held = changes.get(decision.ref);
    if (held !== undefined && compareTimestamps(held.created_at, comment.made_at) >= 0) continue;
    changes.set(decision.ref, {
      id: comment.id,
      body: comment.text,
      author,
      created_at: comment.made_at,
      edited_at: string(data.edited_at) ?? string(comment.edited_at) ?? null,
      anchor: (data.anchor ?? comment.anchor ?? null) as ChangeComment["anchor"],
      deleted_at: null,
    });
  }
  const grouped = decisionsParts({
    asks,
    changes,
    decisions: { entries: records, decisions: [], open_questions: [], document: null },
    issueKey: issue,
    nodeIdOf: (ref) => references.get(ref),
    reader,
    root,
  });
  const attach = <T extends DecisionsEntry>(entry: T): T => {
    const node = source.nodes.get(entry.node.id);
    if (node === undefined) return entry;
    const readings =
      entry.kind !== "decision" || entry.decision?.decided_by?.kind === "person"
        ? undefined
        : (source.childrenByParent.get(node.id) ?? []).flatMap((placement) => {
            const reading = nodes.get(placement.nodeId);
            return reading?.type === "reading" ? [reading] : [];
          });
    return {
      ...entry,
      sourceNode: node,
      life: node.state,
      visibility: node.visibility,
      ...(readings === undefined ? {} : { readings }),
    };
  };
  const parts: DecisionsParts = {
    ...grouped,
    open_questions: grouped.open_questions.map(attach),
    review: grouped.review.map(attach),
    yours: grouped.yours.map(attach),
    others: grouped.others.map(attach),
    agents: grouped.agents.map(attach),
  };
  const open_questions = parts.open_questions.filter(entryIsWaiting).length;
  const review = parts.review.filter(entryIsWaiting).length;
  return {
    parts,
    restated: source.restated,
    waiting: { open_questions, review, total: open_questions + review },
  };
}

/** The shared AskBody consumes the real ask when available. The legacy TreeNode adapter supplies
 * only fields its read actually held; it never writes a second version of an answered question. */
export function decisionQuestion(entry: AskEntry): AskWithTrees {
  if (entry.ask !== undefined) return entry.ask;
  const node = entry.node;
  return {
    anchor: null,
    answer:
      node.answer === undefined
        ? null
        : {
            at: node.answer.at,
            selected: [...node.answer.selected],
            text: node.answer.text,
            user: node.answer.by?.id ?? "",
          },
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: node.author ?? { id: "", kind: "unknown" },
    block_id: null,
    created_at: node.at ?? "",
    edited_at: null,
    id: node.id,
    issue_key: node.source?.issue ?? null,
    kind: "question",
    multiple: node.multiple === true,
    options: node.options === undefined ? null : [...node.options],
    question: node.text,
    ...(node.tree === undefined ? {} : { question_tree: node.tree }),
    state: node.question ? "open" : (node.state ?? "open"),
    urgency: "med",
    ...(entry.declined === undefined
      ? {}
      : {
          resolution: {
            actor: entry.declined.by,
            at: entry.at ?? "",
            kind: "declined",
            reason: entry.declined.note ?? "",
          },
        }),
  };
}

function fields(value: unknown): Readonly<Record<string, unknown>> {
  return value !== null && typeof value === "object"
    ? (value as Readonly<Record<string, unknown>>)
    : {};
}
function string(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}
function actorOf(value: Readonly<Record<string, unknown>> | undefined): Actor | undefined {
  if (value === undefined || typeof value.id !== "string") return undefined;
  const kind = value.kind === "person" ? "user" : value.kind;
  return typeof kind === "string" ? ({ ...value, id: value.id, kind } as Actor) : undefined;
}

function questionRecord(node: OutlineNode, issue: string): TreeAsk {
  const ask = fields(node.ask);
  const answer = string(ask.answer);
  const state = string(ask.answer_state) ?? string(ask.state) ?? "open";
  const answered = state === "answered";
  return {
    ...ask,
    anchor: (ask.anchor ?? null) as TreeAsk["anchor"],
    artifact_id: string(ask.artifact_id) ?? null,
    asked_of: string(ask.asked_of) ?? null,
    asked_of_at: string(ask.asked_of_at) ?? null,
    asked_of_by: string(ask.asked_of_by) ?? null,
    author: actorOf(node.author[0]) ?? { id: "", kind: "unknown" },
    block_id: string(ask.block_id) ?? null,
    created_at: node.made_at ?? "",
    edited_at: null,
    id: node.id,
    issue_key: issue,
    kind: string(ask.kind) ?? "question",
    multiple: ask.multiple === true,
    options: (ask.options ?? null) as TreeAsk["options"],
    question: node.text,
    ...(node.text_tree === undefined ? {} : { question_tree: node.text_tree as DisplayTree }),
    state,
    urgency: string(ask.urgency) ?? "med",
    answer: !answered
      ? null
      : {
          at: string(ask.answered_at) ?? "",
          user: string(ask.answered_by) ?? "",
          text: answer ?? null,
          selected: (ask.selected ?? null) as string[] | null,
        },
    ...(ask.resolution == null ? {} : { resolution: ask.resolution as TreeAsk["resolution"] }),
  };
}

function decisionRecord(
  node: OutlineNode,
  source: OutlineSource,
  tuples: readonly OutlineTuple[]
): ReadDecision | undefined {
  const raw = fields(node.decision);
  if (Object.keys(raw).length === 0) return undefined;
  const ask = fields(node.ask);
  const document = fields(node.document);
  const ref = string(raw.ref) ?? `dispatch://${node.id}`;
  const tuple = tuples.find((tie) => tie.kind === "decided_by");
  const recorded = fields(raw.decided_by);
  const author = tuple === undefined ? recorded : { ...recorded, ...tuple.to };
  const context =
    typeof author.id === "string" ? source.nodes.get(author.id)?.author[0] : undefined;
  const title = string(author.title) ?? string(fields(context?.origin).session_title);
  const decided_by =
    typeof author.id === "string" && typeof author.kind === "string"
      ? {
          kind: author.kind === "user" ? "person" : author.kind,
          id: author.id,
          ...(title === undefined ? {} : { title }),
        }
      : null;
  const shaped = tuples.filter((tie) => tie.kind === "shaped");
  const fromBlock = string(raw.block_id) ?? "";
  const links =
    shaped.length === 0
      ? ((raw.links ?? []) as DecisionLink[])
      : shaped.flatMap((tie) => shapedLink(tie, source, fromBlock));
  const kept = (raw.kept ?? null) as ReadDecision["kept"];
  return {
    ...raw,
    answer: node.kind === "ask" ? (string(ask.answer) ?? null) : null,
    answer_state:
      node.kind === "ask" ? (string(ask.answer_state) ?? string(ask.state) ?? null) : null,
    answered_at: string(ask.answered_at) ?? null,
    answered_by: string(ask.answered_by) ?? null,
    changed_at: string(raw.changed_at) ?? node.made_at,
    changed_version: Number(raw.changed_version ?? 0),
    decided_by,
    declined: false,
    declined_note: null,
    document:
      typeof document.artifact_id !== "string"
        ? null
        : {
            artifact_id: document.artifact_id,
            block: node.id,
            block_id: string(node.block_id) ?? "",
            ref,
          },
    from_ask: (raw.asks ?? []) as string[],
    kept,
    kept_by: kept?.kept_by ?? null,
    kept_text_sum: null,
    kind: node.kind === "ask" ? "person" : "agent",
    multiple: null,
    node: { id: node.id, kind: node.kind },
    options: null,
    question: null,
    readings: [],
    ref,
    replaced: raw.replaced === true,
    resolution: null,
    selected: null,
    shaped: links,
    state: node.state as ReadDecision["state"],
    text: node.text,
    text_sha256: string(raw.text_sha256) ?? "",
    ...(node.text_tree === undefined ? {} : { text_tree: node.text_tree as DisplayTree }),
    uncertainty: string(raw.uncertainty) ?? null,
    uncertainty_reason: string(raw.uncertainty_reason) ?? null,
    urgency: null,
    waiting_review: raw.waiting_review === true,
  };
}

type GraphNodeKind = DecisionLink["to"]["kind"];

/** Every kind a graph read names a node by (`GraphNode.kind`). */
const GRAPH_NODE_KINDS: Readonly<Record<GraphNodeKind, true>> = {
  artifact: true,
  ask: true,
  ask_block: true,
  block: true,
  comment: true,
  comment_block: true,
  component: true,
  constraint: true,
  interaction: true,
  issue: true,
  lens: true,
  lens_block: true,
  lens_kind: true,
  message: true,
  message_block: true,
  page: true,
  person: true,
  result: true,
  risk: true,
  role: true,
  session: true,
};

function isGraphNodeKind(kind: string): kind is GraphNodeKind {
  return Object.hasOwn(GRAPH_NODE_KINDS, kind);
}

/** A `shaped` tuple as the decision read's link. Its far end holds only what the tree read gives
 *  of that node; a far end of a kind no graph read names is no link. */
function shapedLink(tie: OutlineTuple, source: OutlineSource, fromBlock: string): DecisionLink[] {
  const kind = tie.to.kind;
  if (!isGraphNodeKind(kind)) return [];
  const target = source.nodes.get(tie.to.id);
  return [
    {
      changed_since_tie: tie.changed_since_tie === true,
      created_at: string(tie.created_at) ?? "",
      created_version: Number(tie.created_version ?? 0),
      from_block: fromBlock,
      stale: tie.stale === true,
      to: {
        block_id: string(target?.block_id),
        changed_at: null,
        changed_by: null,
        id: tie.to.id,
        kind,
        made_at: target?.made_at ?? null,
        made_by: null,
        parent: null,
        parent_version: null,
        ref: string(tie.to.ref) ?? `dispatch://${tie.to.id}`,
        text: target?.text,
      },
    },
  ];
}
