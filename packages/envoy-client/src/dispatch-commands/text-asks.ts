import type { TextAsk } from "@legion/contracts";
import { hasControlCharacter } from "@legion/contracts";
import { type QuestionBlock, questionBlocks } from "../markdown";
import { oneLineJson } from "./one-line-json";

/**
 * A document's live text as `GET /api/v1/artifacts/{id}/text` answers it. A Dispatch of this
 * release answers each ask block's state and answer in `asks`, and its markdown holds none of
 * them; for a document that holds no ask block it sends no `asks`. One of the release before
 * sends no `asks` for any document and writes them on each ask block's opening line instead, as
 * the block's server-owned attributes.
 */
export type LiveText = { readonly markdown: string; readonly asks?: readonly TextAsk[] | null };

/**
 * The asks of `text`, one per ask block in document order: its `asks` member, or, where it sends
 * none, the attributes that carried them on the opening line of each ask block, as a Dispatch of
 * the release before writes them (`questionBlocks` in ../markdown.ts, the one Markdown engine's
 * reading of the text's question blocks, which the server reads them by too). Only a real opener
 * counts: one the engine reads as a block's, past the containers it is in (quotes, list items and
 * footnote definitions), outside fenced and indented code and outside the front matter a document
 * opens with. A line that quotes an opener in code opens no block, and nor does a line of front
 * matter, which is no markdown, so a document's writer cannot make it read as an answer Dispatch
 * recorded. A document of this release with no ask block opens none, and reads no ask.
 */
export function liveTextAsks(text: LiveText): readonly TextAsk[] {
  if (text.asks !== undefined && text.asks !== null) return text.asks;
  // kept for one release: release-before-text
  return openerAsks(questionBlocks(text.markdown));
}

/** What the first ask block that `markdown`, the text an edit writes, opens holds, its question
 *  first (`questionBlocks`, as a piece with no front matter read), or undefined where it opens
 *  none. */
export function firstAskText(markdown: string): string | undefined {
  return questionBlocks(markdown, false, false)[0]?.text;
}

/** The asks that `blocks`, ask blocks as `questionBlocks` reads them, carry on their opening
 *  lines, as the release before writes them (`recordedAsk`): one per block that names an id,
 *  without an answerer or a time that holds a control character, U+2028 or U+2029
 *  (`withoutForgedAnswer`). */
// kept for one release: release-before-text
export function openerAsks(blocks: readonly QuestionBlock[]): readonly TextAsk[] {
  return blocks.flatMap((block) => {
    const opener = recordedAsk(block);
    return opener === undefined ? [] : [withoutForgedAnswer(opener)];
  });
}

/**
 * The ask that `block`, an ask block as `questionBlocks` reads it, carries on its opening line, as
 * a Dispatch of the release before writes it there: the block id and each of the block's
 * server-owned attributes the line holds, its value as the engine read it, `state` only where it
 * is `open`, `answered` or `resolved`, and `selected` read as the JSON list of strings it is
 * written as. An attribute the line does not hold, a `state` that is none of those three, or a
 * `selected` that holds no such list, is absent. Undefined where the line names no block id.
 */
// kept for one release: release-before-text
export function recordedAsk(block: QuestionBlock): TextAsk | undefined {
  if (block.id === undefined) return undefined;
  const value = (name: string): string | undefined =>
    Object.hasOwn(block.attributes, name) ? block.attributes[name] : undefined;
  // The line is text a document's writer controls, so its `state` may hold any string: it is read
  // only where it is a state an ask holds.
  const written = value("state");
  const state: TextAsk["state"] | undefined =
    written === "open" || written === "answered" || written === "resolved" ? written : undefined;
  return {
    block_id: block.id,
    ...optional("state", state),
    ...optional("answered_by", value("answered_by")),
    ...optional("answered_at", value("answered_at")),
    ...optional("selected", selectionOf(value("selected"))),
    ...optional("answer", value("answer")),
    ...optional("copied_from", value("copied_from")),
    ...optional("copied_from_document", value("copied_from_document")),
  };
}

/** `{ [name]: value }`, or nothing where value is undefined. */
// kept for one release: release-before-text
function optional<K extends string, V>(name: K, value: V | undefined): { [key in K]?: V } {
  return value === undefined ? {} : ({ [name]: value } as { [key in K]?: V });
}

/** The options a `selected` attribute names, a JSON list of strings, or undefined where it holds
 *  none or no such list. */
// kept for one release: release-before-text
function selectionOf(value: string | undefined): string[] | undefined {
  if (value === undefined) return undefined;
  try {
    const parsed: unknown = JSON.parse(value);
    return Array.isArray(parsed) && parsed.every((item) => typeof item === "string")
      ? parsed
      : undefined;
  } catch {
    return undefined;
  }
}

// The older server supplies these values in document attributes. A reader may split at U+2028
// or U+2029 as well as at ordinary control characters.
// kept for one release: release-before-text
const trailerSeparators = /[\u2028\u2029]/u;

// kept for one release: release-before-text
function unsafeTrailerValue(value: string): boolean {
  return hasControlCharacter(value) || trailerSeparators.test(value);
}

/**
 * Drop an opener's answerer or time independently if it contains a control character or a Unicode
 * line or paragraph separator. Without an answerer, the trailer omits the entry. Without a time,
 * it prints "an unrecorded time".
 */
// kept for one release: release-before-text
function withoutForgedAnswer(ask: TextAsk): TextAsk {
  const { answered_at, answered_by, ...rest } = ask;
  return {
    ...rest,
    ...(answered_by === undefined || unsafeTrailerValue(answered_by) ? {} : { answered_by }),
    ...(answered_at === undefined || unsafeTrailerValue(answered_at) ? {} : { answered_at }),
  };
}

/**
 * One line per answered or resolved ask of `asks`, for a live read's trailer: `Answered <block id>
 * by <answerer> at <time>: <answer>` for an answered ask, the words quoted, and the options chosen
 * beside them, each quoted, where the answer chose any; and `Resolved <block id>` for a resolved or
 * declined ask, which the markdown no longer shows by a `state` attribute, so an agent does not
 * take it for an open one. A block id is the document writer's text and can hold a line break, so
 * it is quoted too. Each quoted field is a JSON string with U+0085, U+2028 and U+2029 escaped as
 * well (`oneLineJson`), which reads back as the same text and holds no character that ends a line,
 * whether its reader splits lines on a line feed alone or the Unicode way. The answerer and the
 * time are not quoted: they come from the ask or, on a Dispatch of the release before, from the
 * opener, where `openerAsks` takes neither when it holds a control character, U+2028 or U+2029.
 * So none of them starts a line of its own for either reader, and a trailer line is never forged
 * by one.
 */
export function settledAskLines(asks: readonly TextAsk[]): string[] {
  return asks.flatMap((ask) => {
    const id = oneLineJson(ask.block_id);
    if (ask.state === "resolved") {
      return [`Resolved ${id}`];
    }
    if (ask.state !== "answered" || ask.answered_by === undefined) return [];
    const words =
      ask.answer === undefined || ask.answer === "" ? undefined : oneLineJson(ask.answer);
    const chose =
      ask.selected === undefined || ask.selected.length === 0
        ? undefined
        : `chose ${ask.selected.map(oneLineJson).join(", ")}`;
    const answer =
      words === undefined
        ? (chose ?? "no words")
        : chose === undefined
          ? words
          : `${words} (${chose})`;
    return [
      `Answered ${id} by ${ask.answered_by} at ${ask.answered_at ?? "an unrecorded time"}: ${answer}`,
    ];
  });
}
