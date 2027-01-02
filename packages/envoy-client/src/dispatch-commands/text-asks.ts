import type { AskWithTrees, TextAsk } from "@legion/contracts";
import { askOpenerBlockId, askOpenerLines } from "@legion/contracts";
import { type AsOfRead, type DispatchClient, DispatchServiceError } from "../dispatch-http";
import type { ResolvedArtifact } from "./context";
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
  resolved: ResolvedArtifact,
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
  let read: { readonly asks: readonly TextAsk[]; readonly unknown: readonly string[] };
  try {
    read = await asksOfBlocks(client, resolved, unrecorded, cut);
  } catch (error) {
    if (!(error instanceof DispatchServiceError) || !error.fromDispatch) throw error;
    return [`${unnamed} The answers ${when} could not be read: ${error.message}`];
  }
  const settled = settledAskLines(read.asks);
  const known = settled.length === 0 && read.unknown.length === 0 ? " none." : "";
  return [
    `${unnamed} Answers ${when}:${known}`,
    ...settled,
    ...read.unknown.map(
      (block) =>
        `Unknown ${oneLineJson(block)}: this document does not hold the question ${when} and no ask of its own names it. A copy of a question is answered where the question was asked.`
    ),
  ];
}

export async function blockAsks(
  client: DispatchClient,
  resolved: ResolvedArtifact,
  state?: "all" | "open" | "answered",
  read: AsOfRead = {}
): Promise<Array<AskWithTrees & { readonly block_id: string }>> {
  const asks = await (resolved.issue === undefined
    ? client.getArtifactAsks(resolved.artifact.id, state, read)
    : client.listIssueAsks(resolved.issue.key, state, read));
  return asks.filter(
    (ask): ask is AskWithTrees & { readonly block_id: string } =>
      typeof ask.block_id === "string" && ask.block_artifact?.id === resolved.artifact.id
  );
}

async function asksOfBlocks(
  client: DispatchClient,
  resolved: ResolvedArtifact,
  blocks: ReadonlySet<string>,
  cut: AsOfRead | undefined
): Promise<{ readonly asks: readonly TextAsk[]; readonly unknown: readonly string[] }> {
  const text = await client.docRead(resolved.artifact.id, undefined, cut);
  const live = liveTextAsks(text).filter((ask) => blocks.has(ask.block_id));
  const held = new Set(live.map((ask) => ask.block_id));
  const unread = new Set([...blocks].filter((block) => !held.has(block)));
  if (unread.size === 0) return { asks: live, unknown: [] };
  const removed = (await blockAsks(client, resolved, "all", cut)).filter((ask) =>
    unread.delete(ask.block_id)
  );
  return {
    asks: [...live, ...removed.map((ask) => textAskOf(ask.block_id, ask))],
    unknown: [...unread],
  };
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
