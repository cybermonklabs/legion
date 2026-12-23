import type { QueryClient, QueryKey } from "@tanstack/react-query";

import { api, createCommentRequest } from "../../api/client";
import { replaceQueryData } from "../../api/query-client";
import type {
  CreateCommentInput,
  DecisionEntry,
  DecisionKeep,
  DisplayTree,
  IssueDecisions,
} from "../../api/types";
import { decisionBlockOf, ownTree } from "../issue/decision-text";
import { ownWords } from "../issue/decision-words";
import { wordsOf } from "../refs/tree-fragment";
import { DECISION_ACT_WORDS } from "./decision-card-words";
import { storedReading } from "./stored-reading";

/**
 * Where a Change of a decision is anchored, and the document it is anchored in
 * (dispatch://INFRA-5702/spec#b-r-two-lists).
 *
 * An agent's decision is a `decision` block of one of the issue's documents, the spec's or
 * another's (`decisionread`): the decisions read's entry for it (`DecisionEntry`) names it by that
 * block's address (`DecisionEntry.ref`) and answers its text as that one block, whose own content
 * is what the decision says (`decisionContent`). A Change is a comment of the issue anchored to
 * the decision's own words in the document its block stands in (`decisionDocumentId`), which is
 * the write the Decisions tab, its comments margin, Dashboard and the new issue page's
 * `DecisionActions.tsx` make; `changeAnchor` gives the quote and the occurrence it is written
 * with, counted over that document's own reading, so it lands on the decision's first block that
 * is no heading though another decision, or the document's text around it, holds the same words.
 *
 * The decision card's callers read these functions, and the new issue page's
 * `issue-page/decision-review.ts` reads `decisionDocumentId`, `decisionBlockId`, `decisionWords`
 * and `flat` to find the Changes a person asked. Keep and Change are written by the same rules on
 * both pages (`useDecisionWrites.ts`, `issue-page/DecisionActions.tsx`): the entry a Keep settles
 * (`keptDecisions`) and how its answer is stored (`applyDecisionKeep`), the comment a Change is
 * (`changeCommentInput`), the anchor it is sent with (`readChangeAnchor`) and the subject a reload
 * keeps it under (`changeSubject`). This module, as
 * every file under `features/decision-card/`, imports no file under `features/issue-page/` (R22).
 */

/**
 * What `decision` says: the decisions read answers a decision's text as its one `decision` block
 * (`decisionread`'s words, the block rendered alone, the readings it closes with left out as
 * `pmdoc.TypedContent` leaves them) and the server's reading of it as that block's
 * (`DecisionEntry.text_tree`), so its own words are that text with the lines that open and close
 * the block left out (`ownWords`), and its own reading is the block's content at the top level
 * (`ownTree`), where a section's blocks stood. `decisionBlock` says the reading was that one
 * block (`decisionBlockOf`), so `tree` is its content. A text or a reading that is no such block
 * is its own already. `tree` is absent where the read sent no reading. Every reader of a
 * decision's words reads them here: the tree's node (`issue-page/tree-drafts.ts`) and a Change's
 * quote (`anchorQuote`).
 */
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

/**
 * The id of the document whose block `decision` is: the document the decisions read names for
 * it (`DecisionEntry.document`), the spec or another of the issue's documents. A Change's anchor
 * names the document it is anchored in by that id (`Anchor.artifact_id`), and a Keep is written
 * against it. Undefined for an entry that names none: an ask on the issue itself, and an ask whose
 * block its document no longer holds.
 */
export function decisionDocumentId(decision: Pick<DecisionEntry, "document">): string | undefined {
  return decision.document?.artifact_id;
}

/**
 * The id of the block `decision` is: the block the read names its document by
 * (`DecisionEntry.document`), which a Keep is written against. Undefined for an entry that names
 * none, as `decisionDocumentId` is.
 */
export function decisionBlockId(decision: Pick<DecisionEntry, "document">): string | undefined {
  return decision.document?.block_id;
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
  decision: Pick<DecisionEntry, "document" | "text" | "text_tree">,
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
  decision: Pick<DecisionEntry, "document" | "text" | "text_tree">,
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
