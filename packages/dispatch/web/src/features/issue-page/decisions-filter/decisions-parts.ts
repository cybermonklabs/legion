import type {
  Actor,
  CommentWithTrees,
  DisplayTree,
  IssueDecisions,
  DecisionEntry as ReadEntry,
} from "../../../api/types";
import { compareTimestamps, isTimestamp } from "../../../lib/timestamps";
import { isDecisionEntry, personDecisionAsk } from "../../issue/decision-entries";
import { blockFragment } from "../../refs/block-reference";
import { buildIssuePath } from "../../refs/page-routes";
import { parseNodeReference } from "../../refs/routes";
import type { TextSource } from "../../refs/text-references";
import { type ChangeComment, inReviewList } from "../decision-review";
import { presetPath } from "../issue-address";
import { type ParentLine, parentLineOf, type TreeAsk, type TreeNode } from "../issue-tree";
import { type DecisionState, isReader } from "../page-words";
import { deciderOf } from "../tree-drafts";

export const DECISIONS_PART_ORDER = [
  "named",
  "open_questions",
  "review",
  "yours",
  "others",
  "agents",
] as const;

export type DecisionsPart = (typeof DECISIONS_PART_ORDER)[number];

export interface ShapedStatement {
  readonly id: string;
  readonly node: TreeNode;
  readonly path?: string;
  readonly stale: boolean;
}

interface EntryBase {
  readonly at?: string;
  readonly node: TreeNode;
  readonly parent?: ParentLine;
  readonly path?: string;
  readonly shapes: readonly ShapedStatement[];
}

export interface AskDeclined {
  readonly by: Actor;
  readonly note?: string;
  readonly source: TextSource;
  readonly tree?: DisplayTree;
}

export interface AskEntry extends EntryBase {
  readonly declined?: AskDeclined;
  readonly kind: "ask";
}

export interface DecisionChange {
  readonly at: string;
  readonly body: string;
  readonly by: Actor;
  readonly editedAt: string | null;
  readonly id: string;
  readonly path: string;
  readonly source: TextSource;
  readonly tree?: DisplayTree;
}

export interface DecisionEntry extends EntryBase {
  readonly change?: DecisionChange;
  readonly keptBy?: Actor;
  readonly kind: "decision";
  readonly standing?: DecisionState;
}

export interface NamedEntry extends EntryBase {
  readonly kind: "named";
}

export type DecisionsEntry = AskEntry | DecisionEntry;

export interface DecisionsParts {
  readonly agents: readonly DecisionEntry[];
  readonly named: readonly NamedEntry[];
  readonly open_questions: readonly AskEntry[];
  readonly others: readonly DecisionsEntry[];
  readonly review: readonly DecisionEntry[];
  readonly yours: readonly DecisionsEntry[];
}

export type DecisionsAsk = Pick<TreeAsk, "id" | "resolution">;

export function conversationPath(node: Pick<TreeNode, "reference">): string | undefined {
  const route = node.reference === undefined ? undefined : parseNodeReference(node.reference);
  if (route === undefined || !("key" in route)) return undefined;
  if (route.kind === "ask" || route.kind === "comment" || route.kind === "message") {
    return buildIssuePath({ id: route.id, key: route.key, kind: route.kind });
  }
  const block = "block" in route ? route.block : undefined;
  return block === undefined
    ? undefined
    : `${presetPath(route.key, "conversation")}${blockFragment(block.id)}`;
}

export function decisionsParts({
  asks,
  changes,
  decisions,
  issueKey,
  nodeIdOf,
  reader,
  root,
  view,
}: {
  readonly asks: readonly DecisionsAsk[] | undefined;
  readonly changes?: ReadonlyMap<
    string,
    ChangeComment & Pick<CommentWithTrees, "body_tree" | "question_document">
  >;
  readonly decisions: IssueDecisions | undefined;
  readonly issueKey: string;
  readonly nodeIdOf: (reference: string) => string | undefined;
  readonly reader: string | undefined;
  readonly root: TreeNode;
  readonly view?: TreeNode;
}): DecisionsParts {
  const placed = placements(root);
  const kept = view === undefined ? undefined : idsOf(view);
  const decided = (decisions?.entries ?? []).filter(isDecisionEntry);
  const rows = new Map(decided.map((row) => [row.ref, row]));
  const personal = new Map<string, ReadEntry[]>();
  for (const row of decided) {
    const ask = personDecisionAsk(row);
    if (ask === undefined) continue;
    const held = personal.get(ask);
    if (held === undefined) personal.set(ask, [row]);
    else held.push(row);
  }
  const closings = new Map((asks ?? []).map((ask) => [ask.id, ask.resolution]));
  const isStatement = (reference: string): boolean =>
    placed.get(nodeIdOf(reference) ?? "")?.node.type === "requirement";
  const open: AskEntry[] = [];
  const review: DecisionEntry[] = [];
  const yours: DecisionsEntry[] = [];
  const others: DecisionsEntry[] = [];
  const agents: DecisionEntry[] = [];
  const named: NamedEntry[] = [];
  const decidedBy = (by: Actor | undefined): DecisionsEntry[] =>
    isReader(by, reader) ? yours : others;
  for (const { node, parent } of placed.values()) {
    if (kept !== undefined && !kept.has(node.id)) continue;
    const base = {
      node,
      ...(parent === undefined ? {} : { parent }),
      ...pathOf(node),
    };
    if (node.type === "ask") {
      const askId = askIdOf(node) ?? "";
      const shaped = (personal.get(askId) ?? []).flatMap((row) => row.shaped ?? []);
      const shapes = shapesOf({ shaped }, nodeIdOf, placed);
      const closing = closings.get(askId);
      if (node.question) {
        open.push({ ...base, ...timeOf(node.at), kind: "ask", shapes });
        continue;
      }
      const note = closing?.reason ?? "";
      const declined: AskDeclined | undefined =
        node.state === "declined" && closing !== undefined
          ? {
              by: closing.actor,
              // The ask's node names the document its read named for the ask's texts.
              source: { document: node.source?.document, id: askId, issue: issueKey, kind: "ask" },
              ...(note === "" ? {} : { note }),
              ...(note === "" || closing.reason_tree === undefined
                ? {}
                : { tree: closing.reason_tree }),
            }
          : undefined;
      decidedBy(node.answer?.by ?? closing?.actor).push({
        ...base,
        ...timeOf(node.answer?.at ?? closing?.at ?? node.at),
        ...(declined === undefined ? {} : { declined }),
        kind: "ask",
        shapes,
      });
      continue;
    }
    if (node.type !== "decision") {
      if (kept !== undefined && node !== root) {
        named.push({ ...base, ...timeOf(node.at), kind: "named", shapes: [] });
      }
      continue;
    }
    const row = rows.get(node.reference ?? "");
    if (row === undefined) {
      agents.push({ ...base, ...timeOf(node.at), kind: "decision", shapes: [] });
      continue;
    }
    const shapes = shapesOf(row, nodeIdOf, placed);
    const asked = row.replaced ? undefined : changes?.get(row.ref);
    const standing = standingOf(row, asked !== undefined);
    const keptBy: Actor | undefined =
      standing !== "kept" || row.kept === null ? undefined : { id: row.kept.kept_by, kind: "user" };
    const entry: DecisionEntry = {
      ...base,
      ...timeOf(row.changed_at ?? node.at),
      ...(asked === undefined
        ? {}
        : {
            change: {
              at: asked.created_at,
              body: asked.body,
              by: asked.author,
              editedAt: asked.edited_at,
              id: asked.id,
              path: buildIssuePath({ id: asked.id, key: issueKey, kind: "comment" }),
              source: {
                document: asked.question_document,
                id: asked.id,
                issue: issueKey,
                kind: "comment",
              },
              ...(asked.body_tree === undefined ? {} : { tree: asked.body_tree }),
            },
          }),
      ...(keptBy === undefined ? {} : { keptBy }),
      kind: "decision",
      shapes,
      ...(standing === undefined ? {} : { standing }),
    };
    const decider = deciderOf(row.decided_by);
    if (decider?.kind === "user") {
      decidedBy(decider).push(entry);
    } else if (row.replaced) {
      agents.push(entry);
    } else if (asked !== undefined) {
      decidedBy(asked.author).push({ ...entry, ...timeOf(asked.created_at) });
    } else if (inReviewList(row, isStatement)) {
      review.push(entry);
    } else if (shapes.length === 0) {
      agents.push(entry);
    } else {
      decidedBy(keptBy).push({
        ...entry,
        ...timeOf(row.kept?.kept_at ?? row.changed_at ?? node.at),
      });
    }
  }
  return {
    agents: newestFirst(agents),
    named,
    open_questions: [
      ...open.filter((entry) => entry.node.waiting),
      ...open.filter((entry) => !entry.node.waiting),
    ],
    others: newestFirst(others),
    review: newestFirst(review),
    yours: newestFirst(yours),
  };
}

interface Placement {
  readonly node: TreeNode;
  readonly parent?: ParentLine;
}

export function placements(root: TreeNode): ReadonlyMap<string, Placement> {
  const placed = new Map<string, Placement>();
  const walk = (node: TreeNode, above: TreeNode | undefined): void => {
    if (!placed.has(node.id)) {
      placed.set(node.id, {
        node,
        ...(above === undefined || above === root ? {} : { parent: parentLineOf(above) }),
      });
    }
    for (const child of node.children) walk(child, node);
  };
  walk(root, undefined);
  return placed;
}

function idsOf(view: TreeNode): ReadonlySet<string> {
  const ids = new Set<string>();
  const walk = (node: TreeNode): void => {
    ids.add(node.id);
    for (const child of node.children) walk(child);
  };
  walk(view);
  return ids;
}

export function askIdOf(node: TreeNode): string | undefined {
  if (node.type !== "ask" || node.reference === undefined) return undefined;
  const route = parseNodeReference(node.reference);
  return route?.kind === "ask" ? route.id : undefined;
}

function timeOf(at: string | null | undefined): { readonly at?: string } {
  return at == null || !isTimestamp(at) ? {} : { at };
}

function pathOf(node: TreeNode): { readonly path?: string } {
  const path = conversationPath(node);
  return path === undefined ? {} : { path };
}

function standingOf(
  row: Pick<ReadEntry, "kept" | "replaced" | "waiting_review">,
  changed: boolean
): DecisionState | undefined {
  if (row.replaced) return "replaced";
  if (changed) return "change_requested";
  if (row.waiting_review) return "waiting_review";
  return row.kept === null ? undefined : "kept";
}

function shapesOf(
  row: Pick<ReadEntry, "shaped">,
  nodeIdOf: (reference: string) => string | undefined,
  placed: ReadonlyMap<string, Placement>
): readonly ShapedStatement[] {
  const shapes = new Map<string, ShapedStatement>();
  for (const link of row.shaped ?? []) {
    const statement =
      link.to.ref === undefined ? undefined : placed.get(nodeIdOf(link.to.ref) ?? "");
    if (statement === undefined || statement.node.type !== "requirement") continue;
    const node = statement.node;
    const held = shapes.get(node.id);
    shapes.set(node.id, {
      id: node.id,
      node,
      ...pathOf(node),
      stale: link.stale || held?.stale === true,
    });
  }
  return [...shapes.values()];
}

function newestFirst<Entry extends EntryBase>(entries: readonly Entry[]): readonly Entry[] {
  return entries
    .map((entry, index) => ({ entry, index }))
    .sort((one, other) => {
      const left = one.entry.at;
      const right = other.entry.at;
      if (left === undefined || right === undefined) {
        return left === right ? one.index - other.index : left === undefined ? 1 : -1;
      }
      return compareTimestamps(right, left) || one.index - other.index;
    })
    .map(({ entry }) => entry);
}
