import type { Actor, ReferenceTarget } from "../../api/types";
import type { AgentText } from "./AgentName";
import { routeItem } from "./block-reference";
import { deletedLineText, editedName, type PostDeletion } from "./post-marks";
import type { DispatchReferenceRoute } from "./routes";
import { referenceTargetKind } from "./target-id";

/**
 * The one rule every surface names a reference to a post by where the text writes the post's
 * address: its citation (`postCitation`), and what a read answered of the post for it
 * (`CitedPost`).
 *
 * It loads no renderer - no React and no reader of stored text - so the issue page's model
 * (`issue-page/target-naming.ts`) names a post by it without loading the document schema, and
 * so do the Playwright specs that import that model, which Node loads to list them.
 */

/** The type of a part of an ask (`AskParts`, `packages/envoy/internal/dispatch/refs/ask_blocks.go`):
 *  its question, one of its options, or its answer. A part's address does not say it: the batched
 *  read answers it (`ReferenceTarget.ask_part`), and a surface that reads its own target reads it
 *  off the ask (`reference-target.ts`'s `askPartType`). */
export type AskPartType = NonNullable<ReferenceTarget["ask_part"]>;

/** What a read answered of the post a reference cites, beside the address it is cited by: who
 *  made it, the type of the part of an ask it is, and the name of the project document an item of
 *  one is on. Each is absent until read, and where the read names none: an older server's answer
 *  names none of them. */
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

/** The words a citation names a post's kind and its author by, by the kind of post: a whole
 *  ask, its question part and each option part are a "question", since an option is a part of
 *  the question as it was asked, and its answer part an "answer". One list, so every surface says
 *  them alike. */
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
 * The one rule a reference to a post is named by where it stands as its own address: a citation,
 * `<KEY> · <kind> by <author>`, as `ACME-1 · comment by Release bot`, never the post's own first
 * characters, which read as a cut quote. A `#id` names an ask by no address of it, so it reads by
 * the ask's question instead (`reference-target.ts`'s `useReferenceLabel`). Every surface names
 * one by it: a link (`RefLink`, through `useReferenceLabel`), the document editor's titles, a
 * plain line, and the names a page publishes from its batched read (`reference-names.tsx`'s
 * `NameProjection`, and the issue page's rows by `citedPostName`). The post's opening words are
 * its peek's (`RefPreview`).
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
 *  store's, which reads no agent registry (`reference-names.tsx`'s `NAMES_TEXT`). */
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
