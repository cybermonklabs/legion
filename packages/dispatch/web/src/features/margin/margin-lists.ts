import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { useLocation } from "react-router-dom";

import { artifactAtAddress, primarySpec } from "../../api/issue-cache";
import { issueQuery, type ListOwner, listOwnerOf } from "../../api/queries";
import type { Anchor, Ask, Comment } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import type { ComposerOwner } from "../conversation/composer-model";
import { rootOf } from "../conversation/conversation-model";
import { useProjectArtifact } from "../document/useProjectArtifact";
import type { AskTakenOut } from "../inbox/outstanding-answers";
import { useIssuePageChoice } from "../issue-page/choice";
import {
  type IssueRoute,
  type ProjectDocumentRoute,
  parseIssuePath,
  parseProjectPath,
  unknownToShell,
} from "../refs/page-routes";
import type { MarginOwner, Thread, ThreadComment } from "./useMarginItems";

/*
 * What the margin lists, and whose it is: its owner, the document it stands beside, its open asks
 * and its comment threads. The margin reads each from here (`useMarginItems.ts`,
 * `useMarginSheet.ts`), and so does what starts the reads of its cards while the margin's own code
 * is still on its way (`MarginCardReads.tsx`), which the entry carries: one rule each, so the
 * cards that start no read of their own are exactly the cards the margin draws. Nothing here draws
 * anything, so the margin's chunk keeps every card.
 */

/** The addresses the margin reads its owner and its document from. */
export interface MarginRoutes {
  /** A project document's, on that document's page. */
  readonly document: ProjectDocumentRoute | undefined;
  /** An issue's, unless it is an address of the new issue page alone where the reader draws
   *  today's page. */
  readonly issue: IssueRoute | undefined;
}

/** The margin's addresses on this route. Each caller reads them once and hands them to
 *  `useMarginOwner` and `useMarginArtifact`. */
export function useMarginRoutes(): MarginRoutes {
  const { pathname, search } = useLocation();
  // Where the reader draws today's page, an address of the new issue page alone is no issue's,
  // so the margin has no owner there, as on `main` (`unknownToShell`).
  const newPage = useIssuePageChoice()[0] === "outline";
  const issue = unknownToShell(pathname, newPage) ? undefined : parseIssuePath(pathname, search);
  const project = parseProjectPath(pathname, search);
  return { document: project?.kind === "document" ? project : undefined, issue };
}

/** The margin's owner, stable while the route and its artifact are: a fresh object here gave
 *  every `owner`-keyed memo, callback and effect in the margin a new identity each render. */
export function useMarginOwner({ document, issue }: MarginRoutes): MarginOwner | undefined {
  const artifact = useProjectArtifact(document);
  const issueKey = issue?.key;
  const artifactId = artifact.data?.id;
  const project = document?.project;
  const slug = document?.slug;

  return useMemo(() => {
    if (issueKey !== undefined) {
      return { key: issueKey, kind: "issue" };
    }
    if (project !== undefined && slug !== undefined && artifactId !== undefined) {
      return { artifactId, kind: "document", project, slug };
    }
    return undefined;
  }, [artifactId, issueKey, project, slug]);
}

/** Where a composer in the margin sends: the margin's issue, or its project document. */
export function composerOwner(owner: MarginOwner): Exclude<ComposerOwner, { kind: "session" }> {
  return owner.kind === "issue"
    ? { issueKey: owner.key, kind: "issue" }
    : { artifactId: owner.artifactId, kind: "artifact", project: owner.project };
}

/** The margin's owner's lists - its comments, its asks - under the keys every other reader of
 *  them reads them by: the issue's, or the project document's own. With no owner yet there is no
 *  list to read. */
export function marginListOwner(owner: MarginOwner | undefined): ListOwner | undefined {
  return owner === undefined ? undefined : listOwnerOf(composerOwner(owner));
}

/** The document the margin stands beside: a project's document page's own, else the issue's
 *  artifact the address names, else the issue's spec; and the issue read it is taken from. */
export function useMarginArtifact(
  owner: MarginOwner | undefined,
  { document, issue: issueRoute }: MarginRoutes
) {
  const documentArtifact = useProjectArtifact(document);
  const issueKey = owner?.kind === "issue" ? owner.key : undefined;
  const issue = useQuery({ ...issueQuery(issueKey), enabled: issueKey !== undefined });
  const slug = issueRoute?.kind === "artifact" ? issueRoute.slug : document?.slug;
  const artifact =
    document === undefined
      ? slug === undefined
        ? primarySpec(issue.data)
        : artifactAtAddress(issue.data?.artifacts, slug)
      : documentArtifact.data;
  return { artifact, issue };
}

export function isInBlock(anchor: Anchor | null, blockFilterId: string | undefined): boolean {
  return blockFilterId === undefined || anchor?.block_id === blockFilterId;
}

/** Whether the margin's list owner is a project document, whose every ask the margin lists. */
export function listsDocument(owner: ListOwner | undefined): boolean {
  return owner !== undefined && "artifact" in owner;
}

/** The asks of the margin's owner on the document it stands beside: every ask of a project
 *  document (`ofDocument`), and those of an issue anchored to that document. */
export function ownerAsksOn(
  ofDocument: boolean,
  asks: readonly Ask[] | undefined,
  artifactId: string | undefined
): readonly Ask[] {
  const all = asks ?? [];
  return ofDocument ? all : all.filter((ask) => ask.anchor?.artifact_id === artifactId);
}

/** An ask of an owner's own list, which on an issue's list carries its thread's newest reply. */
type OwnerAsk = Ask & { readonly last_reply?: { readonly created_at: string } | null };

/** One owner's open asks in the Inbox's order (`listInbox`'s `order by`, the server's
 *  `api/inbox.go`): the priority their issue resolves to, which every ask of one owner shares and
 *  so orders nothing here; then the person's turn before the agent's; then the newest activity
 *  first, its thread's newest reply or else when it was asked; then the greater id. An issue's
 *  list carries each ask's newest reply (`last_reply`); a document's carries none, so it is taken
 *  from `comments`, the owner's whole comment list, which holds the replies to its asks (each
 *  naming its ask in `ask_id`): the newest by `created_at` and then by id, as the server picks
 *  `last_reply` (`newestReply`, the server's `api/ask_rows.go`). */
function inInboxOrder(asks: readonly OwnerAsk[], comments: readonly Comment[]): OwnerAsk[] {
  const newest = new Map<string, Comment>();
  for (const comment of comments) {
    if (comment.ask_id === null) continue;
    const held = newest.get(comment.ask_id);
    const later = held === undefined ? 1 : compareTimestamps(comment.created_at, held.created_at);
    if (later > 0 || (later === 0 && held !== undefined && comment.id > held.id)) {
      newest.set(comment.ask_id, comment);
    }
  }
  const activity = (ask: OwnerAsk) =>
    ask.last_reply?.created_at ?? newest.get(ask.id)?.created_at ?? ask.created_at;
  return [...asks].sort((left, right) => {
    const turn = Number(left.waiting_on !== "human") - Number(right.waiting_on !== "human");
    if (turn !== 0) return turn;
    const moved = compareTimestamps(activity(right), activity(left));
    if (moved !== 0) return moved;
    return left.id === right.id ? 0 : left.id < right.id ? 1 : -1;
  });
}

/** What the margin's Needs you is picked from (`needsYouAsks`). */
export interface NeedsYouReads {
  /** Every ask of the owner's own list (`ownerAsksQuery`), in every state. */
  readonly all: readonly OwnerAsk[];
  /** Those of them on the document the margin stands beside (`ownerAsksOn`). */
  readonly onDocument: readonly Ask[];
  /** The owner's whole comment list (`ownerCommentsQuery`), which holds the replies to its asks. */
  readonly comments: readonly Comment[];
  /** The block the reader filtered the margin to. */
  readonly blockFilterId: string | undefined;
  readonly ownerKind: MarginOwner["kind"] | undefined;
  /** Whether the owner's issue is closed, from its issue read: undefined for a document, and
   *  while that read has not answered. */
  readonly issueClosed: boolean | undefined;
  /** Whether a press of the reader's has taken an ask out of the Inbox (`useAsksTakenOut`). */
  readonly takenOut: AskTakenOut;
  /** When the owner's list last answered (`dataUpdatedAt`), which `takenOut` is asked about. */
  readonly listedAt: number;
}

/**
 * The open asks the margin lists under Needs you, in the block the reader filtered it to, in the
 * order it draws them. A project document's every open ask, and an open issue's, are the owner's
 * open asks in the Inbox, in the Inbox's order (`inInboxOrder`). A closed issue has no Inbox
 * entries, and an issue whose read has not answered is not known to be open, so its margin lists
 * only the open asks on the visible document, in that document's order. An ask the reader's answer
 * or decline has taken out of the Inbox leaves Needs you as it leaves the Inbox: while that press
 * is out, and after it lands until the owner's list answers again. One of the visible document's
 * asks stays where the reader is, and moves to the decided asks in place once its list holds it
 * answered.
 */
export function needsYouAsks({
  all,
  blockFilterId,
  comments,
  issueClosed,
  listedAt,
  onDocument,
  ownerKind,
  takenOut,
}: NeedsYouReads): Ask[] {
  const shown = (ask: Ask) => ask.state === "open" && isInBlock(ask.anchor, blockFilterId);
  if (ownerKind !== "document" && issueClosed !== false) return onDocument.filter(shown);
  const visible = new Set(onDocument.map((ask) => ask.id));
  return inInboxOrder(
    all.filter((ask) => shown(ask) && (visible.has(ask.id) || !takenOut(ask.id, listedAt))),
    comments
  );
}

// A comment that replies directly to an ask (`ask_id` set), or transitively replies to one
// of those replies, belongs to that ask's own thread — AskCard already renders it via
// AskThread. Without this exclusion it would also surface here as a standalone root
// comment, rendering the same reply twice.
function withoutAskThreadReplies(comments: Comment[]): Comment[] {
  const askThreadIds = new Set(
    comments.filter((comment) => comment.ask_id !== null).map((comment) => comment.id)
  );
  let grew = true;
  while (grew) {
    grew = false;
    for (const comment of comments) {
      if (
        !askThreadIds.has(comment.id) &&
        comment.reply_to !== null &&
        askThreadIds.has(comment.reply_to)
      ) {
        askThreadIds.add(comment.id);
        grew = true;
      }
    }
  }
  return comments.filter((comment) => !askThreadIds.has(comment.id));
}

/**
 * Comments whose thread root is anchored to `artifactId`: the roots themselves and every reply
 * chained to one.
 */
export function anchoredThreadComments(
  comments: Comment[],
  artifactId: string | undefined
): Comment[] {
  if (artifactId === undefined) {
    return [];
  }
  const byId = new Map(comments.map((comment) => [comment.id, comment]));
  return comments.filter((comment) => rootOf(byId, comment).anchor?.artifact_id === artifactId);
}

function commentThreads(comments: Comment[]): Thread[] {
  const byId = new Map(comments.map((comment) => [comment.id, comment]));
  const threads = new Map<string, { replies: Comment[]; root: Comment }>();
  for (const comment of comments) {
    const rootId = rootOf(byId, comment).id;
    const root = byId.get(rootId);
    if (root === undefined) {
      continue;
    }
    const entry = threads.get(rootId) ?? { replies: [], root };
    if (comment.id !== rootId) {
      entry.replies.push(comment);
    }
    threads.set(rootId, entry);
  }
  return [...threads.values()].map(({ replies, root }) => {
    replies.sort(
      (left, right) =>
        compareTimestamps(left.created_at, right.created_at) || left.id.localeCompare(right.id)
    );
    return {
      anchor: root.anchor,
      key: root.id,
      lastReplyAt: replies.at(-1)?.created_at,
      replies,
      resolved: root.resolved || (root.suggestion !== null && root.suggestion.accepted !== null),
      root: { comment: root, kind: "comment" },
    };
  });
}

/** The margin's comment threads, in the order the owner's list holds them, in the block the
 *  reader filtered the margin to. Issue-level (unanchored) comments belong to the Conversation
 *  tab; a standalone document has no Conversation, so its margin also lists document-level
 *  threads without a mark. */
export function marginThreads(
  comments: Comment[],
  ownerKind: MarginOwner["kind"] | undefined,
  artifactId: string | undefined,
  blockFilterId: string | undefined
): Thread[] {
  const visibleComments =
    ownerKind === "document" ? comments : anchoredThreadComments(comments, artifactId);
  return commentThreads(withoutAskThreadReplies(visibleComments)).filter((thread) =>
    isInBlock(thread.anchor, blockFilterId)
  );
}

/** Whether a thread sits with the resolved ones, which the margin folds away: where its card's
 *  reply holds a send of its own, where it was when that hold began (`placement`), else whether
 *  it is resolved. */
export function threadResolved(thread: Thread, placement: ReadonlyMap<string, boolean>): boolean {
  return placement.get(thread.key) ?? thread.resolved;
}

/** No thread's reply holds a send: the placement `threadResolved` reads before any hold begins,
 *  and the one the margin's cards are read by before the margin first draws its list. */
export const NO_HOLDS: ReadonlyMap<string, boolean> = new Map();

/** Whether a collapsed thread card draws its root's words (`ThreadCard`): every root but a
 *  suggestion on an anchor that says nothing beyond it, whose card draws the diff alone. */
export function drawsRootPreview(root: ThreadComment): boolean {
  return root.suggestion === null || root.anchor === null || root.body !== "Suggested replacement.";
}
