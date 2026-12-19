import { parseBlockPointerValue } from "@legion/contracts/dispatch-block-ref";
import { referenceSpans } from "@legion/contracts/reference-spans";

import { primarySpec, roleDocument } from "../../api/issue-cache";
import type {
  Actor,
  ArtifactBlock,
  Ask,
  DecisionEntry,
  DisplayTree,
  IssueDecisions,
  IssueDetails,
  ReferenceTarget,
} from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import {
  type DecisionDocuments,
  decisionBlockId,
  decisionContent,
  decisionDocumentId,
  decisionWords,
  flat,
} from "../decision-card/change-anchor";
import type { StoredReader } from "../decision-card/stored-reading";
import { isDecisionEntry, isPersonDecision, personDecisionAsk } from "../issue/decision-entries";
import { deletedLineText, type PostDeletion, postDeletion } from "../refs/post-marks";
import { buildDispatchReference, issueOrDocumentTitle, parseNodeReference } from "../refs/routes";
import { textSourceOf } from "../refs/text-references";
import { firstWordedBlock, wordsOf } from "../refs/tree-fragment";
import { historyIds, isThreadsOnly } from "./agents-only";
import type { ChangeComment } from "./decision-review";
import { artifactsBySlug } from "./issue-artifacts";
import type {
  DocumentBlocks,
  IssueTreeReads,
  LineReading,
  NodeAnswer,
  NodeChip,
  ParentLine,
  TreeAsk,
  TreeNode,
} from "./issue-tree";
import {
  type AskState,
  blockAttributeLabel,
  NODE_STATE_WORDS,
  NODE_TYPES,
  type NodeType,
} from "./node-words";
import { addAskedReference, citedReferences } from "./row-references";
import { blockNodeId, checkStanding, coverageStatements, titleReading } from "./statement-rules";
import { ACTOR, documentReading, type TreeContext, treeContext } from "./target-naming";
import type { Draft } from "./tree-drafts";

/**
 * Canonical node data, placement, classification and name selection for early registration and
 * the mounted issue page. Presets and the frontier consume these same nodes. This module makes
 * no reads and loads no parser or feature model; its model imports are types only.
 *
 * Facts, gap detection and rendering metadata are added by the mounted tree-drafts adapter.
 */

/**
 * Where a child of the issue sits among the issue's own children: the typed blocks of its
 * documents first, the spec's before the rest, each in its own document's order, so the
 * questions inside the spec open at the top of the tree; then the decisions no question holds,
 * then the requirements, then the group of its child issues, and the conversation last: the
 * questions asked of the issue itself and the turns, together, in the order they were made
 * (`orderConversation`), so a question and a comment the reader writes from the line at the
 * foot both land at the outline's end, where the reader is taken once it is sent. A node's order
 * under any other parent is its own place in what it came from.
 */
export const ROOT_ORDER = {
  /** The first block of the issue's spec; every other document's blocks follow, one whole
   *  number per document (`documentRanks`), which keeps them under the decisions' `1000`. */
  block: 0,
  /** The group of child issues, each a fraction of one past it in the issue read's order, so
   *  however many children an issue has none reaches the conversation's orders. */
  child: 3000,
  /** A question of the issue's own and a turn: `orderConversation` counts up from here. */
  conversation: 4000,
  decision: 1000,
  requirement: 2000,
} as const;

/** Every draft the reads hold, by its node id. */
export function outlineDrafts(
  input: IssueTreeReads,
  context: TreeContext
): {
  readonly asks: ReadonlyMap<string, string>;
  readonly changes: ReadonlyMap<string, ChangeComment>;
  readonly drafts: Map<string, Draft>;
} {
  const messages = input.messages?.filter((thread) => !isThreadsOnly(thread));
  const reads = messages === undefined ? input : { ...input, messages };
  const drafts = new Map<string, Draft>();
  addDocumentBlocks(drafts, reads, context);
  addChildren(drafts, reads);
  const asks = addAsks(drafts, reads, context);
  const placed = decisionChangeComments(
    reads.decisions,
    reads.comments,
    reads.issue,
    reads.documents,
    reads.read
  );
  const changes = decisionChanges(
    reads.decisions,
    reads.comments,
    reads.issue,
    reads.documents,
    reads.read,
    placed
  );
  addTurns(drafts, reads, context, asks, placed);
  orderConversation(drafts);
  addDecisions(drafts, reads, context, asks, changes);
  addReadingParents(drafts, reads, context, asks);
  addRequirements(drafts, reads, context);
  addChecks(drafts, reads, context);
  servePlacements(drafts, context);
  addDocumentChips(drafts, reads, context);
  return { asks, changes, drafts };
}

/**
 * The conversation's own nodes under the issue - a question asked of the issue itself and each
 * turn - in the one order they were made, a question among the comments it was asked between
 * (`ROOT_ORDER.conversation`): the questions and the reader's threads are the Contents list's
 * entries in that order, as the approved pictures draw them, and a write from the line at the
 * foot is the newest, so it lands at the end, where the page takes the reader once it is sent.
 * Two made in the same instant are drawn by id, so the same reads always draw the same tree.
 */
function orderConversation(drafts: Map<string, Draft>): void {
  const conversation = [...drafts.values()].filter(
    (draft) => draft.order >= ROOT_ORDER.conversation
  );
  conversation.sort(
    (one, other) =>
      compareTimestamps(one.at ?? "", other.at ?? "") || one.id.localeCompare(other.id)
  );
  conversation.forEach((draft, index) => {
    draft.order = ROOT_ORDER.conversation + index;
  });
}

/**
 * A chip that opens each document of the issue a node's own words cite (R3): a document is no
 * node of the outline, so a block that names one carries a chip of its own for it, which opens
 * the document at its own address in place of the outline (`NodeRow.tsx`'s `NodeReference`). The
 * chip draws the page's word for the document, as every chip naming a whole document does
 * (`documentReading`): the filter's name for the spec and for the plan and Verification
 * documents, and "document" for any other, never its file name (decision 39). It
 * addresses the document as `artifact/<slug>` - the spec too, whose `spec` reference is the Spec
 * filter's address - and carries the name a link to that address reads, the document's file
 * name. A citation of one block of a document names that block, which the text's own link opens,
 * and no chip.
 */
function addDocumentChips(
  drafts: Map<string, Draft>,
  reads: IssueTreeReads,
  context: TreeContext
): void {
  const bySlug = artifactsBySlug(reads.issue);
  if (bySlug.size === 0) return;
  for (const draft of drafts.values()) {
    // The words a node is drawn by can leave a citation out - the coverage read drops every
    // link's target of a requirement, a `dispatch://` reference written as one among them
    // (`api/results.go`'s `blockWords`) - so the node's own source, the excerpt the reference
    // read names it by, is read as well.
    const source = draft.reference === undefined ? "" : context.excerptOf(draft.reference);
    for (const span of [
      ...referenceSpans(draft.text, "dispatch://"),
      ...referenceSpans(source, "dispatch://"),
    ]) {
      const route = parseNodeReference(span.value);
      if (route === undefined || !("key" in route) || route.key !== context.key) continue;
      if ("block" in route && route.block !== undefined) continue;
      const slug =
        route.kind === "artifact" ? route.slug : route.kind === "spec" ? context.specSlug : "";
      const artifact = bySlug.get(slug);
      if (artifact === undefined) continue;
      const address = { key: context.key, kind: "artifact", slug } as const;
      const ref = buildDispatchReference(address);
      if (draft.chips.some((chip) => chip.ref === ref)) continue;
      draft.chips = [
        ...draft.chips,
        {
          answered: true,
          gone: false,
          reading: documentReading(
            reads.issue,
            artifact,
            issueOrDocumentTitle(address, reads.issue, artifact)
          ),
          ref,
        },
      ];
    }
  }
}

/** Where each document of the issue stands among its own, by its artifact id: the spec
 *  (`primarySpec`) first and the rest in the order the issue carries them, which is the order
 *  their blocks are drawn in under the issue (`ROOT_ORDER.block`). */
function documentRanks(reads: IssueTreeReads): ReadonlyMap<string, number> {
  const specId = primarySpec(reads.issue)?.id;
  const ranks = new Map<string, number>();
  (reads.issue.artifacts ?? []).forEach((artifact, index) => {
    ranks.set(artifact.id, artifact.id === specId ? 0 : index + 1);
  });
  return ranks;
}

/** Puts `draft` in, over whatever draft held its id. */
function add(drafts: Map<string, Draft>, draft: Draft): Draft {
  drafts.set(draft.id, draft);
  return draft;
}

/** A draft with nothing on it but its id and its type, for a builder to fill in. */
function blank(id: string, type: NodeType, order: number): Draft {
  return {
    chips: [],
    facts: [],
    gaps: [],
    id,
    order,
    parents: [],
    pointers: {},
    question: false,
    replaced: false,
    text: "",
    type,
    waiting: false,
  };
}

/**
 * Each document's typed blocks, in document order. A block of no declared node type - a
 * paragraph, a heading, a table - is the document's own text and no node of the tree. A block's
 * `block[]` attributes are kept as its pointers, which is where `serves` and `needs` are read
 * from; its words come from the batched reference read, since nothing reads the document's text.
 *
 * Every block sits under the issue, and never under its document, which is no node of the tree
 * (R3, R4): a builder after this one places a block the model gives a parent of its own - a
 * requirement by its `from`, a check and a plan task by their `serves`. Among the issue's own
 * children a document's blocks keep the order they have in it, one document after another.
 *
 * A `reading` is the one block placed here: it is an agent's reading of the ask or the decision
 * it reads, never of the issue, and its block stands inside that ask's or decision's block, which
 * the block index records as its parent and the store as its `part_of`. So it sits under the
 * ask or decision block that holds it (`holderOf`), and under the issue only where no such block
 * holds it. Where the decisions read names the node its `part_of` reaches, that read places it
 * instead (`addReadingParents`).
 *
 * A block plays the part its type names only in the document that plays that part, which the
 * issue read names by its id (`primarySpec`, `roleDocument`): a `requirement` block of the spec
 * is a statement (`Draft.statement`) before the
 * coverage read answers as after, and a `check` block of the Verification document is a check,
 * which draws a state. The same block of any other document - a `requirement` in the plan, a
 * `check` in the spec - keeps its type and is a block and nothing more: no
 * filter draws or counts it as its kind, nothing is placed under it, and a check of it draws no
 * state word, since the results read never answers for it.
 */
function addDocumentBlocks(
  drafts: Map<string, Draft>,
  reads: IssueTreeReads,
  context: TreeContext
): void {
  const types: readonly string[] = NODE_TYPES;
  const ranks = documentRanks(reads);
  const specId = primarySpec(reads.issue)?.id;
  const verificationId = roleDocument(reads.issue, "verification")?.id;
  for (const document of reads.documents ?? []) {
    const slug = context.slugOf(document.artifactId);
    if (slug === undefined) continue;
    const rank = ranks.get(document.artifactId) ?? 0;
    document.blocks.forEach((block, index) => {
      if (!types.includes(block.type)) return;
      const reference = buildDispatchReference({
        block: { id: block.id },
        key: context.key,
        kind: "artifact",
        slug,
      });
      const pointers: Record<string, readonly string[]> = {};
      for (const attribute of block.attributes ?? []) {
        // A pointer value is text; only a `minutes` attribute's value is a number.
        if (attribute.kind === "block[]" && typeof attribute.value === "string") {
          pointers[attribute.name] = parseBlockPointerValue(attribute.value) ?? [];
        }
      }
      // The document's rank, and the block's place inside it as a fraction of one, so no two
      // documents' blocks interleave.
      const order = ROOT_ORDER.block + rank + index / document.blocks.length;
      const draft = add(drafts, blank(blockNodeId(slug, block.id), block.type as NodeType, order));
      draft.pointers = pointers;
      draft.reference = reference;
      draft.text = context.excerptOf(reference);
      // The block's own words whole, as the server reads them, where the reference read sent
      // them: the excerpt above is the block's stored source, cut at 480 runes and unread.
      const tree = context.treeOf(reference);
      if (tree !== undefined) {
        draft.tree = tree;
        draft.source = textSourceOf("artifact", document.artifactId, context.key);
      }
      if (block.type === "requirement" && document.artifactId === specId) draft.statement = true;
      // A check with no result recorded against it is in no state the results read would name,
      // and `no-result` is that state (`NODE_STATE_WORDS.check`), so a check drawn before the
      // results read answers says so rather than drawing a state nothing recorded.
      if (block.type === "check" && document.artifactId === verificationId) {
        draft.state = "no-result";
      }
      if (block.type === "ask") draft.state = "open";
      if (block.type === "reading") {
        const holder = holderOf(document.blocks, block);
        if (holder !== undefined) draft.parents = [blockNodeId(slug, holder.id)];
      }
    });
  }
}

/**
 * The ask or decision block of `blocks` that `block` stands in, the parent the block index
 * records for a reading: the innermost ask or decision block whose markdown range holds the
 * block's (`ArtifactBlock.from`, `to`), since the blocks read names no block's parent and lists
 * a block inside another beside it. Undefined for a block no ask or decision holds.
 */
function holderOf(
  blocks: readonly ArtifactBlock[],
  block: ArtifactBlock
): ArtifactBlock | undefined {
  let holder: ArtifactBlock | undefined;
  for (const one of blocks) {
    if (one.id === block.id || (one.type !== "ask" && one.type !== "decision")) continue;
    if (one.from > block.from || block.to > one.to) continue;
    if (holder === undefined || one.from >= holder.from) holder = one;
  }
  return holder;
}

/**
 * The issue's children, each a node of the tree and a row of the outline, one group of them in
 * the issue read's order: its title as its words, and how it stands, what blocks it, who holds it
 * and its key as the tag drawn from the child itself (`IssueChildren.tsx`). The model places a
 * child under the words that filed it once it holds that edge; today's reads hold no such edge,
 * so the group sits under the issue. A child's own tree is its own page, so a child holds no
 * node below it.
 */
function addChildren(drafts: Map<string, Draft>, reads: IssueTreeReads): void {
  const children = reads.issue.children ?? [];
  children.forEach((child, index) => {
    const order = ROOT_ORDER.child + index / children.length;
    const draft = add(drafts, blank(child.key, "child_issue", order));
    draft.child = child;
    draft.text = child.title;
  });
}

/**
 * Every question asked of the issue: the block the server indexed it from, where it has one,
 * else a node of its own under the issue. An approval request belongs to the document it reviews
 * rather than to the reasoning, so the tree draws none.
 *
 * A person's answer is part of the ask and no node of its own: it is kept on the ask's draft as
 * the store holds it, which the ask's own row and body draw.
 *
 * Answers the node id each ask is drawn under, by the ask's own id, which is how a decision
 * names the question it answers (its entry's `from_ask`).
 */
function addAsks(
  drafts: Map<string, Draft>,
  reads: IssueTreeReads,
  context: TreeContext
): ReadonlyMap<string, string> {
  const asks = new Map<string, TreeAsk>();
  for (const ask of [...(reads.issue.open_asks ?? []), ...(reads.asks ?? [])]) {
    if (ask.kind === "question") asks.set(ask.id, ask);
  }
  const placed = new Map<string, string>();
  for (const ask of asks.values()) {
    // The document holding the typed `ask` block is `block_artifact`; `artifact_id` is the
    // document an anchored ask is anchored in, which a block ask does not carry.
    const slug = ask.block_artifact?.slug ?? context.slugOf(ask.artifact_id ?? "");
    const block = ask.block_id ?? undefined;
    const id = slug !== undefined && block !== undefined ? blockNodeId(slug, block) : ask.id;
    const draft = drafts.get(id) ?? add(drafts, blank(id, "ask", ROOT_ORDER.conversation));
    placed.set(ask.id, id);
    draft.at = ask.created_at;
    draft.author = ask.author;
    if (ask.answer !== null) draft.answer = answerOf(ask.answer);
    if ((ask.options ?? []).length > 0) {
      draft.options = (ask.options ?? []).map((option) => ({
        ...(option.description === undefined || option.description === ""
          ? {}
          : {
              description: option.description,
              ...(option.description_tree === undefined
                ? {}
                : { descriptionTree: option.description_tree }),
            }),
        label: option.label,
        ...(option.label_tree === undefined ? {} : { labelTree: option.label_tree }),
      }));
    }
    if (ask.multiple) draft.multiple = true;
    draft.reference = buildDispatchReference({ id: ask.id, key: context.key, kind: "ask" });
    draft.source = textSourceOf("ask", ask.id, context.key);
    draft.state = askState(ask);
    draft.text = ask.question;
    draft.tree = ask.question_tree;
    // An open question is what the fold unfolds the path to, whatever its depth (R6).
    draft.question = ask.state === "open";
    // An open question whose turn is the reader's own waits on the reader, and is what the
    // header's count of what waits puts the focus on (R13, `dashboard/useWaitingItems.ts`'s
    // `waitingItems`): the person the server resolved it waits on (`waiting_on_person`), as every
    // other count of what waits on the reader reads it (`inbox/BlockedOnYou.tsx`'s
    // `waitingOnYou`). A question waiting on somebody else is open all the same, and the fold
    // still unfolds the path to it.
    draft.waiting =
      ask.state === "open" &&
      ask.waiting_on === "human" &&
      context.viewer !== undefined &&
      ask.waiting_on_person === context.viewer;
  }
  return placed;
}

/** An ask's answer as the tree holds it: the person it is theirs, with the agent they answered
 *  through where they did, and their choices and words as stored, with the server's reading of
 *  each where the read sent one. */
function answerOf(answer: NonNullable<TreeAsk["answer"]>): NodeAnswer {
  return {
    at: answer.at,
    by: { id: answer.user, kind: "user", ...(answer.act === undefined ? {} : { act: answer.act }) },
    selected: answer.selected ?? [],
    ...(answer.selected_trees === undefined ? {} : { selectedTrees: answer.selected_trees }),
    text: answer.text ?? "",
    ...(answer.text_tree === undefined ? {} : { textTree: answer.text_tree }),
  };
}

/**
 * How an ask stands, in one of the words the page declares for an ask (`NODE_STATE_WORDS.ask`):
 * the kind of its resolution for an ask that was closed rather than answered, so the tree says
 * "Declined" where the card and the margin beside it say "Declined", and the `state` the server
 * wrote for every other ask. The server types both as plain strings (`Ask.state`,
 * `AskResolution.kind`), and a token the page declares no word for is drawn as no state rather
 * than as the server's own token (R21).
 */
export function askState(ask: Ask): AskState | undefined {
  const words: Readonly<Record<string, string | undefined>> = NODE_STATE_WORDS.ask;
  const token =
    ask.state === "resolved" && ask.resolution !== undefined ? ask.resolution.kind : ask.state;
  return words[token] === undefined ? undefined : (token as AskState);
}

/** One turn of the conversation as the tree holds it: a comment and a message are the same row
 *  here, told apart by the kind they are drawn as and by the address they carry. */
interface Turn {
  /** When it was made, which is the order the conversation is read in. */
  readonly at: string;
  readonly author: Actor;
  readonly body: string;
  /** The server's reading of `body`. */
  readonly bodyTree?: DisplayTree;
  /** Its author's delete of it (`postDeletion`), null for a turn nobody deleted. */
  readonly deleted: PostDeletion | null;
  /** When its author last replaced its body, null for a turn nobody edited. */
  readonly editedAt: string | null;
  readonly id: string;
  readonly kind: "comment" | "message";
  /** The node it answers, `null` for a root turn under the issue. */
  readonly replyTo: string | null;
}

/**
 * The line a deleted comment's or message's node holds in place of its body: the words
 * `DeletedBody` (`refs/PostBody.tsx`) prints where the body was, `Deleted by <who> · <when>`, or
 * `Deleted · <when>` for a delete whose read names nobody (`deletedLineText`). The model is pure
 * and reads no agent registry and no clock, so `<who>` is the actor as `AgentName` names one
 * before the registry answers (`actorLabelText`: a person's login, a session's stamped title
 * else its short id), and `<when>` is the time the read stores (`deleted_at`) as it stores it,
 * never an age; a view that draws the line itself names the actor from `deletedBy` and draws
 * the time from `deletedAt`. It is made from the delete alone, so it holds no part of the body
 * even where a read still carries one.
 * It is also the node's canonical selection text: `treeReferences` reads `nodeWords`, including
 * citations in the deleting session's stamped title. Keeping it here preserves that names key;
 * the deleted row's renderer and live actor naming remain mounted.
 */
function deletedPostLine(deleted: PostDeletion): string {
  return `${deletedLineText(deleted, ACTOR)} · ${deleted.at}`;
}

/**
 * The conversation's own turns: each comment and each message that is no turn of a thread the
 * panel's history holds, a node of this tree, a root turn under the issue and a reply under
 * the entry it answers (R1, R16). A thread head a page never read is no node, so a reply whose
 * parent is missing falls back to the issue, as every node whose parent is absent does
 * (`assembleOutline`). A thread the history holds is no node at all (`agents-only.ts`): one the Legion
 * daemon began, whoever wrote in it, and one tied to no text that no person wrote in.
 *
 * One conversation is one order, so the turns are drawn by the time they were made and not by
 * their place in the read that carried them: the comments and the messages are two lists, each
 * counting from zero, and a message sent today drawn among yesterday's comments is the reader
 * reading the conversation out of order (`orderConversation`).
 *
 * A comment is drawn under the entry it answers: `answers`, the comment its write named, and
 * never `reply_to`, which that same write climbed to the head of the thread before it stored
 * (`packages/envoy/internal/dispatch/api/comment_create.go`'s `threadHeadOf`), so a reply to a
 * reply parented by `reply_to` would be drawn under the thread's head. A comment stored before
 * `comments.answers` existed (migration 20261105014808) carries none, and its thread's head is
 * then the one entry it names. A reply to an ask names the ask alone (`ask_id`) and is drawn
 * under the ask's node, whatever state the ask is in, a resolved one included. An approval
 * request is no node (`addAsks`), so the replies under one
 * are no node either where only agents wrote them, and sit under the issue once a person has
 * written among them. A message carries no such column, so its thread stays as
 * `in_reply_to` holds it. A comment that is a change a person asked of a decision, and answers
 * nothing else, is drawn under that decision: every change newer than the decision's words, and
 * not only the newest, which `changeOf` holds by the comment's id (`decisionChangeComments`), so
 * each change stands tied to the decision it changes.
 *
 * An address naming a comment or a message of the outline (`/comments/<id>`, `/messages/<id>`,
 * `?comment=`) is therefore an address of a row of this tree.
 *
 * A turn its author corrected keeps its place (INFRA-1523, R2 and R3). An edited one keeps its
 * words and carries when it was last edited (`editedAt`). A deleted one carries when and by whom
 * (`deletedAt`, `deletedBy`), and holds the deleted line as its text (`deletedPostLine`) and no
 * reading, so no line, body, filter or citation read from the node reads any part of its body.
 * It carries no `editedAt`: the deleted line already says what became of the text, as the
 * byline's ` · edited` says nothing of a deleted post (`EditedMark`).
 */
function addTurns(
  drafts: Map<string, Draft>,
  reads: IssueTreeReads,
  context: TreeContext,
  asks: ReadonlyMap<string, string>,
  changeOf: ReadonlyMap<string, string>
): void {
  // The asks `addAsks` drew its nodes from, which is what tells a reply under a question the
  // tree draws from one under an approval request, which it does not.
  const history = historyIds(reads.comments, reads.messages, [
    ...(reads.issue.open_asks ?? []),
    ...(reads.asks ?? []),
  ]);
  const turns: Turn[] = [
    ...(reads.comments ?? []).map((comment) => ({
      at: comment.created_at,
      author: comment.author,
      body: comment.body,
      bodyTree: comment.body_tree,
      deleted: postDeletion(comment),
      editedAt: comment.edited_at,
      id: comment.id,
      kind: "comment" as const,
      replyTo:
        comment.answers ??
        comment.reply_to ??
        (comment.ask_id === null
          ? (context.nodeIdOf(changeOf.get(comment.id) ?? "") ?? null)
          : (asks.get(comment.ask_id) ?? comment.ask_id)),
    })),
    ...(reads.messages ?? [])
      .flatMap((thread) => [thread.message, ...(thread.replies ?? [])])
      .map((message) => ({
        at: message.created_at,
        author: message.author,
        body: message.body,
        bodyTree: message.body_tree,
        deleted: postDeletion(message),
        editedAt: message.edited_at,
        id: message.id,
        kind: "message" as const,
        replyTo: message.in_reply_to,
      })),
  ].filter((turn) => !history.has(turn.id));
  for (const turn of turns) {
    const draft = add(drafts, blank(turn.id, turn.kind, ROOT_ORDER.conversation));
    draft.at = turn.at;
    draft.author = turn.author;
    draft.parents = turn.replyTo === null ? [] : [turn.replyTo];
    draft.reference = buildDispatchReference({ id: turn.id, key: context.key, kind: turn.kind });
    draft.source = textSourceOf(turn.kind, turn.id, context.key);
    if (turn.deleted === null) {
      draft.text = turn.body;
      draft.tree = turn.bodyTree;
      if (turn.editedAt !== null) draft.editedAt = turn.editedAt;
    } else {
      draft.deletedAt = turn.deleted.at;
      if (turn.deleted.by !== null) draft.deletedBy = turn.deleted.by;
      draft.text = deletedPostLine(turn.deleted);
    }
  }
}

/**
 * Each decision of the issue under the question it settles (R4): an agent's decision is a
 * `decision` block of the spec or of another of the issue's documents (`decisionread`), and the
 * asks its entry names for it (`DecisionEntry.from_ask`, the asks its `from_ask` settles) place
 * it, the first of them where it is edited and every other one a transclusion, as a check sits
 * under each requirement it serves. An ask the tree draws no node for - another issue's, or an
 * approval request - places nothing and stays the decision's chip, so a decision that names no
 * question of this issue sits under the issue, as any node whose spine parent is absent does, and
 * never inside its document, which is no node at all. It carries no gap for that: a lack every
 * such decision shares tells none of them apart (R10). It names every node its `shaped` edge
 * reaches as a chip, since that edge places nothing: the entry's links are those edges
 * (`DecisionEntry.shaped`), and they are what `addRequirements` reads a `shaped_disagreement`
 * from. The decisions are the read's entries that are decisions (`isDecisionEntry`): an open or a
 * declined ask decided nothing.
 *
 * The decision's block was drafted already where the tree read its document's blocks
 * (`addDocumentBlocks`); this draft stands in its place, keeps its pointers, and draws the
 * decision's own content as the read answers it (`decisionContent`), whose references resolve
 * against the document the block stands in (`decisionDocumentId`).
 *
 * Who decided a `decision` block, a person or an agent, is its entry's `decided_by`: the draft's
 * author is that decider (`deciderOf`), and a decision no entry names a decider for has none, so
 * its row says nobody was recorded (R9).
 *
 * An ask a person answered is a decision of its own shape (`DecisionEntry.kind` `person`): the
 * read names it by the ask's own address, and `addAsks` drew the ask with the person's answer on
 * it. It is no decision node of its own, so it neither restates the question under itself nor
 * stands in the ask's place; the ask's node carries the chips of what it shaped.
 */
function addDecisions(
  drafts: Map<string, Draft>,
  reads: IssueTreeReads,
  context: TreeContext,
  asks: ReadonlyMap<string, string>,
  changes: ReadonlyMap<string, ChangeComment>
): void {
  // A decision waits for the reader's review where it is on their review list (R35), which
  // reads a statement as a requirement the coverage read holds (`coverageStatements`), the rule
  // the header's count reads too (`features/dashboard/useWaitingItems.ts`), and not as the rows
  // read one (`Draft.statement`): a spec's `requirement` block that read does not hold - each
  // one, before it answers - is a statement on its row, and a tie to it puts no decision on the
  // list.
  const isCoverageStatement = coverageStatements(reads.issue, reads.coverage);
  (reads.decisions?.entries ?? []).filter(isDecisionEntry).forEach((decision, index) => {
    const id = decisionNodeId(decision, context, asks);
    if (id === undefined) return;
    // A target with no address of its own is named by nothing, so there is no chip to draw for
    // it (`GraphNode.ref` is optional). Each target is one chip, stale where any of its links is,
    // though a read names it more than once.
    const linked = new Map<string, NodeChip>();
    for (const link of decision.shaped ?? []) {
      const ref = link.to.ref;
      if (ref === undefined) continue;
      const stale = link.stale || linked.get(ref)?.stale === true;
      linked.set(ref, { ...context.chipOf(ref), stale });
    }
    if (decision.kind === "person") {
      // Two sections of the release before can cite one ask (`personDecisionAsk`): its node
      // carries each target once, stale where any of its links is.
      const ask = drafts.get(id);
      if (ask === undefined) return;
      const chips = new Map(ask.chips.map((chip) => [chip.ref, chip]));
      for (const [ref, chip] of linked) {
        chips.set(ref, { ...chip, stale: chip.stale || chips.get(ref)?.stale === true });
      }
      ask.chips = [...chips.values()];
      return;
    }
    const held = drafts.get(id);
    const draft = add(drafts, blank(id, "decision", ROOT_ORDER.decision + index));
    const answers = decision.from_ask ?? [];
    draft.chips = [
      ...linked.values(),
      ...[...new Set(answers)]
        .filter((ask) => !asks.has(ask))
        .map((ask) =>
          context.chipOf(buildDispatchReference({ id: ask, key: context.key, kind: "ask" }))
        ),
    ];
    draft.parents = answers.flatMap((ask) => {
      const parent = asks.get(ask);
      return parent === undefined ? [] : [parent];
    });
    if (decision.changed_at !== null) draft.at = decision.changed_at;
    const decider = deciderOf(decision.decided_by);
    if (decider !== undefined) draft.author = decider;
    draft.pointers = held?.pointers ?? {};
    draft.reference = decision.ref;
    draft.replaced = decision.replaced;
    const own = decisionContent(decision);
    draft.source = textSourceOf("artifact", decisionDocumentId(reads.issue, decision), context.key);
    draft.text = own.text;
    draft.tree = own.tree;
    // The tie to a statement decides whether it waits on the reader, and a decision the reader
    // asked to change waits on its agent, not on the reader (`decisionChanges`). Nothing
    // waits on a reader whose login has not resolved, as `dashboard/useWaitingItems.ts`'s
    // `waitingItems` counts it.
    draft.waiting =
      context.viewer !== undefined &&
      inReviewList(decision, isCoverageStatement, changes.has(decision.ref));
    if (decision.kept !== null && !decision.waiting_review) {
      draft.keptBy = { id: decision.kept.kept_by, kind: "user" };
    }
  });
}

/**
 * The node the tree draws `decision` as: an agent's decision its own block's node, and a
 * person's, which is the answered ask itself (`DecisionEntry.kind`), the node `addAsks` drew
 * that ask as (`personDecisionAsk`). Undefined for a decision the tree addresses no node for,
 * and for a person's whose ask it drew no node for. `addDecisions` draws each decision at it and
 * `addRequirements` reads each one's `shaped` edge from it, so the two name one node.
 */
export function decisionNodeId(
  decision: Pick<DecisionEntry, "from_ask" | "kind" | "node" | "ref">,
  context: TreeContext,
  asks: ReadonlyMap<string, string>
): string | undefined {
  if (decision.kind !== "person") return context.nodeIdOf(decision.ref);
  const ask = personDecisionAsk(decision);
  return ask === undefined ? undefined : asks.get(ask);
}

/**
 * Who decided, as the page names an author: the far end of an entry's `decided_by` tuple, a
 * session for an agent (`session:<id>`) and a person by login (`person:<login>`), which every
 * other read names as a `user` actor. A session carries the title it stamped on what it wrote
 * (`decided_by.title`) as its origin's `session_title`, so a session the registry no longer lists
 * is still named by it (`AgentName.tsx`'s `drawnSessionName`); one that stamped none carries no
 * origin. Undefined where the entry names nobody, or a node of another kind.
 */
export function deciderOf(node: DecisionEntry["decided_by"]): Actor | undefined {
  if (node === null) return undefined;
  if (node.kind === "session") {
    return node.title === undefined
      ? { id: node.id, kind: "session" }
      : { id: node.id, kind: "session", origin: { session_title: node.title } };
  }
  return node.kind === "person" ? { id: node.id, kind: "user" } : undefined;
}

/**
 * Each reading the decisions read names under the ask or the decision its `part_of` reaches:
 * every entry of the read lists the live readings whose `part_of` reaches its node
 * (`DecisionEntry.readings`), and the reading's node is placed under the node the tree draws that
 * entry as - a decision's own block's node, or the ask's node `addAsks` drew (an answered ask's,
 * an open one's or a declined one's alike). That is the block the reading stands in, as
 * `addDocumentBlocks` already placed it, for every reading but one in a copy of another
 * document's answered ask, which reads the source's ask and is placed under it. A reading the read
 * names no document for (`DecisionReading.artifact_id`, null while its document owes its block
 * index), one of a document the tree read no blocks of, and one whose entry the tree draws no
 * node for keep the place their block gave them.
 */
function addReadingParents(
  drafts: Map<string, Draft>,
  reads: IssueTreeReads,
  context: TreeContext,
  asks: ReadonlyMap<string, string>
): void {
  for (const entry of reads.decisions?.entries ?? []) {
    const holder =
      entry.node.kind === "ask" ? asks.get(entry.node.id) : context.nodeIdOf(entry.ref);
    if (holder === undefined || !drafts.has(holder)) continue;
    for (const reading of entry.readings ?? []) {
      const slug = reading.artifact_id === null ? undefined : context.slugOf(reading.artifact_id);
      const draft =
        slug === undefined ? undefined : drafts.get(blockNodeId(slug, reading.block_id));
      if (draft?.type === "reading") draft.parents = [holder];
    }
  }
}

/**
 * Every requirement of the issue's spec sits under the node its `from` names. No requirement
 * carries one - the `requirement` block declares no attributes at all
 * (`packages/envoy/internal/dispatch/pmdoc/schema/blocks.json:70-75`, read 2026-11-05) - so each
 * sits under the issue, beside the two counts the coverage read holds for it and the gaps that
 * read already carries. An absent `from` is no gap of its own: every requirement lacks one, so it
 * tells none of them apart (R10). A decision is never a requirement's parent (R4): a `from` that
 * names one places nothing, and the requirement sits under the issue.
 *
 * The decisions read's links are each decision's `shaped` edge (`DecisionEntry.shaped`): they are
 * the decision's chips (`addDecisions`) and what the disagreement is read from. Where a
 * requirement has an origin and a decision that is not that origin links to it, the two edges
 * disagree: the requirement is placed by its `from` and the disagreement is drawn as a gap. The
 * decision its `from` names linking to it is the two edges agreeing, which draws none.
 *
 * Every requirement the coverage read holds is a statement of the spec (`Draft.statement`), as
 * the spec's own `requirement` block was before the read answered (`addDocumentBlocks`).
 */
function addRequirements(
  drafts: Map<string, Draft>,
  reads: IssueTreeReads,
  context: TreeContext
): void {
  // The spec, which a statement's words are a block of and its references resolve against.
  const specId = primarySpec(reads.issue)?.id;
  (reads.coverage?.requirements ?? []).forEach((requirement, index) => {
    const id = blockNodeId(context.specSlug, requirement.block_id);
    const held = drafts.get(id);
    // The `from` edge is the single placement authority (R4): the requirement's own pointer,
    // never the decision that claims to have shaped it.
    const origin = context.nodeIdOf(held?.pointers.from?.[0] ?? "");
    const draft = add(drafts, blank(id, "requirement", ROOT_ORDER.requirement + index));
    draft.chips = held?.chips ?? [];
    draft.counts = { checks: requirement.checks, planTasks: requirement.plan_tasks };
    draft.parents = origin === undefined || drafts.get(origin)?.type === "decision" ? [] : [origin];
    draft.pointers = held?.pointers ?? {};
    draft.reference = requirement.ref;
    draft.statement = true;
    draft.text = requirement.text;
    // The server's reading of the statement's own words, with the link targets the coverage
    // read's plain words leave out: the read's own, else the one its block carried.
    const tree = requirement.text_tree ?? held?.tree;
    if (tree !== undefined) {
      draft.tree = tree;
      draft.source = held?.source ?? textSourceOf("artifact", specId, context.key);
    }
  });
}

/**
 * Each check's own words and state, and one node per result under the check it was recorded
 * against (R4). `checkStanding` is the one classification the row, frontier and Verification
 * filter read. The mounted adapter adds the check's and result's body facts separately.
 * The check's `serves` is no part of this read (`CheckBlock` carries none), so placement comes
 * from its block's pointers.
 *
 * A result is drawn from the server's reading of its observed text (`observed_tree`) where the
 * read carries one, so the page parses no result's text; only from a server that sends none, a
 * build before it, is that text parsed from its stored markdown (`storedReading`). Its node names
 * no `source`: a result is no record the reference graph indexes a text under (`TextSource`), so
 * a `#id` in its observed text declares nothing.
 */
function addChecks(drafts: Map<string, Draft>, reads: IssueTreeReads, context: TreeContext): void {
  for (const check of reads.results?.checks ?? []) {
    const slug = context.slugOf(check.artifact_id);
    if (slug === undefined) continue;
    const id = blockNodeId(slug, check.block_id);
    const held = drafts.get(id);
    const draft = add(drafts, blank(id, "check", held?.order ?? ROOT_ORDER.block));
    draft.parents = held?.parents ?? [];
    draft.pointers = held?.pointers ?? {};
    draft.reference = check.ref;
    draft.state = checkStanding(check).state;
    draft.text = check.text;
    const tree = check.text_tree ?? held?.tree;
    if (tree !== undefined) {
      draft.tree = tree;
      draft.source = held?.source ?? textSourceOf("artifact", check.artifact_id, context.key);
    }
    (check.results ?? []).forEach((result, index) => {
      const row = add(drafts, blank(result.id, "result", index));
      row.at = result.created_at;
      row.author = result.actor;
      row.parents = [id];
      row.text = result.observed;
      if (result.observed_tree !== undefined) row.tree = result.observed_tree;
    });
  }
}

/** Place checks and tasks under their statements, and retain every selected needs chip. */
function servePlacements(drafts: Map<string, Draft>, context: TreeContext): void {
  for (const draft of drafts.values()) {
    if (draft.type !== "check" && draft.type !== "plan_task") continue;
    const cited = draft.pointers.serves ?? [];
    const named = cited.map(context.nodeIdOf);
    const serves = named.filter(
      (id): id is string => id !== undefined && drafts.get(id)?.statement === true
    );
    if (serves.length > 0) draft.parents = serves;
    draft.chips = [...draft.chips, ...needsChips(draft.pointers.needs ?? [], context)];
  }
}

/**
 * The chips of what a block `needs`, one per target, in the
 * order its pointers first name each. The server accepts one task needed by a pinned and an
 * unpinned pointer at once (`#b-a1@v1 #b-a1`), and both need the one task, so the pointers are
 * told apart by what they name with any version pin dropped (`pinDropped`). A target named both
 * ways is drawn by its unpinned pointer's chip, which names the block's current words; one only
 * pinned pointers name, by the first one's.
 */
function needsChips(needs: readonly string[], context: TreeContext): NodeChip[] {
  const needed = new Map<string, { readonly pinned: boolean; readonly reference: string }>();
  for (const reference of needs) {
    const { pinned, target } = pinDropped(reference);
    const held = needed.get(target);
    if (held === undefined || (held.pinned && !pinned)) needed.set(target, { pinned, reference });
  }
  return [...needed.values()].map(({ reference }) => ({
    ...context.chipOf(reference),
    label: blockAttributeLabel("needs"),
  }));
}

/**
 * What `reference` names with any version pin dropped, a block's (`#b-a1@v1`) and a document's
 * (`artifact/plan-md@v1`), as the reference its route writes with none (`target`), and whether
 * it pinned one (`pinned`). A reference that does not parse is its own target, pinning nothing.
 */
function pinDropped(reference: string): { readonly pinned: boolean; readonly target: string } {
  const route = parseNodeReference(reference);
  if (route === undefined) return { pinned: false, target: reference };
  const block = "block" in route ? route.block : undefined;
  const version = "version" in route ? route.version : undefined;
  return {
    pinned: block?.pin !== undefined || version !== undefined,
    target: buildDispatchReference({
      ...route,
      ...(block === undefined ? {} : { block: { id: block.id } }),
      ...(version === undefined ? {} : { version: undefined }),
    }),
  };
}
/** The line a filter's row names `node` by on its child's row (`ParentLine`): its id, its kind,
 *  its address where it has one, the words a row projects its one line from, and a comment's or
 *  a message's marks, which the child's row draws with the line (deleted-post R2 and R3). */
export function parentLineOf(node: TreeNode): ParentLine {
  return {
    ...(node.deletedAt === undefined ? {} : { deletedAt: node.deletedAt }),
    ...(node.deletedBy === undefined ? {} : { deletedBy: node.deletedBy }),
    ...(node.editedAt === undefined ? {} : { editedAt: node.editedAt }),
    id: node.id,
    ...(node.reference === undefined ? {} : { reference: node.reference }),
    ...(node.source === undefined ? {} : { source: node.source }),
    text: node.text,
    ...(node.tree === undefined ? {} : { tree: node.tree }),
    type: node.type,
  };
}
/**
 * Whether `node` is a statement: a `requirement` block of the issue's own spec, the document the
 * issue read names by `primary_artifact_id`, drawn before the coverage read answers as after it,
 * or a requirement that read holds. A `requirement` block of the plan, of the Verification
 * document or of any other document keeps its type and is a block and nothing more: no row of
 * the Spec filter and none of its count, no context row of the Verification filter and none of
 * its statements, and nothing placed under it (`servePlacements`, which reads the same field on
 * its drafts). The review list is no reader of this rule: it reads a
 * requirement the coverage read holds (`inReviewList`'s callers).
 */
export function isStatement(node: Pick<TreeNode, "statement">): boolean {
  return node.statement === true;
}

/**
 * Whether `node` is a check: a `check` block of the issue's Verification document, the one the
 * issue read names by `verification_artifact_id`, or a check the results read answers for. Each
 * draws a state - `no-result` until the results read answers (`addDocumentBlocks`) - and a
 * `check` block of any other document draws none and is a block and
 * nothing more: no row and no count of the Verification filter, no check of a statement, and no
 * open check of the fold's frontier (`tree-fold.ts`).
 */
export function isCheck(node: Pick<TreeNode, "state" | "type">): boolean {
  return node.type === "check" && node.state !== undefined;
}
/** The node's own words as a reader reads them: the words of the server's reading of its text
 *  where its read sent one (`tree`), and its text as stored otherwise; the issue's, its key and
 *  then its title, as Dispatch names an issue everywhere (`assembleOutline`). A bare address stays in
 *  them as written: nothing draws these words - the body draws the reading itself - and they
 *  are what the words filter matches (`presets.ts`) and what the citations the batched reference
 *  read is asked to name are read from (`treeReferences`), which a name in an address's place
 *  would drop. */
export function nodeWords(node: TreeNode): string {
  if (node.type === "issue") {
    // The issue's title, joined to its key for the words alone (`surface-lists.test.ts`'s list
    // of what holds no draw).
    const title = node.text;
    return `${node.id} ${title}`;
  }
  return node.tree === undefined ? node.text : wordsOf(node.tree);
}
/**
 * What a node's one line is projected from by the shared plain-text projection, which R1's
 * first-line rule (`firstLineOf`) then cuts and `drawnLine` draws: every place that draws one line
 * for a node draws it from here - a folded branch's line, a parent's line under a filter and a
 * crumb above a zoom (`node-line.tsx`). The projection reads every reference in it as a rendered
 * body does: as its target's current name, and as the words its author wrote until it resolves
 * (R8, issue page decision 350); and it reads no list or block marker as a word, but for an
 * ordered list's number (decisions 66 and 88).
 *
 * - **A node with a reading** by the first block that holds any words (`firstWordedBlock`):
 *   a heading or a paragraph, and of a list, an item or a block quote the first block of its own
 *   that holds any, so a later item or paragraph is no part of the line. A heading so ends at its
 *   own line and its marker is no word of it, so `## # 1 rule` reads `# 1 rule`. A block that
 *   holds no words - a horizontal rule, a paragraph that is only an image - is passed over, or
 *   the line would be empty while the node has words, and a reading none of whose blocks holds a
 *   word reads as none (`none`). A decision's content opens with its own heading where it has
 *   one, and a line cut from the whole reading ran the heading into its body: "Keep it Keep the
 *   model pure.". A decision passes as its own content (`decisionContent`, in
 *   `decision-card/change-anchor.ts`).
 * - **The issue and a child issue** by its title, which is no markdown and carries no reading:
 *   read as one text run (`titleReading`), so nothing in it is parsed and `1. Migrate the table`
 *   keeps its label, ``Add `x` flag`` its backticks and `Fix <script> handling` its tag. The
 *   issue's own node holds its title as its text and its key as its id (`assembleOutline`); its key is
 *   the page's word for it and none of the title's words, so the title alone is projected and the
 *   key is written before its line (`key`), where R1's rule reads a label after it
 *   (`firstLineOf`'s `lead`) and no name of the issue takes its place.
 * - **A node whose read sent no reading** - a result from a server of the build before - by its
 *   stored text, which the line parses once for as long as it draws it (`node-line.tsx`'s
 *   `useNodeLine`), the projection reading the parse's first line.
 */
export function lineReading(node: {
  readonly id: string;
  readonly text: string;
  readonly tree?: DisplayTree | undefined;
  readonly type: NodeType;
}): LineReading {
  if (node.type === "issue") return { key: node.id, tree: titleReading(node.text) };
  if (node.type === "child_issue") return { tree: titleReading(node.text) };
  if (node.tree === undefined) return { markdown: node.text };
  const block = firstWordedBlock(node.tree);
  return block === undefined ? { none: true } : { tree: block };
}
/** How many nodes a branch holds below `children`, at any depth. */
export function heldBy(children: readonly TreeNode[]): number {
  return children.reduce((held, child) => held + child.held + 1, 0);
}

/** The order the tree draws siblings in: a draft's own order, then its id. */
function drawOrder(one: Draft, other: Draft): number {
  return one.order - other.order || one.id.localeCompare(other.id);
}

/**
 * The drafts as one tree under the issue: one node per placement, each naming the parents it is
 * also drawn under and counting the nodes it holds. A placement that would sit under itself, or
 * under a node it already holds, is dropped, so a `from` edge that ever points in a circle still
 * draws a tree.
 *
 * A parent no draft answers to is no placement at all: a reply to a turn the page never read,
 * or a `from` naming a node the tree holds no draft for. Rather than dropping the
 * node with its missing parent, it sits under the issue, which is where every node whose parent
 * is absent goes (R4). A draft the issue cannot reach is the same case one step further out,
 * and `bringHome` answers it the same way.
 */
export function assembleOutline(
  issue: IssueDetails,
  drafts: readonly Draft[],
  chipOf: (reference: string) => NodeChip
): TreeNode {
  const key = issue.key;
  const byParent = new Map<string, Draft[]>();
  const references = new Map<string, string>();
  const known = new Set(drafts.map((draft) => draft.id));
  /** Where each draft is actually drawn: the parents a draft of its own answers for, and the
   *  issue itself for a draft whose every named parent is absent. */
  const placements = new Map<string, readonly string[]>();
  for (const draft of drafts) {
    references.set(draft.id, draft.reference ?? draft.id);
    // A parent named twice is one placement: a decision may name the same question twice - the
    // read of the release before named it once for each paragraph of a section that cited it -
    // and drawing it twice there would count it twice in `held` and give both rows one key
    // (`tree-keys.ts`).
    const named = [...new Set(draft.parents)].filter((parent) => known.has(parent));
    placements.set(draft.id, named.length === 0 ? [key] : named);
  }
  bringHome(key, drafts, placements);
  for (const draft of drafts) {
    for (const parent of placements.get(draft.id) ?? []) {
      const siblings = byParent.get(parent);
      if (siblings === undefined) byParent.set(parent, [draft]);
      else siblings.push(draft);
    }
  }
  const childrenOf = (id: string, above: readonly string[]): readonly TreeNode[] =>
    (byParent.get(id) ?? [])
      .filter((child) => child.id !== id && !above.includes(child.id))
      .sort(drawOrder)
      .map((child) => build(child, id, [...above, id]));
  const build = (draft: Draft, parent: string, above: readonly string[]): TreeNode => {
    const children = childrenOf(draft.id, above);
    const parents = placements.get(draft.id) ?? [];
    const others = parents.filter((one) => one !== parent);
    return {
      alsoUnder: others.map((one) => chipOf(references.get(one) ?? one)),
      ...(draft.answer === undefined ? {} : { answer: draft.answer }),
      ...(draft.at === undefined ? {} : { at: draft.at }),
      ...(draft.author === undefined ? {} : { author: draft.author }),
      children,
      chips: draft.chips,
      ...(draft.counts === undefined ? {} : { counts: draft.counts }),
      ...(draft.decisionBlock === undefined ? {} : { decisionBlock: draft.decisionBlock }),
      ...(draft.deletedAt === undefined ? {} : { deletedAt: draft.deletedAt }),
      ...(draft.deletedBy === undefined ? {} : { deletedBy: draft.deletedBy }),
      ...(draft.editedAt === undefined ? {} : { editedAt: draft.editedAt }),
      facts: draft.facts,
      gaps: draft.gaps,
      held: heldBy(children),
      id: draft.id,
      ...(draft.child === undefined ? {} : { child: draft.child }),
      ...(draft.keptBy === undefined ? {} : { keptBy: draft.keptBy }),
      ...(draft.multiple === undefined ? {} : { multiple: draft.multiple }),
      ...(draft.options === undefined ? {} : { options: draft.options }),
      question: draft.question,
      ...(draft.reference === undefined ? {} : { reference: draft.reference }),
      replaced: draft.replaced,
      ...(draft.source === undefined ? {} : { source: draft.source }),
      ...(draft.state === undefined ? {} : { state: draft.state }),
      ...(draft.statement === undefined ? {} : { statement: draft.statement }),
      text: draft.text,
      transcluded: parents.indexOf(parent) > 0,
      ...(draft.tree === undefined ? {} : { tree: draft.tree }),
      type: draft.type,
      ...(draft.unsure === undefined ? {} : { unsure: draft.unsure }),
      waiting: draft.waiting,
    };
  };
  const children = childrenOf(key, [key]);
  return {
    alsoUnder: [],
    at: issue.created_at,
    ...(issue.created_by === null ? {} : { author: issue.created_by }),
    children,
    chips: [],
    facts: [],
    gaps: [],
    held: heldBy(children),
    id: key,
    question: false,
    replaced: false,
    // How Dispatch names an issue everywhere: its key and then its title, which the node holds
    // apart - its key as its id and its title as its text - so its words write the key before the
    // title (`nodeWords`) and its one line reads a label after the key (`lineReading`). The
    // outline draws no row of it - the header is the issue - and a line that names the issue,
    // the breadcrumb's first crumb, names it by its key alone.
    text: issue.title,
    transcluded: false,
    type: "issue",
    waiting: false,
  };
}

/**
 * Puts back under the issue every draft the walk from the issue cannot reach, so that nothing
 * the reads hold is lost (R1): the tree is built downwards from the issue, so a ring of
 * placements nothing above it holds would be drawn nowhere, and every node inside it with it.
 * A `from` edge that points in a circle makes one.
 *
 * The ring is opened at one draft and no more, and that draft is a member of the ring itself:
 * the first of the ring members the issue cannot reach, in the order the tree draws siblings
 * in - its own order, then its id - comes home to the issue, and whatever that lets the issue
 * reach keeps the place its edge gave it, so the same reads always draw the same tree.
 *
 * It is the ring's own member and never the lowest order among the drafts the issue cannot
 * reach, because a node hanging off a ring is unreachable too and may sort before every member
 * of it: a block's order is its place among the issue's documents, and a requirement's is
 * `ROOT_ORDER.requirement` and up, so a plan task serving a requirement of a ring is the
 * first of them. Re-rooting that task would tear it off the requirement it serves and leave
 * the ring to be opened anyway.
 */
function bringHome(
  key: string,
  drafts: readonly Draft[],
  placements: Map<string, readonly string[]>
): void {
  const below = new Map<string, string[]>();
  for (const draft of drafts) {
    for (const parent of placements.get(draft.id) ?? []) {
      const siblings = below.get(parent);
      if (siblings === undefined) below.set(parent, [draft.id]);
      else siblings.push(draft.id);
    }
  }
  const reached = new Set<string>([key]);
  const walk = (from: string): void => {
    const queue = [from];
    for (;;) {
      const id = queue.pop();
      if (id === undefined) return;
      for (const child of below.get(id) ?? []) {
        if (reached.has(child)) continue;
        reached.add(child);
        queue.push(child);
      }
    }
  };
  walk(key);
  const ordered = [...drafts].sort(drawOrder);
  /** Whether `id` is a member of a ring: a draft its own placements lead back to. */
  const inRing = (id: string): boolean => {
    const seen = new Set<string>();
    const queue = [...(placements.get(id) ?? [])];
    for (;;) {
      const above = queue.pop();
      if (above === undefined) return false;
      if (above === id) return true;
      if (seen.has(above)) continue;
      seen.add(above);
      queue.push(...(placements.get(above) ?? []));
    }
  };
  // Nothing the reads hold is lost (R1): every draft the issue cannot reach sits under a ring,
  // since a draft whose placements run out sits under the issue and is reached, so the rings
  // this opens answer for them all.
  for (;;) {
    const member = ordered.find((draft) => !reached.has(draft.id) && inRing(draft.id));
    if (member === undefined) break;
    placements.set(member.id, [key]);
    reached.add(member.id);
    walk(member.id);
  }
}
/** The fields of a decision this module reads: an entry of the decisions read. */
type ChangedDecision = Pick<
  DecisionEntry,
  "changed_at" | "document" | "kept" | "node" | "ref" | "replaced" | "text" | "text_tree"
>;

/**
 * Whether `decision` is an entry of the review list (R35): an agent's decision that waits for a
 * person's review - neither kept as it reads now nor replaced, which is the server's
 * `waiting_review` - that a link ties to a statement of this issue, and that the reader has not
 * asked to change since it last changed (`changed`).
 * `isCoverageStatement` answers whether an address names a statement as the list reads one, a
 * requirement the coverage read holds: a caller passes `coverageStatements(issue, coverage)`
 * (`statement-rules.ts`), not the rows' `isStatement` in this module.
 *
 * It is the one rule that decides the list, so the count of what waits on the reader (R13), the
 * filter's "to review" signal and the node's own `waiting` read it too and cannot disagree with
 * the list.
 */
export function inReviewList(
  decision: Pick<DecisionEntry, "shaped" | "waiting_review">,
  isCoverageStatement: (reference: string) => boolean,
  changed = false
): boolean {
  return (
    !changed &&
    decision.waiting_review &&
    (decision.shaped ?? []).some(
      (link) => link.to.ref !== undefined && isCoverageStatement(link.to.ref)
    )
  );
}

/**
 * Each of the issue's decisions a Change can be asked of, by the document its block stands in
 * (`decisionDocumentId`), replaced ones included: their blocks hold blocks too, and a comment
 * anchored in one changes no other decision. Those are the decisions an agent made: an agent's
 * `decision` block and an agent's section of the release before. A person's decision
 * (`isPersonDecision`) is none - an answered ask, though the read names the document its block
 * stands in, a `decision` block whose `decided_by` names a person, and a section of the release
 * before that cites an ask - since what a person decided is theirs and every view places it as
 * its decider's, and no Change is written on it. Nor is an ask that is open or declined, which
 * decided nothing.
 */
export function changeableByDocument(
  issue: DecisionDocuments,
  decisions: Pick<IssueDecisions, "entries"> | undefined
): ReadonlyMap<string, readonly ChangedDecision[]> {
  const byDocument = new Map<string, ChangedDecision[]>();
  for (const row of decisions?.entries ?? []) {
    const document =
      row.node.kind === "ask" || isPersonDecision(row) ? undefined : decisionDocumentId(issue, row);
    if (document === undefined) continue;
    const held = byDocument.get(document);
    if (held === undefined) byDocument.set(document, [row]);
    else held.push(row);
  }
  return byDocument;
}

/**
 * Each change a person asked of a decision, by the comment's id, to the decision's own address
 * (`DecisionEntry.ref`): every comment a person wrote, anchored in the document a decision's block
 * stands in (`decisionDocumentId`) on the words of the decision whose block holds the anchor's
 * block (`sectionsOf`), made after the decision last changed and after it was last kept. A
 * decision that was replaced takes no change: nothing waits on it any longer. A quote is matched
 * against the decision's words as the server matches quotes (`pmdoc.FindQuote`), on its text and
 * not its markdown: the words of its own reading (`decisionWords`), its stored text read by
 * `read` where its read sent no reading that holds blocks. While `read` is undefined - the reads
 * the shell starts before the page's chunk arrives - such a decision has no words and takes no
 * change.
 *
 * The decision is read from `documents`, the blocks of the issue's documents the page has read.
 * Only where the anchor stores no block, or that document's blocks are not read or do not hold
 * the anchor's block yet, does the quote alone decide: the change is the first decision of that
 * document whose words hold it. A block no decision's block holds belongs to no decision, and a
 * comment anchored there is no change. Every comment it holds is drawn under its decision; one
 * older than the decision's words is no change and is not held.
 */
export function decisionChangeComments(
  decisions: Pick<IssueDecisions, "entries"> | undefined,
  comments: readonly ChangeComment[] | undefined,
  issue: DecisionDocuments,
  documents: readonly DocumentBlocks[] | undefined,
  read?: StoredReader
): ReadonlyMap<string, string> {
  const changes = new Map<string, string>();
  const byDocument = changeableByDocument(issue, decisions);
  // A decision's whole words as a quote is matched against them (`decisionWords`), for each one a
  // change can be asked of and whose words can be read.
  const words = new Map(
    [...byDocument.values()]
      .flat()
      .filter((row) => !row.replaced)
      .flatMap((row) => {
        const own = decisionWords(row, read);
        return own === undefined ? [] : [[row.ref, flat(own)] as const];
      })
  );
  if (words.size === 0) return changes;
  const holds = (row: ChangedDecision, quote: string): boolean =>
    words.get(row.ref)?.includes(quote) === true;
  // The decision each block sits in, by document, read once for the first comment of each.
  const sections = new Map<string, ReadonlyMap<string, string | null>>();
  for (const comment of comments ?? []) {
    const anchor = comment.anchor;
    if (anchor === null || comment.author.kind !== "user") continue;
    const rows = byDocument.get(anchor.artifact_id);
    if (rows === undefined) continue;
    const quote = flat(anchor.quote);
    if (quote === "") continue;
    let placed = sections.get(anchor.artifact_id);
    if (placed === undefined) {
      placed = sectionsOf(
        rows,
        documents?.find((one) => one.artifactId === anchor.artifact_id)?.blocks
      );
      sections.set(anchor.artifact_id, placed);
    }
    const section = anchor.block_id ? placed.get(anchor.block_id) : undefined;
    const row =
      section === undefined
        ? rows.find((one) => holds(one, quote))
        : rows.find((one) => one.ref === section && holds(one, quote));
    if (row !== undefined && after(comment.created_at, row)) changes.set(comment.id, row.ref);
  }
  return changes;
}

/**
 * The decision each block of one document sits in, by the block's id, to the decision's own
 * address: the decision whose own block (`decisionBlockId`) is that block or holds it - its
 * markdown range covers the block's - a replaced decision's included, and `null` for a block no
 * decision's block holds. Empty where the document's blocks are not read.
 */
function sectionsOf(
  decisions: readonly ChangedDecision[],
  blocks: DocumentBlocks["blocks"] | undefined
): ReadonlyMap<string, string | null> {
  const own = new Map(
    decisions.flatMap((row) => {
      const block = decisionBlockId(row);
      return block === undefined ? [] : [[block, row.ref] as const];
    })
  );
  const spans = (blocks ?? []).flatMap((block) => {
    const ref = own.get(block.id);
    return ref === undefined ? [] : [{ from: block.from, ref, to: block.to }];
  });
  const sections = new Map<string, string | null>();
  for (const block of blocks ?? []) {
    const holder = spans.find((span) => span.from <= block.from && block.to <= span.to);
    sections.set(block.id, holder?.ref ?? null);
  }
  return sections;
}

/**
 * The change each decision waits on, by the decision's own address (`DecisionEntry.ref`): the
 * newest of the changes a person asked of it (`decisionChangeComments`, which `placed` holds where
 * the caller has read it already) that its author has not deleted. A deleted change keeps its
 * place under the decision (`decisionChangeComments` still holds it), but asks nothing any more: a
 * decision whose every change was deleted waits for review again, as it did before the first.
 * `documents` are the blocks of the issue's documents the page has read, `undefined` where it has
 * read none. A decision with none is not held. Each change is the comment as `comments` holds it,
 * so a caller reads whatever else its read gave of it. `read` reads a decision's stored text, as
 * `decisionChangeComments` does.
 */
export function decisionChanges<Change extends ChangeComment>(
  decisions: Pick<IssueDecisions, "entries"> | undefined,
  comments: readonly Change[] | undefined,
  issue: DecisionDocuments,
  documents: readonly DocumentBlocks[] | undefined,
  read?: StoredReader,
  placed: ReadonlyMap<string, string> = decisionChangeComments(
    decisions,
    comments,
    issue,
    documents,
    read
  )
): ReadonlyMap<string, Change> {
  const changes = new Map<string, Change>();
  for (const comment of comments ?? []) {
    const ref = placed.get(comment.id);
    if (ref === undefined || postDeletion(comment) !== null) continue;
    const held = changes.get(ref);
    if (held === undefined || compareTimestamps(comment.created_at, held.created_at) > 0) {
      changes.set(ref, comment);
    }
  }
  return changes;
}

/** Whether a comment made at `at` is newer than the decision's words and its last Keep. */
function after(at: string, row: ChangedDecision): boolean {
  const since = [row.changed_at, row.kept?.kept_at].filter(
    (moment): moment is string => typeof moment === "string"
  );
  return since.every((moment) => compareTimestamps(at, moment) > 0);
}

/** The canonical selection tree, with no mounted facts, gaps or rendering metadata. */
export function buildOutlineTree(reads: IssueTreeReads): TreeNode {
  const context = treeContext(reads);
  const { drafts } = outlineDrafts(reads, context);
  return assembleOutline(reads.issue, [...drafts.values()], context.chipOf);
}

/**
 * The documents whose blocks the tree reads: the spec and the plan and Verification documents,
 * whose typed blocks are the ones the page draws (the root spec's R2), each the one the issue
 * read names by its id (`primarySpec`, `roleDocument`). That id is the server's own answer to
 * which document plays the part - the one in that role, or a role-less one under the role's
 * slug, which is how a row a rolling deploy left with no role still plays it
 * (`api/artifacts.go`'s `documentPlays`) - and the coverage and results reads find the
 * document by the same rule. The artifact's own `role` is no answer: the server omits it on
 * such a row, so a plan read by its role would leave that plan's tasks out of the tree while
 * the coverage counts them. A decision is a `decision` block of the spec or of another of the
 * issue's documents, so the spec's own blocks carry its decisions, and the decisions read names
 * every decision of every document (`IssueTreeReads.decisions`); no decisions document plays a
 * part, and one an earlier release stored is read no more than any other document. A block read
 * for every document of the issue was 25 of a first load's 47 requests, so no other document's
 * blocks are read: three reads at most, and fewer where one document plays two parts or the
 * issue holds none in a part.
 */
export function treeDocumentIds(issue: IssueDetails): string[] {
  const ids = new Set<string>();
  for (const document of [
    primarySpec(issue),
    roleDocument(issue, "plan"),
    roleDocument(issue, "verification"),
  ]) {
    if (document !== undefined) ids.add(document.id);
  }
  return [...ids];
}

/**
 * Every `dispatch://` address the tree holds: each node's own, so a block's words can be read,
 * each chip's, so a chip can name its target, and each one a node's words or its answer cite, so
 * a row links what its words name from this read and makes none per mention
 * (`row-references.ts`). This is what the batched reference read is given, which is why the page
 * draws every chip and every link in one request rather than one per node (R21); a block whose
 * words come from that read's own answer cites what nothing else cites, which one more read
 * names (`issue-tree-reads.ts`). Query and retained-answer state stay in that adapter; this
 * calculation reads citations through the existing `citedReferences` rule.
 *
 * Beside an issue's whole spec goes the issue's own address. A link titles the spec by the
 * issue's title (`issueOrDocumentTitle`), which the read answers only under that address, so
 * without it a plain line the page feeds would name another issue's spec by the page's word for
 * a document, where a link and a line's own read name it by that title (`target-naming.ts`'s
 * `treeContext`).
 *
 * The note a person wrote as they declined an ask is drawn under the ask's row in the Decisions
 * view (`DecisionsRow.tsx`'s `Declined`) from the asks read, not from a node, so what each note
 * cites (`asks`) is asked for here too. An ask is declined by the tree's own rule (`askState`):
 * the server stores a decline as a `resolved` ask whose resolution is of kind `declined`.
 */
export function treeReferences(root: TreeNode, asks: readonly TreeAsk[] = []): string[] {
  const refs = new Set<string>();
  const walk = (node: TreeNode): void => {
    if (node.reference !== undefined) addAskedReference(refs, node.reference);
    for (const chip of [...node.chips, ...node.alsoUnder]) addAskedReference(refs, chip.ref);
    for (const reference of citedReferences(nodeWords(node))) addAskedReference(refs, reference);
    for (const reference of citedReferences(node.answer?.text ?? "", { wholeText: true })) {
      addAskedReference(refs, reference);
    }
    for (const child of node.children) walk(child);
  };
  walk(root);
  for (const ask of asks) {
    if (askState(ask) !== "declined") continue;
    for (const reference of citedReferences(ask.resolution?.reason ?? "", { wholeText: true })) {
      addAskedReference(refs, reference);
    }
  }
  return [...refs];
}

/** References not answered or requested by the first read, retaining its previous extra set. */
export function extraTreeReferences(
  root: TreeNode,
  askedFor: readonly string[],
  first: readonly ReferenceTarget[] | undefined,
  refs: readonly string[],
  kept: readonly string[]
): string[] {
  if (first === undefined) return [];
  const asked = new Set([...askedFor, ...first.map((target) => target.ref)]);
  const held = new Set(refs);
  const before = new Set(kept);
  return treeReferences(root).filter(
    (reference) => !asked.has(reference) && (!held.has(reference) || before.has(reference))
  );
}

/** The second answer wins only for references it is currently asked to name. */
export function mergeTreeTargets(
  first: readonly ReferenceTarget[] | undefined,
  added: readonly ReferenceTarget[],
  extra: readonly string[]
): readonly ReferenceTarget[] | undefined {
  if (first === undefined || added.length === 0) return first;
  const asked = new Set(extra);
  const ordered = [
    ...added.filter((target) => !asked.has(target.ref)),
    ...first,
    ...added.filter((target) => asked.has(target.ref)),
  ];
  return [...new Map(ordered.map((target) => [target.ref, target])).values()];
}
