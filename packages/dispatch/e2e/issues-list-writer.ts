/** The live events check c-fast's loads and presses run under (`e2e/issues-list-speed.e2e.ts`):
 *  ten times today's rate, 9.2 events a second (the R2 load contract:
 *  79,142 events a day, times ten), spread over the seeded shape's issues, asks and agents in
 *  proportion to the counts the shape holds of each, as R2 asks ("The events are spread over the
 *  shape's issues, asks and agents, with a share about the page's own issue in proportion to its
 *  size"; /issues has no issue of its own, so the shown rows take the share their count gives).
 *
 *  Each write goes through the server's own routes and appends a live event:
 *
 *  - an issue's title, label, status (backlog and todo, which every issue may take) or rank (between
 *    two neighbours read in the one board order), as a seeded agent session, which appends
 *    `issue.updated`;
 *  - an open ask's question reworded, or a reply on its thread, as the reader, which appends
 *    `ask.updated` or `comment.created`;
 *  - a message to a seeded session, or that session's reply to it, which appends
 *    `message.created` or `message.answered` (`internal/dispatch/api/messages.go`).
 *
 *  The fake Envoy's roster is not written: it changes the fixture and appends no live event.
 *  The writer keeps its own pace, one write each 1/9.2 s however long the writes before it take,
 *  with a refused write tried again on another target in the same tick, and counts what it wrote;
 *  at its stop it also counts the events the server's log holds since its start, the reading that
 *  says what the page received.
 */
import { setTimeout as sleep } from "node:timers/promises";

import { MAX_ISSUE_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";

import type { Actor } from "../web/src/api/types";
import {
  baseUrl,
  createAgentMessage,
  createComment,
  e2eAgentToken,
  editAsk,
  listIssueAsks,
  patchIssue,
  replyToMessageDelivery,
} from "./api";
import type { ShapeCounts } from "./issues-list-speed";

/** Ten times today's live events a second (R2). */
export const WRITER_EVENTS_PER_SECOND = 9.2;

/** The writes at once at most: a tick that finds this many still out is a missed write, which
 *  the rate the row asserts counts against the writer. */
const MOST_IN_FLIGHT = 48;

/** How many maximum-sized pages of board order supply the writer's issue targets. */
const ISSUE_PAGES = 8;

/** The open asks the writer writes to, read from the sampled issues' threads. */
const ASKS_WANTED = 200;

/** The label the writer puts on an issue and takes off again. */
const WRITER_LABEL = "speed-writer";

/** The two statuses the writer moves an issue between. */
const WRITER_STATUSES = ["backlog", "todo"];

interface IssueTarget {
  readonly key: string;
  readonly title: string;
  status: string;
  labels: string[];
  writes: number;
}

interface AskTarget {
  readonly id: string;
  readonly issue: string;
  readonly question: string;
  writes: number;
}

/** What the writer did, and what the server's log holds of it. */
interface WriterTally {
  readonly seconds: number;
  readonly ticks: number;
  readonly written: number;
  readonly missed: number;
  readonly perSecond: number;
  readonly byWrite: Readonly<Record<string, { written: number; refused: number }>>;
  readonly refusals: readonly string[];
  readonly logged: { readonly events: number; readonly byType: Readonly<Record<string, number>> };
}

interface LiveWriter {
  /** Stops the writer, waits for every write still out, and reads the log since its start. */
  stop(): Promise<WriterTally>;
}

/** A read as the shared agent bearer, the seed's own credential, which sees every project. */
async function agentRead(path: string): Promise<unknown> {
  const response = await fetch(new URL(path, baseUrl), {
    headers: { Authorization: `Bearer ${e2eAgentToken}` },
  });
  if (!response.ok)
    throw new Error(`GET ${path} failed: ${response.status} ${await response.text()}`);
  return response.json();
}

/** The `items` of a v2 list answer, each an object. */
function itemsOf(answer: unknown, path: string): Record<string, unknown>[] {
  if (typeof answer !== "object" || answer === null || !("items" in answer)) {
    throw new Error(`GET ${path} answered no items`);
  }
  const { items } = answer;
  if (!Array.isArray(items)) throw new Error(`GET ${path} answered items that are no list`);
  return items.filter(
    (item): item is Record<string, unknown> => typeof item === "object" && item !== null
  );
}

/** A deterministic source of numbers in [0, 1) (mulberry32), so two runs write alike. */
function randomFrom(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = Math.imul(state ^ (state >>> 15), state | 1);
    mixed ^= mixed + Math.imul(mixed ^ (mixed >>> 7), mixed | 61);
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4_294_967_296;
  };
}

/** The id of the newest event of the log, the writer's start. */
async function newestEvent(): Promise<number> {
  const path = "/api/v2/events?sort=-id&limit=1";
  const [newest] = itemsOf(await agentRead(path), path);
  return typeof newest?.id === "number" ? newest.id : 0;
}

/** The events of the log after `after`, by type, paged forward until a page comes back short. */
async function eventsAfter(after: number): Promise<WriterTally["logged"]> {
  const byType: Record<string, number> = {};
  let events = 0;
  for (let from = after; ; ) {
    const path = `/api/v2/events?after=${from}&limit=1000`;
    const page = itemsOf(await agentRead(path), path);
    for (const event of page) {
      events += 1;
      const type = typeof event.type === "string" ? event.type : "unknown";
      byType[type] = (byType[type] ?? 0) + 1;
      if (typeof event.id === "number") from = Math.max(from, event.id);
    }
    if (page.length < 1000) return { byType, events };
  }
}

/** Reads the writer's targets through the server and starts it writing. */
export async function startLiveWriter(counts: ShapeCounts, seed: number): Promise<LiveWriter> {
  const origin = new URL(baseUrl);
  if (origin.protocol !== "http:" || origin.hostname !== "127.0.0.1") {
    throw new Error("the scale writer needs the loopback Dispatch harness");
  }
  const random = randomFrom(seed);
  const drawFrom = <T>(from: readonly T[]): T => from[Math.floor(random() * from.length)];
  const sessions = Array.from(
    { length: counts.sessions },
    // The seed's session ids (`planSessions`, packages/envoy/cmd/dispatch-seed/plan.go).
    (_, index) => `seed-session-${String(index + 1).padStart(5, "0")}`
  );
  const sessionActor = (): Actor => ({ id: drawFrom(sessions), kind: "session" });

  // Read board order in maximum-sized pages at offsets spread over the whole list, each kept
  // in its order, so a rank write names two neighbours the server holds in order.
  const pages: IssueTarget[][] = [];
  for (let index = 0; index < ISSUE_PAGES; index += 1) {
    const offset = Math.floor(random() * Math.max(1, counts.issues - MAX_ISSUE_PAGE_LIMIT));
    const path = `/api/v2/issues?sort=rank&limit=${MAX_ISSUE_PAGE_LIMIT}&offset=${offset}`;
    pages.push(
      itemsOf(await agentRead(path), path).map((item) => ({
        key: String(item.key),
        labels: Array.isArray(item.labels) ? item.labels.map(String) : [],
        status: String(item.status),
        title: String(item.title),
        writes: 0,
      }))
    );
  }
  const issues = pages.flat();
  if (issues.length === 0) throw new Error("the writer read no issue of the seeded shape");

  const asks: AskTarget[] = [];
  for (const issue of issues) {
    if (asks.length >= ASKS_WANTED) break;
    for (const ask of await listIssueAsks(issue.key, { as: "agent" })) {
      if (ask.state !== "open" || ask.block_id || ask.kind === "approval") continue;
      asks.push({ id: ask.id, issue: issue.key, question: ask.question, writes: 0 });
    }
  }
  if (asks.length === 0) throw new Error("the writer found no open ask on the sampled issues");
  const sent = new Map<string, string[]>();

  /** A message from the reader to a seeded session, which the agent writes reply to. */
  const sendMessage = async (): Promise<void> => {
    const session = drawFrom(sessions);
    const message = await createAgentMessage(session, {
      body: "How far along is it?",
      delivery: "aside",
    });
    sent.set(session, [...(sent.get(session) ?? []), message.id]);
  };
  const kinds: readonly {
    readonly name: string;
    readonly weight: number;
    readonly writes: Readonly<Record<string, () => Promise<void>>>;
  }[] = [
    {
      name: "issue",
      weight: counts.issues,
      writes: {
        label: async () => {
          const issue = drawFrom(issues);
          const labels = issue.labels.includes(WRITER_LABEL)
            ? issue.labels.filter((label) => label !== WRITER_LABEL)
            : [...issue.labels, WRITER_LABEL];
          await patchIssue(issue.key, { labels }, { actor: sessionActor(), as: "agent" });
          issue.labels = labels;
        },
        rank: async () => {
          const moved = drawFrom(issues);
          const into = drawFrom(pages.filter((page) => page.length >= 3));
          const at = 1 + Math.floor(random() * (into.length - 2));
          const [above, below] = [into[at - 1], into[at]];
          if (above === moved || below === moved) throw new Error("the move would stay in place");
          await patchIssue(
            moved.key,
            { rank: { after: above.key, before: below.key } },
            { actor: sessionActor(), as: "agent" }
          );
          for (const page of pages) {
            const was = page.indexOf(moved);
            if (was !== -1) page.splice(was, 1);
          }
          into.splice(into.indexOf(below), 0, moved);
        },
        status: async () => {
          const issue = drawFrom(
            issues.filter((candidate) => WRITER_STATUSES.includes(candidate.status))
          );
          if (issue === undefined) throw new Error("no sampled issue is in backlog or todo");
          const status = WRITER_STATUSES.find((other) => other !== issue.status) ?? "todo";
          await patchIssue(issue.key, { status }, { actor: sessionActor(), as: "agent" });
          issue.status = status;
        },
        title: async () => {
          const issue = drawFrom(issues);
          issue.writes += 1;
          await patchIssue(
            issue.key,
            { title: `${issue.title} (writer ${issue.writes})` },
            { actor: sessionActor(), as: "agent" }
          );
        },
      },
    },
    {
      name: "ask",
      weight: counts.asks,
      writes: {
        edit: async () => {
          const ask = drawFrom(asks);
          ask.writes += 1;
          await editAsk(ask.id, { question: `${ask.question} (writer ${ask.writes})` });
        },
        reply: async () => {
          const ask = drawFrom(asks);
          ask.writes += 1;
          await createComment(ask.issue, { ask_id: ask.id, body: `Writer reply ${ask.writes}.` });
        },
      },
    },
    {
      name: "agent",
      weight: counts.sessions,
      writes: {
        message: sendMessage,
        reply: async () => {
          const [session, waiting] = [...sent].find(([, ids]) => ids.length > 0) ?? [];
          const id = waiting?.shift();
          if (session === undefined || id === undefined) return sendMessage();
          await replyToMessageDelivery(
            id,
            { attempt: 1, body: "Done." },
            { id: session, kind: "session" }
          );
        },
      },
    },
  ];
  const weights = kinds.reduce((sum, kind) => sum + kind.weight, 0);

  const byWrite: Record<string, { written: number; refused: number }> = {};
  const refusals: string[] = [];
  let written = 0;
  let missed = 0;
  let ticks = 0;

  /** One tick's write: a kind by its share, a write of that kind, and up to two more targets
   *  where the server refuses one, so a refusal costs the rate nothing. */
  const writeOnce = async (): Promise<void> => {
    let draw = random() * weights;
    let kind = kinds[0];
    for (const candidate of kinds) {
      kind = candidate;
      draw -= candidate.weight;
      if (draw < 0) break;
    }
    const [name, run] = drawFrom(Object.entries(kind.writes));
    const label = `${kind.name} ${name}`;
    byWrite[label] ??= { refused: 0, written: 0 };
    const tally = byWrite[label];
    for (let attempt = 0; attempt < 3; attempt += 1) {
      try {
        await run();
        tally.written += 1;
        written += 1;
        return;
      } catch (error) {
        tally.refused += 1;
        if (refusals.length < 50) refusals.push(`${label}: ${String(error).slice(0, 300)}`);
      }
    }
  };

  const since = await newestEvent();
  const started = performance.now();
  const interval = 1_000 / WRITER_EVENTS_PER_SECOND;
  const out = new Set<Promise<void>>();
  let stopping = false;
  const loop = (async () => {
    while (!stopping) {
      const wait = started + ticks * interval - performance.now();
      // The writer's own pace, one write each 1/9.2 s: R2's live events at ten times today's.
      if (wait > 0) await sleep(wait);
      if (stopping) break;
      ticks += 1;
      if (out.size >= MOST_IN_FLIGHT) {
        missed += 1;
        continue;
      }
      const one: Promise<void> = writeOnce().finally(() => out.delete(one));
      out.add(one);
    }
  })();

  return {
    async stop() {
      stopping = true;
      await loop;
      await Promise.all(out);
      const seconds = (performance.now() - started) / 1_000;
      return {
        byWrite,
        logged: await eventsAfter(since),
        missed,
        perSecond: written / seconds,
        refusals,
        seconds,
        ticks,
        written,
      };
    },
  };
}
