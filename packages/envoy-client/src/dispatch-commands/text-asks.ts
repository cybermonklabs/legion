import type { TextAsk } from "@legion/contracts";
import { askOpenerAttributes, askOpenerLines, hasControlCharacter } from "@legion/contracts";
import { DispatchServiceError } from "../dispatch-http";
import { oneLineJson } from "./one-line-json";

export type LiveText = {
  readonly markdown: string;
  readonly asks?: readonly TextAsk[] | null;
  readonly delete_count?: number;
};

export async function deleteCountOf(read: Promise<LiveText>): Promise<number | undefined> {
  try {
    const { delete_count: count } = await read;
    return typeof count === "number" ? count : undefined;
  } catch (error) {
    if (!(error instanceof DispatchServiceError) || !error.fromDispatch) throw error;
    return error.code === "DOC_SCHEMA" ? error.deleteCount : undefined;
  }
}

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
