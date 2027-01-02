import type { AskWithTrees, TextAsk } from "@legion/contracts";
import { askOpenerBlockId, askOpenerLines } from "@legion/contracts";
import { type AsOfRead, type DispatchClient, DispatchServiceError } from "../dispatch-http";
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

const recordedState = /[\s{]state="(?:open|answered|resolved)"/u;

export async function versionAskLines(
  client: DispatchClient,
  artifactId: string,
  version: { readonly number: number; readonly markdown: string },
  cut: AsOfRead | undefined
): Promise<string[]> {
  const unrecorded = new Set(
    askOpenerLines(version.markdown)
      .filter((line) => !recordedState.test(line))
      .flatMap((line) => askOpenerBlockId(line) ?? [])
  );
  if (unrecorded.size === 0) return [];
  const when = cut?.asOf === undefined ? "now" : `at ${cut.asOf}`;
  const questions = [...unrecorded].map(oneLineJson).join(", ");
  const unnamed = `Version ${version.number} records no answer to ${questions}.`;
  let asks: readonly TextAsk[];
  try {
    asks = await asksOfBlocks(client, artifactId, unrecorded, cut);
  } catch (error) {
    if (!(error instanceof DispatchServiceError) || !error.fromDispatch) throw error;
    return [`${unnamed} The answers ${when} could not be read: ${error.message}`];
  }
  const settled = settledAskLines(asks);
  return settled.length === 0
    ? [`${unnamed} Answers ${when}: none.`]
    : [`${unnamed} Answers ${when}:`, ...settled];
}

async function asksOfBlocks(
  client: DispatchClient,
  artifactId: string,
  blocks: ReadonlySet<string>,
  cut: AsOfRead | undefined
): Promise<readonly TextAsk[]> {
  const live = liveTextAsks(await client.docRead(artifactId, undefined, cut)).filter((ask) =>
    blocks.has(ask.block_id)
  );
  const held = new Set(live.map((ask) => ask.block_id));
  if (held.size === blocks.size) return live;
  const removed = (await client.getArtifactAsks(artifactId, "all", cut)).flatMap((ask) =>
    ask.block_id && blocks.has(ask.block_id) && !held.has(ask.block_id)
      ? [textAskOf(ask.block_id, ask)]
      : []
  );
  return [...live, ...removed];
}

function textAskOf(blockId: string, { state, answer }: AskWithTrees): TextAsk {
  return {
    block_id: blockId,
    ...(state === "open" || state === "answered" || state === "resolved" ? { state } : {}),
    ...(answer
      ? {
          answered_by: answer.user,
          answered_at: answer.at,
          selected: answer.selected ?? [],
          answer: answer.text ?? "",
        }
      : {}),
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
