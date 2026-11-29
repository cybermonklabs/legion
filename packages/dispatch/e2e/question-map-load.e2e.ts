/**
 * The question-map load of one open issue, measured in a real browser on the real server: how
 * many `GET /api/v1/references/questions` requests the page makes for each event, by event class
 * (dispatch://INFRA-6470/spec, R1, R3, R6 and R7).
 *
 * The page is the Conversation of issue A (`/issues/<A>/conversation`), on the issue page a
 * reader has unless they chose the new one: it draws every comment, asks and messages list whole,
 * and each comment that writes a `#` candidate reads the question map of its source there
 * (`useTextReferences`). The new page's rows read none (`node-row-words`), so a reader there
 * makes no such request to count.
 *
 * The data has a shape, named by `DISPATCH_E2E_QUESTION_MAP_SHAPE` (`SHAPES` below): `ci`, the
 * default, which the browser lane runs; `production`, the shape of R7, which the measurement runs
 * at the base and the head; and `empty`, whose comments write no `#` candidate, so the load
 * reads no question map of a source and the row says UNKNOWN rather than passing on a page that
 * made no request it could count.
 *
 * Each class window opens and closes the same way, and no wait in it is a fixed time. It opens
 * with the page clock moved `SETTLE_MS` on, so no fetch of the window before holds a query inside
 * the scheduler's interval, and then held still. Then the class write, as bob, and the `/ws/live`
 * frames of every event that write makes: an answer to a block ask makes two, the answer and,
 * about 250 ms on, the version its settlement writes. Then a comment by bob on A that writes no
 * `#` candidate, which reads no question map on either build, and its frame. The clock runs
 * `SETTLE_MS`, by which every refresh those events asked for has started, and flows again; the
 * comment is drawn, and every question-map request the page sent has its answer. The window's
 * count is every question-map request from the class write to that point, and beside it the
 * count of the window's events whose question-map rule names A's spec, the one document the page
 * shows (`documentOf`): R1 allows one request for each such event and none for any other.
 *
 * The clock stands still while the events arrive so that every event of one class write lands in
 * one batch of the event feed (`BATCH_WINDOW_MS`), whenever the server delivers it and whatever
 * else the page's main thread is doing: with the clock flowing, an answer's two events fell into
 * one batch or two from run to run on the production shape, so its window counted 152 or 304 on
 * the base build. A count that holds still says what the events are and not when each frame came.
 * In production the settlement comes 2 s after the answer (the document service's default), so
 * there the two land in two batches, and a page that reads once for each event reads twice,
 * which the per-event bound allows.
 *
 * The row prints one line, `question-map-load {json}`, before it asserts anything, so a build
 * that breaks a bound prints its counts too. The bounds are R1's for each event, R3's for a hidden
 * page, and R6's for the entry chunk: `br`, with a `Vary` that names `Accept-Encoding`.
 */

import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  editArtifact,
  getAsk,
  getIssue,
} from "./api";
import { expect, type Page, type Request, type Response, test } from "./test";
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

/** `production` is dispatch://INFRA-3862 on 2026-11-29 (R7): 463 comments, 152 of which write a
 *  `#` candidate, 60 asks - the 57 below and the spec's three block asks - and a spec of 45,793
 *  bytes, with three question blocks added so the events of a block can be measured. Its row took
 *  84 to 102 s on the base build, against 6 to 9 s at `ci`, so it takes a budget of its own. */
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

/** The page time after the closing comment's frame by which every refresh the events before it
 *  asked for has started, and past which each window opens: the feed's batch window
 *  (`BATCH_WINDOW_MS`, 100 ms, `web/src/api/event-feed.ts`), plus the scheduler's interval between
 *  two fetches of one query (`MIN_REFETCH_INTERVAL_MS`, 1,000 ms, `web/src/api/query-refresh.ts`),
 *  plus 1. */
const SETTLE_MS = 1_101;

const BOB = { login: "bob" } as const;

/** The question blocks of A's spec, and B's one. */
const A_BLOCKS = ["q1", "q2", "q3"] as const;
const B_BLOCK = "qb";

/** The event classes, in the order each round writes them. */
const CLASSES = [
  "b_spec_version",
  "b_ask_without_block",
  "a_spec_version",
  "a_block_ask_answer",
] as const;
type EventClass = (typeof CLASSES)[number];

/** One `GET /api/v1/references/questions` the page sent. */
interface MapRequest {
  readonly kind: string;
  readonly id: string;
  answered: boolean;
}

/** One event the page's `/ws/live` socket carried: its type, its payload's `id`, and the document
 *  whose question map it can change (`documentOf`). */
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

/** Every question-map request `page` sends, in order, each marked once it has its answer. */
function recordMapRequests(page: Page): MapRequest[] {
  const sent: MapRequest[] = [];
  const byRequest = new Map<Request, MapRequest>();
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() !== "GET" || url.pathname !== "/api/v1/references/questions") return;
    const entry: MapRequest = {
      answered: false,
      id: url.searchParams.get("id") ?? "",
      kind: url.searchParams.get("kind") ?? "",
    };
    sent.push(entry);
    byRequest.set(request, entry);
  });
  const answer = (request: Request) => {
    const entry = byRequest.get(request);
    if (entry !== undefined) entry.answered = true;
  };
  page.on("requestfinished", answer);
  page.on("requestfailed", answer);
  return sent;
}

/** `value[key]` where `value` is an object, else undefined: a read of a frame's JSON, which no
 *  type here describes. */
function field(value: unknown, key: string): unknown {
  return typeof value === "object" && value !== null ? Reflect.get(value, key) : undefined;
}

/** The document whose question map an event can change, as the page's rule reads the event: a
 *  version's own document, and an ask event's block document or anchor document
 *  (`eventDocument`, `web/src/api/event-refresh.ts`). Undefined for every other event. */
function documentOf(type: string, payload: unknown): unknown {
  if (type === "artifact.version") return field(payload, "artifact_id");
  if (!Object.hasOwn(DOCUMENT_ASK_EVENTS, type)) return undefined;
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
      events.push({ document: documentOf(type, body), id: field(body, "id"), type });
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
// it, and each of eight class windows and the hidden and shown steps waits for real writes, their
// frames and the page's refreshes, and runs the page clock past the refresh interval twice: 6 to
// 9 s at `ci` on the base build.
test("question-map requests for each event, by event class, and the entry chunk in brotli", async ({
  browser,
}) => {
  const shapeName = process.env.DISPATCH_E2E_QUESTION_MAP_SHAPE || "ci";
  const shape = SHAPES[shapeName];
  if (shape === undefined) {
    throw new Error(
      `DISPATCH_E2E_QUESTION_MAP_SHAPE is ${shapeName}, which is none of ${Object.keys(SHAPES).join(", ")}`
    );
  }
  if (shape.timeoutMs !== undefined) test.setTimeout(shape.timeoutMs);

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

    // The class windows, `repeats` rounds of the four classes in their order.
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
      b_spec_version: async (round) => {
        await writeVersion(specB, `B's version note ${round}.`);
        return [versionOf(specB, `B's version of round ${round}`)];
      },
    };
    // Each window's requests, and beside them its events whose question-map rule names A's spec,
    // the one document the page shows: R1 allows one request for each such event.
    const windows: Record<EventClass, { requests: number[]; a_spec_events: number[] }> = {
      b_spec_version: { requests: [], a_spec_events: [] },
      b_ask_without_block: { requests: [], a_spec_events: [] },
      a_spec_version: { requests: [], a_spec_events: [] },
      a_block_ask_answer: { requests: [], a_spec_events: [] },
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
        windows[name].requests.push(requests.length - from);
        windows[name].a_spec_events.push(
          events.slice(fromEvent).filter((event) => event.document === specA).length
        );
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
    // R1, for each event: B's events name no document the page shows, so a B window makes no
    // request, and an A window makes at most one for each of its events that names A's spec.
    const none = Array.from({ length: shape.repeats }, () => 0);
    expect
      .soft(windows.b_spec_version.requests, "requests for a version of B's spec")
      .toEqual(none);
    expect
      .soft(windows.b_ask_without_block.requests, "requests for an ask opened on B")
      .toEqual(none);
    for (const name of ["a_spec_version", "a_block_ask_answer"] as const) {
      for (const [round, count] of windows[name].requests.entries()) {
        const named = windows[name].a_spec_events[round] ?? 0;
        expect
          .soft(
            count,
            `${name} of round ${round}: more than one request for each of its ${named} events that name A's spec`
          )
          .toBeLessThanOrEqual(named);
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
