import type { QueryClient, QueryKey } from "@tanstack/react-query";

import { createCommentRequest } from "../../api/client";
import { liveTextQueryOptions } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type {
  Artifact,
  CreateCommentInput,
  DecisionEntry,
  DecisionKeep,
  DisplayTree,
  IssueDecisions,
  IssueDetails,
} from "../../api/types";
import { decisionBlockOf, ownTree } from "../issue/decision-text";
import { ownWords } from "../issue/decision-words";
import { parseNodeReference } from "../refs/routes";
import { wordsOf } from "../refs/tree-fragment";
import { DECISION_ACT_WORDS } from "./decision-card-words";
import type { StoredReader } from "./stored-reading";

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
 * `issue-page/outline-core.ts` reads `decisionDocumentId`, `decisionBlockId`, `decisionWords`
 * and `flat` to find the Changes a person asked. Keep and Change are written by the same rules on
 * both pages (`useDecisionWrites.ts`, `issue-page/DecisionActions.tsx`): the entry a Keep settles
 * (`keptDecisions`) and how its answer is stored (`applyDecisionKeep`), the comment a Change is
 * (`changeCommentInput`), the anchor it is sent with (`readChangeAnchor`) and the subject a reload
 * keeps it under (`changeSubject`). This module, as
 * every file under `features/decision-card/`, imports no file under `features/issue-page/` (R22).
 */

/** The fields of the issue read a decision's document is found by, where the decisions read names
 *  none (`decisionDocumentId`): its key, its documents and which of them is its spec. */
export type DecisionDocuments = Pick<IssueDetails, "key" | "primary_artifact_id"> & {
  readonly artifacts?: readonly Pick<Artifact, "id" | "slug">[] | null;
};

/**
 * What `decision` says: the decisions read answers a decision's text as its one `decision` block
 * (`decisionread`'s words, the block rendered alone, the readings it closes with left out as
 * `pmdoc.TypedContent` leaves them) and the server's reading of it as that block's
 * (`DecisionEntry.text_tree`), so its own words are that text with the lines that open and close
 * the block left out (`ownWords`), and its own reading is the block's content at the top level
 * (`ownTree`), where a section's blocks stood. `decisionBlock` says the reading was that one
 * block (`decisionBlockOf`), so `tree` is its content. A text or a reading that is no such block
 * is its own already. `tree` is absent where the read sent no reading. Every reader of a
 * decision's words reads them here: the tree's node (`issue-page/outline-core.ts`) and a Change's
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
 * it (`DecisionEntry.document`), the spec or another of the issue's documents, whether or not the
 * issue read has listed the issue's documents yet. A Change's anchor names the document it is
 * anchored in by that id (`Anchor.artifact_id`), and a Keep is written against it. Undefined for
 * an entry that names none and whose address names no block of the issue's documents: an ask on
 * the issue itself, an address of another issue. Undefined too for an entry that names none while
 * `issue` is undefined, where the caller's issue read has not answered.
 */
export function decisionDocumentId(
  issue: DecisionDocuments | undefined,
  decision: Pick<DecisionEntry, "document" | "ref">
): string | undefined {
  const named = decision.document?.artifact_id;
  if (named !== undefined) return named;
  // A decision a server of the release before answered names no document (`withEntries`): its
  // address is its section's heading block, `artifact/<slug>#b-…` of the issue's document that
  // held it, found among the issue's documents once the issue read lists them.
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

/**
 * The id of the block `decision` is: the block the read names its document by
 * (`DecisionEntry.document`), which a Keep is written against. Undefined for an entry that names
 * none and whose address names no block, an ask on the issue itself.
 */
export function decisionBlockId(
  decision: Pick<DecisionEntry, "document" | "ref">
): string | undefined {
  if (decision.document !== null) return decision.document.block_id;
  // A decision a server of the release before answered names no document (`withEntries`): its
  // address is its section's heading block in the document that held it, and that block is the
  // one a Keep is written against and a Change is placed by.
  // kept for one release: compat-objects
  const route = parseNodeReference(decision.ref);
  return route !== undefined && "block" in route ? route.block?.id : undefined;
}

/**
 * The decision's first block that is no heading, which is what a change is anchored to, as a
 * reading of that block alone: the server matches an anchor quote against the document's own
 * text (`pmdoc.FindQuote`), never its markdown, so a list or a hard break quoted as markdown
 * would anchor on nothing. It is read from the decision's reading (`readingOf`), whose top-level
 * blocks are the blocks of the decision's own content: the tree Go read the decision's text into
 * (`DecisionEntry.text_tree`), and where the read carried none that holds blocks - a pod of the
 * build before during a rolling deploy - the reading `read` gives of its stored text
 * (`storedReading`, which the caller hands in). Undefined for a decision whose headings are all
 * it holds. The Change draws this block's plain-text projection (`issue-page/DecisionActions.tsx`),
 * and anchors to its words (`anchorQuote`).
 */
export function anchorBlock(
  decision: Pick<DecisionEntry, "text" | "text_tree">,
  read: StoredReader
): DisplayTree | undefined {
  const reading = readingOf(decision, read);
  const blocks = reading?.content;
  const block = Array.isArray(blocks)
    ? (blocks as DisplayTree[]).find((node) => node.type !== "heading")
    : undefined;
  return reading === undefined || block === undefined
    ? undefined
    : { ...reading, content: [block] };
}

/** The words a change is anchored to: the words of the decision's first block that is no heading
 *  (`anchorBlock`, its stored text read by `read`), as the document's own text holds them, so a
 *  decision's quote is the words of its text either way, never its markdown. Undefined for a
 *  decision whose headings are all it holds. */
export function anchorQuote(
  decision: Pick<DecisionEntry, "text" | "text_tree">,
  read: StoredReader
): string | undefined {
  const block = anchorBlock(decision, read);
  return block === undefined ? undefined : wordsOf(block);
}

/**
 * The anchor a Change of a decision is written with: the quote (`anchorQuote`) and its zero-based
 * occurrence in the text of the document the decision's block stands in. The occurrence is absent
 * where that document's reading is not in hand, or does not line up with the decisions read
 * (`changeAnchor`). A write without it is anchored by the server where the quote stands once in
 * the document, and refused (409) where it stands more than once, rather than landed on the wrong
 * place.
 */
export interface ChangeAnchor {
  readonly occurrence?: number;
  readonly quote: string;
}

/**
 * The anchor a Change of `decision` is written with: the quote `anchorQuote` gives, its stored
 * text read by `read`, and which of that quote's places in the decision's document is the
 * decision's own first block that is no heading. Two decisions can open with the same sentence,
 * and the spec's text around a decision can hold it too, and the server refuses a quote that
 * matches more than one place unless the write names its zero-based occurrence (409, "matches 2
 * places; pass a zero-based occurrence"); so a Change names it. Undefined for a decision whose
 * headings are all it holds.
 *
 * The server counts the quote's places over the whole document (`docs.MarkQuote`,
 * `pmdoc.FindQuote`), so this counts over it too: the text before the decision's block, every
 * other decision's block, a replaced one's included, and a heading's words. The blocks read
 * (`ArtifactBlock`) cannot serve: it holds each block's id, type and markdown range, and no text.
 * So the caller passes `document`, the reading of the document the decision's block stands in
 * (`decisionDocumentId`): the `markdown_tree` of its text read (`api.getArtifactText`), read once
 * when the reader sends the Change.
 *
 * The document's text is every text node's text joined, with one space wherever two text runs are
 * not adjacent, as between two blocks or two list items (`buildFlattenedText`): the words of the
 * reading (`wordsOf`). A quote's matches are every exact match in that text, overlapping ones
 * included, in document order (`findAll`), and the occurrence picks one of them: it is the number
 * of matches that start before the decision's first block that is no heading. A match that starts
 * in a heading and runs into the block counts too, since the server lists it first. Where the
 * block's words start is read off the nodes above it, never found by searching for the quote.
 *
 * The decision is found in the reading as its `decision` block, whose id (`attrs.blockId`) is the
 * decision's own (`decisionBlockId`), at whatever depth it stands. The reading lines up with the
 * read only where that block is there and its first child that is no heading is a block whose
 * words are the quote. Otherwise, and where `document` is undefined, the anchor carries no
 * occurrence (`ChangeAnchor`): a reading of another version than the read, one that lacks the
 * decision, or one whose block opens with other words.
 *
 * One assumption remains: the reading's text runs are the stored document's, which the server
 * makes its display reading from.
 */
export function changeAnchor(
  decision: Pick<DecisionEntry, "document" | "ref" | "text" | "text_tree">,
  document: DisplayTree | undefined,
  read: StoredReader
): ChangeAnchor | undefined {
  const quote = anchorQuote(decision, read);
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
  // The block's words start one space after the words of the nodes above it, where those hold
  // any: `wordsOf` writes that space before a block, as the server does.
  const above = wordsOf(before(document, [...path, first]));
  const start = above === "" ? 0 : above.length + 1;
  return { occurrence: matchesBefore(wordsOf(document), quote, start), quote };
}

/** The anchor a Change of `decision` is sent with, read at the send: the text of the document the
 *  decision's block stands in (`documentId`), read once now, and the anchor `changeAnchor` counts
 *  over its reading, the decision's stored text read by `read`. With no reading - the read failed
 *  - the anchor names no place, and where `changeAnchor` gives none it is `quote` alone, the words
 *  the Change quotes. */
export function readChangeAnchor(
  queryClient: QueryClient,
  decision: Pick<DecisionEntry, "document" | "ref" | "text" | "text_tree">,
  documentId: string,
  quote: string,
  read: StoredReader
): Promise<ChangeAnchor> {
  return queryClient
    .fetchQuery({ ...liveTextQueryOptions(documentId), staleTime: 0 })
    .then(
      (text) => text.markdown_tree,
      () => undefined
    )
    .then((tree) => changeAnchor(decision, tree, read) ?? { quote });
}

/** One press of a Change: the decision's words it is anchored on, and the reader's own. */
export interface ChangeInput {
  readonly anchor: ChangeAnchor;
  readonly body: string;
}

/** The subject a Change of the decision at `ref` (`DecisionEntry.ref`) is of (`WriteSpec.subject`):
 *  the decision card and the issue page's controls each name it so, so either takes up the
 *  Change a reload kept of the other's (`useKeyedWrite`'s `drawnFor`). */
export function changeSubject(ref: string): string {
  return `change:${ref}`;
}

/** The comment a Change is: the issue's own, anchored to the decision's words (`anchor`) in the
 *  document `documentId` its block stands in. A comment on an issue's document is the issue's own
 *  write: the artifact route refuses it, naming the issue route (`send-request.ts` follows the
 *  same rule for a thread's replies). */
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

/** What a Change of the decision at `ref` writes, in the document `documentId` its block stands in
 *  of issue `issueKey`, whichever control presses it (`useKeyedWrite`'s spec): the issue's own
 *  comment made from its request alone, what it may have been once it ends without Dispatch's
 *  verdict, and its subject (`changeSubject`) on no target line. The decision card and the issue
 *  page's controls each write it so, so either takes up the Change a reload kept of the other's. */
export function changeWrite(issueKey: string, documentId: string, ref: string) {
  return {
    made: DECISION_ACT_WORDS.stopped.change_done,
    request: (input: ChangeInput) =>
      createCommentRequest(issueKey, changeCommentInput(documentId, input)),
    subject: () => changeSubject(ref),
    target: () => undefined,
  };
}

/** The words a Change's kept request body (`changeCommentInput`) was made of; `undefined` for a
 *  body that is no Change's. */
export function changeWordsOf(body: unknown): string | undefined {
  const input = body as CreateCommentInput | undefined;
  const quote = input?.anchor?.quote;
  if (typeof quote !== "string" || typeof input?.body !== "string") return undefined;
  return input.body;
}

/** The decisions read `view` once a Keep of `decision`, of the text whose sum it holds, has landed
 *  (`kept`). The Keep is of the text the card showed, which the server took, so it applies to the
 *  entry of the decision's node that still holds that text. */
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

/** Stores the answer of a Keep of `decision` (`kept`) in the decisions read `queryKey` names.
 *  An answer that holds no Keep says nothing of the decision, so the read is asked again. A Keep
 *  is written over any read of the decisions still out, which was asked before the Keep and would
 *  put the decision back as waiting (`replaceQueryData`), and settles the entry `keptDecisions`
 *  finds. */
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

/** Where the `decision` block of id `blockId` stands in `node`'s reading, as the index of each
 *  node on the way down to it, at whatever depth; undefined where the reading holds none. */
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

/** A typed block's id in a reading (`attrs.blockId`), and undefined for a node that holds none. */
function blockIdOf(node: DisplayTree): string | undefined {
  const attrs = node.attrs;
  const id =
    typeof attrs === "object" && attrs !== null && "blockId" in attrs ? attrs.blockId : undefined;
  return typeof id === "string" ? id : undefined;
}

/** The node at `path` below `node` (`decisionPath`). */
function nodeAt(node: DisplayTree, path: readonly number[]): DisplayTree | undefined {
  let at: DisplayTree | undefined = node;
  for (const index of path) {
    const content: unknown = at?.content;
    at = Array.isArray(content) ? (content as DisplayTree[])[index] : undefined;
  }
  return at;
}

/** `node` cut to what stands before the node at `path` below it: on the way down, each node's
 *  children before the one the path goes on to, then that one cut the same way, and at the end
 *  of the path its children before the node it names. Its words are the words above that node. */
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

/** A decision's whole words, as a Change's quote is matched against them: the words of its
 *  reading (`readingOf`), which `anchorQuote` reads its first block from too. Undefined for a
 *  decision whose read sent no reading that holds blocks while `read` is undefined: its stored
 *  text has no reader yet (`issue-page/outline-core.ts`'s `decisionChangeComments`). */
export function decisionWords(
  row: Pick<DecisionEntry, "text" | "text_tree">,
  read: StoredReader | undefined
): string | undefined {
  const reading = readingOf(row, read);
  return reading === undefined ? undefined : wordsOf(reading);
}

/** The reading a decision is read by, the one rule this module reads a decision by: the server's
 *  reading of its own content (`decisionContent`) where the read carried one that holds blocks,
 *  and otherwise the reading `read` gives of its own stored words (`storedReading`), which the
 *  row holds, so it is remembered while the row lives. A reading with no `content` holds no
 *  blocks and is none, so a decision whose read sent one is read by its stored words. The caller
 *  hands `read` in, since this module is reached by the reads the shell starts before the page's
 *  chunk, which carries the parse, arrives; undefined for such a decision while `read` is. */
function readingOf(
  row: Pick<DecisionEntry, "text" | "text_tree">,
  read: StoredReader | undefined
): DisplayTree | undefined {
  const own = decisionContent(row);
  return own.tree !== undefined && Array.isArray(own.tree.content)
    ? own.tree
    : read?.(own.text, row);
}

/** How many places of `text` hold `quote` and start before `end`, overlapping ones included, as
 *  the server lists a quote's matches (`pmdoc.findAll`); an empty quote matches nowhere, as
 *  there. */
function matchesBefore(text: string, quote: string, end: number): number {
  if (quote === "") return 0;
  let count = 0;
  for (let at = text.indexOf(quote); at !== -1 && at < end; at = text.indexOf(quote, at + 1)) {
    count += 1;
  }
  return count;
}

/** `text` with every run of white space one space, so a quote and the words it was taken from
 *  are compared as words. */
export function flat(text: string): string {
  return text.replace(/\s+/gu, " ").trim();
}
