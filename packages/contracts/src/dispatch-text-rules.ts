/**
 * Nine rules every TypeScript reader and writer of Dispatch text shares, so no copy drifts: the
 * session id an agent's conversation is addressed by, whether an id is written short, how many
 * UTF-8 bytes a string holds, the most bytes a reference's target id may hold, the words a
 * picture's caption carries, the address a picture shows, the text a streamed row carries for a
 * block it renders no other way, which uploads are pictures, and the lines a person's message is
 * compared by when a session says it delivered it. None reads Markdown: a rule that needs a fact
 * of a text's Markdown, such as where its pictures stand, takes it from its caller, who reads it
 * off the one Markdown engine's syntax tree (`@legion/proof-editor/headless`), and a picture's
 * Markdown is written by that engine's writer. The Go server holds the same session-id rule
 * (`text.IsSessionID`), short-id rule (`mentions.IsIDPrefix`) and target bound
 * (`text.MaxTargetBytes`), all pinned against the TypeScript readers by
 * `DISPATCH_TEXT_REFERENCES`, and classifies an upload as a picture by the same four types, read
 * from its bytes. The tabs of an issue's page whose address names the issue are a module of their
 * own (`dispatch-issue-tabs.ts`), which a reader of the tabs imports without these.
 */

/** Where a piece of a text stands, as UTF-16 offsets into it: from `start` up to `end`. A rule here
 *  that reads a fact of a text's Markdown takes it as such ranges, which the caller reads off the
 *  positions of the one Markdown engine's syntax tree. */
export interface TextRange {
  readonly start: number;
  readonly end: number;
}

/**
 * The characters a session id may hold, as a regular-expression source for the `u` flag: anything
 * but `/`, `?` and `#` (which structure a reference), whitespace and every separator (`\p{Z}`,
 * which covers U+FEFF), a control character, or a character that ends a reference in running
 * text (`<>"'`[]|`). Embed it in a larger pattern; `isSessionId` tests a whole value.
 */
export const SESSION_ID_PATTERN = "[^/?#\\s\\p{Z}\\p{Cc}<>\"'`\\[\\]|]+";

const sessionIdOnly = new RegExp(`^${SESSION_ID_PATTERN}$`, "u");

export function isSessionId(value: string): boolean {
  return sessionIdOnly.test(value);
}

/** An id written short: a hex digit and seven or more hex digits and hyphens, read without case.
 *  A whole uuid is no prefix of anything - an exact id needs no resolving and always wins - in
 *  either spelling an id prefix's characters allow: canonical, and 32 hex digits. */
const idPrefixPattern = /^[0-9a-f][0-9a-f-]{7,}$/i;
const wholeIdPattern =
  /^(?:[0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$/i;

/**
 * Whether `value` is an id written short, the one rule every TypeScript caller asks: the
 * dashboard, which resolves such an id against the reference graph before it reads anything
 * under it, and `dispatch`'s own executor, which resolves one against the items of the owner a
 * reference names. Go's twin is `mentions.IsIDPrefix`.
 */
export function isIdPrefix(value: string): boolean {
  return idPrefixPattern.test(value) && !wholeIdPattern.test(value);
}

/**
 * How many UTF-8 bytes `value` holds, as Go's `len` counts a string: counted by code point, a lone
 * surrogate being the three of U+FFFD, which is what UTF-8 encoding writes for one. Every byte
 * bound the server shares is counted with it, never with TextEncoder: Bun 1.3's `encode` writes a
 * non-ASCII Latin-1 character of a long string as one byte, so 2000 `a`s and an `é` come to 2001.
 */
export function utf8Bytes(value: string): number {
  let bytes = 0;
  for (const character of value) {
    const code = character.codePointAt(0) ?? 0;
    bytes += code < 0x80 ? 1 : code < 0x800 ? 2 : code < 0x10000 ? 3 : 4;
  }
  return bytes;
}

/**
 * The most UTF-8 bytes a reference's target id may hold in text: the id the server's graph stores
 * the edge under (`text.TargetID`), in Postgres B-tree keys of at most 2704 bytes. It is an
 * issue's key, a document's `<issue key or project>/<slug>` (`spec` for an issue's spec) or
 * `agent/<session id>/<slug>`, an ask's, a comment's or a message's id (decoded), a component's
 * `<project>/<id>`, or a block's `<document's id>#<block id>`. The grammar bounds none of those
 * parts but a project key, and text none but a block id (MAX_BLOCK_ID_BYTES), so text citing a
 * target whose id is past this cites nothing (`referenceTargetFits`), and a live document page
 * whose fragment names a block past it is its document. The bound decides only what text indexes:
 * a document stored under a longer name is read and written all the same, and a request naming it
 * by its own reference reads it. Go's twin is `text.MaxTargetBytes`.
 */
export const MAX_REFERENCE_TARGET_BYTES = 2048;

/**
 * Whether `target`, a reference's target id as MAX_REFERENCE_TARGET_BYTES spells it, holds at most
 * that many UTF-8 bytes (`utf8Bytes`), as the server's `text.targetFits` counts `text.TargetID`.
 */
export function referenceTargetFits(target: string): boolean {
  return utf8Bytes(target) <= MAX_REFERENCE_TARGET_BYTES;
}

/**
 * A file name as the words of its picture's caption: every run of whitespace one space, so the
 * picture is written on one line. The file keeps its name; only the caption changes. The
 * caption's Markdown, the escapes its brackets, backslashes and backticks need, is the one
 * engine's writer's, which writes the picture as an image node whose `alt` these words are.
 */
export function pictureCaptionText(name: string): string {
  return name.replace(/\s+/g, " ");
}

/** An image source that identifies an upload, not a stored file. */
export const PENDING_PICTURE_PREFIX = "pending-upload:";

const pendingPicturePattern = new RegExp(
  `^${PENDING_PICTURE_PREFIX}[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`
);

export function pendingPictureAddress(id: string): string {
  return `${PENDING_PICTURE_PREFIX}${id}`;
}

export function isPendingPictureAddress(src: string): boolean {
  return pendingPicturePattern.test(src);
}

/**
 * The address a picture of Dispatch shows: `dispatch://`, a target id, which holds at most
 * MAX_REFERENCE_TARGET_BYTES (2048) UTF-8 bytes, so 2048 characters is at least as much, and the
 * version it pins, a positive int64, whose largest value is 19 digits.
 */
const pictureAddressPattern = /^dispatch:\/\/[^\s()]{1,2048}@v[1-9][0-9]{0,18}$/;

/**
 * Whether `address`, the destination of an image the one Markdown engine read (an image node's
 * `url`), is the address of a picture of Dispatch: a Dispatch address that names a version. A
 * reader of the pictures a text shows takes each image of its syntax tree whose address this
 * holds, so a picture written in code, which the engine reads as code, is none.
 */
export function isPictureAddress(address: string): boolean {
  return pictureAddressPattern.test(address);
}

/**
 * The text a streamed row carries for a content block it renders no other way: the block's own
 * type in brackets. `conversationParts` (`@legion/pi-shared/agent-stream`) writes it for every
 * block that is neither text, thinking nor a tool call, which is how a picture reaches a reader
 * that carries no bytes.
 */
export function blockPlaceholder(type: string): string {
  return `[${type}]`;
}

/**
 * The text an image block becomes in a streamed row. The writer and the Agents page's guard on
 * what a streamed row may say of a person's message read this one spelling: written apart, the
 * guard refused every honest picture row the moment the writer changed and the message showed
 * twice, with no error anywhere (INFRA-1026 review).
 */
export const PICTURE_PLACEHOLDER = blockPlaceholder("image");

/**
 * The lines a text is read as: each line trimmed, and the empty ones dropped. The line step of
 * `comparableLines`, exported because the Agents page reads a streamed row's side by it after
 * it has spent the body's own pictures against what the row carries (`rowLines` in
 * `packages/dispatch/web/src/features/agent-view/conversation.ts`), which is a strip of its
 * own that the body's side does not share. One step with both callers, so a later change to it
 * - CRLF, say - moves the two sides together; a copy of it on one side would leave every
 * honest row unmatched and every message shown twice (INFRA-1026).
 */
export function trimmedLines(text: string): string[] {
  return text
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "");
}

/**
 * The lines a person's message is compared by, where a session's streamed row of it is read
 * against the body Dispatch stored: the pictures the body embeds taken out, and what is left read
 * as lines (`trimmedLines`). `pictures` is where each picture of `text` stands, in order: each
 * image node of the one Markdown engine's syntax tree of `text` whose address is a picture's
 * (`isPictureAddress`), from its node's start to its end.
 *
 * One rule with two readers, so a person's message is shown once rather than twice: the Claude
 * Code plugin tags the row with the Dispatch message it carries by it (`observe` in
 * `packages/claude-envoy/src/user-turn-router.ts`), and the Agents page hides Dispatch's stored
 * copy of a tagged message by it (`turnSaysBody` in
 * `packages/dispatch/web/src/features/agent-view/conversation.ts`, which reads the body's side
 * by this rule and the streamed row's side by its line step, once its own check of what the row
 * claims has passed). If the two drifted, one of them would stop recognising the row and the
 * person would read their own message twice.
 *
 * The pictures come out because a message carrying one reaches the session as its text and a
 * block of its own, so the markdown the body held is no word of the text the session says it
 * delivered: measured on Claude Code 2.1.310, a pane answering
 * `What colour is this picture? ![blue](dispatch://agent/<id>/artifact/i3-blue96-png@v1)` drew
 * the person's text with the markdown gone (INFRA-1026).
 */
export function comparableLines(text: string, pictures: readonly TextRange[]): string[] {
  let kept = "";
  let from = 0;
  for (const picture of pictures) {
    kept += text.slice(from, picture.start);
    from = picture.end;
  }
  return trimmedLines(kept + text.slice(from));
}

/** The picture types a model is shown and the server stores as `kind: image`: what their bytes
 *  say, never a name or a header. Everything else, an SVG included, is a file. */
export type PictureType = "image/png" | "image/jpeg" | "image/gif" | "image/webp";

const PICTURE_TYPES: Readonly<Record<string, true>> = {
  "image/png": true,
  "image/jpeg": true,
  "image/gif": true,
  "image/webp": true,
};

/** The accepted MIME types for a picture file input. */
export const PICTURE_ACCEPT = Object.keys(PICTURE_TYPES).join(",");

export function isPictureType(mime: string): mime is PictureType {
  return PICTURE_TYPES[mime] === true;
}
