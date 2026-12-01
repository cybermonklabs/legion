/**
 * The question-map load of one open issue, measured in a real browser on the real server: how
 * many `GET /api/v1/references/questions` requests the page makes for each event, by event class.
 *
 * The page is the Conversation of issue A (`/issues/<A>/conversation`), on the issue page a
 * reader has unless they chose the new one: it draws every comment, asks and messages list whole,
 * and each comment that writes a `#` candidate reads the question map of its source there
 * (`useTextReferences`). The new page's rows read none (`node-row-words`), so a reader there
 * makes no such request to count.
 *
 * The data has a shape, named by `DISPATCH_E2E_QUESTION_MAP_SHAPE` (`SHAPES` below): `ci`, the
 * default, which the browser lane runs; `production`, the shape of a large issue in production,
 * which a measurement runs on the build before a change and the build after it; and `empty`, whose
 * comments write no `#` candidate, so the load reads no question map of a source and the row says
 * UNKNOWN rather than passing on a page that made no request it could count.
 *
 * Each class window opens and closes the same way, and no wait in it is a fixed time. It opens
 * with the page clock moved `SETTLE_MS` on, so no fetch of the window before holds a query inside
 * the scheduler's interval, and then held still. Then the class write, as bob, and the `/ws/live`
 * frames of every event that write makes: an answer to a block ask makes two, the answer and the
 * version its settlement writes, 250 ms on in this harness (`DISPATCH_TEST_SETTLE_DELAY`,
 * `e2e/run-server.sh`). Then a comment by bob on A that writes no `#` candidate, which reads no
 * question map on either build, and its frame. The clock runs `SETTLE_MS`, by which every refresh
 * those events asked for has started, and flows again; the comment is drawn, and every
 * question-map request the page sent has its answer.
 *
 * Each question-map request counts against one document: a `kind=artifact` read against its
 * `id`, and a read of a source against the `document` its answer names (`documentOf`). A request
 * whose answer names no document fails the window. The window's requests to each document are
 * then held to the window's events whose question-map rule names that document
 * (`questionMapTargets`: a version's document, and a block ask's event's document, which no event of
 * an ask on no block names; `eventDocumentOf` mirrors it): the bound allows one request for each
 * such event and none for any other document.
 *
 * The clock stands still while the events arrive so that every event of one class write lands in
 * one batch of the event feed (`BATCH_WINDOW_MS`), whenever the server delivers it and whatever
 * else the page's main thread is doing: with the clock flowing, an answer's two events fall into
 * one batch or two from run to run, and the window's count changes with them. A count that holds
 * still says what the events are and not when each frame came.
 * In production the settlement comes 2 s after the answer (the document service's default), so
 * there the two land in two batches, and a page that reads once for each event reads twice,
 * which the per-event bound allows.
 *
 * The row prints one line, `question-map-load {json}`, before it asserts anything, so a build
 * that breaks a bound prints its counts too. The bounds are the one above for each event; for a
 * hidden page, no request while it is hidden and one read of A's spec once it shows; and for the
 * entry chunk, `br`, with a `Vary` that names `Accept-Encoding`.
 *
 * The separate compatibility row keeps real clocks running for eight future-type events at a
 * 7.5-second cadence. It counts every GET in each event's refresh window, synchronizing with the
 * app's own credential-poll interval so independent polling stays between those windows. It
 * prints the real event ids and each window's reads before checking their exact scope.
 */

import { setTimeout as delay } from "node:timers/promises";
import { BATCH_WINDOW_MS } from "../web/src/api/event-feed";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import { CREDENTIAL_POLL_INTERVAL_MS } from "../web/src/features/credentials/pending";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createPriority,
  createProject,
  editArtifact,
  getAsk,
  getIssue,
  patchIssue,
  putIssueState,
  rotateLiveSockets,
} from "./api";
import { issueReferenceName } from "./reference-surfaces";
import { expect, type Page, type Request, type Response, test } from "./test";
import { watchTraffic } from "./traffic";
import { asUser } from "./users";

/** One shape of the seeded issue A. */
interface Shape {
  /** Comments on A, written before the page opens. */
  readonly comments: number;
  /** How many of them write a `#` candidate: half `#q1` to `#q3`, half pull-request numbers. */
  readonly candidates: number;
  /** Asks on A with no question block. */
  readonly asks: number;
  /** The bytes of A's spec as it is written, its three question blocks among them. */
  readonly specBytes: number;
  /** How many times each event class is written. */
  readonly repeats: number;
  /** The row's own budget, where the suite's 60 s is too short for what the shape seeds and
   *  writes; absent, the row runs under the suite's. */
  readonly timeoutMs?: number;
}

/** `production` is the shape of a large issue in production: 463 comments, 152 of which write a
 *  `#` candidate, 60 asks - the 57 below and the spec's three block asks - and a spec of 45,793
 *  bytes, with three question blocks added so the events of a block can be measured. It seeds and
 *  writes far more than `ci`, so its row takes a budget of its own. */
const SHAPES: Readonly<Record<string, Shape>> = {
  ci: { asks: 4, candidates: 12, comments: 24, repeats: 2, specBytes: 4_096 },
  empty: { asks: 4, candidates: 0, comments: 24, repeats: 2, specBytes: 4_096 },
  production: {
    asks: 57,
    candidates: 152,
    comments: 463,
    repeats: 5,
    specBytes: 45_793,
    timeoutMs: 300_000,
  },
};

/** The shape `DISPATCH_E2E_QUESTION_MAP_SHAPE` names (`ci` when it names none), with its name. It
 *  sets the calling row's budget to the shape's own, else to `rowTimeoutMs`, a row's budget for a
 *  shape that names none, else leaves the suite's. */
function selectedShape(rowTimeoutMs?: number): { shape: Shape; shapeName: string } {
  const shapeName = process.env.DISPATCH_E2E_QUESTION_MAP_SHAPE || "ci";
  const shape = SHAPES[shapeName];
  if (shape === undefined) {
    throw new Error(
      `DISPATCH_E2E_QUESTION_MAP_SHAPE is ${shapeName}, which is none of ${Object.keys(SHAPES).join(", ")}`
    );
  }
  const timeoutMs = shape.timeoutMs ?? rowTimeoutMs;
  if (timeoutMs !== undefined) test.setTimeout(timeoutMs);
  return { shape, shapeName };
}

/** The page time after the closing comment's frame by which every refresh the events before it
 *  asked for has started, and past which each window opens: the feed's batch window, plus the
 *  scheduler's interval between two fetches of one query, plus 1. */
const SETTLE_MS = BATCH_WINDOW_MS + MIN_REFETCH_INTERVAL_MS + 1;

const BOB = { login: "bob" } as const;

/** The question blocks of A's spec, and B's one. */
const A_BLOCKS = ["q1", "q2", "q3"] as const;
const B_BLOCK = "qb";

/** The event classes, in the order each round writes them. */
const CLASSES = [
  "b_spec_version",
  "b_ask_without_block",
  "b_block_ask_opened",
  "b_close_and_reopen",
  "a_spec_version",
  "a_block_ask_answer",
] as const;
type EventClass = (typeof CLASSES)[number];

/** One `GET /api/v1/references/questions` the page sent, and, once it has its answer, the
 *  document it counts against: its own `id` for a `kind=artifact` read, the `document` its answer
 *  names for a read of a source, and null for a request whose answer names none (a failed request,
 *  a refusal, or a source whose text belongs to no document). */
interface MapRequest {
  readonly kind: string;
  readonly id: string;
  answered: boolean;
  document: string | null;
}

/** One event the page's `/ws/live` socket carried: its type, its payload's `id`, and the document
 *  whose question map it can change (`eventDocumentOf`). */
interface FeedEvent {
  readonly type: string;
  readonly id: unknown;
  readonly document: unknown;
}

/** The ask events whose document is their block's or their anchor's (`eventDocument` in
 *  `web/src/api/event-refresh.ts`). */
const DOCUMENT_ASK_EVENTS: Readonly<Record<string, true>> = {
  "ask.anchor_refreshed": true,
  "ask.answered": true,
  "ask.edited": true,
  "ask.handed_back": true,
  "ask.opened": true,
  "ask.resolved": true,
};

/** An event a class write makes, which the window waits for before it closes. */
interface ExpectedEvent {
  readonly what: string;
  readonly match: (event: FeedEvent) => boolean;
}

const FILLER =
  "the ledger and the mirror each keep a clock of their own, and a reader compares the two. ";

/** A spec of exactly `bytes` bytes: a heading, prose, and the question blocks `blocks`. The prose
 *  writes no `#` and no word shaped like an issue key, so the spec cites nothing. */
function specOf(title: string, bytes: number, blocks: readonly string[]): string {
  const head = `# ${title}\n\n`;
  const tail = blocks
    .map(
      (id) =>
        `:::ask{#${id} urgency="med" multiple="false"}\nWhich way does ${id} settle?\n\n- Yes\n- No\n:::\n`
    )
    .join("\n");
  const room = bytes - head.length - tail.length - 2;
  const paragraphs: string[] = [];
  for (let size = 0, n = 1; size < room; n += 1) {
    const paragraph = `Paragraph ${n}: ${FILLER.repeat(3).trimEnd()}\n\n`;
    paragraphs.push(paragraph);
    size += paragraph.length;
  }
  const prose = paragraphs.join("").slice(0, room).trimEnd().padEnd(room, ".");
  const spec = `${head}${prose}\n\n${tail}`;
  if (Buffer.byteLength(spec) !== bytes) {
    throw new Error(`the spec is ${Buffer.byteLength(spec)} bytes, not ${bytes}`);
  }
  return spec;
}

/** The body of comment `index` of `shape`: the candidates spread evenly over the comments, and
 *  every other candidate a question id, the rest pull-request numbers. */
function commentBody(shape: Shape, index: number): string {
  const before = Math.floor((index * shape.candidates) / shape.comments);
  const through = Math.floor(((index + 1) * shape.candidates) / shape.comments);
  if (through === before) {
    return `Note ${index}: the ledger and the mirror agree on this one.`;
  }
  return before % 2 === 0
    ? `Note ${index}: see #${A_BLOCKS[(before / 2) % A_BLOCKS.length]} for the decision.`
    : `Note ${index}: the fix landed in #${6224 + before}.`;
}

/** Every question-map request `page` sends, in order, each marked once it has its answer and the
 *  document it counts against has been read from that answer. */
function recordMapRequests(page: Page): MapRequest[] {
  const sent: MapRequest[] = [];
  const byRequest = new Map<Request, MapRequest>();
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() !== "GET" || url.pathname !== "/api/v1/references/questions") return;
    const entry: MapRequest = {
      answered: false,
      document: null,
      id: url.searchParams.get("id") ?? "",
      kind: url.searchParams.get("kind") ?? "",
    };
    sent.push(entry);
    byRequest.set(request, entry);
  });
  page.on("requestfinished", async (request) => {
    const entry = byRequest.get(request);
    if (entry === undefined) return;
    const response = await request.response();
    const ok = response?.ok() === true;
    const answer: unknown = ok ? await response?.json().catch(() => undefined) : undefined;
    entry.document = documentOf(entry, ok, answer);
    entry.answered = true;
  });
  page.on("requestfailed", (request) => {
    const entry = byRequest.get(request);
    if (entry !== undefined) entry.answered = true;
  });
  return sent;
}

/** The document a question-map request counts against: an answered `kind=artifact` read's own
 *  `id`, and a read of a source the `document` its answer names; null where a request has no
 *  answer or its answer names no document. */
function documentOf(
  request: Pick<MapRequest, "id" | "kind">,
  ok: boolean,
  answer: unknown
): string | null {
  if (!ok) return null;
  if (request.kind === "artifact") return request.id;
  const named = field(answer, "document");
  return typeof named === "string" && named !== "" ? named : null;
}

/** `value[key]` where `value` is an object, else undefined: a read of a frame's JSON, which no
 *  type here describes. */
function field(value: unknown, key: string): unknown {
  return typeof value === "object" && value !== null ? Reflect.get(value, key) : undefined;
}

/** The document whose question map an event can change, as the page's rule reads the event: a
 *  version's own document, and a block ask's event's block document, or its anchor document where
 *  it names no block document (`questionMapTargets`, `web/src/api/event-refresh.ts`). Undefined
 *  for every other event, an event of an ask on no block among them. */
function eventDocumentOf(type: string, payload: unknown): unknown {
  if (type === "artifact.version") return field(payload, "artifact_id");
  if (!Object.hasOwn(DOCUMENT_ASK_EVENTS, type) || typeof field(payload, "block_id") !== "string") {
    return undefined;
  }
  return (
    field(field(payload, "block_artifact"), "id") ?? field(field(payload, "anchor"), "artifact_id")
  );
}

/** Every event the page's `/ws/live` sockets carry, in order: a reconnect's socket too. */
function recordFeedEvents(page: Page): FeedEvent[] {
  const events: FeedEvent[] = [];
  page.on("websocket", (socket) => {
    if (new URL(socket.url()).pathname !== "/ws/live") return;
    socket.on("framereceived", ({ payload }) => {
      const frame: unknown = JSON.parse(String(payload));
      if (field(frame, "type") !== "event") return;
      const event = field(frame, "event");
      const type = field(event, "type");
      if (typeof type !== "string") return;
      const body = field(event, "payload");
      events.push({ document: eventDocumentOf(type, body), id: field(body, "id"), type });
    });
  });
  return events;
}

/** Every response under `/assets/` the page receives, by path. */
function recordAssets(page: Page): Map<string, Response> {
  const assets = new Map<string, Response>();
  page.on("response", (response) => {
    const path = new URL(response.url()).pathname;
    if (path.startsWith("/assets/")) assets.set(path, response);
  });
  return assets;
}

/** Waits until an event `match` names has arrived at or after `from`. */
async function eventArrived(
  events: readonly FeedEvent[],
  from: number,
  { match, what }: ExpectedEvent
): Promise<void> {
  await expect
    .poll(() => events.slice(from).some(match), { message: `no /ws/live frame of ${what}` })
    .toBe(true);
}

/** Waits until every question-map request the page sent has its answer. */
async function everyMapAnswered(requests: readonly MapRequest[], when: string): Promise<void> {
  await expect
    .poll(() => requests.filter((request) => !request.answered).length, {
      message: `${when}: a question-map request the page sent has no answer`,
    })
    .toBe(0);
}

function versionOf(artifact: string, what: string): ExpectedEvent {
  return {
    match: (event) => event.type === "artifact.version" && event.document === artifact,
    what,
  };
}

function eventOf(type: string, id: string, what: string): ExpectedEvent {
  return { match: (event) => event.type === type && event.id === id, what };
}

/** Inserts one paragraph at the end of document `artifact`, as bob. */
async function writeVersion(artifact: string, words: string): Promise<void> {
  await editArtifact(
    artifact,
    { ops: [{ after: "end", markdown: `${words}\n`, op: "insert" }] },
    BOB
  );
}

/** Sets the page's `document.visibilityState`, as a tab put behind another and brought back,
 *  and tells the page as the browser does: `visibilitychange` on `document`, which bubbles to
 *  `window`, where TanStack's `focusManager` listens. */
async function setHidden(page: Page, hidden: boolean): Promise<void> {
  await page.evaluate((hide) => {
    if (hide) {
      Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
    } else {
      Reflect.deleteProperty(document, "visibilityState");
    }
    document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
  }, hidden);
}

// SLOW(>=2s): the shape's issue is seeded through the API (24 comments at `ci`), the page loads
// it, and each of the twelve windows of the six classes at `ci` and the hidden and shown steps
// waits for real writes, their frames and the page's refreshes, and runs the page clock past the
// refresh interval twice.
test("question-map requests for each event, by event class, and the entry chunk in brotli", async ({
  browser,
}) => {
  const { shape, shapeName } = selectedShape();

  await createProject({ key: "CORE", name: "Core" });
  const a = await createIssue({
    project: "CORE",
    spec: specOf("Issue A", shape.specBytes, A_BLOCKS),
    title: "Issue A",
  });
  // B's spec shares A's prose, which the duplicate check would refuse it for.
  const b = await createIssue({
    force: true,
    project: "CORE",
    spec: specOf("Issue B", 1_024, [B_BLOCK]),
    title: "Issue B",
  });
  const blockAsks = async (key: string) =>
    ((await getIssue(key)).open_asks ?? []).filter((ask) => ask.block_id !== null);
  await expect
    .poll(async () => (await blockAsks(a.key)).length, { message: "A's question blocks settle" })
    .toBe(A_BLOCKS.length);
  await expect
    .poll(async () => (await blockAsks(b.key)).length, { message: "B's question block settles" })
    .toBe(1);
  const answered = (await blockAsks(a.key)).find((ask) => ask.block_id === A_BLOCKS[0]);
  if (answered === undefined) throw new Error(`A holds no ask of block ${A_BLOCKS[0]}`);
  for (let index = 0; index < shape.asks; index += 1) {
    await createAsk(a.key, { question: `Open question ${index}: which reader goes first?` });
  }
  const comments: string[] = [];
  for (let index = 0; index < shape.comments; index += 1) {
    comments.push((await createComment(a.key, { body: commentBody(shape, index) })).id);
  }
  const lastComment = comments.at(-1) ?? "";

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const requests = recordMapRequests(page);
    const events = recordFeedEvents(page);
    const assets = recordAssets(page);

    /** Opens a window: the page clock moves `SETTLE_MS` on, past the interval of every fetch
     *  before it, and then stands still, so every event that reaches the page until the close
     *  runs the clock lands in one batch (the head comment). */
    const openWindow = async () => {
      const pageNow = await page.evaluate(() => Date.now());
      await page.clock.pauseAt(pageNow + SETTLE_MS);
    };
    /** Closes a window: a comment by bob that writes no `#` candidate and its frame, the clock
     *  run `SETTLE_MS` and let flow, the comment drawn and every question-map request answered. */
    let closings = 0;
    const closeWindow = async (when: string) => {
      closings += 1;
      const from = events.length;
      const closing = await createComment(
        a.key,
        { body: `Closing note ${closings}: nothing in it names a question.` },
        BOB
      );
      await eventArrived(events, from, eventOf("comment.created", closing.id, `${when}'s close`));
      await page.clock.runFor(SETTLE_MS);
      await page.clock.resume();
      await expect(
        page.locator(`[data-turn="comment:${closing.id}"]`),
        `${when}'s closing comment`
      ).toBeVisible();
      await everyMapAnswered(requests, when);
    };

    // The load, and the asset step: the module script index.html names, as Chromium fetched it.
    const opened = await page.goto(`/issues/${a.key}/conversation`);
    const html = (await opened?.text()) ?? "";
    const entry = /<script\b[^>]*\btype="module"[^>]*\bsrc="([^"]+)"/.exec(html)?.[1];
    if (entry === undefined) throw new Error("index.html names no module script");
    await expect(page.getByRole("list", { name: "Conversation turns" })).toBeVisible();
    await expect.poll(() => assets.has(entry), { message: `no answer to ${entry}` }).toBe(true);
    const entryHeaders = (await assets.get(entry)?.allHeaders()) ?? {};
    await page.clock.runFor(SETTLE_MS);
    await expect(
      page.locator(`[data-turn="comment:${lastComment}"]`),
      "the load draws the last comment"
    ).toBeVisible();
    await everyMapAnswered(requests, "the load");
    const load = [...requests];
    const sourceReads = load.filter((request) => request.kind !== "artifact").length;
    if (sourceReads === 0) {
      const unknown = `UNKNOWN: the page read no question map of a source (shape ${shapeName}, ${shape.candidates} of ${shape.comments} comments write a # candidate)`;
      console.log(unknown);
      throw new Error(unknown);
    }

    // The class windows, `repeats` rounds of the six classes in their order.
    const specA = a.primary_artifact_id;
    const specB = b.primary_artifact_id;
    const writes: Record<EventClass, (round: number) => Promise<readonly ExpectedEvent[]>> = {
      a_block_ask_answer: async (round) => {
        const { ask } = await getAsk(answered.id);
        await answerAsk(
          answered.id,
          {
            expected_edited_at: ask.edited_at,
            ...(ask.answer?.at === undefined ? {} : { expected_answer_at: ask.answer.at }),
            selected: [round % 2 === 0 ? "Yes" : "No"],
          },
          BOB
        );
        return [
          eventOf("ask.answered", answered.id, `the answer of round ${round}`),
          versionOf(specA, `the version the answer of round ${round} settles`),
        ];
      },
      a_spec_version: async (round) => {
        await writeVersion(specA, `A's version note ${round}.`);
        return [versionOf(specA, `A's version of round ${round}`)];
      },
      b_ask_without_block: async (round) => {
        const ask = await createAsk(b.key, { question: `Plain question ${round} on B?` }, BOB);
        return [eventOf("ask.opened", ask.id, `B's ask of round ${round}`)];
      },
      // A question block added to B's spec: its version, and the ask.opened its settlement
      // writes, which names B's spec as the block's document.
      b_block_ask_opened: async (round) => {
        await writeVersion(
          specB,
          `:::ask{#${B_BLOCK}${round + 1} urgency="med" multiple="false"}\nWhich colour does round ${round} of B take?\n\n- Red\n- Blue\n:::`
        );
        return [
          versionOf(specB, `B's block version of round ${round}`),
          {
            match: (event) => event.type === "ask.opened",
            what: `the ask.opened of B's block of round ${round}`,
          },
        ];
      },
      // Issue B closed and reopened: the close withdraws B's open asks and the reopen restores
      // them, and each ask event of a block ask names B's spec as the block's document.
      b_close_and_reopen: async (round) => {
        await patchIssue(b.key, { status: "done" }, BOB);
        await patchIssue(b.key, { status: "todo" }, BOB);
        return [
          {
            match: (event) => event.type === "ask.resolved" && event.document === specB,
            what: `the close's withdrawal of a block ask of B, round ${round}`,
          },
          {
            match: (event) => event.type === "ask.opened" && event.document === specB,
            what: `the reopen's restoration of a block ask of B, round ${round}`,
          },
        ];
      },
      b_spec_version: async (round) => {
        await writeVersion(specB, `B's version note ${round}.`);
        return [versionOf(specB, `B's version of round ${round}`)];
      },
    };
    /** A document as the line names it: A's and B's specs by name, any other by its id, and a
     *  request whose answer named none as `no_document`. */
    const label = (document: unknown): string =>
      document === specA
        ? "A_spec"
        : document === specB
          ? "B_spec"
          : typeof document === "string"
            ? document
            : "no_document";
    // Each window, round by round: its requests, those requests by the document each counts
    // against, its events with the document each one's question-map rule names, and how many of
    // those name A's spec, the one document the page shows.
    const windows: Record<
      EventClass,
      {
        requests: number[];
        a_spec_events: number[];
        documents: Record<string, number>[];
        events: { type: string; document: string | null }[][];
      }
    > = {
      b_spec_version: { a_spec_events: [], documents: [], events: [], requests: [] },
      b_ask_without_block: { a_spec_events: [], documents: [], events: [], requests: [] },
      b_block_ask_opened: { a_spec_events: [], documents: [], events: [], requests: [] },
      b_close_and_reopen: { a_spec_events: [], documents: [], events: [], requests: [] },
      a_spec_version: { a_spec_events: [], documents: [], events: [], requests: [] },
      a_block_ask_answer: { a_spec_events: [], documents: [], events: [], requests: [] },
    };
    for (let round = 0; round < shape.repeats; round += 1) {
      for (const name of CLASSES) {
        await openWindow();
        const from = requests.length;
        const fromEvent = events.length;
        for (const awaited of await writes[name](round)) {
          await eventArrived(events, fromEvent, awaited);
        }
        await closeWindow(`${name} of round ${round}`);
        const sent = requests.slice(from);
        const seen = events.slice(fromEvent);
        const documents: Record<string, number> = {};
        for (const request of sent) {
          const key = label(request.document);
          documents[key] = (documents[key] ?? 0) + 1;
        }
        windows[name].requests.push(sent.length);
        windows[name].documents.push(documents);
        windows[name].events.push(
          seen.map((event) => ({
            document: event.document === undefined ? null : label(event.document),
            type: event.type,
          }))
        );
        windows[name].a_spec_events.push(seen.filter((event) => event.document === specA).length);
      }
    }

    // The hidden step: three versions of A's spec reach a hidden page, in a window that opens as
    // a class window does and closes with no comment, since a page that holds every read while
    // it is hidden draws none.
    const hiddenFrom = requests.length;
    const hiddenEvents = events.length;
    await setHidden(page, true);
    await openWindow();
    for (let index = 0; index < 3; index += 1) {
      await writeVersion(specA, `A's hidden version note ${index}.`);
    }
    const hiddenVersions = versionOf(specA, "A's versions while hidden").match;
    await expect
      .poll(() => events.slice(hiddenEvents).filter(hiddenVersions).length, {
        message: "the three versions written while the page is hidden reach it",
      })
      .toBe(3);
    await page.clock.runFor(SETTLE_MS);
    await page.clock.resume();
    await everyMapAnswered(requests, "the hidden step");
    const hidden = requests.length - hiddenFrom;
    // The shown step: the page shows again in a window of its own.
    await openWindow();
    const shownFrom = requests.length;
    await setHidden(page, false);
    await closeWindow("the shown step");
    const shown = requests.slice(shownFrom).map(({ id, kind }) => ({ id, kind }));

    const line = {
      shape: shapeName,
      comments: shape.comments,
      candidates: shape.candidates,
      repeats: shape.repeats,
      specs: { A_spec: specA, B_spec: specB },
      load: {
        document_reads: load.length - sourceReads,
        source_reads: sourceReads,
      },
      windows,
      hidden,
      on_show: shown.length,
      entry_chunk: {
        path: entry,
        content_encoding: entryHeaders["content-encoding"] ?? null,
        vary: entryHeaders.vary ?? null,
      },
    };
    console.log(`question-map-load ${JSON.stringify(line)}`);

    // Only now the bounds, so a build that breaks them has printed its counts. Each is soft, so
    // the row names every bound it breaks.
    expect.soft(line.entry_chunk.content_encoding, `${entry}'s content-encoding`).toBe("br");
    expect
      .soft(
        (line.entry_chunk.vary ?? "").split(",").map((name) => name.trim().toLowerCase()),
        `${entry}'s vary`
      )
      .toContain("accept-encoding");
    // For each event: each window's requests to one document are at most its events whose
    // question-map rule names that document, and a request whose answer names no document breaks
    // the window. B's events name no document the page shows, so a B window makes no request at
    // all.
    const none = Array.from({ length: shape.repeats }, () => 0);
    expect
      .soft(windows.b_spec_version.requests, "requests for a version of B's spec")
      .toEqual(none);
    expect
      .soft(windows.b_ask_without_block.requests, "requests for an ask opened on B")
      .toEqual(none);
    expect
      .soft(windows.b_block_ask_opened.requests, "requests for a question block added to B's spec")
      .toEqual(none);
    expect
      .soft(windows.b_close_and_reopen.requests, "requests for B's close and reopen")
      .toEqual(none);
    for (const name of CLASSES) {
      for (const [round, documents] of windows[name].documents.entries()) {
        const named = windows[name].events[round] ?? [];
        for (const [document, count] of Object.entries(documents)) {
          if (document === "no_document") {
            expect
              .soft(count, `${name} of round ${round}: requests whose answer names no document`)
              .toBe(0);
            continue;
          }
          const allowed = named.filter((event) => event.document === document).length;
          expect
            .soft(
              count,
              `${name} of round ${round}: requests to ${document}, against its ${allowed} events that name it`
            )
            .toBeLessThanOrEqual(allowed);
        }
      }
    }
    expect.soft(hidden, "question-map requests while the page is hidden").toBe(0);
    expect
      .soft(shown, "question-map requests once the page shows again")
      .toEqual([{ id: specA, kind: "artifact" }]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds the selected issue shape and measures real server writes spaced 7.5 seconds
// apart. Timers define the workload and observation windows, not waits for UI readiness.
test("unknown event types refresh only their issue over eight events per minute", async ({
  browser,
}) => {
  // Eight events 7.5 s apart take a minute on their own, more than the suite's 60 s.
  const { shape, shapeName } = selectedShape(120_000);
  const cadenceMs = 7_500;
  const pollPhaseMs = cadenceMs / 2;
  expect(
    CREDENTIAL_POLL_INTERVAL_MS >= cadenceMs &&
      CREDENTIAL_POLL_INTERVAL_MS % cadenceMs === 0 &&
      pollPhaseMs > SETTLE_MS,
    `Credential polling (${CREDENTIAL_POLL_INTERVAL_MS} ms) must be a positive multiple of ` +
      `the event cadence (${cadenceMs} ms), with half that cadence longer than the ` +
      `${SETTLE_MS} ms refresh window; rephase this row if either interval changes.`
  ).toBe(true);
  await createProject({ key: "CORE", name: "Core" });
  const shown = await createIssue({
    project: "CORE",
    title: "Compatibility source",
    spec: specOf("Compatibility", shape.specBytes, A_BLOCKS),
  });
  const changed = await createIssue({ project: "CORE", title: "Changed reference" });
  const unrelated = await createIssue({
    project: "CORE",
    title: "Unrelated reference",
    spec: "# Unrelated\n\n:::callout{#untouched}\nUnrelated cached block.\n:::\n",
  });
  const ask = await createAsk(unrelated.key, { question: "Unrelated cached question?" });
  const comment = await createComment(unrelated.key, { body: "Unrelated cached comment." });
  for (let index = 0; index < shape.asks; index += 1) {
    await createAsk(shown.key, { question: `Compatibility question ${index}?` });
  }
  for (let index = 0; index < shape.comments; index += 1) {
    await createComment(shown.key, { body: commentBody(shape, index) });
  }
  await createMessage(
    shown.key,
    {
      body: [
        `dispatch://${changed.key}`,
        `dispatch://${unrelated.key}`,
        `dispatch://${unrelated.key}/ask/${ask.id}`,
        `dispatch://${unrelated.key}/comment/${comment.id}`,
        `dispatch://${unrelated.key}/spec#b-untouched`,
      ].join("\n\n"),
    },
    BOB
  );
  await putIssueState(shown.key, { last_read_seq: (await getIssue(shown.key)).last_seq });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const { gets, quietFor } = watchTraffic(page);
    const rewritten: string[] = [];
    const resumes: string[] = [];
    const unscoped: string[] = [];
    let control = false;
    await page.routeWebSocket(
      (url) => url.pathname === "/ws/live",
      (route) => {
        const server = route.connectToServer();
        route.onMessage((message) => {
          const frame = JSON.parse(String(message));
          if (
            frame.type === "subscribe" &&
            frame.view?.kind === "events" &&
            frame.resume?.since !== undefined
          )
            resumes.push(frame.resume.since);
          server.send(message);
        });
        server.onMessage((message) => {
          const frame = JSON.parse(String(message));
          if (
            frame.type === "event" &&
            frame.event.type === "priority.updated" &&
            frame.event.payload.id === "compatibility-unscoped"
          ) {
            expect(frame.event.issue_key ?? null).toBeNull();
            expect(frame.event.artifact_id ?? null).toBeNull();
            expect(frame.event.project ?? "").toBe("");
            unscoped.push(frame.id);
            route.send(
              JSON.stringify({ ...frame, event: { ...frame.event, type: "future.global.changed" } })
            );
            return;
          }
          if (
            frame.type === "event" &&
            frame.event?.issue_key === changed.key &&
            frame.event.type === "issue.updated" &&
            !control
          ) {
            rewritten.push(frame.id);
            route.send(
              JSON.stringify({ ...frame, event: { ...frame.event, type: "future.issue.changed" } })
            );
          } else route.send(message);
        });
      }
    );
    await page.goto(`/issues/${shown.key}/conversation`);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    // The reference to `changed` draws its status mark and its key, its title in its accessible
    // name, so the title each read of it brings is read through that name.
    const changedReference = (title: string) =>
      turns.getByRole("link", { exact: true, name: issueReferenceName({ ...changed, title }) });
    await expect(changedReference(changed.title)).toBeVisible();
    await expect(turns).toContainText("Unrelated cached question?");
    await expect(turns).toContainText("Unrelated cached comment.");
    await expect(turns).toContainText("Unrelated cached block.");
    await expect
      .poll(() => gets.includes(`/api/v1/issues/${shown.key}/events?limit=1&order=desc`))
      .toBe(true);
    // Observe the normal refresh window before counting events, so reader-startup work cannot enter a measured event row.
    await delay(SETTLE_MS);
    await expect.poll(() => quietFor(0)).toBe(true);
    const loaded = [...gets];
    for (const path of [
      `/api/v1/issues/${unrelated.key}/summary`,
      `/api/v1/asks/${ask.id}`,
      `/api/v1/comments/${comment.id}`,
    ])
      expect(loaded, `the control must load ${path}`).toContain(path);
    const referenceReads = loaded.filter(
      (path) => new URL(path, "http://dispatch.test").pathname === "/api/v1/references"
    );
    expect(
      referenceReads.length,
      "the control must load an unrelated reference list"
    ).toBeGreaterThan(0);
    // Synchronize with the real independent broker poll, not a guessed delay from navigation.
    const credentialPoll = await page.waitForResponse(
      (response) =>
        response.request().method() === "GET" &&
        new URL(response.url()).pathname === "/api/v1/credential-requests" &&
        new URL(response.url()).searchParams.get("approver") === "me"
    );
    expect(credentialPoll.ok(), "the independent credential poll must complete normally").toBe(
      true
    );
    // Place each event midway between real polling ticks while every client timer keeps running.
    await delay(pollPhaseMs);
    await expect.poll(() => quietFor(0)).toBe(true);
    gets.length = 0;
    const started = performance.now();
    // A real workspace-level priority event carries no issue, document or project id.
    await createPriority(
      { id: "compatibility-unscoped", title: "Compatibility unscoped event" },
      BOB
    );
    await expect.poll(() => unscoped.length).toBe(1);
    await expect(page.getByRole("button", { name: "Reload", exact: true })).toBeVisible();
    // Watch a whole refresh window for forbidden reads; an empty synchronous queue alone cannot prove the event starts none.
    await delay(SETTLE_MS);
    expect(gets, "an unknown event with no identifiers starts no reads").toEqual([]);
    const rows: { event: number; at: number; reads: string[] }[] = [];
    for (let index = 0; index < 8; index += 1) {
      // Schedule real server writes seven and a half seconds apart; the client refresh timers must keep running between them.
      await delay(Math.max(0, started + (index + 1) * cadenceMs - performance.now()));
      const start = gets.length;
      const at = performance.now();
      await patchIssue(changed.key, { title: `Changed reference ${index}` }, BOB);
      await expect.poll(() => rewritten.length).toBe(index + 1);
      // Observe the entire refresh window, including delayed family reads, rather than ending when the first reference text changes.
      await delay(SETTLE_MS);
      await expect(changedReference(`Changed reference ${index}`)).toBeVisible();
      await expect.poll(() => quietFor(0)).toBe(true);
      rows.push({ event: index, at, reads: gets.slice(start) });
    }
    console.log(JSON.stringify({ compatibility: shapeName, events: rewritten, rows }));
    for (let index = 1; index < rows.length; index += 1) {
      expect(rows[index].at - rows[index - 1].at).toBeGreaterThanOrEqual(cadenceMs - 500);
      expect(rows[index].at - rows[index - 1].at).toBeLessThan(cadenceMs + 1_500);
    }
    const unrelatedReads = gets.filter(
      (path) => path.includes(unrelated.key) || path.includes(ask.id) || path.includes(comment.id)
    );
    const referenceReloads = gets.filter(
      (path) => new URL(path, "http://dispatch.test").pathname === "/api/v1/references"
    );
    expect(referenceReloads, "unknown events must not traverse unrelated reference lists").toEqual(
      []
    );
    expect(
      unrelatedReads,
      "unknown events must not traverse unrelated summaries, asks or comments"
    ).toEqual([]);
    expect(gets.filter((path) => path === `/api/v1/issues/${changed.key}/summary`)).toHaveLength(8);
    for (const row of rows) expect(row.reads).toEqual([`/api/v1/issues/${changed.key}/summary`]);
    await expect(page.getByRole("button", { name: "Reload", exact: true })).toBeVisible();
    await page.screenshot({ path: test.info().outputPath("unknown-event-reload.png") });
    // A rotation resumes from the unchanged real server id. A subsequent known event still lands.
    control = true;
    const lastId = rewritten.at(-1);
    await rotateLiveSockets();
    await expect.poll(() => resumes).toContain(lastId);
    await patchIssue(changed.key, { title: "Known correction after resume" }, BOB);
    // Keep the refresh timers running for their full window to prove a known correction still reaches the reopened reader.
    await delay(SETTLE_MS);
    await expect(changedReference("Known correction after resume")).toBeVisible();
  } finally {
    await alice.close();
  }
});
