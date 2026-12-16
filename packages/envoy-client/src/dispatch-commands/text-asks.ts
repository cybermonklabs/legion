import type { TextAsk } from "@legion/contracts";
import { askOpenerAttributes, askOpenerLines, hasControlCharacter } from "@legion/contracts";
import { DispatchServiceError } from "../dispatch-http";
import { oneLineJson } from "./one-line-json";

/**
 * A document's live text as `GET /api/v1/artifacts/{id}/text` answers it. A Dispatch of this
 * release answers each ask block's state and answer in `asks`, and its markdown holds none of
 * them; for a document that holds no ask block it sends no `asks`. One of the release before
 * sends no `asks` for any document and writes them on each ask block's opening line instead, as
 * the block's server-owned attributes. `delete_count` is how many times the document was deleted,
 * which a Dispatch older than the count does not answer.
 */
export type LiveText = {
  readonly markdown: string;
  readonly asks?: readonly TextAsk[] | null;
  readonly delete_count?: number;
};

/**
 * The count of deletes that `read`, a read of a document's live text, answers: the count a write
 * of the caller's content to that document names as the one it was made at (`delete_count`), which
 * Dispatch holds to the document's own and refuses `409 DOCUMENT_DELETED_SINCE_READ` where the two
 * differ. A document whose stored tree is outside the Proof schema, which an upload repairs, is
 * refused `409 DOC_SCHEMA` with its count beside the refusal. Undefined where the answer names
 * none, as a Dispatch older than the count answers, and where Dispatch refuses the read for any
 * other reason, a name its owner holds no document under (404) among them: the write then names
 * none, which Dispatch reads as 0, so the write can be refused for its count but never stored past
 * a delete. A read that Dispatch itself did not answer fails the call, as every other read of the
 * call does.
 */
export async function deleteCountOf(read: Promise<LiveText>): Promise<number | undefined> {
  try {
    const { delete_count: count } = await read;
    return typeof count === "number" ? count : undefined;
  } catch (error) {
    if (!(error instanceof DispatchServiceError) || !error.fromDispatch) throw error;
    return error.code === "DOC_SCHEMA" ? error.deleteCount : undefined;
  }
}

/** The lines a read or a write of a document prints to name the document as it read or wrote it:
 *  its token, and on the line under it the count of deletes, which a write made from that read
 *  names beside the token; each only where Dispatch answered it. */
export function documentTrailer(
  token: string | undefined,
  deleteCount: number | undefined
): string[] {
  return [
    ...(token === undefined ? [] : [`Document token: ${token}`]),
    ...(deleteCount === undefined ? [] : [`Delete count: ${deleteCount}`]),
  ];
}

/**
 * The asks of `text`, one per ask block in document order: its `asks` member, or, where it sends
 * none, the attributes that carried them on each line that opens an ask block, as a Dispatch of the
 * release before writes them (`askOpenerLines` in packages/contracts, which the web reads them by
 * too). Only a real opener counts: a line that opens the directive past the containers it is in
 * (quotes, list items and footnote definitions), within three columns of them, outside fenced and
 * indented code and outside the front matter a document opens with. A line that quotes an opener
 * in code - a fence, one opened on a footnote's label line too, or a later line of an inline code
 * span that stands four columns or more past its containers - opens no block, and nor does a
 * line of front matter, which is no markdown, so a document's writer cannot make it read as an
 * answer Dispatch recorded. A document of this release with no ask block opens none, and reads no
 * ask.
 */
export function liveTextAsks(text: LiveText): readonly TextAsk[] {
  if (text.asks !== undefined && text.asks !== null) return text.asks;
  // kept for one release: release-before-text
  return openerAsks(askOpenerLines(text.markdown));
}

/** The asks that `lines`, opening lines of ask blocks as `askOpenerLines` gives them, carry on
 *  them, as the release before writes them (`askOpenerAttributes` in packages/contracts, which the
 *  web reads them by too): one per line that names a block id, without an answerer or a time that
 *  holds a control character, U+2028 or U+2029 (`withoutForgedAnswer`). */
// kept for one release: release-before-text
export function openerAsks(lines: readonly string[]): readonly TextAsk[] {
  return lines.flatMap((line) => {
    const opener = askOpenerAttributes(line);
    return opener === undefined ? [] : [withoutForgedAnswer(opener)];
  });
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
