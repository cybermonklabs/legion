import { useQueries } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { dispatchOrigins } from "../../api/origins";
import { issueCollaboratorsQuery } from "../../api/queries";
import type { Actor, CommentWithTrees, MessageWithTrees } from "../../api/types";
import {
  addressNames,
  type RegistryNames,
  useAgentRegistry,
  useNamesAnswered,
} from "../refs/agent-registry";
import { type TextParty, textParties } from "../refs/early-name-reads";
import { MarkdownBodyNames } from "../refs/MarkdownBody";
import { PostPreviewNames } from "../refs/PostBody";
import { postDeletion } from "../refs/post-marks";
import { useEarlyRoleRecords } from "../refs/reference-target";
import { isSessionActor } from "../refs/SessionName";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import type { Conversation, ConversationInput } from "./conversation-model";
import { FIRST_CARDS } from "./near-cards";

/** The addresses a card's deliveries are aimed at, as `addressNames` reads them. */
type Addresses = readonly (string | null | undefined)[];

/** The addresses a comment thread's card names its deliveries by: its root's mention deliveries,
 *  by their address. */
function commentTargets(root: CommentWithTrees): Addresses {
  return (root.deliveries ?? []).map((delivery) => delivery.target);
}

/** The addresses a message thread's card names its deliveries by: each post's target and the
 *  session of each of its attempts. */
function messageTargets(posts: readonly MessageWithTrees[]): Addresses {
  return posts.flatMap((post) => [
    post.target,
    ...(post.deliveries ?? []).map((delivery) =>
      delivery.session_id === "" ? undefined : `session:${delivery.session_id}`
    ),
  ]);
}

/** Delivery states the selected Conversation cards use, not targets in filtered-out cards: a
 *  comment's mention deliveries by their address, and a message's target and each attempt's
 *  session, as the mounted card names its recipient (`recipientOf`, `deliveryAttempts`). */
export function conversationTargets(items: readonly Conversation[]) {
  return addressNames(
    items.flatMap((item): Addresses => {
      if (item.kind === "handoff" || item.kind === "ask") return [];
      if (item.kind === "comment") return commentTargets(item.root);
      return messageTargets([item.root, ...item.replies]);
    })
  );
}

/** How a card's texts read raw HTML: as the text it shows, as a comment's collapsed preview
 *  (`MarkdownPreview`) and a message's body (`MarkdownBody`) both read it. */
const CARD_RAW_HTML = "text";

/** A post of a card whose text the card draws: a comment's root, in its collapsed preview, or a
 *  message of a thread. */
type CardPost = CommentWithTrees | MessageWithTrees;

/** What one post reads before its card is drawn, each part built once for the post's record: a
 *  read keeps a post's object while the post stays as it was, its text among it
 *  (`sameConversation`), so the record stands for the card's identity and its text, and the entry
 *  goes with the record. */
interface PostScope {
  /** The element that reads what the post's text cites, for a post of a first card. */
  reader?: ReactNode;
  /** The parties the post's text draws (`textParties`), with the origins they were read by, for a
   *  post of a card past the first ones, and for every post of the landed cards (`listedScope`). */
  parties?: { readonly origins: readonly string[]; readonly routes: readonly TextParty[] };
}

const postScopes = new WeakMap<CardPost, PostScope>();

function postScope(post: CardPost): PostScope {
  let scope = postScopes.get(post);
  if (scope === undefined) {
    scope = {};
    postScopes.set(post, scope);
  }
  return scope;
}

/** The reader of a first card's comment: what its collapsed preview reads as it mounts
 *  (`PostPreviewNames`). */
function commentReader(item: Extract<Conversation, { kind: "comment" }>): ReactNode {
  const scope = postScope(item.root);
  scope.reader ??= (
    <PostPreviewNames
      deleted={postDeletion(item.root)}
      key={item.id}
      markdown={item.root.body}
      source={textSourceOf("comment", item.root.id, item.root.issue_key)}
      tree={item.root.body_tree}
      wholeText
    />
  );
  return scope.reader;
}

/** The reader of a first card's message: what its body reads as it mounts (`MarkdownBodyNames`). */
function messageReader(post: MessageWithTrees): ReactNode {
  const scope = postScope(post);
  scope.reader ??= (
    <MarkdownBodyNames
      key={post.id}
      markdown={post.body}
      source={textSourceOf("message", post.id, post.issue_key)}
      taskComments={WHOLE_TEXT}
      tree={post.body_tree}
      wholeText
    />
  );
  return scope.reader;
}

/** The parties a post draws in its text (`textParties`), where its card's text is named by its
 *  parties: none for a deleted post, whose line names nobody. Read again only for a new record, or
 *  where the page's origins changed. */
function postParties(post: CardPost): readonly TextParty[] {
  const scope = postScope(post);
  const origins = dispatchOrigins();
  if (scope.parties?.origins !== origins) {
    scope.parties = {
      origins,
      routes:
        postDeletion(post) === null ? textParties(post.body, post.body_tree, CARD_RAW_HTML) : [],
    };
  }
  return scope.parties.routes;
}

/** What the Conversation's shown cards name and read before they are drawn
 *  (`conversationScope`, `listedScope`). */
export interface ConversationScope {
  /** Every session and role the cards draw that their early reads name: each byline's session,
   *  as its `AgentName` names it; the sessions and roles the cards' texts draw - each text past
   *  the first cards, and each text of the landed cards (`listedScope`); and the parties the
   *  cards' deliveries are aimed at (`conversationTargets`). */
  readonly names: RegistryNames;
  /** Each role those texts draw, which starts the issue's stored roles (`useEarlyRoleRecords`). */
  readonly roles: readonly Extract<TextParty, { kind: "role" }>[];
  /** For each post of the first cards (`FIRST_CARDS`), the element that reads what its text
   *  cites, the same element while the read holds the post's record. */
  readonly readers: readonly ReactNode[];
}

/** For each post of the first cards of `items` (`FIRST_CARDS`), the element that reads what its
 *  text cites as the card's own text reads it as it mounts: a comment's collapsed preview, and
 *  each message of a thread that stands; an ask's card and a handoff's read no text here. */
function firstCardReaders(items: readonly Conversation[]): readonly ReactNode[] {
  const readers: ReactNode[] = [];
  for (const item of items.slice(0, FIRST_CARDS)) {
    if (item.kind === "comment") {
      readers.push(commentReader(item));
    } else if (item.kind === "message" || item.kind === "targeted-message") {
      for (const post of [item.root, ...item.replies]) {
        if (postDeletion(post) === null) readers.push(messageReader(post));
      }
    }
  }
  return readers;
}

/** What a list of cards names (`ConversationScope`), without what its first cards read. */
type ScopeNames = Pick<ConversationScope, "names" | "roles">;

/** What collects the names of a list's cards, card by card, by the cards' own rules
 *  (`namesCollector`). */
interface NamesCollector {
  /** An ask's card, or a handoff's: its author's session, as its `AgentName` names it. */
  byline(actor: Actor): void;
  /** A comment thread's card, drawn collapsed: no byline; its root's text by its parties where
   *  `named`; and its deliveries. */
  comment(root: CommentWithTrees, named: boolean): void;
  /** A message thread's card: each post's author and deleter, each standing post's text by its
   *  parties where `named`, and the posts' deliveries. */
  message(posts: readonly MessageWithTrees[], named: boolean): void;
  /** What the cards collected name. */
  names(): ScopeNames;
}

/** A collector of the names of a list's cards (`NamesCollector`): the session of each byline
 *  they draw (a person names none), the parties of each text named by its parties
 *  (`textParties`), and, after those, the parties their deliveries are aimed at. */
function namesCollector(): NamesCollector {
  const sessions: string[] = [];
  const roles: Extract<TextParty, { kind: "role" }>[] = [];
  const targets: (string | null | undefined)[] = [];
  const byline = (actor: Actor) => {
    if (isSessionActor(actor)) sessions.push(actor.id);
  };
  const text = (post: CardPost) => {
    for (const party of postParties(post)) {
      if (party.kind === "agent-session") sessions.push(party.session);
      else roles.push(party);
    }
  };
  return {
    byline,
    comment(root, named) {
      if (named) text(root);
      targets.push(...commentTargets(root));
    },
    message(posts, named) {
      for (const post of posts) {
        byline(post.author);
        const deleted = postDeletion(post);
        if (deleted?.by != null) byline(deleted.by);
        if (deleted === null && named) text(post);
      }
      targets.push(...messageTargets(posts));
    },
    names() {
      const addressed = addressNames(targets);
      return {
        names: {
          roles: [...roles.map((party) => party.role), ...(addressed.roles ?? [])],
          sessions: [...sessions, ...(addressed.sessions ?? [])],
        },
        roles,
      };
    },
  };
}

/** The names of `cards` (`ConversationScope.names`, `.roles`): each card's bylines and the
 *  parties its deliveries are aimed at, and the parties the texts of the cards from `from` on draw
 *  (`textParties`); the texts before `from` are their readers'. */
function cardNames(cards: readonly Conversation[], from: number): ScopeNames {
  const names = namesCollector();
  for (const [index, item] of cards.entries()) {
    const named = index >= from;
    if (item.kind === "handoff") names.byline(item.handoff.author);
    else if (item.kind === "ask") names.byline(item.ask.author);
    else if (item.kind === "comment") names.comment(item.root, named);
    else names.message([item.root, ...item.replies], named);
  }
  return names.names();
}

/**
 * What the Conversation's cards `items`, as the tab lists them, read before each is drawn, by the
 * cards' own rules: the session of each byline a card draws - a handoff's author, an ask's, and
 * each message's and its deleter's, where a collapsed comment draws none - as `AgentName` names
 * it (a person names none), and the parties the cards' deliveries are aimed at.
 *
 * Of the texts, a first card's (`FIRST_CARDS`) is read as the card reads it as it mounts (its
 * `reader`): such a card never holds its reads, so its text reads every target it cites. A card
 * past them holds its reads until it comes near the screen (`HeldUntilNear`), so its text starts
 * no read here, for no target it cites: its parties alone are named (`textParties`), the sessions
 * and roles its links draw, by the rules its body draws them by, so the page's first states read
 * holds every name a drawn card shows.
 *
 * Each post's part is built once for its record and kept while the read holds the record
 * (`PostScope`): the tab lists its cards anew on every read that answers, and a reader handed the
 * very element it drew before is not drawn again.
 */
export function conversationScope(items: readonly Conversation[]): ConversationScope {
  return {
    ...cardNames(items, Math.min(FIRST_CARDS, items.length)),
    readers: firstCardReaders(items),
  };
}

/** What the cards of one set of the landing's lists name (`landedNames`), with every record those
 *  names are read from: each ask, handoff and root comment, and each post of a message thread. */
interface LandedNames extends ScopeNames {
  readonly records: ReadonlySet<object>;
}

/**
 * The names of every card the landing's lists `landed` hold, each text named by its parties, read
 * from the records themselves rather than from cards built and ordered from them
 * (`buildConversations`), which on the largest issue groups thousands of comments into threads
 * and orders a thousand cards by their activity. There is one card per ask, per handoff, per
 * message thread, and per root comment - one under no ask that answers no other comment, which is
 * each comment thread's root (`commentThreads`) and the one post its collapsed card draws. The
 * names are those `cardNames` reads off the same cards, in the lists' order rather than the
 * cards'.
 */
function landedNames({ asks, comments, handoffs, messages }: ConversationInput): LandedNames {
  const names = namesCollector();
  const records = new Set<object>();
  for (const ask of asks) {
    names.byline(ask.author);
    records.add(ask);
  }
  for (const comment of comments) {
    if (comment.ask_id !== null || comment.reply_to !== null) continue;
    names.comment(comment, true);
    records.add(comment);
  }
  for (const read of messages) {
    const posts = [read.message, ...(read.replies ?? [])];
    names.message(posts, true);
    for (const post of posts) records.add(post);
  }
  for (const handoff of handoffs) {
    names.byline(handoff.author);
    records.add(handoff);
  }
  return { ...names.names(), records };
}

/** Whether the names of `records` (`LandedNames`) name everything the card `item` names: each
 *  record it is named from is one of them. */
function namedFrom(item: Conversation, records: ReadonlySet<object>): boolean {
  switch (item.kind) {
    case "ask":
      return records.has(item.ask);
    case "handoff":
      return records.has(item.handoff);
    case "comment":
      return records.has(item.root);
    default:
      return records.has(item.root) && item.replies.every((reply) => records.has(reply));
  }
}

/** The names of one set of the landing's lists (`landedNames`), with the lists they were read
 *  from. */
interface KeptNames {
  readonly landed: ConversationInput;
  readonly named: LandedNames;
}

/** The names of each set of the landing's lists, by its comment list. */
const landedNamesKept = new WeakMap<readonly CommentWithTrees[], KeptNames>();

/** `landedNames`, read once for each set of the landing's lists: kept while the four lists are
 *  the same objects, so the tab and what reads its cards ahead of its code share one reading. */
function namesOfLanded(landed: ConversationInput): LandedNames {
  const kept = landedNamesKept.get(landed.comments);
  if (
    kept !== undefined &&
    kept.landed.asks === landed.asks &&
    kept.landed.handoffs === landed.handoffs &&
    kept.landed.messages === landed.messages
  ) {
    return kept.named;
  }
  const named = landedNames(landed);
  landedNamesKept.set(landed.comments, { landed, named });
  return named;
}

/**
 * The scope of the Conversation's cards as the tab and what reads its cards ahead of its code
 * (`ConversationTabReads`) both name it, by the one rule: the names of the cards the landing's
 * lists hold (`landed`, `useLandedLists`), each card's text named by its parties
 * (`textParties`), and the readers of the first cards of `drawn` - the cards the list draws, in
 * its order, or before it draws the first of the cards built from the landed lists.
 *
 * The landed cards are the cards the list will draw, so their names are named with the page's
 * first draw, in the same states read as every other name the page draws, whichever of the two
 * draws first. They are read from the lists' records once for each set of lists and kept while
 * the landing's data stands (`namesOfLanded`): the list draws the largest issue a page of threads
 * at a time, and each page it lands reads its first cards' readers and looks each drawn card's
 * records up, never naming the thousand cards again. A drawn card over another record than the
 * lists hold - one written or edited since the landing - is named after its own records. A first
 * card's text is named by its parties here and read by its reader too, which names the same
 * parties. Where the landing seeded no list, the scope is the cards drawn (`conversationScope`).
 */
export function listedScope(
  landed: ConversationInput | undefined,
  drawn: readonly Conversation[]
): ConversationScope {
  if (landed === undefined) return conversationScope(drawn);
  const named = namesOfLanded(landed);
  const readers = firstCardReaders(drawn);
  const unlisted = drawn.filter((item) => !namedFrom(item, named.records));
  if (unlisted.length === 0) return { names: named.names, readers, roles: named.roles };
  const more = cardNames(unlisted, 0);
  return {
    names: {
      roles: [...(named.names.roles ?? []), ...(more.names.roles ?? [])],
      sessions: [...(named.names.sessions ?? []), ...(more.names.sessions ?? [])],
    },
    readers,
    roles: [...named.roles, ...more.roles],
  };
}

/** The reads of the cards' `scope` (`conversationScope`, `listedScope`), before and after each
 *  card is drawn: its names, held in the page's set and read by the states read the page sends
 *  with its first draw; the issue's stored roles where a text the scope names names a role; and
 *  the first cards' text readers. `issueKey` is the issue the cards' records are on. */
export function ConversationScopeReads({
  issueKey,
  scope,
}: {
  readonly issueKey: string;
  readonly scope: ConversationScope;
}): ReactNode {
  useAgentRegistry(scope.names);
  useEarlyRoleRecords(scope.roles, issueKey);
  return scope.readers;
}

/**
 * Whether the reads that name what the shown cards `scope` draws have each answered once: the
 * states of its names (`useNamesAnswered`), and, where a far card's text names a role, the
 * issue's stored roles, which name a role no session holds (`useEarlyRoleRecords`). A read that
 * fails ends the wait as an answer does. It asks no read: `ConversationScopeReads` makes them.
 * Until it holds, the list draws no card past its first ones (`DrawnTurns`).
 */
export function useScopeAnswered(scope: ConversationScope, issueKey: string): boolean {
  const named = useNamesAnswered(scope.names);
  // The issue's stored roles where a far card's text names a role, observed and never read here.
  const storedRoles: readonly string[] = scope.roles.length === 0 ? [] : [issueKey];
  const rolesAnswered = useQueries({
    queries: storedRoles.map((key) => ({ ...issueCollaboratorsQuery(key), enabled: false })),
    combine: (results) =>
      results.every((result) => result.data !== undefined || result.errorUpdateCount > 0),
  });
  return named && rolesAnswered;
}
