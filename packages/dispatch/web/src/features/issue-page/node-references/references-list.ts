import type {
  CommentWithTrees,
  DisplayTree,
  GraphEdge,
  GraphReferences,
  IssueAskRow,
  MessageWithTrees,
  ReferenceTarget,
} from "../../../api/types";
import { LINE_FEED } from "../../decision-card/stored-reading";
import { isBlockItemKind } from "../../refs/block-reference";
import { listItemNumber } from "../../refs/markdown-engine";
import { isPartyRoute } from "../../refs/party-references";
import { citesPost } from "../../refs/post-citation";
import type { DispatchReferenceRoute, PartyRoute } from "../../refs/routes";
import { firstWordedBlock, wordsOf } from "../../refs/tree-fragment";
import { drawnLine, firstLineOf } from "../first-line";
import type { LineNames } from "../one-line";
import { NODE_REFERENCES_WORDS } from "../page-words";
import {
  knownIssueKeys,
  plainReferenceWords,
  rowReferenceNames,
  rowReferences,
} from "../row-references";

const MENTIONS = "mentions";

type ReadEdge = NonNullable<GraphReferences["edges"]>[number];

type RowLine = Pick<ReferenceRow, "code" | "words">;

const NO_LINE: RowLine = { code: false, words: "" };

export interface ReferenceRow {
  readonly at: string;
  readonly code: boolean;
  readonly kind: string;
  readonly nodeKind: string;
  readonly ref: string | undefined;
  readonly key: string;
  readonly source: string | undefined;
  readonly words: string;
}

export interface IssueItemReads {
  readonly asks: readonly Pick<IssueAskRow, "id" | "question_tree">[] | undefined;
  readonly comments: readonly Pick<CommentWithTrees, "body_tree" | "id">[] | undefined;
  readonly messages:
    | readonly {
        readonly message: Pick<MessageWithTrees, "body_tree" | "id">;
        readonly replies: readonly Pick<MessageWithTrees, "body_tree" | "id">[] | null;
      }[]
    | undefined;
}

export function issueItemWords(reads: IssueItemReads): ReadonlyMap<string, string> {
  const words = new Map<string, string>();
  const add = (id: string, tree: DisplayTree | undefined): void => {
    if (tree !== undefined) words.set(id, wordsOf(tree));
  };
  for (const ask of reads.asks ?? []) add(ask.id, ask.question_tree);
  for (const comment of reads.comments ?? []) add(comment.id, comment.body_tree);
  for (const thread of reads.messages ?? []) {
    add(thread.message.id, thread.message.body_tree);
    for (const reply of thread.replies ?? []) add(reply.id, reply.body_tree);
  }
  return words;
}

function blockItem(node: GraphEdge["node"]): NonNullable<GraphEdge["node"]["parent"]> | undefined {
  return node.kind === "block" &&
    node.document === undefined &&
    node.parent !== null &&
    isBlockItemKind(node.parent.kind)
    ? node.parent
    : undefined;
}

function citingBlockRef(edge: ReadEdge): string | undefined {
  return edge.node.kind === "block" ? edge.node.ref : undefined;
}

export function citingBlockRefs(
  edges: readonly ReadEdge[],
  itemWords: ReadonlyMap<string, string>
): string[] {
  return edges.flatMap((edge) => {
    const ref = citingBlockRef(edge);
    const item = blockItem(edge.node);
    return ref === undefined || (item !== undefined && itemWords.has(item.id)) ? [] : [ref];
  });
}

export function referenceRows(
  itemWords: ReadonlyMap<string, string>,
  edges: readonly ReadEdge[],
  targets: readonly ReferenceTarget[],
  known: LineNames,
  issue: string | undefined
): ReferenceRow[] {
  const rows = new Map<string, ReferenceRow>();
  const issues = knownIssueKeys(known.names);
  const targetOf = new Map(targets.map((target) => [target.ref, target]));
  for (const edge of edges) {
    const item = blockItem(edge.node);
    const nodeKind = item?.kind ?? edge.node.kind;
    const id = item?.id ?? edge.node.id;
    const key = `${nodeKind}:${id}`;
    const held = rows.get(key);
    if (held !== undefined && (held.kind !== MENTIONS || edge.kind === MENTIONS)) continue;
    const words = isBlockItemKind(nodeKind) ? itemWords.get(id) : undefined;
    const ref = citingBlockRef(edge);
    const target = ref === undefined ? undefined : targetOf.get(ref);
    const line =
      words === undefined
        ? blockLine(target, known, issues, edge.node.issue_key)
        : { code: false, words: namedWords(words, known, issues, issue) };
    rows.set(key, {
      at: held?.at ?? edge.created_at,
      code: line.code,
      key,
      kind: edge.kind,
      nodeKind,
      ref: item?.ref ?? edge.node.ref,
      source: edge.node.issue_key ?? edge.node.project,
      words: line.words,
    });
  }
  return [...rows.values()];
}

const CODE_BLOCK = "code_block";

function blockLine(
  target: ReferenceTarget | undefined,
  known: LineNames,
  issues: readonly string[],
  issue: string | undefined
): RowLine {
  if (target === undefined || target.gone || target.text_tree === undefined) return NO_LINE;
  const reading = firstWordedBlock(target.text_tree);
  if (reading === undefined) return NO_LINE;
  const [block] = reading.content as readonly [DisplayTree];
  if (block.type === CODE_BLOCK) {
    const code = wordsOf(block).split(LINE_FEED);
    return { code: true, words: code.find((line) => line.trim() !== "")?.trim() ?? "" };
  }
  const words = namedWords(`${itemNumbers(reading)}${wordsOf(reading)}`, known, issues, issue);
  return { code: false, words: drawnLine(firstLineOf(words)) };
}

function itemNumbers(reading: DisplayTree): string {
  let numbers = "";
  let node: DisplayTree | undefined = reading;
  while (node !== undefined) {
    const child: DisplayTree | undefined = Array.isArray(node.content)
      ? node.content[0]
      : undefined;
    if (node.type === "ordered_list" && child?.type === "list_item") {
      const attrs = node.attrs as { readonly order?: unknown } | undefined;
      numbers = listItemNumber(attrs?.order, 0, numbers);
    }
    node = child;
  }
  return numbers;
}

function namedWords(
  words: string,
  known: LineNames,
  issues: readonly string[],
  issue: string | undefined
): string {
  const whole = words.replace(/\s+/gu, " ").trim();
  const found = rowReferences(whole, issues);
  const posts = rowReferenceNames(
    found.filter((one) => citesPost(one.route)),
    known,
    (reference) => known.names.get(reference),
    issue,
    known.author
  );
  const names = new Map<string, string>();
  for (const one of found) {
    const name = posts.get(one.reference) ?? known.names.get(one.reference);
    if (name !== undefined) names.set(one.reference, name);
  }
  let written = "";
  let at = 0;
  for (const one of found) {
    written += whole.slice(at, one.start);
    if ((names.get(one.reference) ?? "").trim() === "" && !isPartyRoute(one.route)) {
      written += unnamedWords(one.route);
    } else {
      written += plainReferenceWords(one, { edited: known.edited, names }, issue);
    }
    at = one.end;
  }
  return `${written}${whole.slice(at)}`;
}

function unnamedWords(route: Exclude<DispatchReferenceRoute, PartyRoute>): string {
  switch (route.kind) {
    case "ask":
    case "comment":
    case "message":
      return NODE_REFERENCES_WORDS.kinds[route.kind];
    case "document":
      return NODE_REFERENCES_WORDS.kinds[route.item?.kind ?? "artifact"];
    case "agent-item":
    case "role-item":
      return NODE_REFERENCES_WORDS.kinds[route.item.kind];
    case "agent-artifact":
    case "artifact":
    case "spec":
      return NODE_REFERENCES_WORDS.kinds.artifact;
    case "component":
      return NODE_REFERENCES_WORDS.kinds.component;
    default:
      return route.key;
  }
}
