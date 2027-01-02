import type { TextAsk } from "@legion/contracts";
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
  return text.asks ?? [];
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
