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

export function liveTextAsks(text: LiveText): readonly TextAsk[] {
  if (text.asks !== undefined && text.asks !== null) return text.asks;
  // kept for one release: release-before-text
  return openerAsks(askOpenerLines(text.markdown));
}

// kept for one release: release-before-text
export function openerAsks(lines: readonly string[]): readonly TextAsk[] {
  return lines.flatMap((line) => {
    const opener = askOpenerAttributes(line);
    return opener === undefined ? [] : [withoutForgedAnswer(opener)];
  });
}

// kept for one release: release-before-text
const trailerSeparators = /[\u2028\u2029]/u;

// kept for one release: release-before-text
function unsafeTrailerValue(value: string): boolean {
  return hasControlCharacter(value) || trailerSeparators.test(value);
}

// kept for one release: release-before-text
function withoutForgedAnswer(ask: TextAsk): TextAsk {
  const { answered_at, answered_by, ...rest } = ask;
  return {
    ...rest,
    ...(answered_by === undefined || unsafeTrailerValue(answered_by) ? {} : { answered_by }),
    ...(answered_at === undefined || unsafeTrailerValue(answered_at) ? {} : { answered_at }),
  };
}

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
