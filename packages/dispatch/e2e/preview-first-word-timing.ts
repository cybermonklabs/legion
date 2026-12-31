import { setTimeout as wait } from "node:timers/promises";
import { eventStreamDecoder } from "../web/src/api/event-stream";
import {
  createAsk,
  createIssue,
  createProject,
  defineWords,
  devSessionHeaders,
  getAsk,
  getDefinition,
  openModelDraft,
  rewriteAsk,
  rewriteAskWithInstructions,
} from "./api";

const presses = 10;
const gapMs = 20_000;
const setupBoundMs = 30_000;
const pressBoundMs = 165_000;
const kinds = ["define", "rewrite", "instructed-rewrite"] as const;
type Kind = (typeof kinds)[number];

type Sample = { first_text_ms: number; end_ms: number };
type DraftTimes = { firstText: number | undefined; end: number };
type PressRow = {
  type: "press";
  kind: Kind;
  index: number;
  issue_key: string;
  ask_id?: string;
  definition_id?: string;
  press_started?: string;
  post_status?: number;
  first_text_ms?: number;
  end_ms?: number;
  error?: string;
};
type SummaryRow = {
  type: "summary";
  kind: Kind;
  samples: number;
  failures: number;
  first_text_ms: Statistics;
  end_ms: Statistics;
};
type Statistics = { median: number | null; p90: number | null };
export type TimingRow =
  | PressRow
  | SummaryRow
  | { type: "setup"; error: string }
  | { type: "interrupted"; complete: false; finished: Kind[]; unfinished: Kind[] };

const words = "revision log";
const question =
  "A shared field guide explains how volunteers count birds at a marsh. A coordinator changes " +
  "the boundary of a counting area after two teams have submitted their notes. Should the site " +
  "keep a revision log beside the map, or should it send each volunteer a separate digest? " +
  "Anyone comparing counts from different weeks needs to know which boundary each team used.";
const options = [
  {
    label: "Log beside the map",
    description: "Record changes to the boundary where people inspect the map.",
  },
  { label: "Individual digest", description: "Send each team a dated account of the change." },
];
const instructions =
  "Ask one short question in plain language and preserve the choice between a log and a digest.";
const spec = Array.from(
  { length: 120 },
  (_, index) => `## Field guide scenario ${index + 1}

The volunteers divide the marsh into counting areas before sunrise. A coordinator posts a map with each area marked and leaves a printed copy at the trail entrance. Teams enter the date, the map edition, and the names of the birds they saw. When a footbridge closes, the coordinator changes the western boundary and adds the date of the change to the revision log.

The reviewer checks that a volunteer can match a saved count to its original area after the map changes. A person who joins midseason needs to find the earlier boundaries even if they received no digest. For a closure that lasts only one weekend, check how a team learns that the normal boundary applies again.
`
).join("\n");

export function stats(values: readonly number[]): Statistics {
  if (values.length === 0) return { median: null, p90: null };
  const sorted = [...values].sort((a, b) => a - b);
  const middle = Math.floor(values.length / 2);
  const upper = sorted[middle];
  const lower = sorted[middle - 1];
  const median =
    values.length % 2 === 0 && upper !== undefined && lower !== undefined
      ? (lower + upper) / 2
      : (upper ?? null);
  return { median, p90: sorted[Math.ceil(values.length * 0.9) - 1] ?? null };
}

function loopbackOrigin(raw: string): string {
  const url = new URL(raw);
  if (
    (url.protocol !== "http:" && url.protocol !== "https:") ||
    url.hostname !== "127.0.0.1" ||
    url.username ||
    url.password ||
    url.pathname !== "/" ||
    url.search ||
    url.hash
  ) {
    throw new Error("The preview must be an HTTP or HTTPS origin on 127.0.0.1");
  }
  return url.origin;
}

function nonblank(value: unknown): boolean {
  return typeof value === "string" && value.trim() !== "";
}

function hasVisibleText(draft: unknown, kind: Kind): boolean {
  if (draft === null || typeof draft !== "object") return false;
  if (kind !== "define") return "body" in draft && nonblank(draft.body);
  return (
    "definitions" in draft &&
    Array.isArray(draft.definitions) &&
    draft.definitions.some((word) => nonblank(word?.meaning))
  );
}

async function readDraftTimes(
  response: Response,
  kind: Kind,
  started: number
): Promise<DraftTimes> {
  const media = response.headers.get("content-type")?.split(";", 1)[0]?.trim().toLowerCase();
  if (media !== "text/event-stream" || !response.body) {
    await response.body?.cancel();
    throw new Error("Expected a model draft event stream");
  }
  let firstText: number | undefined;
  let end: number | undefined;
  const feed = eventStreamDecoder((event) => {
    if (end !== undefined) return;
    const elapsed = Math.round(performance.now() - started);
    if (event.name === "end") end = elapsed;
    else if (
      event.name === "draft" &&
      firstText === undefined &&
      hasVisibleText(JSON.parse(event.data), kind)
    ) {
      firstText = elapsed;
    }
  });
  for await (const text of response.body.pipeThrough(new TextDecoderStream())) {
    feed(text);
    if (end !== undefined) break;
  }
  if (end === undefined) feed("", true);
  if (end === undefined) throw new Error("The model stream lacked its end event");
  return { firstText, end };
}

function finishSample(draft: DraftTimes, started: number, visibleFinalText: boolean): Sample {
  if (draft.firstText !== undefined) return { first_text_ms: draft.firstText, end_ms: draft.end };
  if (!visibleFinalText) throw new Error("The finished answer lacked visible text");
  const observed = Math.round(performance.now() - started);
  return { first_text_ms: observed, end_ms: observed };
}

async function pace(ms: number, signal: AbortSignal): Promise<void> {
  await wait(ms, undefined, { signal });
}

export async function runPreviewFirstWordTiming(
  rawOrigin: string | undefined,
  login: string | undefined,
  emit: (row: TimingRow) => void,
  signal: AbortSignal,
  waitBetweenPresses = pace
): Promise<number> {
  const finished: Kind[] = [];
  try {
    signal.throwIfAborted();
    if (!rawOrigin || !login?.trim()) {
      throw new Error("Usage: bun e2e/preview-first-word-timing.ts <loopback-origin> <dev-login>");
    }
    const origin = loopbackOrigin(rawOrigin);
    const setupSignal = AbortSignal.any([signal, AbortSignal.timeout(setupBoundMs)]);
    const session = await devSessionHeaders(login, origin, setupSignal);
    const request = { baseUrl: origin, redirect: "error" as const };
    const setup = { ...request, session, signal: setupSignal, expectedStatus: 201 };
    const project = `PT${crypto.randomUUID().slice(0, 8).toUpperCase()}`;
    await createProject({ key: project, name: "Preview first-word timing" }, setup);
    const issue = await createIssue(
      { project, title: "Map editions in the field guide", spec, assignee: login, force: true },
      setup
    );
    if (!nonblank(issue.key)) throw new Error("Creating the preview issue returned no key");
    const actor = { kind: "session" as const, id: `preview-timing-${project.toLowerCase()}` };
    let failed = false;
    for (const kind of kinds) {
      const measured: Sample[] = [];
      for (let index = 1; index <= presses; index++) {
        if (kind !== "define" || index > 1) await waitBetweenPresses(gapMs, signal);
        signal.throwIfAborted();
        const row: PressRow = { type: "press", kind, index, issue_key: issue.key };
        const pressSignal = AbortSignal.any([signal, AbortSignal.timeout(pressBoundMs)]);
        try {
          const ask = await createAsk(
            issue.key,
            { actor, question, options, multiple: false, urgency: "high" },
            {
              ...request,
              as: "agent",
              actor,
              token: "e2e-token",
              signal: pressSignal,
              expectedStatus: 201,
            }
          );
          if (!nonblank(ask.id)) throw new Error("Opening the preview ask returned no ID");
          row.ask_id = ask.id;
          const person = { ...request, session, signal: pressSignal };
          row.press_started = new Date().toISOString();
          const started = performance.now();
          let timing: Sample;
          if (kind === "define") {
            const created = await defineWords(
              { ask_id: ask.id, words: [words] },
              { ...person, expectedStatus: 201 }
            );
            if (!nonblank(created.id) || created.id === ask.id || created.ask_id !== ask.id) {
              throw new Error("Define returned no distinct definition for the preview ask");
            }
            row.definition_id = created.id;
            row.post_status = 201;
            const draft = await readDraftTimes(
              await openModelDraft("definition", created.id, person),
              kind,
              started
            );
            const read = await getDefinition(created.id, { ...person, expectedStatus: 200 });
            if (read.id !== created.id || read.ask_id !== ask.id || read.state !== "defined") {
              throw new Error(`Definition ${created.id} did not finish for ask ${ask.id}`);
            }
            timing = finishSample(draft, started, hasVisibleText(read, kind));
          } else {
            const post = { ...person, expectedStatus: 202 };
            const created =
              kind === "rewrite"
                ? await rewriteAsk(ask.id, post)
                : await rewriteAskWithInstructions(ask.id, instructions, post);
            if (created.started !== true || created.ask_id !== ask.id) {
              throw new Error(`Rewrite did not start for ask ${ask.id}`);
            }
            row.post_status = 202;
            const draft = await readDraftTimes(
              await openModelDraft("rewrite", ask.id, person),
              kind,
              started
            );
            const read = await getAsk(ask.id, { ...person, expectedStatus: 200 });
            if (read.ask?.id !== ask.id || read.ask.rewrite?.state !== "rewritten") {
              throw new Error(`Rewrite did not finish for ask ${ask.id}`);
            }
            timing = finishSample(draft, started, nonblank(read.ask.question));
          }
          pressSignal.throwIfAborted();
          measured.push(timing);
          Object.assign(row, timing);
        } catch (error) {
          signal.throwIfAborted();
          failed = true;
          row.error = String(error);
        }
        emit(row);
      }
      const count = measured.length;
      emit({
        type: "summary",
        kind,
        samples: count,
        failures: presses - count,
        first_text_ms: stats(measured.map((sample) => sample.first_text_ms)),
        end_ms: stats(measured.map((sample) => sample.end_ms)),
      });
      finished.push(kind);
    }
    return failed ? 1 : 0;
  } catch (error) {
    if (signal.aborted) {
      emit({
        type: "interrupted",
        complete: false,
        finished,
        unfinished: kinds.filter((kind) => !finished.includes(kind)),
      });
    } else {
      emit({ type: "setup", error: String(error) });
    }
    return 1;
  }
}

if (import.meta.main) {
  const stop = new AbortController();
  const interrupt = () => stop.abort();
  process.once("SIGTERM", interrupt);
  try {
    process.exitCode = await runPreviewFirstWordTiming(
      Bun.argv[2],
      Bun.argv[3],
      (row) => console.log(`PREVIEW-TIMING ${JSON.stringify(row)}`),
      stop.signal
    );
  } finally {
    process.off("SIGTERM", interrupt);
  }
}
