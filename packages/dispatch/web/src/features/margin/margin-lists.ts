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

/** The open asks the margin lists under Needs you: the owner's open ones in the Inbox's read and
 *  in its own list of asks on the document, the list's row standing for an ask both hold, in the
 *  block the reader filtered the margin to. */
export function needsYouAsks(
  inbox: readonly Ask[] | undefined,
  asks: readonly Ask[],
  owner: MarginOwner | undefined,
  blockFilterId: string | undefined
): Ask[] {
  const open = new Map<string, Ask>();
  for (const ask of inbox ?? []) {
    if (
      ask.state === "open" &&
      (owner?.kind === "issue"
        ? ask.issue_key === owner.key
        : owner?.kind === "document"
          ? ask.artifact_id === owner.artifactId
          : false)
    ) {
      open.set(ask.id, ask);
    }
  }
  for (const ask of asks) {
    if (ask.state === "open") {
      open.set(ask.id, ask);
    }
  }
  return [...open.values()].filter((ask) => isInBlock(ask.anchor, blockFilterId));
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
