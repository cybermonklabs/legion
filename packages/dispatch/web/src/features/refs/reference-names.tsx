import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useId,
  useLayoutEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
} from "react";

import type { Actor, DisplayTree, ReferenceTarget } from "../../api/types";
import { type AgentText, actorLabelText } from "./AgentName";
import { routeItem } from "./block-reference";
import { type ReferenceNaming, useMarkdownHeadline } from "./markdown-engine";
import { deletedLineText, editedName, type PostDeletion } from "./post-marks";
import { type DispatchReferenceRoute, parseNodeReference } from "./routes";
import { referenceTargetKind } from "./target-id";
import { firstWordedBlock } from "./tree-fragment";

/**
 * The names a page has already read for the references it draws, shared with every surface the
 * shell mounts beside it.
 *
 * A link to a block shows the block's own words, and reading them one link at a time is one
 * `GET /api/v1/references` per pointer - the read `GET /api/v1/reference-targets` makes once for
 * them all (its declaration in `packages/envoy/internal/dispatch/api`). A page that has
 * made that batched read publishes what it read here, and every surface under the shell names a
 * reference from it instead of asking for it again: the plain-text projection before it mounts a
 * read of its own (`plain-text.tsx`), and the new issue page's rows. A page that publishes
 * nothing leaves every surface exactly as it was, reading its own targets.
 *
 * A page publishes how each target is named - the reading its name is projected from - and the
 * store projects each one once, by the one reader every surface reads a stored text with
 * (`useMarkdownHeadline`), so no page writes a target's words by a reader of its own. A name is a
 * title drawn over one record: the references inside it read as their short forms, as a link's
 * title reads them (`ReferenceNaming.readsNone`), since a name inside a name resolves nothing.
 * The store holds each name as a link to the target reads it (R8, `RefLink`): a post - a comment,
 * an ask, a part of an ask, a message, or a block of a comment or a message - by its citation
 * (`postCitation`), a block of a document by its first characters and an ellipsis, cut where the
 * link cuts it (`linkTitleMax`), and any other target by its whole title. A chip names a block by
 * its first block that holds words instead, and a whole document by the page's word for it
 * (`ReferenceNameReading.chipWord`), which the store projects beside its name
 * (`KnownReferences.lines`), and a chip cuts what it draws to its own room where it draws it.
 *
 * The store sits above the router, beside the margin's slot (`issue-page/margin-slot.tsx`),
 * because the margin is mounted beside the router and its cards draw the same references as the
 * page's own column: a context inside the page would not reach them. A page publishes in the
 * layout phase of the commit that draws what it read, so the page hands its own subtree the same
 * value in the render that draws it as well (`PublishedReferenceNames`).
 *
 * More than one surface can publish at once: the page's own column and a sheet that draws the
 * outline beside it each read the tree and publish what they read. The store keeps one value per
 * publisher and hands readers the union of every value still published (`merged`), so a surface
 * that unmounts takes only its own value with it, and every surface keeps the names the surfaces
 * still mounted read. Each part readers are handed changes only where what it holds does, so a
 * publisher that publishes the same references again, in sets made anew, draws no surface
 * again.
 */

/** How much of a target's own text titles it where a title is cut from that text: a block of a
 *  document's name, and the title a card or a peek gives an ask, a comment or a message
 *  (`reference-target.ts`'s `useReferenceTarget`). Long enough to recognise, short enough for a
 *  link inside a sentence. */
const TITLE_HEADLINE_MAX = 60;

/** How many characters a title of the target `route` names holds where it is cut from the
 *  target's own text: an ask's, a comment's, a message's or a block's, in the first
 *  `TITLE_HEADLINE_MAX` of it and an ellipsis, as `useMarkdownHeadline` cuts a headline; any
 *  other target - an issue, a document, a component, a party - by its whole title. A link names a
 *  block of a document by such a title, and the store cuts the name it publishes for one by this
 *  too (`NameProjection`), so a name reads as a link to its target reads it (R8). A post's name is
 *  its citation (`postCitation`), which no cut takes: what is cut by this for a post is the title
 *  of its card and its peek. */
export function linkTitleMax(route: DispatchReferenceRoute | undefined): number {
  switch (route === undefined ? undefined : referenceTargetKind(route)) {
    case "ask":
    case "block":
    case "comment":
    case "message":
      return TITLE_HEADLINE_MAX;
    default:
      return Number.POSITIVE_INFINITY;
  }
}

/** The type of a part of an ask (`AskParts`, `packages/envoy/internal/dispatch/refs/ask_blocks.go`):
 *  its question, one of its options, or its answer. A part's address does not say it: the batched
 *  read answers it (`ReferenceTarget.ask_part`), and a surface that reads its own target reads it
 *  off the ask (`reference-target.ts`'s `askPartType`). */
export type AskPartType = NonNullable<ReferenceTarget["ask_part"]>;

/** What a read answered of the post a reference cites, beside the address it is cited by (R2 of
 *  dispatch://INFRA-6289): who made it, the type of the part of an ask it is, and the name of
 *  the project document an item of one is on. Each is absent until read, and where the read
 *  names none: an older server's answer names none of them. */
export interface CitedPost {
  /** The post's maker: a comment's or a message's author, an ask's asker, a part of an ask's
   *  maker - the answerer for its answer, the asker for its question and each option - and the
   *  maker of a block of a comment or a message, which is the post's author. */
  readonly author?: Actor;
  /** The type of the part of an ask the reference cites; absent for every other post. */
  readonly askPart?: AskPartType;
  /** The name of the project document the cited ask or comment is on, a part or a block of one
   *  included (`document.md`); absent for an item of an issue. */
  readonly documentName?: string;
}

/** The words a citation names a post's kind and its author by (spec R2 of dispatch://INFRA-6289),
 *  by the kind of post: a whole ask, its question part and each option part are a "question",
 *  since an option is a part of the question as it was asked, and its answer part an "answer".
 *  One list, so every surface says them alike. */
const CITATION_WORDS = Object.freeze({
  answer: "answer",
  ask: "question",
  by: "by",
  comment: "comment",
  comment_block: "block of a comment",
  message: "message",
  message_block: "block of a message",
} as const);

/** What a citation says beside its address, each read by the surface that draws it
 *  (`postCitation`). */
interface CitationFacts {
  /** The author's name as the surface names the actor (`AgentText.author`), or undefined while
   *  the post's maker is unread, or where its read names none. */
  readonly author?: string | undefined;
  /** The type of the cited part of an ask; while it is unread, the part is a "question". */
  readonly askPart?: AskPartType | undefined;
  /** The deleted line's words (`deletedLineText`) where the cited comment or message is deleted. */
  readonly deletedLine?: string | undefined;
  /** The project document's name, which stands in place of an issue's key for an item of one;
   *  while it is unread, the project's key stands there. */
  readonly documentName?: string | undefined;
  /** Whether the post's author edited it, which a citation marks ` · edited` (`editedName`). */
  readonly edited?: boolean | undefined;
}

/** The word a citation names the post `route` cites by, the type of the part of an ask it names
 *  where `askPart` says it; undefined for a route that cites no post: an issue, a document, a
 *  block of a document, a component and a party. A route names a post where it names an ask, a
 *  comment or a message (`routeItem`), itself or through a block of it. */
function citedKind(
  route: DispatchReferenceRoute,
  askPart: AskPartType | undefined
): string | undefined {
  const item = routeItem(route);
  if (item === undefined) return undefined;
  if (referenceTargetKind(route) !== "block") return CITATION_WORDS[item.kind];
  switch (item.kind) {
    case "ask":
      return askPart === "answer" ? CITATION_WORDS.answer : CITATION_WORDS.ask;
    case "comment":
      return CITATION_WORDS.comment_block;
    case "message":
      return CITATION_WORDS.message_block;
  }
}

/** Whether `route` cites a post, which a reference standing as its own address reads as a
 *  citation of (`postCitation`): a comment, an ask, a part of an ask, a message, or a block of a
 *  comment or a message, an issue's or a project document's. */
export function citesPost(route: DispatchReferenceRoute | undefined): boolean {
  return route !== undefined && citedKind(route, undefined) !== undefined;
}

/**
 * The one rule a reference to a post is named by where it stands as its own address (R2 of
 * dispatch://INFRA-6289): a citation, `<KEY> · <kind> by <author>`, as `BET-83 · comment by
 * Legion controller · INFRA`, never the post's own first characters, which read as a cut quote.
 * Every surface names one by it: a link (`RefLink`, through `reference-target.ts`'s
 * `useReferenceLabel`), the document editor's titles, a plain line, and the names a page
 * publishes from its batched read (`NameProjection`, and the issue page's rows by
 * `citedPostName`). The post's opening words are its peek's (`RefPreview`).
 *
 * - `<KEY>` is the issue key the address holds; for an item of a project document, the
 *   document's name (`documentName`), and the project's key while that is unread.
 * - `<kind>` is `CITATION_WORDS`': "comment", "message", "question" for an ask, "question" for
 *   its question or an option part and "answer" for its answer part (`askPart`), and "block of a
 *   comment" or "block of a message".
 * - ` by <author>` follows where the author is read (`author`), so a target that loads, or whose
 *   read failed for any reason but that it does not exist, reads `<KEY> · <kind>`.
 * - An edited post's citation ends ` · edited` (`editedName`), and a deleted one's ` · ` and the
 *   deleted line (`deletedLine`), which a surface draws in the deleted line's italic, the
 *   citation with it.
 *
 * Undefined for a route that cites no post (`citesPost`): every other kind reads by its own rule.
 */
function postCitation(route: DispatchReferenceRoute, facts: CitationFacts): string | undefined {
  const kind = citedKind(route, facts.askPart);
  if (kind === undefined) return undefined;
  const owner =
    route.kind === "document"
      ? facts.documentName === undefined || facts.documentName === ""
        ? route.project
        : facts.documentName
      : "key" in route
        ? route.key
        : undefined;
  if (owner === undefined) return undefined;
  const author = facts.author?.trim() ?? "";
  const citation = `${owner} · ${kind}${author === "" ? "" : ` ${CITATION_WORDS.by} ${author}`}`;
  return facts.deletedLine === undefined
    ? editedName(citation, facts.edited === true)
    : `${citation} · ${facts.deletedLine}`;
}

/** `postCitation` of a post a read answered `cited` for, its author and the actor of its delete
 *  (`deleted`) named by `text`: a surface's own rule for an author (`AgentText.author`), or the
 *  store's, which reads no agent registry (`NAMES_TEXT`). */
export function citedPostName(
  route: DispatchReferenceRoute,
  cited: CitedPost | undefined,
  text: Pick<AgentText, "author" | "label">,
  { deleted, edited = false }: { deleted?: PostDeletion | null; edited?: boolean } = {}
): string | undefined {
  return postCitation(route, {
    askPart: cited?.askPart,
    author: cited?.author === undefined ? undefined : text.author(cited.author),
    deletedLine:
      deleted === undefined || deleted === null ? undefined : deletedLineText(deleted, text),
    documentName: cited?.documentName,
    edited,
  });
}

/** How the store names an actor in the names it publishes: as `AgentName` names one before the
 *  agent registry answers (`actorLabelText`), as it names a deleted post's actor, since the store
 *  sits above every page and reads no registry. The issue page's rows name a post's author and
 *  the actor of its delete by the page's own rule instead (`issue-page/row-references.ts`'s
 *  `rowReferenceNames`), from the facts the store hands on beside each name
 *  (`KnownReferences.cited`). */
const NAMES_TEXT: Pick<AgentText, "author" | "label"> = {
  author: (actor) => (actor === undefined ? "" : actorLabelText(actor)),
  label: actorLabelText,
};

/** How a page names one target it read, which the store projects into the name readers see: the
 *  reading of the name's words - a block's own, or a title's as one text run, which nothing
 *  parses - with the page's own word for the target, which names it where those words project
 *  to none (`fallback`); or words that are no writer's text - the page's own word for a target -
 *  drawn as they stand. A whole document's reading carries the page's word for it as well
 *  (`chipWord`), which a chip draws in place of the name, since a chip never draws a document's
 *  name (decision 39). A post - a comment, an ask, a part of an ask, a message, or a block of a
 *  comment or a message (`citesPost`) - is named by its citation whatever its words
 *  (`postCitation`), and its reading carries what the read answered of it for that (`cited`):
 *  its words stay the reading a chip names a block of one by (`chipLineReading`). */
export type ReferenceNameReading = (
  | { readonly tree: DisplayTree; readonly fallback?: string }
  | { readonly words: string }
) & { readonly chipWord?: string; readonly cited?: CitedPost };

/** What a page publishes from its one batched read, as one value per publisher, so its parts
 *  always come from one read and change together. */
export interface PublishedReferences {
  /** The references the read answered ambiguous: each writes short an id two or more targets
   *  carry, so it names none of them, and a surface draws it as its author wrote it. */
  readonly ambiguous: ReadonlySet<string>;
  /** Every reference the page asks the read for, answered or not yet: a surface waits on the
   *  page's answer for one of these rather than reading it itself. */
  readonly asked: ReadonlySet<string>;
  /** The references among `readings` whose comment or message its author deleted, by the
   *  delete (`useKnownDeletedReferences`). The page names each by its deleted line, which holds
   *  the actor as no registry knows it (`actorLabelText`); the issue page's rows draw the line
   *  from the delete instead, the actor named as the page names an author (`RowText.tsx`). */
  readonly deleted: ReadonlyMap<string, PostDeletion>;
  /** The references among `readings` whose post its author edited, a comment, a message or a
   *  block of either (`useKnownEditedReferences`). A surface that draws such a reference's name
   *  cuts the name to its own length and then marks it ` · edited`, so no cut takes the mark. */
  readonly edited: ReadonlySet<string>;
  /** The references the read answered that nothing answers to now, or that the reader may not
   *  see: a surface draws each as its author wrote it and reads it no more (R8). */
  readonly gone: ReadonlySet<string>;
  /** How the read names each target that has a name, by its reference. */
  readonly readings: ReadonlyMap<string, ReferenceNameReading>;
  /** The references the read answered with no words to name them by - another issue's block it
   *  sent no reading of - which is no answer that the target has no name: a surface reads each
   *  one itself, as a link to it does (`RefLink`, R8). */
  readonly unnamed: ReadonlySet<string>;
}

/** What readers see: the published references, the name each reading projected to, and for a
 *  block and a whole document the line a chip names it by. A reference whose reading has not
 *  projected yet - the reader's engine has not answered - has no name yet, and one whose reading
 *  projected to no words is among `unnamed`. */
export interface KnownReferences {
  readonly ambiguous: ReadonlySet<string>;
  readonly asked: ReadonlySet<string>;
  /** What the read answered of each post among the names, by its reference
   *  (`ReferenceNameReading.cited`): a surface that names a post's author by a rule of its own
   *  names it from these, as the issue page's rows do (`issue-page/row-references.ts`'s
   *  `rowReferenceNames`), where the name the store projected names the author as no registry
   *  knows them (`NAMES_TEXT`). */
  readonly cited: ReadonlyMap<string, CitedPost>;
  readonly deleted: ReadonlyMap<string, PostDeletion>;
  readonly edited: ReadonlySet<string>;
  readonly gone: ReadonlySet<string>;
  /** The line a chip names a target by where it names it otherwise than a link does, by its
   *  reference (`chipLineReading`): a block by the first block of its words that holds any,
   *  whole, and a whole document by the page's word for it (`ReferenceNameReading.chipWord`).
   *  A chip cuts it to its room where it draws it: one drawn in place in a node's words
   *  (`issue-page/row-references.ts`), a tie's naming a block (`issue-page/NodeRow.tsx`'s
   *  `Chip`), the Plan chart's needs and serves (`issue-page/plan-filter/PlanFilterBody.tsx`'s
   *  `chipLine`), and a check's "Also under" line in the Verification view
   *  (`issue-page/verification-filter/VerificationFilterBody.tsx`'s `AlsoUnder`). None for any
   *  other target. */
  readonly lines: ReadonlyMap<string, string>;
  readonly names: ReadonlyMap<string, string>;
  readonly unnamed: ReadonlySet<string>;
}

/** No reference at all: what a page that published nothing has read. */
const NO_REFERENCES: ReadonlySet<string> = new Set();
const NO_READINGS: ReadonlyMap<string, ReferenceNameReading> = new Map();
const NO_NAMES: ReadonlyMap<string, string> = new Map();
const NO_DELETED: ReadonlyMap<string, PostDeletion> = new Map();
const NO_CITED: ReadonlyMap<string, CitedPost> = new Map();

/** What the store holds while no page publishes, and what a surface that publishes nothing hands
 *  what it draws: no reference at all. */
export const NOTHING_PUBLISHED: PublishedReferences = {
  ambiguous: NO_REFERENCES,
  asked: NO_REFERENCES,
  deleted: NO_DELETED,
  edited: NO_REFERENCES,
  gone: NO_REFERENCES,
  readings: NO_READINGS,
  unnamed: NO_REFERENCES,
};

/** What a reader sees while no page publishes, and outside the provider. */
const NOTHING_KNOWN: KnownReferences = {
  ambiguous: NO_REFERENCES,
  asked: NO_REFERENCES,
  cited: NO_CITED,
  deleted: NO_DELETED,
  edited: NO_REFERENCES,
  gone: NO_REFERENCES,
  lines: NO_NAMES,
  names: NO_NAMES,
  unnamed: NO_REFERENCES,
};

/** One publisher's change, handed to the store: what it publishes now, under its own key
 *  (`useId`), or `undefined` as it leaves. */
interface Publication {
  readonly published: PublishedReferences | undefined;
  readonly publisher: string;
}

/** What the store holds: every value still published, by its publisher's key, in the order the
 *  publishers last published, the one value merged from them (`merged`), and what the read
 *  answered of each post among its readings (`citedOf`). */
interface Store {
  readonly cited: ReadonlyMap<string, CitedPost>;
  readonly publications: ReadonlyMap<string, PublishedReferences>;
  readonly value: PublishedReferences;
}

/** No publisher at all: what the store holds before any page publishes and after the last one
 *  leaves. */
const NO_PUBLICATIONS: Store = {
  cited: NO_CITED,
  publications: new Map(),
  value: NOTHING_PUBLISHED,
};

const ReferenceNamesContext = createContext<KnownReferences>(NOTHING_KNOWN);

/** Where a page publishes what it read, and withdraws it again. A page outside the provider
 *  publishes to nobody. */
const ReferenceNamesRegistry = createContext<(publication: Publication) => void>(() => {});

/** Whether `held` holds every reference of `references`: the one test by which the store hands a
 *  reader the set it already holds while what that set holds stays the same (`including`,
 *  `union`). */
function holdsEvery(held: ReadonlySet<string>, references: ReadonlySet<string>): boolean {
  for (const reference of references) {
    if (!held.has(reference)) return false;
  }
  return true;
}

/** `held` where it already holds every reference of `added`, so no copy is made, and the union
 *  of the two otherwise. */
function including(held: ReadonlySet<string>, added: ReadonlySet<string>): ReadonlySet<string> {
  if (holdsEvery(held, added)) return held;
  return held.size === 0 ? added : new Set([...held, ...added]);
}

/** The union of one part of every value still published, `kept` where it holds the same
 *  references, so a reader is handed the set it already holds: a publisher's own set where it
 *  alone holds any, so no copy is made, and a union of them all where two do. */
function union(parts: readonly ReadonlySet<string>[], kept: ReadonlySet<string>) {
  const held = parts.filter((part) => part.size > 0);
  const joined =
    held.length > 1 ? new Set(held.flatMap((part) => [...part])) : (held[0] ?? NO_REFERENCES);
  return joined.size === kept.size && holdsEvery(kept, joined) ? kept : joined;
}

/** The readings of every value still published, `kept` where it holds the same readings. Where
 *  two publishers name one reference, the one that published last stands: a publisher publishes
 *  again each time its read answers anew, so the last to publish holds the newest answer. */
function readingsOf(
  published: readonly PublishedReferences[],
  kept: ReadonlyMap<string, ReferenceNameReading>
): ReadonlyMap<string, ReferenceNameReading> {
  const held = published.map((value) => value.readings).filter((map) => map.size > 0);
  const joined =
    held.length > 1 ? new Map(held.flatMap((map) => [...map])) : (held[0] ?? NO_READINGS);
  const same =
    joined === kept ||
    (joined.size === kept.size &&
      [...joined].every(([reference, reading]) => kept.get(reference) === reading));
  return same ? kept : joined;
}

/** The edited references of every value still published, `kept` where it holds the same
 *  references. Whether a named reference is edited, and whether it is deleted
 *  (`deletedOfLast`), is the answer of the last publisher to name it, so a name and its marks
 *  always come from one read: a newer answer that names a post by its deleted line is never
 *  marked by an older one that read it edited. */
function editedOfLast(
  published: readonly PublishedReferences[],
  kept: ReadonlySet<string>
): ReadonlySet<string> {
  const named = published.filter((value) => value.readings.size > 0);
  let edited: ReadonlySet<string> = named[0]?.edited ?? NO_REFERENCES;
  if (named.length > 1) {
    const marked = new Set<string>();
    for (const value of named) {
      for (const reference of value.readings.keys()) {
        if (value.edited.has(reference)) marked.add(reference);
        else marked.delete(reference);
      }
    }
    edited = marked;
  }
  return edited.size === kept.size && holdsEvery(kept, edited) ? kept : edited;
}

/** The deleted references of every value still published, each with its delete as the last
 *  publisher to name it answers it (`editedOfLast`), `kept` where it holds the same deletes. */
function deletedOfLast(
  published: readonly PublishedReferences[],
  kept: ReadonlyMap<string, PostDeletion>
): ReadonlyMap<string, PostDeletion> {
  const named = published.filter((value) => value.readings.size > 0);
  let deleted: ReadonlyMap<string, PostDeletion> = named[0]?.deleted ?? NO_DELETED;
  if (named.length > 1) {
    const marked = new Map<string, PostDeletion>();
    for (const value of named) {
      for (const reference of value.readings.keys()) {
        const deletion = value.deleted.get(reference);
        if (deletion === undefined) marked.delete(reference);
        else marked.set(reference, deletion);
      }
    }
    deleted = marked;
  }
  const same =
    deleted === kept ||
    (deleted.size === kept.size &&
      [...deleted].every(([reference, deletion]) => kept.get(reference) === deletion));
  return same ? kept : deleted;
}

/** Whether `a` and `b` are one author, by kind, id and the title the write carries, which is how
 *  a citation reads an author that no registry lists (`citedPostName`): a post's author never
 *  changes, so a publication read anew holds an equal one. */
function sameAuthor(a: Actor | undefined, b: Actor | undefined): boolean {
  return (
    a === b ||
    (a !== undefined &&
      b !== undefined &&
      a.kind === b.kind &&
      a.id === b.id &&
      a.origin?.session_title === b.origin?.session_title)
  );
}

/** What the read answered of each post among `readings` (`ReferenceNameReading.cited`), `kept`
 *  where it holds the same facts of the same posts, compared by value: a publisher publishes
 *  again each time its read answers anew, its readings made anew, so a surface that names a post
 *  from these (`KnownReferences.cited`) draws again only where a fact of one changed. */
function citedOf(
  readings: ReadonlyMap<string, ReferenceNameReading>,
  kept: ReadonlyMap<string, CitedPost>
): ReadonlyMap<string, CitedPost> {
  const posts = new Map<string, CitedPost>();
  for (const [reference, reading] of readings) {
    if (reading.cited !== undefined) posts.set(reference, reading.cited);
  }
  const same =
    posts.size === kept.size &&
    [...posts].every(([reference, post]) => {
      const held = kept.get(reference);
      return (
        held !== undefined &&
        held.askPart === post.askPart &&
        held.documentName === post.documentName &&
        sameAuthor(held.author, post.author)
      );
    });
  return same ? kept : posts.size === 0 ? NO_CITED : posts;
}

/** Every value still published as the one value readers see, each part the one `previous`
 *  holds where it holds the same, so a part readers are handed changes only where what it holds
 *  does (`ReferenceNamesProvider`). */
function merged(
  publications: ReadonlyMap<string, PublishedReferences>,
  previous: PublishedReferences
): PublishedReferences {
  if (publications.size === 0) return NOTHING_PUBLISHED;
  const published = [...publications.values()];
  return {
    ambiguous: union(
      published.map((value) => value.ambiguous),
      previous.ambiguous
    ),
    asked: union(
      published.map((value) => value.asked),
      previous.asked
    ),
    deleted: deletedOfLast(published, previous.deleted),
    edited: editedOfLast(published, previous.edited),
    gone: union(
      published.map((value) => value.gone),
      previous.gone
    ),
    readings: readingsOf(published, previous.readings),
    unnamed: union(
      published.map((value) => value.unnamed),
      previous.unnamed
    ),
  };
}

/** The store after one publisher's change. A publisher's value is removed before it is set
 *  again, so one that publishes again moves to the end of the order `merged` reads them by; one
 *  that leaves takes its own value with it and no other. */
function withPublication(store: Store, { published, publisher }: Publication): Store {
  if (published === undefined && !store.publications.has(publisher)) return store;
  const publications = new Map(store.publications);
  publications.delete(publisher);
  if (published !== undefined) publications.set(publisher, published);
  const value = merged(publications, store.value);
  // The posts are read again only where the readings are new.
  const cited =
    value.readings === store.value.readings ? store.cited : citedOf(value.readings, store.cited);
  return { cited, publications, value };
}

/** How a name is read: a title drawn over one record, inside which a reference reads as its
 *  short form and nothing is read (`ReferenceNaming.readsNone`). */
const NAME_NAMING: ReferenceNaming = { names: new Map(), readsNone: true };

/**
 * The name `reading` projects to, by the one reader every surface reads a stored text with
 * (`useMarkdownHeadline`), as a title over one record, so a name inside it resolves nothing
 * (`NAME_NAMING`), and cut to `max` characters: a published name, and a chip's line beside it
 * (`chipLineReading`). Words that are no writer's text are the name as they stand. `undefined`
 * for no reading and until the engine has answered, and `""` for a reading that projects to no
 * words and names no `fallback`.
 */
function useReadingName(
  reading: ReferenceNameReading | undefined,
  max: number
): string | undefined {
  const headline = useMarkdownHeadline(
    reading !== undefined && "tree" in reading ? reading.tree : undefined,
    max,
    undefined,
    NAME_NAMING
  );
  if (reading === undefined) return undefined;
  if ("words" in reading) return reading.words;
  return headline === undefined ? undefined : headline.text || (reading.fallback ?? "");
}

/**
 * Whether a chip names the target `route` by a block's line (issue page decisions 66 and 88):
 * `route` names a block, and the reading the page published for it is the block's whole text,
 * whose first block that holds words the store projects beside its name (`chipLineReading`,
 * `KnownReferences.lines`). A tie's chip (`issue-page/NodeRow.tsx`'s `Chip`) waits on that line
 * where this holds, and reads its address otherwise.
 */
export function namesBlockByLine(
  route: DispatchReferenceRoute | undefined,
  reading: ReferenceNameReading | undefined
): boolean {
  return (
    route !== undefined &&
    referenceTargetKind(route) === "block" &&
    reading !== undefined &&
    "tree" in reading
  );
}

/**
 * The reading a chip names a target by where it names it otherwise than a link does, from the
 * reading the page published for it (`reading`): a whole document by the page's word for it
 * (`ReferenceNameReading.chipWord`); and a block (`namesBlockByLine`), whose reading is its whole
 * text, by its first block that holds any words (`firstWordedBlock`), so a decision is named by
 * its own heading, with the page's word for the block's kind (`fallback`). The page publishes a
 * block's whole text only where a block of it holds words (`issue-page/tree-drafts.ts`'s
 * `treeContext`). A link to the target, and so a plain line, names it by the name instead.
 * Undefined for every target a chip names by that name.
 */
function chipLineReading(
  reference: string,
  reading: ReferenceNameReading
): ReferenceNameReading | undefined {
  if (reading.chipWord !== undefined) return { words: reading.chipWord };
  if (!("tree" in reading) || !namesBlockByLine(parseNodeReference(reference), reading)) {
    return undefined;
  }
  const tree = firstWordedBlock(reading.tree) ?? reading.tree;
  return reading.fallback === undefined ? { tree } : { fallback: reading.fallback, tree };
}

/** What one target's projection reported: its name, `""` for a reading that projected to no
 *  words, and for a block or a whole document the line a chip names it by (`chipLineReading`),
 *  each `undefined` while its projection has not answered or where the reader's schema refuses
 *  its reading. */
interface Named {
  readonly line: string | undefined;
  readonly name: string | undefined;
}

/** How one projection tells the store what its reading projected to, and `undefined` while
 *  nothing of it has answered and as it leaves. */
type NameReport = (reference: string, named: Named | undefined) => void;

/** One target's name, projected from the reading the page published for it as a link to the
 *  target reads it: a post by its citation (`postCitation`), its author and the actor of its
 *  delete (`deletion`) named as the store names an actor (`NAMES_TEXT`), with no mark of an edit,
 *  which a surface adds after any cut of its own (`KnownReferences.edited`); and any other target
 *  by the whole of its reading, cut as the link cuts its title (`linkTitleMax`). For a block or a
 *  whole document, the line a chip names it by beside it (`chipLineReading`). It draws nothing. */
function NameProjection({
  deletion,
  onName,
  reading,
  reference,
}: {
  deletion: PostDeletion | undefined;
  onName: NameReport;
  reading: ReferenceNameReading;
  reference: string;
}): ReactNode {
  const route = useMemo(() => parseNodeReference(reference), [reference]);
  const isPost = citesPost(route);
  const projected = useReadingName(isPost ? undefined : reading, linkTitleMax(route));
  const name =
    route !== undefined && isPost
      ? citedPostName(route, reading.cited, NAMES_TEXT, { deleted: deletion })
      : projected;
  const lineReading = useMemo(() => chipLineReading(reference, reading), [reading, reference]);
  const line = useReadingName(lineReading, Number.POSITIVE_INFINITY);
  // In the layout phase, so a name lands in the commit its projection answered in, before the
  // page is painted with the reference still unnamed.
  useLayoutEffect(() => {
    onName(reference, name === undefined && line === undefined ? undefined : { line, name });
  }, [line, name, onName, reference]);
  useLayoutEffect(() => () => onName(reference, undefined), [onName, reference]);
  return null;
}

/** The names the projections reported, the references whose reading projected to no words, and
 *  the line a chip names each block and each whole document by. */
interface Projected {
  readonly blank: ReadonlySet<string>;
  readonly lines: ReadonlyMap<string, string>;
  readonly names: ReadonlyMap<string, string>;
}

export function ReferenceNamesProvider({ children }: { children: ReactNode }): ReactNode {
  const [{ cited, value }, publish] = useReducer(withPublication, NO_PUBLICATIONS);
  // Every projected name, kept in place as each projection reports, and handed to readers as
  // one map per change (`version`): a page's projections report in one commit, and a map copied
  // for each report would be copied once per target.
  const reported = useRef(new Map<string, Named>());
  const [version, setVersion] = useState(0);
  const onName = useCallback<NameReport>((reference, named) => {
    const all = reported.current;
    const now = all.get(reference);
    if (now?.name === named?.name && now?.line === named?.line) return;
    if (named === undefined) all.delete(reference);
    else all.set(reference, named);
    setVersion((count) => count + 1);
  }, []);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `version` counts each change of the map the ref holds.
  const projected = useMemo<Projected>(() => {
    const names = new Map<string, string>();
    const lines = new Map<string, string>();
    const blank = new Set<string>();
    for (const [reference, { line, name }] of reported.current) {
      if (name === "") blank.add(reference);
      else if (name !== undefined) names.set(reference, name);
      if (line !== undefined && line !== "") lines.set(reference, line);
    }
    return {
      blank: blank.size === 0 ? NO_REFERENCES : blank,
      lines: lines.size === 0 ? NO_NAMES : lines,
      names: names.size === 0 ? NO_NAMES : names,
    };
  }, [version]);
  const { ambiguous, asked, deleted, edited, gone, readings, unnamed } = value;
  const known = useMemo<KnownReferences>(
    () => ({
      ambiguous,
      asked,
      cited,
      deleted,
      edited,
      gone,
      lines: projected.lines,
      names: projected.names,
      unnamed: including(unnamed, projected.blank),
    }),
    [ambiguous, asked, cited, deleted, edited, gone, projected, unnamed]
  );
  // Drawn again only where the readings, or the deletes a post's citation ends on, do, so a
  // publisher that publishes the same readings again projects none of them again.
  const projections = useMemo(
    () =>
      [...readings].map(([reference, reading]) => (
        <NameProjection
          deletion={deleted.get(reference)}
          key={reference}
          onName={onName}
          reading={reading}
          reference={reference}
        />
      )),
    [deleted, onName, readings]
  );
  return (
    <ReferenceNamesRegistry.Provider value={publish}>
      <ReferenceNamesContext.Provider value={known}>
        {children}
        {projections}
      </ReferenceNamesContext.Provider>
    </ReferenceNamesRegistry.Provider>
  );
}

/**
 * Publishes `published` for as long as the calling page is mounted, and withdraws it again when
 * the page leaves, leaving every other publisher's value as it was. It must be stable across
 * renders (`useMemo`): the store holds it in state, so a fresh value every render would register
 * on every commit. `undefined` publishes nothing. It publishes in the layout phase of the commit
 * that draws what the page read, so a surface beside the page drawn in that commit is named in
 * the commit after, before the page is painted; the page's own subtree reads the value in the
 * commit that draws it (`PublishedReferenceNames`).
 */
export function usePublishReferenceNames(published: PublishedReferences | undefined): void {
  const register = useContext(ReferenceNamesRegistry);
  // The key this publisher's value is held under, the same for as long as it is mounted, so its
  // cleanup withdraws its own value and no other.
  const publisher = useId();
  // A new value takes the place of the one before it, and the store keeps every part of it that
  // holds what it held (`merged`); a value withdrawn first would leave the store empty between
  // the two, and every part of the next would be new to it.
  useLayoutEffect(() => {
    register({ published, publisher });
  }, [published, publisher, register]);
  useLayoutEffect(() => () => register({ published: undefined, publisher }), [publisher, register]);
}

/**
 * Hands the subtree of a page that publishes `published` (`usePublishReferenceNames`) the page's
 * own value in the very render that draws it, over what the store holds: the store takes the
 * value in the layout phase of that commit, and a surface the subtree draws in it would read a
 * reference the page is asking for before the page's answer reached it. So a row drawn with the
 * page's read waits on that read for every reference the page asks it for, from its first
 * render, and mounts no read of its own for one (`plain-text.tsx`). A name is the store's alone,
 * since only its projection names one, and so are its marks (`edited`, `deleted`), which come from
 * the read that named it. What the subtree reads changes only where a part of it does, so a page
 * that publishes the same references again, in sets made anew, draws no row again: the one value
 * this hands on is the store's own wherever the store already holds every reference the page's
 * holds.
 */
export function PublishedReferenceNames({
  children,
  published,
}: {
  children: ReactNode;
  published: PublishedReferences;
}): ReactNode {
  const known = useContext(ReferenceNamesContext);
  const { ambiguous, asked, gone, unnamed } = published;
  const own = useMemo<KnownReferences>(() => {
    const value = {
      ambiguous: including(known.ambiguous, ambiguous),
      asked: including(known.asked, asked),
      cited: known.cited,
      deleted: known.deleted,
      edited: known.edited,
      gone: including(known.gone, gone),
      lines: known.lines,
      names: known.names,
      unnamed: including(known.unnamed, unnamed),
    };
    const kept =
      value.ambiguous === known.ambiguous &&
      value.asked === known.asked &&
      value.gone === known.gone &&
      value.unnamed === known.unnamed;
    return kept ? known : value;
  }, [ambiguous, asked, gone, known, unnamed]);
  return <ReferenceNamesContext.Provider value={own}>{children}</ReferenceNamesContext.Provider>;
}

/** Everything the page published, with the names its readings projected to: what the
 *  plain-text projection reads before it mounts a read of its own (`plain-text.tsx`), and what a
 *  row of the new issue page draws its references by (`issue-page/RowText.tsx`). */
export function useKnownReferences(): KnownReferences {
  return useContext(ReferenceNamesContext);
}

/** Every reference among the page's names whose post its author edited, a comment, a message or
 *  a block of either, empty where the page published none. A surface that draws such a
 *  reference's name cuts the name to its own length and then marks it ` · edited`, so no cut
 *  takes the mark: in one string by `editedName`, as a row's link does (`row-references.ts`), or
 *  as an element of its own by `EditedMark`, as the row's chip does with its own name
 *  (`NodeRow.tsx`'s `Chip`). */
export function useKnownEditedReferences(): ReadonlySet<string> {
  return useContext(ReferenceNamesContext).edited;
}

/** Every reference among the page's names whose comment or message its author deleted, by the
 *  delete, empty where the page published none. The page names each by its deleted line, which
 *  holds the actor as no registry knows it (`actorLabelText`); the issue page's rows draw the
 *  line from the delete instead, the actor named as the page names an author (`RowText.tsx`). */
export function useKnownDeletedReferences(): ReadonlyMap<string, PostDeletion> {
  return useContext(ReferenceNamesContext).deleted;
}
