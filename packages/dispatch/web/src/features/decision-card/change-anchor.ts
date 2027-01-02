import type {
  Artifact,
  CreateCommentInput,
  DecisionKeep,
  DisplayTree,
  IssueDetails,
} from "@legion/contracts";
import type { QueryClient, QueryKey } from "@tanstack/react-query";
import { api, createCommentRequest } from "../../api/client";
import type { DecisionEntry, IssueDecisions } from "../../api/node-list";
import { replaceQueryData } from "../../api/query-client";
import { decisionBlockOf, ownTree } from "../issue/decision-text";
import { ownWords } from "../issue/decision-words";
import { parseNodeReference } from "../refs/routes";
import { wordsOf } from "../refs/tree-fragment";
import { doubtedNote, SendInterruptedError } from "../writes/keyed-write";
import { type KeptEnding, keptNote } from "../writes/useKeyedWrite";
import { DECISION_ACT_WORDS } from "./decision-card-words";
import { storedReading } from "./stored-reading";

export type DecisionDocuments = Pick<IssueDetails, "key" | "primary_artifact_id"> & {
  readonly artifacts?: readonly Pick<Artifact, "id" | "slug">[] | null;
};

export function decisionContent(decision: Pick<DecisionEntry, "text" | "text_tree">): {
  readonly decisionBlock?: true;
  readonly text: string;
  readonly tree?: DisplayTree;
} {
  const text = ownWords(decision.text);
  const tree = ownTree(decision.text_tree);
  if (tree === undefined) return { text };
  return decisionBlockOf(decision.text_tree) === undefined
    ? { text, tree }
    : { decisionBlock: true, text, tree };
}

export function decisionDocumentId(
  issue: DecisionDocuments | undefined,
  decision: Pick<DecisionEntry, "document" | "ref">
): string | undefined {
  const named = decision.document?.artifact_id;
  if (named !== undefined) return named;
  // kept for one release: compat-objects
  if (issue === undefined) return undefined;
  const route = parseNodeReference(decision.ref);
  if (route === undefined || !("key" in route) || route.key !== issue.key) return undefined;
  if (!("block" in route) || route.block === undefined) return undefined;
  if (route.kind === "spec") {
    return issue.artifacts?.find((artifact) => artifact.id === issue.primary_artifact_id)?.id;
  }
  if (route.kind !== "artifact") return undefined;
  return issue.artifacts?.find((artifact) => artifact.slug === route.slug)?.id;
}

export function decisionBlockId(
  decision: Pick<DecisionEntry, "document" | "ref">
): string | undefined {
  if (decision.document !== null) return decision.document.block_id;
  // kept for one release: compat-objects
  const route = parseNodeReference(decision.ref);
  return route !== undefined && "block" in route ? route.block?.id : undefined;
}

export function anchorBlock(
  decision: Pick<DecisionEntry, "text" | "text_tree">
): DisplayTree | undefined {
  const reading = readingOf(decision);
  const blocks = reading.content;
  const block = Array.isArray(blocks)
    ? (blocks as DisplayTree[]).find((node) => node.type !== "heading")
    : undefined;
  return block === undefined ? undefined : { ...reading, content: [block] };
}

export function anchorQuote(
  decision: Pick<DecisionEntry, "text" | "text_tree">
): string | undefined {
  const block = anchorBlock(decision);
  return block === undefined ? undefined : wordsOf(block);
}

export interface ChangeAnchor {
  readonly occurrence?: number;
  readonly quote: string;
}

export function changeAnchor(
  decision: Pick<DecisionEntry, "document" | "ref" | "text" | "text_tree">,
  document: DisplayTree | undefined
): ChangeAnchor | undefined {
  const quote = anchorQuote(decision);
  if (quote === undefined) return undefined;
  if (document === undefined) return { quote };
  const blockId = decisionBlockId(decision);
  const path = blockId === undefined ? undefined : decisionPath(document, blockId);
  const owner = path === undefined ? undefined : nodeAt(document, path);
  const children = owner?.content;
  const first = Array.isArray(children)
    ? (children as DisplayTree[]).findIndex((node) => node.type !== "heading")
    : -1;
  const block = path === undefined || first === -1 ? undefined : (children as DisplayTree[])[first];
  if (path === undefined || block === undefined || wordsOf(block) !== quote) return { quote };
  const above = wordsOf(before(document, [...path, first]));
  const start = above === "" ? 0 : above.length + 1;
  return { occurrence: matchesBefore(wordsOf(document), quote, start), quote };
}

export function readChangeAnchor(
  queryClient: QueryClient,
  decision: Pick<DecisionEntry, "document" | "ref" | "text" | "text_tree">,
  documentId: string,
  quote: string
): Promise<ChangeAnchor> {
  return queryClient
    .fetchQuery({
      queryFn: () => api.getArtifactText(documentId),
      queryKey: ["artifact", documentId, "text"],
      staleTime: 0,
    })
    .then(
      (text) => text.markdown_tree,
      () => undefined
    )
    .then((tree) => changeAnchor(decision, tree) ?? { quote });
}

export interface ChangeInput {
  readonly anchor: ChangeAnchor;
  readonly body: string;
}

export function changeSubject(ref: string): string {
  return `change:${ref}`;
}

export function changeCommentInput(documentId: string, input: ChangeInput): CreateCommentInput {
  return {
    anchor: {
      artifact: documentId,
      occurrence: input.anchor.occurrence,
      quote: input.anchor.quote,
    },
    body: input.body,
  };
}

export function changeWrite(issueKey: string, documentId: string, ref: string) {
  return {
    made: DECISION_ACT_WORDS.stopped.change_done,
    request: (input: ChangeInput) =>
      createCommentRequest(issueKey, changeCommentInput(documentId, input)),
    subject: () => changeSubject(ref),
    target: () => undefined,
  };
}

export function changeWordsOf(body: unknown): string | undefined {
  const input = body as CreateCommentInput | undefined;
  const quote = input?.anchor?.quote;
  if (typeof quote !== "string" || typeof input?.body !== "string") return undefined;
  return input.body;
}

export function keptChangeNote(kept: KeptEnding): string {
  const { change, change_anew, change_done } = DECISION_ACT_WORDS.stopped;
  const { refusal } = kept;
  const doubted =
    refusal instanceof SendInterruptedError
      ? undefined
      : doubtedNote(refusal, change, change_done, change_anew);
  return doubted ?? keptNote(kept, change, change_done);
}

function keptDecisions(
  view: IssueDecisions | undefined,
  kept: DecisionKeep,
  decision: Pick<DecisionEntry, "ref" | "text_sha256">
): IssueDecisions | undefined {
  return view === undefined
    ? view
    : {
        ...view,
        entries: (view.entries ?? []).map((row) =>
          row.ref === decision.ref && row.text_sha256 === decision.text_sha256
            ? { ...row, kept, kept_by: kept.kept_by, waiting_review: false }
            : row
        ),
      };
}

export function applyDecisionKeep(
  client: QueryClient,
  queryKey: QueryKey,
  kept: DecisionKeep | null,
  decision: Pick<DecisionEntry, "ref" | "text_sha256">
): void {
  if (kept === null) {
    void client.invalidateQueries({ exact: true, queryKey });
    return;
  }
  replaceQueryData<IssueDecisions>(client, queryKey, (view) => keptDecisions(view, kept, decision));
}

function decisionPath(node: DisplayTree, blockId: string): number[] | undefined {
  const content = node.content;
  if (!Array.isArray(content)) return undefined;
  for (const [index, child] of (content as DisplayTree[]).entries()) {
    if (child.type === "decision" && blockIdOf(child) === blockId) return [index];
    const below = decisionPath(child, blockId);
    if (below !== undefined) return [index, ...below];
  }
  return undefined;
}

function blockIdOf(node: DisplayTree): string | undefined {
  const attrs = node.attrs;
  const id =
    typeof attrs === "object" && attrs !== null && "blockId" in attrs ? attrs.blockId : undefined;
  return typeof id === "string" ? id : undefined;
}

function nodeAt(node: DisplayTree, path: readonly number[]): DisplayTree | undefined {
  let at: DisplayTree | undefined = node;
  for (const index of path) {
    const content: unknown = at?.content;
    at = Array.isArray(content) ? (content as DisplayTree[])[index] : undefined;
  }
  return at;
}

function before(node: DisplayTree, path: readonly number[]): DisplayTree {
  const [index = 0, ...rest] = path;
  const content = Array.isArray(node.content) ? (node.content as DisplayTree[]) : [];
  const kept = content.slice(0, index);
  const next = content[index];
  return {
    ...node,
    content: rest.length === 0 || next === undefined ? kept : [...kept, before(next, rest)],
  };
}

export function decisionWords(row: Pick<DecisionEntry, "text" | "text_tree">): string {
  return wordsOf(readingOf(row));
}

function readingOf(row: Pick<DecisionEntry, "text" | "text_tree">): DisplayTree {
  const own = decisionContent(row);
  return own.tree !== undefined && Array.isArray(own.tree.content)
    ? own.tree
    : storedReading(own.text, row);
}

function matchesBefore(text: string, quote: string, end: number): number {
  if (quote === "") return 0;
  let count = 0;
  for (let at = text.indexOf(quote); at !== -1 && at < end; at = text.indexOf(quote, at + 1)) {
    count += 1;
  }
  return count;
}

export function flat(text: string): string {
  return text.replace(/\s+/gu, " ").trim();
}
