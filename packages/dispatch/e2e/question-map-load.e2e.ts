/** @stack real
 * The question-map load of one open issue, measured in a real browser on the real server: how
 * many `GET /api/v1/references/questions` requests the page makes for each event, by event class.
 *
 * The page is the Conversation of issue A (`/issues/<A>/conversation`), on the issue page a
 * reader has unless they chose the new one: it draws every comment, asks and messages list whole,
 * and resolves each text's `#` candidates against its document's question map. The new page's
 * rows read none (`node-row-words`), so a reader there makes no such request to count.
 *
 * The data has a shape, named by `DISPATCH_E2E_QUESTION_MAP_SHAPE` (`SHAPES` below): `ci`, the
 * default, which the browser lane runs; `production`, the shape of a large issue in production,
 * which a measurement runs on the build before a change and the build after it; and `empty`, whose
 * comments write no document question link, so the event row says UNKNOWN rather than passing
 * without a shown link and a successful map read to guard its load.
 *
 * Each class window opens and closes the same way, and no wait in it is a fixed time. It opens
 * with the page clock moved `SETTLE_MS` on, so no fetch of the window before holds a query inside
 * the scheduler's interval, and then held still. Then the class write, as bob, and the `/ws/live`
 * frames of every event that write makes: an answer to a block ask makes two, the answer and the
 * version its settlement writes, 250 ms on in this harness (`DISPATCH_TEST_SETTLE_DELAY`,
 * `e2e/run-server.sh`). Then a comment by bob on A that writes no `#` candidate, which reads no
 * question map on either build, and its frame. The clock runs `SETTLE_MS`, by which every refresh
 * those events asked for has asked for its start, and on, a turn at a time, until no such read
 * still waits for the shared background budget (`settleReads`), and on again, a turn at a time,
 * until the comment is drawn. Then the clock flows again, and every question-map request the page
 * sent has its answer.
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
 * The row prints one line, `question-map-load {json}`, before it asserts any bound, so a build
 * that breaks a bound prints its counts too; only the load's own checks, that the shown spec's map
 * was read and that each comment draws its `#` link, come before it. The bounds are the one above
 * for each event; for a hidden page, no request while it is hidden and one read of A's spec once
 * it shows; and for the entry chunk, `br`, with a `Vary` that names `Accept-Encoding`.
 *
 * The separate compatibility row keeps real clocks running for eight future-type events at a
 * 7.5-second cadence. It counts every GET in each event's refresh window, synchronizing with the
 * app's own credential-poll interval so independent polling stays between those windows. It
 * prints the real event ids and each window's reads before checking their exact scope.
 *
 * The event-class rows (`event class <name>`, check `c-targeted-browser`) measure each class of
 * `web/src/__tests__/event-classes.ts` - one real write of its class in each window, two windows at
 * `ci` and five at `production` - against the four read families of
 * `reference-read-ledger.test.ts`'s `PAGE`: issue summaries, asks, comments and reference lists.
 * Their page is issue A's Conversation at the selected shape, with a message that cites 132
 * distinct issues, some of them twice, and an ask, comments and blocks of A and of an unrelated
 * issue, and A's own Referenced by panel open (`seedClassScene`, `openClassPage`). A request ledger
 * names each request of the four families by its full query key and the read purpose its
 * `Dispatch-Web-Read` header names (`recordReads`), and question maps stay a ledger of their own
 * (`recordMapRequests`). Each window first proves the ledger: a retitle of a probe issue the page
 * cites must read that issue's summary once, in the background, and nothing else. Then the class
 * write, the event log's id for each event it appended, and the `/ws/live` frame of each of those
 * ids; the page clock then runs past the refresh interval and on, a turn at a time, until no read
 * is out, the shared background budget holds no claim, and two turns start nothing
 * (`settleReads`). Each window prints `event-class-ledger {json}` and writes it beside the row's
 * output before its assertions, and holds it to the reference verdict of `c-targeted-browser`
 * (`ledgerVerdict`): what the class's write changes, written in `classWindows` from the scene and
 * never from the selector, read exactly once each, and no other read of the four families. Its
 * question maps are held to the maps the event can change, apart, and so are the issues its event
 * names: one named only as the owner of what changed carries the owner's mark, `issue_key` equal
 * to its key, and one named directly carries none (`marksVerdict`). The freshness rows hold the
 * reads events keep fresh to no request 31 s after they answered, on a remount, a window focus and
 * a hover, and a hidden page to no automatic read until it is shown.
 *
 * The page-load row counts uncached map reads for all three source kinds and an anchored comment
 * on a second document. The resume rows keep the page clock paused through real socket replay,
 * count full and incomplete recovery separately, and repeat incomplete recovery with old answers.
 */

import { execFile } from "node:child_process";
import { writeFileSync } from "node:fs";
import { writeFile } from "node:fs/promises";
import { setTimeout as delay } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import {
  DISPATCH_WEB_READ_HEADER,
  DISPATCH_WEB_READ_KINDS,
} from "@legion/contracts/dispatch-api-limits";
import {
  EVENT_CLASSES,
  type EventClass as MeasuredClass,
} from "../web/src/__tests__/event-classes";
import { BATCH_WINDOW_MS, WHOLE_CACHE_REFRESH_MS } from "../web/src/api/event-feed";
import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import { CREDENTIAL_POLL_INTERVAL_MS } from "../web/src/features/credentials/pending";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createPriority,
  createProject,
  deleteComment,
  disconnectLiveSockets,
  editArtifact,
  editAsk,
  editComment,
  getArtifactBlocks,
  getArtifactText,
  getAsk,
  getCommentBlocks,
  getDocumentQuestions,
  getIssue,
  getIssueEvents,
  handAskOn,
  listEventLog,
  patchIssue,
  putIssueState,
  removeArtifact,
  renameArtifact,
  rotateLiveSockets,
} from "./api";
import { admissionClaims } from "./background-read-fixture";
import { stackValue } from "./harness-ports";
import { openIssueDetails } from "./issue-details";
import { isLiveSocket, isLiveSocketUrl } from "./live-socket-watch";
import { issueReferenceName } from "./reference-surfaces";
import { navigateInApp } from "./sends";
import { settledState } from "./settled";
import { setHidden } from "./shell";
import {
  type Browser,
  expect,
  type Page,
  type Request,
  type Response,
  test,
  type WebSocket,
} from "./test";
import { watchTraffic } from "./traffic";
import { asUser } from "./users";

interface Shape {
  readonly comments: number;
  readonly candidates: number;
  readonly asks: number;
  readonly specBytes: number;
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

const A_BLOCKS = ["q1", "q2", "q3"] as const;
const B_BLOCK = "qb";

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

interface FeedEvent {
  readonly type: string;
  readonly id: unknown;
  readonly document: unknown;
}

const DOCUMENT_ASK_EVENTS: Readonly<Record<string, true>> = {
  "ask.anchor_refreshed": true,
  "ask.answered": true,
  "ask.edited": true,
  "ask.handed_back": true,
  "ask.opened": true,
  "ask.resolved": true,
};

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

function field(value: unknown, key: string): unknown {
  return typeof value === "object" && value !== null ? Reflect.get(value, key) : undefined;
}

function eventDocumentOf(type: string, payload: unknown): unknown {
  if (type === "artifact.version") return field(payload, "artifact_id");
  if (!Object.hasOwn(DOCUMENT_ASK_EVENTS, type) || typeof field(payload, "block_id") !== "string") {
    return undefined;
  }
  return (
    field(field(payload, "block_artifact"), "id") ?? field(field(payload, "anchor"), "artifact_id")
  );
}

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

function recordAssets(page: Page): Map<string, Response> {
  const assets = new Map<string, Response>();
  page.on("response", (response) => {
    const path = new URL(response.url()).pathname;
    if (path.startsWith("/assets/")) assets.set(path, response);
  });
  return assets;
}

async function eventArrived(
  events: readonly FeedEvent[],
  from: number,
  { match, what }: ExpectedEvent
): Promise<void> {
  await expect
    .poll(() => events.slice(from).some(match), { message: `no /ws/live frame of ${what}` })
    .toBe(true);
}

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

async function writeVersion(artifact: string, words: string): Promise<void> {
  await editArtifact(
    artifact,
    { ops: [{ after: "end", markdown: `${words}\n`, op: "insert" }] },
    BOB
  );
}

// This row's production guard is the longest complete traced run times 1.15, rounded up to a
// whole minute.
// Complete runs took 222,628 ms, 294,778 ms, 272,325 ms, 264,599 ms, 256,008 ms,
// between 333,000 ms and 338,999 ms (Playwright's list reporter printed 5.6 minutes),
// 246,559 ms, 250,640 ms, 240,946 ms and 371,909 ms.
// The longest took 371,909 ms, which times 1.15 is 427,695 ms and rounds up to 8 minutes.
const PRODUCTION_QUESTION_MAP_ROW_TIMEOUT_MS = 480_000;
// SLOW(>=2s): the shape's issue is seeded through the API (24 comments at `ci`), the page loads
// it, and each of the twelve windows of the six classes at `ci` and the hidden and shown steps
// waits for real writes, their frames and the page's refreshes, and runs the page clock past the
// refresh interval twice.
test("question-map requests for each event, by event class, and the entry chunk in brotli", async ({
  browser,
}) => {
  const { shape, shapeName } = selectedShape();
  if (shapeName === "production") test.setTimeout(PRODUCTION_QUESTION_MAP_ROW_TIMEOUT_MS);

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
  const settledAsks = await blockAsks(a.key);
  const answered = settledAsks.find((ask) => ask.block_id === A_BLOCKS[0]);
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

    /** Opens a window with pauseAfterInterval's `SETTLE_MS` lead past its entry reading,
     *  then holds the clock, so every event that reaches the page until the close runs
     *  the clock lands in one batch (the head comment). */
    const openWindow = async () => {
      await pauseAfterInterval(page);
    };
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
      // Past the interval, then a turn at a time until no question-map read the events asked for
      // still waits for the shared background budget (`settleReads`): a read admission holds is
      // one the window owes, and the count must see it.
      expect(await settleReads(page, [], requests, when), `${when}'s reads settle`).toBe(true);
      // The closing comment draws under the held clock too, a turn at a time, before the clock
      // runs again. On a running clock, Playwright's clock runs the page's due timers one real
      // task each and holds every newer timer until that batch ends, so a batch of query stale
      // timeouts that come due together can hold the refresh that draws the comment past the
      // wait below. Stepped, that batch runs inside `runFor`, and the wait below only ends a
      // window whose comment never draws.
      // Each step reads the turns list once it has settled on one of the two states, never with
      // one zero-wait probe (docs/testing/a-dispatch-browser-row.md).
      const closingTurn = page.locator(`[data-turn="comment:${closing.id}"]`);
      const turns = page.getByRole("list", { name: "Conversation turns" });
      const closingDrawn = () =>
        settledState(`${when}'s closing comment`, [
          ["drawn", closingTurn],
          ["not drawn", turns.filter({ hasNot: closingTurn })],
        ]);
      for (let turn = 0; turn < SETTLE_TURNS && (await closingDrawn()) === "not drawn"; turn += 1) {
        await page.clock.runFor(ADMISSION_TURN_MS);
      }
      await page.clock.resume();
      await expect(closingTurn, `${when}'s closing comment`).toBeVisible();
      await everyMapAnswered(requests, when);
    };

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
    const linkedComments = comments.flatMap((id, index) => {
      const block = /#(q[123])\b/.exec(commentBody(shape, index))?.[1];
      return block === undefined ? [] : [{ block, id }];
    });
    if (linkedComments.length === 0) {
      throw new Error(`UNKNOWN: shape ${shapeName} writes no document question link to check`);
    }
    expect(
      load.some(
        (request) =>
          request.kind === "artifact" &&
          request.id === a.primary_artifact_id &&
          request.document === request.id &&
          request.answered
      ),
      "the load successfully reads the shown spec's question map"
    ).toBe(true);
    for (const { block, id } of linkedComments) {
      const ask = settledAsks.find((one) => one.block_id === block);
      if (ask === undefined) throw new Error(`no settled ask for ${block}`);
      await expect(
        page.locator(
          `[data-turn="comment:${id}"] a[data-dispatch-ref="dispatch://${a.key}/ask/${ask.id}"]`
        ),
        `the load draws comment ${id}'s #${block} link`
      ).toHaveAttribute("href", `/issues/${a.key}/asks/${ask.id}`);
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
    const label = (document: unknown): string =>
      document === specA
        ? "A_spec"
        : document === specB
          ? "B_spec"
          : typeof document === "string"
            ? document
            : "no_document";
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
    // An ask's and a comment's addresses, each standing alone, read as their citations, by alice,
    // who made both; their words are their peeks', and a body of several references draws no card.
    for (const citation of [
      `${unrelated.key} · question by alice`,
      `${unrelated.key} · comment by alice`,
    ])
      await expect(turns.getByRole("link", { exact: true, name: citation })).toBeVisible();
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
// ---------------------------------------------------------------------------------------------
// The event classes of check `c-targeted-browser`: one row per class of `EVENT_CLASSES`, and the
// four freshness rows.

/** The four read families of `reference-read-ledger.test.ts`'s `PAGE`, each by the first part of
 *  its query key. A question map (`["references", "questions", ...]`) is none of them: its
 *  requests are a ledger of their own (`recordMapRequests`). */
type Family = "issue-summary" | "ask" | "comment" | "references";

/** A read of one of the four families, by its whole query key. */
interface FamilyKey {
  readonly family: Family;
  readonly key: readonly string[];
}

/** A read and the purpose its request named (`Dispatch-Web-Read`; `none` where it named none). */
interface ReadIdentity extends FamilyKey {
  readonly kind: string;
}

interface CountedRead extends ReadIdentity {
  readonly count: number;
  /** The status each of those requests was answered with, null for one that failed in transit:
   *  how a read's retries show, beside the count the verdict reads. */
  readonly statuses?: readonly (number | null)[];
}

/** One request of the four families the page sent, marked once it has its answer. */
interface SentRead extends ReadIdentity {
  answered: boolean;
  ok: boolean;
  status: number | null;
}

/** The header naming a request's read purpose, as Playwright names a request's headers. */
const READ_HEADER = DISPATCH_WEB_READ_HEADER.toLowerCase();

const READ_KINDS: readonly string[] = DISPATCH_WEB_READ_KINDS;

/** The purpose of every read an event's refresh starts: the scheduler's own, a refresh no one
 *  asked for at that moment. */
const EVENT_READ = "background";

/** The issue keys the class page cites, each read by one summary query. */
const DISTINCT_SUMMARY_KEYS = 132;

/** The paragraph of A's spec the class page cites as a block, and a version rewrites. */
const CITED_PARAGRAPH = "Paragraph 2:";

/** One turn of the page clock while reads settle: longer than the shared background budget's
 *  refill of one start each 570 ms (`api/background-admission.ts`), so a claim waiting for a token
 *  can start in each. */
const ADMISSION_TURN_MS = 600;

/** The most turns a window's reads take to settle: the access class's refresh of every question
 *  map the page holds, about 160 reads at `production`, one start a turn once the budget's four
 *  are spent, and the polls that share the budget while the page clock runs. */
const SETTLE_TURNS = 400;

/** How long a window waits for the `/ws/live` frame of an event the log holds. */
const FRAME_WAIT_MS = 15_000;

const summaryRead = (key: string): FamilyKey => ({
  family: "issue-summary",
  key: ["issue-summary", key],
});
const askRead = (id: string): FamilyKey => ({ family: "ask", key: ["ask", id] });
const commentRead = (id: string): FamilyKey => ({ family: "comment", key: ["comment", id] });
const referencesRead = (reference: string): FamilyKey => ({
  family: "references",
  key: ["references", "to", reference],
});
const mapKey = (request: Pick<MapRequest, "id" | "kind">): readonly string[] => [
  "references",
  "questions",
  request.kind,
  request.id,
];

/**
 * The query key a GET of one of the four families answers, read from its address; undefined for
 * any other request. Each address is the one its builder's query function reads
 * (`features/refs/reference-target.ts`): `GET /issues/{key}/summary` is `issueSummaryQuery`'s, `GET
 * /comments/{id}` `commentQuery`'s and `GET /references?to=` with an optional `kind` the reference
 * list's (`referencesQuery`, and `blockQuery`, which shares its key). `GET /asks/{id}` is
 * `askQuery`'s on the class page, whose only reader of it is a reference to the ask: the ask
 * threads that read the same address under `["ask-thread", id]` are the Inbox's and the new issue
 * page's, and `openClassPage` holds the page to one request for an ask two references cite. A
 * reference list read any other way is named by its whole query, which no window expects.
 */
function familyRead(url: URL): FamilyKey | undefined {
  const path = url.pathname;
  const named = (pattern: RegExp): string | undefined => {
    const part = pattern.exec(path)?.[1];
    return part === undefined ? undefined : decodeURIComponent(part);
  };
  // The recorded summary URL is immutable, so this read needs no settled page.
  const summary = named(/^\/api\/v1\/issues\/([^/]+)\/summary$/);
  if (summary !== undefined) return summaryRead(summary);
  // The recorded ask URL is immutable, so this read needs no settled page.
  const ask = named(/^\/api\/v1\/asks\/([^/]+)$/);
  if (ask !== undefined) return askRead(ask);
  // The recorded comment URL is immutable, so this read needs no settled page.
  const comment = named(/^\/api\/v1\/comments\/([^/]+)$/);
  if (comment !== undefined) return commentRead(comment);
  if (path !== "/api/v1/references") return undefined;
  const to = url.searchParams.get("to");
  const kind = url.searchParams.get("kind");
  const other = [...url.searchParams.keys()].some((name) => name !== "to" && name !== "kind");
  if (to === null || other) return { family: "references", key: ["references", url.search] };
  return { family: "references", key: ["references", "to", to, ...(kind === null ? [] : [kind])] };
}

/** Every request of the four families `page` sends, in order, with the purpose it names, each
 *  marked once it has its answer. */
function recordReads(page: Page): SentRead[] {
  const sent: SentRead[] = [];
  const byRequest = new Map<Request, SentRead>();
  page.on("request", (request) => {
    if (request.method() !== "GET") return;
    const read = familyRead(new URL(request.url()));
    if (read === undefined) return;
    const entry: SentRead = {
      ...read,
      answered: false,
      kind: request.headers()[READ_HEADER] ?? "none",
      ok: false,
      status: null,
    };
    sent.push(entry);
    byRequest.set(request, entry);
  });
  page.on("requestfinished", async (request) => {
    const entry = byRequest.get(request);
    if (entry === undefined) return;
    const response = await request.response();
    entry.ok = response?.ok() === true;
    entry.status = response?.status() ?? null;
    entry.answered = true;
  });
  page.on("requestfailed", (request) => {
    const entry = byRequest.get(request);
    if (entry !== undefined) entry.answered = true;
  });
  return sent;
}

/** One `/ws/live` event frame the page was handed: the frame's id and its event's. */
interface Frame {
  readonly frameId: unknown;
  readonly eventId: unknown;
  readonly type: unknown;
}

/**
 * Every `/ws/live` event frame the page's own socket is handed. The page's live socket runs
 * through this recorder, which passes each message on unchanged in both directions and records an
 * event frame once it has handed it to the page: what the browser's network received is not what
 * the page's script received when anything stands between the two, so a frame counts here only
 * once the page has it.
 */
async function recordFrames(page: Page): Promise<Frame[]> {
  const frames: Frame[] = [];
  await page.routeWebSocket(
    (url) => url.pathname === "/ws/live",
    (route) => {
      const server = route.connectToServer();
      route.onMessage((message) => server.send(message));
      server.onMessage((message) => {
        const frame: unknown = JSON.parse(String(message));
        route.send(message);
        if (field(frame, "type") !== "event") return;
        const event = field(frame, "event");
        frames.push({
          eventId: field(event, "id"),
          frameId: field(frame, "id"),
          type: field(event, "type"),
        });
      });
    }
  );
  return frames;
}

/** An event of the server's log, as `GET /api/v1/events/log` numbers it. */
interface LoggedEvent {
  readonly id: number;
  readonly type: string;
  readonly issue_key: string | null;
  readonly payload: unknown;
}

/** Every event the log holds after event `after`, oldest first. */
async function eventsAfter(after: number): Promise<LoggedEvent[]> {
  const events: LoggedEvent[] = [];
  for (let from = after; ; ) {
    const page = await listEventLog({ after: from, limit: 1_000 });
    for (const event of page) {
      events.push({
        id: event.id,
        issue_key: event.issue_key,
        payload: event.payload,
        type: event.type,
      });
    }
    const last = page.at(-1);
    if (last === undefined || page.length < 1_000) return events;
    from = last.id;
  }
}

/** An event a window's write must append, by what the log says of it. */
interface Wanted {
  readonly what: string;
  readonly match: (event: LoggedEvent) => boolean;
}

/** The events of the log after `after` once it holds one for each of `wanted`, and those. */
async function loggedWrite(
  after: number,
  wanted: readonly Wanted[]
): Promise<{ readonly written: LoggedEvent[]; readonly scenario: LoggedEvent[] }> {
  let written: LoggedEvent[] = [];
  await expect
    .poll(
      async () => {
        written = await eventsAfter(after);
        return wanted.filter((one) => !written.some(one.match)).map((one) => one.what);
      },
      { message: "the event log holds every event the write appends" }
    )
    .toEqual([]);
  const scenario = wanted.flatMap((one) => written.filter(one.match).slice(0, 1));
  return { scenario, written };
}

/** The scenario events as a window's evidence names them. */
function scenarioEvidence(events: readonly LoggedEvent[]): ClassLedger["events"]["scenario"] {
  return events.map(({ id, payload, type }) => ({
    id,
    references_changed: field(payload, "references_changed") ?? null,
    references_changed_truncated_kinds:
      field(payload, "references_changed_truncated_kinds") ?? null,
    type,
  }));
}

/** Whether the page received the `/ws/live` frame of each of `events`, the frame's id and its
 *  event's both the id the log gave it, within `FRAME_WAIT_MS`. */
async function framesDelivered(
  frames: readonly Frame[],
  events: readonly LoggedEvent[]
): Promise<boolean> {
  const deadline = Date.now() + FRAME_WAIT_MS;
  const delivered = () =>
    events.every(({ id }) =>
      frames.some((frame) => frame.eventId === id && frame.frameId === String(id))
    );
  while (!delivered()) {
    if (Date.now() >= deadline) return false;
    // This pause only paces rereads of frames already held by the socket recorder.
    // FRAME_WAIT_MS sets the missing-frame deadline above; expiry returns false,
    // ending the window UNKNOWN rather than failing an assertion.
    await delay(50);
  }
  return true;
}

/** Holds the installed page clock at least `SETTLE_MS` past fetches before its entry reading.
 *  Timers fired by pauseAt can start new fetches; settleReads accounts for those afterward. */
async function pauseAfterInterval(page: Page): Promise<void> {
  const pageNow = await page.evaluate(() => Date.now());
  try {
    await page.clock.pauseAt(pageNow + SETTLE_MS);
  } catch (error) {
    if (!(error instanceof Error) || !error.message.includes("Cannot fast-forward to the past")) {
      throw error;
    }
    // Pinned Playwright 1.64.1: ClockController.pauseAt awaits _innerPause before
    // _innerFastForwardTo rejects a past target, before clamping or firing timers:
    // https://github.com/microsoft/playwright/blob/v1.64.1/packages/injected/src/clock.ts
    // The public page.clock.pauseAt call has therefore already held the clock on this
    // refusal. One fresh SETTLE_MS lead cannot go stale between these protocol calls.
    const held = await page.evaluate(() => Date.now());
    await page.clock.pauseAt(held + SETTLE_MS);
  }
}

async function everyReadAnswered(
  reads: readonly SentRead[],
  maps: readonly MapRequest[],
  what: string
): Promise<void> {
  await expect
    .poll(
      () =>
        reads.filter((read) => !read.answered).length +
        maps.filter((request) => !request.answered).length,
      { message: `${what}: a request the page sent has no answer`, timeout: 30_000 }
    )
    .toBe(0);
}

/**
 * Runs the held page clock until the page's reads settle: past the feed's batch window and the
 * scheduler's interval (`SETTLE_MS`), then a turn at a time (`ADMISSION_TURN_MS`) until no request
 * of the four families or of a question map is out, the shared background budget holds no claim
 * (its Web Lock, which a waiting start holds or queues for), and two whole turns, longer together
 * than the interval, start none. So a read the scheduler still owes, or one admission still
 * holds, ends a window as a request rather than as nothing. False if they never settle.
 */
async function settleReads(
  page: Page,
  reads: readonly SentRead[],
  maps: readonly MapRequest[],
  what: string
): Promise<boolean> {
  await page.clock.runFor(SETTLE_MS);
  for (let turn = 0, quiet = 0; turn < SETTLE_TURNS; turn += 1) {
    await everyReadAnswered(reads, maps, what);
    const before = reads.length + maps.length;
    // This snapshot samples the shared budget's Web Lock at the turn's start. A claim here
    // keeps this turn from counting as quiet; only two whole quiet turns in a row end the wait.
    const claimed = await admissionClaims(page);
    await page.clock.runFor(ADMISSION_TURN_MS);
    await everyReadAnswered(reads, maps, what);
    const started = reads.length + maps.length - before;
    // This second snapshot samples the lock at the turn's end. A claim at either edge, or
    // any start during the turn, resets the count; one instant's answer cannot end the wait.
    quiet = claimed === 0 && started === 0 && (await admissionClaims(page)) === 0 ? quiet + 1 : 0;
    if (quiet === 2) return true;
  }
  return false;
}

function identityOf(read: ReadIdentity): string {
  return JSON.stringify([read.family, read.key, read.kind]);
}

/** The requests `reads` sent, one entry per read and purpose, with how many. */
function counted(
  reads: readonly (ReadIdentity & { readonly status?: number | null })[]
): CountedRead[] {
  const byIdentity = new Map<string, CountedRead>();
  for (const read of reads) {
    const identity = identityOf(read);
    const known = byIdentity.get(identity);
    byIdentity.set(identity, {
      count: (known?.count ?? 0) + 1,
      family: read.family,
      key: read.key,
      kind: read.kind,
      ...(read.status === undefined ? {} : { statuses: [...(known?.statuses ?? []), read.status] }),
    });
  }
  return [...byIdentity.entries()]
    .sort(([left], [right]) => left.localeCompare(right))
    .map(([, read]) => read);
}

/**
 * Which reader of `GET /api/v1/asks/{id}` the class page mounts for each ask, read from the page
 * itself: a reference to the ask in a body (`a[data-dispatch-ref]`), whose read is `askQuery`'s
 * `["ask", id]`, one of the four families, or the ask's own card in the Conversation (`data-turn`
 * `ask:<id>`), whose read is `useAskThreadRead`'s `["ask-thread", id]`, which is not.
 */
interface AskSurface {
  readonly references: ReadonlySet<string>;
  readonly cards: ReadonlySet<string>;
}

/** `reads` by the reader each answers on `surface`: the four families' reads; the reads of an ask
 *  card's thread, apart from them; and an ask read the page mounts both readers of, or neither,
 *  which no request can be told by. Such a read's purpose says so, so that a window holding one
 *  among its requests is UNKNOWN: no verdict takes that purpose as valid. */
function onSurface(
  reads: readonly SentRead[],
  surface: AskSurface
): {
  readonly family: ReadIdentity[];
  readonly threads: ReadIdentity[];
  readonly unattributed: ReadIdentity[];
} {
  const family: ReadIdentity[] = [];
  const threads: ReadIdentity[] = [];
  const unattributed: ReadIdentity[] = [];
  for (const read of reads) {
    const id = read.family === "ask" ? read.key[1] : undefined;
    const cited = id !== undefined && surface.references.has(id);
    const card = id !== undefined && surface.cards.has(id);
    if (id === undefined || (cited && !card)) family.push(read);
    else if (card && !cited) threads.push({ ...read, key: ["ask-thread", id] });
    else {
      const readers = cited ? "a reference and a card" : "no reader";
      unattributed.push({ ...read, kind: `unattributed: ${readers} on the page reads ${id}` });
    }
  }
  return { family, threads, unattributed };
}

/** One window's evidence: the five fields the reference parser of `c-targeted-browser` reads,
 *  and beside them the window's question maps, its events and its ledger proof. */
interface ClassLedger {
  readonly row: string;
  readonly shape: string;
  readonly window: number;
  readonly event_observed: boolean;
  readonly ledger_working: boolean;
  readonly window_complete: boolean;
  readonly expected: readonly ReadIdentity[];
  readonly requests: readonly CountedRead[];
  /** The reads of the Conversation's ask cards' threads (`["ask-thread", id]`), none of the four
   *  families, which `onSurface` tells from a reference's read of the same address. */
  readonly ask_threads: readonly CountedRead[];
  readonly question_maps: {
    readonly expected: readonly (readonly string[])[];
    readonly requests: readonly {
      readonly key: readonly string[];
      readonly count: number;
      readonly documents: readonly (string | null)[];
    }[];
  };
  readonly events: {
    /** Each event the write appended, as the log holds it, with the reference-graph changes its
     *  payload names: what the rules beyond its type read. */
    readonly scenario: readonly {
      readonly id: number;
      readonly type: string;
      readonly references_changed: unknown;
      readonly references_changed_truncated_kinds: unknown;
    }[];
    readonly written: readonly {
      readonly id: number;
      readonly type: string;
      readonly issue_key: string | null;
    }[];
  };
  /** The issue entries of the scenario events' `references_changed`, by whether each carries the
   *  owner's mark (`issue_key` equal to its key), beside the issues the window expects marked as
   *  owners and unmarked as named directly (`ClassWindow.issues`). */
  readonly issue_marks: {
    readonly owners: readonly string[];
    readonly direct: readonly string[];
    readonly marked: readonly string[];
    readonly unmarked: readonly string[];
  };
  readonly probe: {
    readonly event: number | null;
    readonly event_observed: boolean;
    readonly requests: readonly CountedRead[];
    readonly ask_threads: number;
    readonly question_maps: number;
  };
  readonly read_purpose: string;
}

type Verdict = "PASS" | "FAIL" | "UNKNOWN";

interface LedgerVerdict {
  readonly verdict: Verdict;
  readonly missing: readonly string[];
  readonly duplicate: readonly string[];
  readonly unrelated: readonly string[];
}

function validIdentity(read: ReadIdentity): boolean {
  return (
    typeof read.family === "string" &&
    read.family.length > 0 &&
    Array.isArray(read.key) &&
    read.key.length > 0 &&
    READ_KINDS.includes(read.kind)
  );
}

/**
 * The reference verdict of `c-targeted-browser`, the parser's rule in this row: UNKNOWN without
 * the event, the ledger's proof, the whole window or a valid identity in every entry; FAIL when a
 * read is sent twice, when a read is sent that the window does not expect, or when an expected
 * read is not sent exactly once; else PASS, an empty expected set with no request among them.
 */
function ledgerVerdict(ledger: ClassLedger): LedgerVerdict {
  const none = { duplicate: [], missing: [], unrelated: [] };
  if (!ledger.event_observed || !ledger.ledger_working || !ledger.window_complete) {
    return { ...none, verdict: "UNKNOWN" };
  }
  if (
    !ledger.expected.every(validIdentity) ||
    !ledger.requests.every(
      (read) => validIdentity(read) && Number.isInteger(read.count) && read.count >= 1
    )
  ) {
    return { ...none, verdict: "UNKNOWN" };
  }
  const want = new Set(ledger.expected.map(identityOf));
  const actual = new Map<string, number>();
  for (const read of ledger.requests) {
    actual.set(identityOf(read), (actual.get(identityOf(read)) ?? 0) + read.count);
  }
  const duplicate = [...actual].filter(([, count]) => count > 1).map(([id]) => id);
  const unrelated = [...actual.keys()].filter((id) => !want.has(id));
  const missing = [...want].filter((id) => actual.get(id) !== 1);
  const verdict =
    duplicate.length > 0 || unrelated.length > 0 || missing.length > 0 ? "FAIL" : "PASS";
  return { duplicate, missing, unrelated, verdict };
}

/** The question-map requests `sent`, one entry per map with how many, each request named with the
 *  document its answer counts against. */
function countedMaps(sent: readonly MapRequest[]): ClassLedger["question_maps"]["requests"] {
  const byKey = new Map<string, MapRequest[]>();
  for (const request of sent) {
    const key = JSON.stringify(mapKey(request));
    byKey.set(key, [...(byKey.get(key) ?? []), request]);
  }
  return [...byKey.values()].flatMap(([first, ...rest]) =>
    first === undefined
      ? []
      : [
          {
            count: rest.length + 1,
            documents: [first, ...rest].map((request) => request.document),
            key: mapKey(first),
          },
        ]
  );
}

/** The question maps a window sent against those it expects: each expected map once, and no
 *  other, each named with the document its answer counts against. */
function mapsVerdict(ledger: ClassLedger): readonly string[] {
  const want = new Set(ledger.question_maps.expected.map((key) => JSON.stringify(key)));
  const faults: string[] = [];
  for (const request of ledger.question_maps.requests) {
    const key = JSON.stringify(request.key);
    const documents = request.documents.map((document) => document ?? "no document").join(", ");
    if (!want.has(key)) faults.push(`forbidden read ${key} of ${documents}`);
    else if (request.count !== 1) faults.push(`${request.count} reads of ${key}`);
  }
  for (const key of want) {
    if (!ledger.question_maps.requests.some((request) => JSON.stringify(request.key) === key)) {
      faults.push(`missing read ${key}`);
    }
  }
  return faults;
}

/** The issue entries the `references_changed` of `events` name, split by the owner's mark: an
 *  entry whose `issue_key` is its own key, and every other issue entry. */
function issueMarks(
  events: readonly LoggedEvent[],
  { direct, owners }: NonNullable<ClassWindow["issues"]> = { direct: [], owners: [] }
): ClassLedger["issue_marks"] {
  const marked: string[] = [];
  const unmarked: string[] = [];
  for (const event of events) {
    const changed = field(event.payload, "references_changed");
    for (const entry of Array.isArray(changed) ? changed : []) {
      const id = field(entry, "id");
      if (field(entry, "kind") !== "issue" || typeof id !== "string") continue;
      (field(entry, "issue_key") === id ? marked : unmarked).push(id);
    }
  }
  return { direct, marked, owners, unmarked };
}

/** The issues a window's event names other than as the window expects: an owner it leaves
 *  unmarked or names directly too, and an issue named directly that it marks or leaves out. */
function marksVerdict({ issue_marks: marks }: ClassLedger): readonly string[] {
  return [
    ...marks.owners
      .filter((key) => !marks.marked.includes(key) || marks.unmarked.includes(key))
      .map((key) => `${key} is not named only as the owner of what changed, with its mark`),
    ...marks.direct
      .filter((key) => !marks.unmarked.includes(key) || marks.marked.includes(key))
      .map((key) => `${key} is not named directly, unmarked`),
  ];
}

/** The scene every class row loads: issue A at the selected shape, and what its message cites. */
interface ClassScene {
  readonly a: string;
  readonly specA: string;
  /** The block id of `CITED_PARAGRAPH` in A's spec. */
  readonly specBlock: string;
  /** A's child, whose title and status the issue classes move; the page cites it twice. */
  readonly t: string;
  /** The issue each window's ledger proof retitles; the page cites it once. */
  readonly p: string;
  /** The issue the backlink and truncation classes write on; the page shows nothing of it. */
  readonly u: string;
  /** The ask the ask classes write, on the issue Y: no card of it is on A's page, which only two
   *  references to it read (`AskSurface`). */
  readonly ask: string;
  readonly askIssue: string;
  /** Every ask of A, block asks among them: the Conversation draws a card of each. */
  readonly threads: readonly string[];
  /** The asks the page's references cite: the ask classes' ask and Z's. */
  readonly citedAsks: readonly string[];
  /** A's block asks, which the comments' `#` candidates link as well as their cards show. */
  readonly blockAsks: readonly string[];
  /** A's comment every class reply answers, and the reply the comment edits rewrite; the page
   *  cites the reply twice and the root once. */
  readonly root: string;
  readonly reply: string;
  readonly replyBody: string;
  /** One reply to the root for each window's delete, each cited once. */
  readonly doomed: readonly string[];
  /** The block id of each comment the page cites a block of. */
  readonly blocks: Readonly<Record<string, string>>;
  /** Every issue the page cites, each read by one summary query. */
  readonly keys: readonly string[];
  readonly lastComment: string;
  /** Every read of the four families the page loads. */
  readonly setup: readonly FamilyKey[];
  /** The newest event of the log a window has read past. */
  readonly cursor: { at: number };
}

/**
 * Seeds the class page at `shape`: A with its spec of `shape.specBytes` and three block asks, its
 * `shape.asks` asks and `shape.comments` comments (the first a root, the next a reply to it and one
 * reply more for each window, each by bob), A's child T, the probe P, the issue U, the issue Y and
 * its ask, an unrelated issue Z with an ask, a comment and a block, an issue of another project,
 * and fillers up to `DISTINCT_SUMMARY_KEYS` issues; then a message on A citing every one of those
 * issues, T and A (through its spec too) twice, a block of A's spec, of Z's and of each of bob's
 * replies, and, but on a freshness page, which holds only reads events keep fresh, Y's ask twice,
 * Z's ask, the reply twice, the root, each window's reply and Z's comment.
 */
async function seedClassScene(shape: Shape, freshness: boolean): Promise<ClassScene> {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OTHER", name: "Other" });
  const a = await createIssue({
    project: "CORE",
    spec: specOf("Issue A", shape.specBytes, A_BLOCKS),
    title: "Issue A",
  });
  await expect
    .poll(
      async () =>
        ((await getIssue(a.key)).open_asks ?? []).filter((ask) => ask.block_id !== null).length,
      { message: "A's question blocks settle" }
    )
    .toBe(A_BLOCKS.length);
  const asks: string[] = [];
  for (let index = 0; index < shape.asks; index += 1) {
    asks.push(
      (await createAsk(a.key, { question: `Open question ${index}: who reads first?` })).id
    );
  }
  const blockAsks = ((await getIssue(a.key)).open_asks ?? []).filter(
    (ask) => ask.block_id !== null
  );
  // Bob's comments - the root, the reply the edits rewrite, and one reply for each window's
  // delete - are those of the shape whose words link no question (`#q1`): a link to an ask is a
  // read of the ask, which keeps the app's defaults (`askQuery`) and which a card of the same ask
  // reads too, so an edit that draws the words again would read it for reasons of its own.
  const bobs = Array.from({ length: shape.comments }, (_, index) => index)
    .filter((index) => !commentBody(shape, index).includes("see #"))
    .slice(0, 2 + shape.repeats);
  const comments: string[] = [];
  for (let index = 0; index < shape.comments; index += 1) {
    const byBob = bobs.includes(index);
    const root = comments[bobs[0] ?? 0];
    const made = await createComment(
      a.key,
      {
        body: commentBody(shape, index),
        ...(byBob && index !== bobs[0] ? { reply_to: root } : {}),
      },
      byBob ? BOB : {}
    );
    comments.push(made.id);
  }
  const [root, reply, ...rest] = bobs.map((index) => comments[index] ?? "");
  const lastComment = comments.at(-1);
  if (
    bobs.length < 2 + shape.repeats ||
    root === undefined ||
    reply === undefined ||
    lastComment === undefined
  ) {
    throw new Error(`the ${shape.comments} comments leave too few without a question link`);
  }
  const replyBody = commentBody(shape, bobs[1] ?? 1);
  const doomed = rest;
  const t = await createIssue({ parent: a.key, project: "CORE", title: "Class target" });
  const p = await createIssue({ project: "CORE", title: "Ledger probe" });
  const u = await createIssue({ project: "CORE", title: "Citing source" });
  const y = await createIssue({ project: "CORE", title: "Asking source" });
  const ask = (await createAsk(y.key, { question: "Which reader goes first on Y?" })).id;
  const z = await createIssue({
    project: "CORE",
    spec: "# Unrelated\n\n:::callout{#untouched}\nUnrelated cached block.\n:::\n",
    title: "Unrelated reference",
  });
  const zAsk = await createAsk(z.key, { question: "Unrelated cached question?" });
  const zComment = await createComment(z.key, { body: "Unrelated cached comment." });
  const o = await createIssue({ project: "OTHER", title: "Other project reference" });
  const keys = [a.key, t.key, p.key, u.key, y.key, z.key, o.key];
  while (keys.length < DISTINCT_SUMMARY_KEYS) {
    const made = await Promise.all(
      Array.from({ length: Math.min(4, DISTINCT_SUMMARY_KEYS - keys.length) }, (_, offset) =>
        createIssue({ force: true, project: "CORE", title: `Cited filler ${keys.length + offset}` })
      )
    );
    keys.push(...made.map((issue) => issue.key));
  }

  const specA = a.primary_artifact_id;
  const { markdown } = await getArtifactText(specA);
  const specBlock = (await getArtifactBlocks(specA)).find((block) =>
    markdown.slice(block.from, block.to).startsWith(CITED_PARAGRAPH)
  )?.id;
  if (specBlock === undefined) throw new Error(`A's spec holds no block "${CITED_PARAGRAPH}"`);
  const blocks: Record<string, string> = {};
  for (const id of [reply, ...doomed]) {
    const first = (await getCommentBlocks(id)).blocks?.[0]?.id;
    if (first === undefined) throw new Error(`comment ${id} holds no block`);
    blocks[id] = first;
  }
  const commentBlockOf = (id: string) => `dispatch://${a.key}/comment/${id}#b-${blocks[id]}`;
  const specBlockRef = `dispatch://${a.key}/spec#b-${specBlock}`;
  const zBlockRef = `dispatch://${z.key}/spec#b-untouched`;
  const cited = [
    `dispatch://${t.key}`,
    `dispatch://${t.key}`,
    `dispatch://${a.key}`,
    `dispatch://${a.key}/spec`,
    ...keys.filter((key) => key !== a.key && key !== t.key).map((key) => `dispatch://${key}`),
    specBlockRef,
    zBlockRef,
    ...[reply, ...doomed].map(commentBlockOf),
    ...(freshness
      ? []
      : [
          `dispatch://${y.key}/ask/${ask}`,
          `dispatch://${y.key}/ask/${ask}`,
          `dispatch://${z.key}/ask/${zAsk.id}`,
          `dispatch://${a.key}/comment/${reply}`,
          `dispatch://${a.key}/comment/${reply}`,
          `dispatch://${a.key}/comment/${root}`,
          ...doomed.map((id) => `dispatch://${a.key}/comment/${id}`),
          `dispatch://${z.key}/comment/${zComment.id}`,
        ]),
  ];
  await createMessage(a.key, { body: cited.join("\n\n") }, BOB);
  await putIssueState(a.key, { last_read_seq: (await getIssue(a.key)).last_seq });
  const setup: FamilyKey[] = [
    ...keys.map(summaryRead),
    referencesRead(specBlockRef),
    referencesRead(zBlockRef),
    ...[reply, ...doomed].map((id) => referencesRead(commentBlockOf(id))),
    ...(freshness
      ? []
      : [
          askRead(ask),
          askRead(zAsk.id),
          commentRead(reply),
          commentRead(root),
          ...doomed.map(commentRead),
          commentRead(zComment.id),
          // A's own Referenced by panel, which `openClassPage` opens.
          referencesRead(`dispatch://${a.key}`),
        ]),
  ];
  return {
    a: a.key,
    ask,
    askIssue: y.key,
    blocks,
    citedAsks: freshness ? [] : [ask, zAsk.id],
    cursor: { at: (await eventsAfter(0)).at(-1)?.id ?? 0 },
    doomed,
    keys,
    lastComment,
    p: p.key,
    reply,
    replyBody,
    root,
    setup,
    specA,
    specBlock,
    t: t.key,
    blockAsks: blockAsks.map((blockAsk) => blockAsk.id),
    threads: [...asks, ...blockAsks.map((blockAsk) => blockAsk.id)],
    u: u.key,
  };
}

/** The class page as alice opened it, its three ledgers, and which reader reads each ask. */
interface ClassPage {
  readonly page: Page;
  readonly reads: SentRead[];
  readonly maps: MapRequest[];
  readonly frames: Frame[];
  readonly surface: AskSurface;
  /** Every question map the load read, which a change of access reads again. */
  readonly heldMaps: readonly (readonly string[])[];
}

function sameKey(left: FamilyKey, right: FamilyKey): boolean {
  return JSON.stringify([left.family, left.key]) === JSON.stringify([right.family, right.key]);
}

/** The asks the page mounts a reader of, by the attribute each reader carries: `ask:<id>` turns,
 *  the cards of A's asks, or `dispatch://<KEY>/ask/<id>` references. */
async function askIds(page: Page, selector: string, attribute: string): Promise<string[]> {
  const values = await page
    .getByRole("list", { name: "Conversation turns" })
    .locator(selector)
    .evaluateAll(
      (elements, name) => elements.map((element) => element.getAttribute(name) ?? ""),
      attribute
    );
  return [
    ...new Set(values.map((value) => /(?:^ask:|\/ask\/)([^/#]+)$/.exec(value)?.[1] ?? value)),
  ];
}

/**
 * Opens A's Conversation as alice under the page clock, with A's Referenced by panel open but on a
 * freshness page, and proves the load: every page of A's comments read, a card of each of A's asks
 * drawn, every read the scene names answered, one request each however many references observe
 * it, no other read of the four families, the page cites `DISTINCT_SUMMARY_KEYS` issues, and each
 * ask is read by a card or by references, never both.
 */
async function openClassPage(
  page: Page,
  scene: ClassScene,
  freshness: boolean
): Promise<ClassPage> {
  await page.clock.install();
  const reads = recordReads(page);
  const maps = recordMapRequests(page);
  const frames = await recordFrames(page);
  await page.goto(`/issues/${scene.a}/conversation`);
  const turns = page.getByRole("list", { name: "Conversation turns" });
  await expect(turns).toBeVisible();
  await page.clock.runFor(SETTLE_MS);
  await expect(
    page.locator(`[data-turn="comment:${scene.lastComment}"]`),
    "the load draws the last comment"
  ).toBeVisible();
  // The Conversation reads A's comments a page at a time and draws an ask only once the pages read
  // reach its activity (`activityFrontier`). A's asks are older than every comment, so the load is
  // whole only once the last page is read and the line under the list is gone. `settleReads` waits
  // on the four families, not that list; this waits while the clock flows, as a person's page does.
  await expect(
    page.getByText("Loading older comments…", { exact: true }),
    "the load reads every page of A's comments"
  ).toHaveCount(0, { timeout: 60_000 });
  // The Conversation draws its cards in steps, each in a timer of its own (`useDrawnCount`), and
  // A's asks, older than every comment, are drawn last. The clock's pause below stops the steps,
  // so this waits for a card of each ask while the clock still flows, as a person's page does.
  await expect
    .poll(async () => (await askIds(page, '[data-turn^="ask:"]', "data-turn")).length, {
      message: "the load draws a card of each of A's asks",
      timeout: 60_000,
    })
    .toBe(scene.threads.length);
  if (!freshness) {
    await openIssueDetails(page);
    const header = page.getByTestId("issue-header");
    await header.getByRole("button", { name: /^Referenced by/ }).click();
    await expect(header.getByRole("region", { name: "Referenced by" })).toBeVisible();
    await expect(
      turns.locator(`a[data-dispatch-ref="dispatch://${scene.askIssue}/ask/${scene.ask}"]`),
      "Y's ask is cited by two references"
    ).toHaveCount(2);
  }
  await expect
    .poll(
      () =>
        scene.setup
          .filter((read) => !reads.some((sent) => sameKey(sent, read) && sent.ok))
          .map((read) => read.key),
      { message: "the load answers every read the page holds", timeout: 60_000 }
    )
    .toEqual([]);
  await pauseAfterInterval(page);
  expect(await settleReads(page, reads, maps, "the load"), "the load's reads settle").toBe(true);
  const cards = await askIds(page, '[data-turn^="ask:"]', "data-turn");
  const references = await askIds(page, 'a[data-dispatch-ref*="/ask/"]', "data-dispatch-ref");
  expect([...cards].sort(), "the Conversation draws a card of each of A's asks").toEqual(
    [...scene.threads].sort()
  );
  // Beside the scene's citations, the comments' `#` candidates link A's block asks.
  expect(
    scene.citedAsks.filter((id) => !references.includes(id)),
    "the page's references cite each ask the scene cites"
  ).toEqual([]);
  expect(
    references.filter((id) => !scene.citedAsks.includes(id) && !scene.blockAsks.includes(id)),
    "the page's references cite no ask but the scene's and A's block asks"
  ).toEqual([]);
  const surface: AskSurface = { cards: new Set(cards), references: new Set(references) };
  const { family, threads, unattributed } = onSurface(reads, surface);
  const loaded = counted(family);
  writeFileSync(
    test.info().outputPath("load.json"),
    `${JSON.stringify({ ask_threads: counted(threads), question_maps: countedMaps(maps), requests: loaded, unattributed: counted(unattributed) }, null, 2)}\n`
  );
  const byKey = counted(family.map((read) => ({ ...read, kind: "load" })));
  expect(
    byKey.filter((read) => !scene.setup.some((one) => sameKey(one, read))).map((read) => read.key),
    "the load reads nothing of the four families the scene does not name"
  ).toEqual([]);
  expect(
    byKey.filter((read) => read.count !== 1).map((read) => [read.key, read.count]),
    "the load sends one request for each read, however many references observe it"
  ).toEqual([]);
  expect(
    counted(threads.map((read) => ({ ...read, kind: "load" })))
      .filter((read) => read.count !== 1)
      .map((read) => [read.key, read.count]),
    "the load reads each ask card's thread once"
  ).toEqual([]);
  expect(
    unattributed
      .filter((read) => !scene.blockAsks.includes(read.key[1] ?? ""))
      .map((read) => read.key),
    "the only asks both a card and a reference read are A's block asks"
  ).toEqual([]);
  expect(
    reads.filter((read) => !read.ok).map((read) => read.key),
    "every read of the load answers"
  ).toEqual([]);
  expect(
    new Set(byKey.filter((read) => read.family === "issue-summary").map((read) => read.key[1]))
      .size,
    "the page holds the summaries of distinct issues"
  ).toBe(DISTINCT_SUMMARY_KEYS);
  const heldMaps = [
    ...new Map(maps.map((request) => [JSON.stringify(mapKey(request)), mapKey(request)])).values(),
  ];
  return { frames, heldMaps, maps, page, reads, surface };
}

/**
 * Proves the ledger before a window: the probe P, which the page cites once and nothing else
 * names, is retitled by bob, the page receives the frame of the event the log gave the write, and
 * the ledger then holds exactly one background read of P's summary and no question map. The
 * requests it took are left behind: the window counts from after them.
 */
async function proveLedger(
  view: ClassPage,
  scene: ClassScene,
  title: string
): Promise<ClassLedger["probe"] & { readonly working: boolean }> {
  const { frames, maps, page, reads, surface } = view;
  await pauseAfterInterval(page);
  const fromReads = reads.length;
  const fromMaps = maps.length;
  await patchIssue(scene.p, { title }, BOB);
  const { scenario, written } = await loggedWrite(scene.cursor.at, [
    {
      match: (event) => event.type === "issue.updated" && event.issue_key === scene.p,
      what: `the probe's retitle of ${scene.p}`,
    },
  ]);
  const observed = await framesDelivered(frames, scenario);
  const settled = await settleReads(page, reads, maps, `the ledger proof "${title}"`);
  scene.cursor.at = written.at(-1)?.id ?? scene.cursor.at;
  const { family, threads, unattributed } = onSurface(reads.slice(fromReads), surface);
  const requests = counted([...family, ...unattributed]);
  const proof: ClassLedger = {
    ask_threads: [],
    event_observed: observed,
    events: { scenario: [], written: [] },
    expected: [{ ...summaryRead(scene.p), kind: EVENT_READ }],
    issue_marks: issueMarks([]),
    ledger_working: true,
    probe: {
      ask_threads: 0,
      event: null,
      event_observed: false,
      question_maps: 0,
      requests: [],
    },
    question_maps: { expected: [], requests: [] },
    read_purpose: READ_HEADER,
    requests,
    row: "ledger proof",
    shape: "",
    window: 0,
    window_complete: settled,
  };
  return {
    ask_threads: threads.length,
    event: scenario[0]?.id ?? null,
    event_observed: observed,
    question_maps: maps.length - fromMaps,
    requests,
    working:
      ledgerVerdict(proof).verdict === "PASS" && maps.length === fromMaps && threads.length === 0,
  };
}

/** One window of a class: the events its write appends, and what it changes of the page's reads. */
interface ClassWindow {
  readonly events: readonly Wanted[];
  /** The page's reads of the four families the write changes. */
  readonly expected: readonly FamilyKey[];
  /** The question maps it can change, or every map the page holds. */
  readonly maps: readonly (readonly string[])[] | "held";
  /** The issues its event names in `references_changed` only as the owner of content the write
   *  changed, which the server marks with `issue_key` equal to the key, and those it names itself,
   *  which it leaves unmarked (`refs.CountedChanges`): whether the event says which issue's own
   *  panel moved. */
  readonly issues?: { readonly owners: readonly string[]; readonly direct: readonly string[] };
}

const execFileAsync = promisify(execFile);

/** The harness's own server binary (`e2e/run-server.sh`), which the access class runs. */
const SERVER_BIN =
  process.env.DISPATCH_E2E_SERVER_BIN ||
  fileURLToPath(new URL("../../envoy/dispatch-e2e", import.meta.url));

/**
 * Gives `project` to `owner` as an operator does, `envoy-dispatch project-owner`, the one writer of
 * `project.access_changed` (`access.SetOwner`): no route writes it. It writes into this stack's own
 * database, and the server's feed carries what another process commits. Answers the id of the
 * event it wrote.
 */
async function giveProject(project: string, owner: string): Promise<number> {
  const database = stackValue(process.env, "DATABASE_URL");
  if (database === undefined) throw new Error("no DATABASE_URL names this stack's database");
  const { stdout } = await execFileAsync(SERVER_BIN, ["project-owner", project, owner], {
    env: { DATABASE_URL: database, PATH: process.env.PATH ?? "" },
  });
  const id = /\(event (\d+)\)/.exec(stdout)?.[1];
  if (id === undefined) throw new Error(`project-owner wrote no event: ${stdout}`);
  return Number(id);
}

/**
 * Each class's write for one window, and what it changes, written from the scene alone: which
 * reads the page holds, and what the write changes of what each answers.
 */
function classWindows(
  scene: ClassScene
): Record<MeasuredClass, (window: number) => Promise<ClassWindow>> {
  const issueEvent = (type: string, key: string): Wanted => ({
    match: (event) => event.type === type && event.issue_key === key,
    what: `${type} of ${key}`,
  });
  const itsEvent = (type: string, id: string): Wanted => ({
    match: (event) => event.type === type && field(event.payload, "id") === id,
    what: `${type} of ${id}`,
  });
  const panelA = referencesRead(`dispatch://${scene.a}`);
  const specBlock = referencesRead(`dispatch://${scene.a}/spec#b-${scene.specBlock}`);
  const commentBlock = (id: string) =>
    referencesRead(`dispatch://${scene.a}/comment/${id}#b-${scene.blocks[id]}`);
  let inventory = "";
  let paragraph = CITED_PARAGRAPH;
  return {
    // T is A's child: A's panel lists T's child_of edge, whose excerpt is T's title.
    "issue title": async (window) => {
      await patchIssue(scene.t, { title: `Class target retitled ${window}` }, BOB);
      return {
        events: [issueEvent("issue.updated", scene.t)],
        expected: [summaryRead(scene.t), panelA],
        maps: [],
      };
    },
    // A status is in T's summary alone: no edge or excerpt shows it.
    "issue status": async (window) => {
      await patchIssue(scene.t, { status: window % 2 === 0 ? "in_progress" : "todo" }, BOB);
      return {
        events: [issueEvent("issue.updated", scene.t)],
        expected: [summaryRead(scene.t)],
        maps: [],
      };
    },
    // A's summary lists its documents, and A's panel lists each one's attached_to edge: a new
    // document, a rename and a removal each move both. The removed document's own panel is not
    // on this page.
    "document inventory": async (window) => {
      const step = window % 3;
      if (step === 0) {
        const name = `inventory-${window}.md`;
        inventory = (await createIssueArtifact(scene.a, { name }, BOB)).artifact.id;
      } else if (step === 1) {
        await renameArtifact(inventory, { name: `inventory-${window}-renamed.md` }, BOB);
      } else {
        await removeArtifact(inventory, BOB);
      }
      const type = ["artifact.created", "artifact.renamed", "artifact.removed"][step] ?? "";
      return {
        events: [
          {
            match: (event) =>
              event.type === type && field(field(event.payload, "artifact"), "id") === inventory,
            what: `${type} of ${inventory}`,
          },
        ],
        expected: [summaryRead(scene.a), panelA],
        maps: [],
      };
    },
    // A's summary names its spec's latest version, the cited paragraph's read holds its text, and
    // A's spec's question map is the questions its latest version declares. The event names A only
    // as the owner of the changed paragraph, marked, so A's own panel, which lists the edges into
    // A alone, is not read.
    "document version": async (window) => {
      const next = `Paragraph 2, version ${window + 1}:`;
      await editArtifact(
        scene.specA,
        { ops: [{ find: paragraph, op: "replace", with: next }] },
        BOB
      );
      paragraph = next;
      return {
        events: [
          {
            match: (event) =>
              event.type === "artifact.version" &&
              field(event.payload, "artifact_id") === scene.specA,
            what: `artifact.version of ${scene.specA}`,
          },
        ],
        expected: [summaryRead(scene.a), specBlock],
        issues: { direct: [], owners: [scene.a] },
        maps: [["references", "questions", "artifact", scene.specA]],
      };
    },
    // The ask's read holds its question; the ask is on no block, so no question map holds it.
    "ask edit": async (window) => {
      await editAsk(scene.ask, { question: `Open question 0, edited ${window}: who reads first?` });
      return {
        events: [itsEvent("ask.edited", scene.ask)],
        expected: [askRead(scene.ask)],
        maps: [],
      };
    },
    "ask answer": async (window) => {
      const { ask } = await getAsk(scene.ask);
      await answerAsk(
        scene.ask,
        {
          expected_edited_at: ask.edited_at,
          ...(ask.answer?.at === undefined ? {} : { expected_answer_at: ask.answer.at }),
          text: `Answer ${window}: the ledger reads first.`,
        },
        BOB
      );
      return {
        events: [itsEvent("ask.answered", scene.ask)],
        expected: [askRead(scene.ask)],
        maps: [],
      };
    },
    "ask recipient": async (window) => {
      await handAskOn(scene.ask, window % 2 === 0 ? "bob" : "alice");
      return {
        events: [itsEvent("ask.asked_of", scene.ask)],
        expected: [askRead(scene.ask)],
        maps: [],
      };
    },
    // The reply's read holds its body, its root's lists it, and its block's holds the block's text.
    "comment edit": async (window) => {
      await editComment(scene.reply, { body: `${scene.replyBody} Reworded ${window}.` }, BOB);
      return {
        events: [itsEvent("comment.edited", scene.reply)],
        expected: [commentRead(scene.reply), commentRead(scene.root), commentBlock(scene.reply)],
        maps: [],
      };
    },
    "comment delete": async (window) => {
      const doomed = scene.doomed[window];
      if (doomed === undefined) throw new Error(`no reply is left to delete in window ${window}`);
      await deleteComment(doomed, BOB);
      return {
        events: [itsEvent("comment.deleted", doomed)],
        expected: [commentRead(doomed), commentRead(scene.root), commentBlock(doomed)],
        maps: [],
      };
    },
    // The root's read lists its replies; the new one names no block and no question.
    "comment reply": async (window) => {
      const made = await createComment(
        scene.a,
        { body: `Reply ${window}: nothing in it names a question.`, reply_to: scene.root },
        BOB
      );
      return {
        events: [itsEvent("comment.created", made.id)],
        expected: [commentRead(scene.root)],
        maps: [],
      };
    },
    // A comment on U cites A, Y's ask and A's cited paragraph: A's panel lists the new edge, the
    // ask's read counts it, and the paragraph's read lists it. A's summary counts nothing. The
    // event names A directly, unmarked, though the paragraph is A's content too, and Y only as the
    // ask's owner, marked: a new direct citation of A still reads A's panel.
    "backlink change": async (window) => {
      const made = await createComment(
        scene.u,
        {
          body: `Window ${window} cites dispatch://${scene.a}, dispatch://${scene.askIssue}/ask/${scene.ask} and dispatch://${scene.a}/spec#b-${scene.specBlock}.`,
        },
        BOB
      );
      return {
        events: [itsEvent("comment.created", made.id)],
        expected: [panelA, askRead(scene.ask), specBlock],
        issues: { direct: [scene.a], owners: [scene.askIssue] },
        maps: [],
      };
    },
    // No read of the four families is scoped by project (`reference-read-ledger.test.ts`), and
    // every question map the reader holds can change (`QUESTION_MAP_RULES`).
    "access change": async (window) => {
      const id = await giveProject("CORE", window % 2 === 0 ? "bob" : "alice");
      return {
        events: [{ match: (event) => event.id === id, what: `project.access_changed ${id}` }],
        expected: [],
        maps: "held",
      };
    },
    // A comment on U cites every issue the page cites, more than an event names of one kind
    // (`refs.CountedChangeLimit`, 100): every issue's panel holds a count it may have moved, A's
    // the one on this page, and no summary counts anything.
    "truncated reference list": async (window) => {
      const made = await createComment(
        scene.u,
        {
          body: `Window ${window} cites every issue:\n\n${scene.keys.map((key) => `dispatch://${key}`).join("\n\n")}`,
        },
        BOB
      );
      return { events: [itsEvent("comment.created", made.id)], expected: [panelA], maps: [] };
    },
  };
}

function slug(name: string): string {
  return name.replaceAll(/[^a-z0-9]+/g, "-");
}

/** Writes `ledger` beside the row's output and prints it, before any assertion reads it. */
function exportLedger(ledger: ClassLedger, name: string): void {
  const json = JSON.stringify(ledger);
  console.log(`event-class-ledger ${json}`);
  writeFileSync(test.info().outputPath(`${name}.json`), `${JSON.stringify(ledger, null, 2)}\n`);
}

/** Holds one window's ledger to the reference verdict, its question maps to theirs and its issue
 *  entries to the marks it expects, softly, so the row names every window that breaks any. */
function expectLedger(ledger: ClassLedger): void {
  const { verdict, missing, duplicate, unrelated } = ledgerVerdict(ledger);
  const where = `${ledger.row}, window ${ledger.window}`;
  expect
    .soft(
      { duplicate, missing, unrelated, verdict },
      `${where}: ${verdict}; event observed ${ledger.event_observed}, ledger working ${ledger.ledger_working}, window complete ${ledger.window_complete}`
    )
    .toEqual({ duplicate: [], missing: [], unrelated: [], verdict: "PASS" });
  expect.soft(mapsVerdict(ledger), `${where}: question maps`).toEqual([]);
  expect.soft(marksVerdict(ledger), `${where}: issue marks`).toEqual([]);
}

/** The row's budget: the shape's seed and load, and two settled ledgers in each window. */
function classRowTimeout(shape: Shape): number {
  return 120_000 + shape.comments * 300 + shape.repeats * 40_000;
}

for (const eventClass of EVENT_CLASSES) {
  // SLOW(>=2s): seeds the selected shape with 132 cited issues, loads the page, and runs two windows
  // at `ci` and five at `production`, each a real write of the class and a ledger proof before it,
  // with the page clock run past the refresh interval and the shared budget's admission.
  test(`event class ${eventClass}: each window reads what its event changes once and nothing else of the four families`, async ({
    browser,
  }) => {
    const { shape, shapeName } = selectedShape();
    test.setTimeout(classRowTimeout(shape));
    const scene = await seedClassScene(shape, false);
    const alice = await asUser(browser, "alice");
    try {
      const view = await openClassPage(await alice.newPage(), scene, false);
      const { frames, heldMaps, maps, page, reads, surface } = view;
      const windows = classWindows(scene);
      for (let window = 0; window < shape.repeats; window += 1) {
        const probe = await proveLedger(view, scene, `Ledger probe before ${eventClass} ${window}`);
        // The ledger's own requests are the probe's: the window counts from here.
        const fromReads = reads.length;
        const fromMaps = maps.length;
        const from = scene.cursor.at;
        await pauseAfterInterval(page);
        const write = await windows[eventClass](window);
        const { scenario } = await loggedWrite(from, write.events);
        const observed = await framesDelivered(frames, scenario);
        const complete = await settleReads(page, reads, maps, `${eventClass} window ${window}`);
        const written = await eventsAfter(from);
        scene.cursor.at = written.at(-1)?.id ?? scene.cursor.at;
        const mapRequests = countedMaps(maps.slice(fromMaps));
        const { family, threads, unattributed } = onSurface(reads.slice(fromReads), surface);
        const ledger: ClassLedger = {
          ask_threads: counted(threads),
          event_observed: observed,
          events: {
            scenario: scenarioEvidence(scenario),
            written: written.map(({ id, issue_key, type }) => ({ id, issue_key, type })),
          },
          expected: write.expected.map((read) => ({ ...read, kind: EVENT_READ })),
          issue_marks: issueMarks(scenario, write.issues),
          ledger_working: probe.working,
          probe: {
            ask_threads: probe.ask_threads,
            event: probe.event,
            event_observed: probe.event_observed,
            question_maps: probe.question_maps,
            requests: probe.requests,
          },
          question_maps: {
            expected: write.maps === "held" ? heldMaps : write.maps,
            requests: mapRequests,
          },
          read_purpose: READ_HEADER,
          requests: counted([...family, ...unattributed]),
          row: `event class ${eventClass}`,
          shape: shapeName,
          window,
          window_complete: complete,
        };
        exportLedger(ledger, `${slug(eventClass)}-window-${window}`);
        expectLedger(ledger);
      }
    } finally {
      await alice.close();
    }
  });
}

/** What a freshness row does to the page 31 s after its reads answered, under the page clock. */
interface FreshnessStep {
  readonly name: string;
  readonly act: (page: Page, scene: ClassScene) => Promise<void>;
}

/** Past the app's 30 s staleness (`main.tsx`), which a read events keep fresh never reaches. */
const PAST_STALENESS_MS = 31_000;

const FRESHNESS_STEPS: readonly FreshnessStep[] = [
  {
    // The Activity tab unmounts the Conversation, and the Conversation tab mounts its references
    // again. The page clock flows while the tabs draw, and stops again for the settle.
    act: async (page, scene) => {
      await page.clock.resume();
      await page.getByRole("tab", { name: "Activity" }).click();
      await expect(page.getByRole("list", { name: "Issue activity" })).toBeVisible();
      await page.getByRole("tab", { name: "Conversation" }).click();
      await expect(page.locator(`[data-turn="comment:${scene.lastComment}"]`)).toBeVisible();
    },
    name: "a remount",
  },
  {
    // TanStack's focus manager reads `visibilitychange` on a page that shows.
    act: async (page) => {
      await page.evaluate(() => {
        document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
        window.dispatchEvent(new Event("focus"));
      });
    },
    name: "a window focus",
  },
  {
    // A link to A's spec reads A's summary, and a link to the cited paragraph its block read: the
    // hover of each warms what its card shows (`prefetchReference`).
    act: async (page, scene) => {
      const turns = page.getByRole("list", { name: "Conversation turns" });
      for (const reference of [
        `dispatch://${scene.a}/spec`,
        `dispatch://${scene.a}/spec#b-${scene.specBlock}`,
      ]) {
        await turns.locator(`a[data-dispatch-ref="${reference}"]`).first().hover();
        await page.clock.runFor(SETTLE_MS);
      }
    },
    name: "a hover over a reference",
  },
];

for (const step of FRESHNESS_STEPS) {
  // SLOW(>=2s): seeds the selected shape, loads the page, proves the ledger with a real event, and
  // runs the page clock 31 s and past the refresh interval.
  test(`event class freshness: ${step.name} 31 s after the reads answered sends no read that events keep fresh`, async ({
    browser,
  }) => {
    const { shape, shapeName } = selectedShape();
    test.setTimeout(classRowTimeout(shape));
    const scene = await seedClassScene(shape, true);
    const alice = await asUser(browser, "alice");
    try {
      const view = await openClassPage(await alice.newPage(), scene, true);
      const { maps, page, reads, surface } = view;
      const probe = await proveLedger(view, scene, `Ledger probe before ${step.name}`);
      const fromReads = reads.length;
      const fromMaps = maps.length;
      await page.clock.runFor(PAST_STALENESS_MS);
      await step.act(page, scene);
      await pauseAfterInterval(page);
      const complete = await settleReads(page, reads, maps, step.name);
      const { family, threads, unattributed } = onSurface(reads.slice(fromReads), surface);
      // The reads events keep fresh: a summary and a block read (`issueSummaryQuery`,
      // `blockQuery`), an ask card's thread (`useAskThreadRead`), each never stale by its age,
      // and a question map (`EVENT_FRESH`). A reference to an ask reads it under the app's
      // defaults (`askQuery`), stale after 30 s, as `reference-read-ledger.test.ts` says, so a
      // remount or a focus may read it once: the comments' `#` links to A's block asks, whose
      // cards read the same address, so those requests name no reader of their own.
      const fresh = counted(family.filter((read) => read.family !== "ask"));
      const askThreads = counted(threads);
      const sentMaps = countedMaps(maps.slice(fromMaps));
      const appDefaults = counted([
        ...family.filter((read) => read.family === "ask"),
        ...unattributed,
      ]);
      const evidence = {
        app_default_reads: appDefaults,
        ask_threads: askThreads,
        expected: [],
        ledger_working: probe.working,
        probe,
        question_maps: sentMaps,
        requests: fresh,
        row: `event class freshness: ${step.name}`,
        shape: shapeName,
        step_done: true,
        window_complete: complete,
      };
      console.log(`event-class-freshness ${JSON.stringify(evidence)}`);
      writeFileSync(
        test.info().outputPath(`freshness-${slug(step.name)}.json`),
        `${JSON.stringify(evidence, null, 2)}\n`
      );
      expect.soft(probe.working, "the ledger proof before the step").toBe(true);
      expect.soft(complete, "the step's reads settle").toBe(true);
      expect
        .soft(fresh, `${step.name} 31 s after the load: summaries and reference lists`)
        .toEqual([]);
      expect.soft(sentMaps, `${step.name} 31 s after the load: question maps`).toEqual([]);
      expect.soft(askThreads, `${step.name} 31 s after the load: ask cards' threads`).toEqual([]);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): seeds the selected shape, loads the page, proves the ledger with a real event, and
// runs the page clock past the refresh interval while the page is hidden and once it shows.
test("event class freshness: a hidden page starts no automatic read until it is shown, and then reads what the event changed once", async ({
  browser,
}) => {
  const { shape, shapeName } = selectedShape();
  test.setTimeout(classRowTimeout(shape));
  const scene = await seedClassScene(shape, true);
  const alice = await asUser(browser, "alice");
  try {
    const view = await openClassPage(await alice.newPage(), scene, true);
    const { frames, maps, page, reads, surface } = view;
    const probe = await proveLedger(view, scene, "Ledger probe before the hidden page");
    const fromReads = reads.length;
    const fromMaps = maps.length;
    const from = scene.cursor.at;
    await setHidden(page, true);
    await pauseAfterInterval(page);
    await patchIssue(scene.t, { title: "Class target retitled while hidden" }, BOB);
    const { scenario } = await loggedWrite(from, [
      {
        match: (event) => event.type === "issue.updated" && event.issue_key === scene.t,
        what: `issue.updated of ${scene.t}`,
      },
    ]);
    const observed = await framesDelivered(frames, scenario);
    const hiddenComplete = await settleReads(page, reads, maps, "the hidden page");
    const hiddenReads = reads.length;
    const hiddenMaps = maps.length;
    await setHidden(page, false);
    await pauseAfterInterval(page);
    const shownComplete = await settleReads(page, reads, maps, "the page shown again");
    const written = await eventsAfter(from);
    const ledgerOf = (
      window: number,
      expected: readonly FamilyKey[],
      sent: readonly SentRead[],
      sentMaps: readonly MapRequest[],
      complete: boolean
    ): ClassLedger => {
      const { family, threads, unattributed } = onSurface(sent, surface);
      return {
        ask_threads: counted(threads),
        event_observed: observed,
        events: {
          scenario: scenarioEvidence(scenario),
          written: written.map(({ id, issue_key, type }) => ({ id, issue_key, type })),
        },
        expected: expected.map((read) => ({ ...read, kind: EVENT_READ })),
        issue_marks: issueMarks(scenario),
        ledger_working: probe.working,
        probe: {
          ask_threads: probe.ask_threads,
          event: probe.event,
          event_observed: probe.event_observed,
          question_maps: probe.question_maps,
          requests: probe.requests,
        },
        question_maps: { expected: [], requests: countedMaps(sentMaps) },
        read_purpose: READ_HEADER,
        requests: counted([...family, ...unattributed]),
        row: `event class freshness: ${window === 0 ? "hidden" : "shown again"}`,
        shape: shapeName,
        window,
        window_complete: complete,
      };
    };
    // Hidden, the page reads nothing; shown again, it reads T's summary, which the retitle moved,
    // once. A's panel, which the retitle moves too, is not open on a freshness page.
    const hidden = ledgerOf(
      0,
      [],
      reads.slice(fromReads, hiddenReads),
      maps.slice(fromMaps, hiddenMaps),
      hiddenComplete
    );
    const shown = ledgerOf(
      1,
      [summaryRead(scene.t)],
      reads.slice(hiddenReads),
      maps.slice(hiddenMaps),
      shownComplete
    );
    exportLedger(hidden, "freshness-hidden");
    exportLedger(shown, "freshness-shown-again");
    expectLedger(hidden);
    expectLedger(shown);
  } finally {
    await alice.close();
  }
});

type SourceKind = "comment" | "ask" | "message";
const SOURCE_KINDS: readonly SourceKind[] = ["comment", "ask", "message"];
const RESUME_BLOCKS = ["c1", "c2", "c3a", "c3b"] as const;

/** The page address of the ask a question map's `reference` names, on issue `key`. */
function askHref(key: string, reference: string): string {
  return `/issues/${key}/asks/${reference.slice(reference.lastIndexOf("/") + 1)}`;
}

function questionBlock(id: string): string {
  return `:::ask{#${id} urgency="med" multiple="false"}\nWhich way does ${id} settle?\n\n- Yes\n- No\n:::`;
}

/** Wait on the real server, not the page clock: a version can precede its settled block asks. */
async function settledQuestions(document: string, blocks: readonly string[]) {
  const read = async () => (await getDocumentQuestions(document)).questions ?? [];
  await expect
    .poll(
      async () => {
        const questions = await read();
        return blocks.every((block) =>
          questions.some((one) => one.block_id === block && one.reference !== "")
        );
      },
      { message: `all question blocks of ${document} settle`, timeout: 60_000 }
    )
    .toBe(true);
  return Object.fromEntries((await read()).map((one) => [one.block_id, one.reference]));
}

interface ShownText {
  readonly kind: SourceKind;
  readonly id: string;
  readonly block: string;
  readonly lead: string;
  readonly reference: string;
  readonly href: string;
}

async function seedQuestionPage(ciShape: boolean) {
  const shape = SHAPES.ci;
  await createProject({ key: "CORE", name: "Core" });
  const a = await createIssue({
    project: "CORE",
    spec: specOf("Issue A", shape.specBytes, A_BLOCKS),
    title: "Issue A",
  });
  if (ciShape) {
    for (let index = 0; index < shape.comments; index += 1) {
      await createComment(a.key, { body: commentBody(shape, index) });
    }
    for (let index = 0; index < shape.asks; index += 1) {
      await createAsk(a.key, { question: `Open question ${index}: which reader goes first?` });
    }
  }
  const { artifact: second } = await createIssueArtifact(a.key, {
    content: `# Review notes\n\nThe second document keeps its own ledger.\n\n${questionBlock("n1")}\n`,
    name: "review-notes.md",
  });
  const comment = await createComment(a.key, { body: "Comment reference: see #q1." });
  const ask = await createAsk(a.key, { question: "Ask reference: what follows #q2?" });
  const message = await createMessage(a.key, { body: "Message reference: see #q3." });
  // An artifact-comment write can select a different owner. This must be an issue comment.
  const anchored = await createComment(a.key, {
    anchor: { artifact: second.slug, quote: "The second document keeps its own ledger." },
    body: "Second document reference: see #n1.",
  });
  expect(anchored.anchor?.artifact_id, "the issue comment is anchored to the second document").toBe(
    second.id
  );
  const links = await settledQuestions(a.primary_artifact_id, A_BLOCKS);
  const secondLinks = await settledQuestions(second.id, ["n1"]);
  const text = (kind: SourceKind, id: string, block: string, lead: string): ShownText => {
    const reference = (block === "n1" ? secondLinks : links)[block];
    return { block, href: askHref(a.key, reference), id, kind, lead, reference };
  };
  const texts = [
    text("comment", comment.id, "q1", "Comment reference:"),
    text("ask", ask.id, "q2", "Ask reference:"),
    text("message", message.id, "q3", "Message reference:"),
    text("comment", anchored.id, "n1", "Second document reference:"),
  ];
  return { a, second, texts };
}

function mapCounts(requests: readonly MapRequest[], documents: Readonly<Record<string, string>>) {
  const byDocument: Record<string, number> = Object.fromEntries(
    Object.keys(documents).map((key) => [key, 0])
  );
  const byKind: Record<string, number> = { artifact: 0, ask: 0, comment: 0, message: 0 };
  for (const request of requests) {
    const document =
      Object.entries(documents).find(([, id]) => id === request.document)?.[0] ??
      request.document ??
      "no_document";
    byDocument[document] = (byDocument[document] ?? 0) + 1;
    byKind[request.kind] = (byKind[request.kind] ?? 0) + 1;
  }
  return { documents: byDocument, kinds: byKind, requests: requests.length };
}

/** Routing and continuing these reads disables Playwright's HTTP cache, including the server's
 *  60-second source-map cache headers. Counts therefore cover every query fetch on either build. */
async function uncachedQuestionMaps(page: Page): Promise<void> {
  await page.route("**/api/v1/references/questions?*", (route) => route.continue());
}

/** A mixed-build control. Set DISPATCH_E2E_STRIP_QUESTION_DOCUMENT=comment,ask,message (or one
 *  kind) for the page-load row and the first resume row; the older-answers resume row strips
 *  every kind (`openResumePage(browser, true)`). */
async function stripQuestionDocuments(page: Page, kinds: readonly SourceKind[]) {
  const removed = { fields: 0 };
  if (kinds.length === 0) return removed;
  await page.route("**/api/v1/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    const selected =
      kinds.length === SOURCE_KINDS.length ||
      kinds.some((kind) => path.split("/").includes(`${kind}s`));
    if (request.method() !== "GET" || path === "/api/v1/references/questions" || !selected) {
      await route.fallback();
      return;
    }
    const response = await route.fetch();
    if (!response.ok() || !response.headers()["content-type"]?.includes("application/json")) {
      await route.fulfill({ response });
      return;
    }
    const strip = (value: unknown): unknown => {
      if (Array.isArray(value)) return value.map(strip);
      if (value === null || typeof value !== "object") return value;
      return Object.fromEntries(
        Object.entries(value).flatMap(([key, child]) => {
          if (key === "question_document") {
            removed.fields += 1;
            return [];
          }
          return [[key, strip(child)]];
        })
      );
    };
    const headers = Object.fromEntries(
      Object.entries(response.headers()).filter(
        ([key]) => key !== "content-encoding" && key !== "content-length"
      )
    );
    await route.fulfill({ headers, json: strip(await response.json()), response });
  });
  return removed;
}

function strippedKinds(): SourceKind[] {
  const value = process.env.DISPATCH_E2E_STRIP_QUESTION_DOCUMENT;
  if (!value) return [];
  const kinds = value.split(",");
  for (const kind of kinds) {
    if (!SOURCE_KINDS.includes(kind as SourceKind)) throw new Error(`unknown source kind ${kind}`);
  }
  return kinds as SourceKind[];
}

/** Keep the count window open until admission has released every owed read and a whole
 *  recovery interval starts no map. Issued-request quiet alone misses reads still queued by
 *  the shared budget; measuring a full quiet interval after them also catches a delayed repeat. */
async function drainMaps(
  page: Page,
  requests: readonly MapRequest[],
  quietFor: (ms: number) => boolean
) {
  const started = await page.evaluate(() => performance.now());
  for (let turn = 0; turn < SETTLE_TURNS; turn += 1) {
    const before = requests.length;
    expect(
      await settleReads(page, [], requests, "the document-map count window"),
      "document-map admission and reads settle"
    ).toBe(true);
    await page.clock.runFor(WHOLE_CACHE_REFRESH_MS + SETTLE_MS);
    await expect.poll(() => quietFor(0), { message: "all issued page reads answer" }).toBe(true);
    await everyMapAnswered(requests, "the count window");
    if (before === requests.length && (await admissionClaims(page)) === 0) {
      return (await page.evaluate(() => performance.now())) - started;
    }
  }
  throw new Error("document-map count window never reached a full admitted quiet interval");
}

async function drawnHref(page: Page, turn: string, reference: string) {
  return page.evaluate(
    ({ turnId, ref }) => {
      const links = document.querySelectorAll(
        `[data-turn="${turnId}"] a[data-dispatch-ref="${ref}"]`
      );
      return links.length === 1 ? (links[0]?.getAttribute("href") ?? null) : null;
    },
    { ref: reference, turnId: turn }
  );
}

async function shownTexts(page: Page, texts: readonly ShownText[]) {
  for (const text of texts) {
    await expect(page.locator(`[data-turn="${text.kind}:${text.id}"]`)).toContainText(text.lead);
  }
}

// SLOW(>=2s): writes and settles four real block asks, then drains the uncached browser's reads
// through the whole refresh window before counting and checking each kind's rendered question.
test("a page load reads one question map for each shown document", async ({ browser }) => {
  test.setTimeout(120_000);
  const world = await seedQuestionPage(false);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const requests = recordMapRequests(page);
    const traffic = watchTraffic(page);
    await uncachedQuestionMaps(page);
    const stripped = await stripQuestionDocuments(page, strippedKinds());
    await page.goto(`/issues/${world.a.key}/conversation`);
    await shownTexts(page, world.texts);
    await page.clock.pauseAt((await page.evaluate(() => Date.now())) + SETTLE_MS);
    await drainMaps(page, requests, traffic.quietFor);
    const documents = { A_spec: world.a.primary_artifact_id, A_second: world.second.id };
    const links = await Promise.all(
      world.texts.map(async (text) => ({
        ...text,
        drawn_href: await drawnHref(page, `${text.kind}:${text.id}`, text.reference),
        source_reads: requests.filter(
          (request) => request.kind === text.kind && request.id === text.id
        ).length,
      }))
    );
    const line = {
      ...mapCounts(requests, documents),
      ids: documents,
      links,
      stripped_fields: stripped.fields,
    };
    console.log(`question-map-load-page ${JSON.stringify(line)}`);
    await writeFile(
      test.info().outputPath("question-map-load-page.json"),
      JSON.stringify(line, null, 2)
    );
    await page.screenshot({ path: test.info().outputPath("question-map-load-page.png") });
    for (const kind of SOURCE_KINDS) {
      expect.soft(line.kinds[kind], `${kind} texts read documents, not source maps`).toBe(0);
    }
    expect
      .soft(
        requests.every((request) => request.kind === "artifact"),
        "each request reads kind=artifact"
      )
      .toBe(true);
    expect
      .soft(
        Object.entries(line.documents)
          .filter(([document, count]) => count > 0 && !Object.hasOwn(documents, document))
          .map(([document]) => document),
        "question-map requests count only against shown documents"
      )
      .toEqual([]);
    for (const [document, count] of Object.entries(line.documents)) {
      expect.soft(count, `${document} is read at most once`).toBeLessThanOrEqual(1);
    }
    for (const link of links) {
      expect
        .soft(link.drawn_href, `${link.kind} #${link.block} draws its settled ask link`)
        .toBe(link.href);
    }
  } finally {
    await alice.close();
  }
});

interface ResumeSocket {
  readonly socket: WebSocket;
  readonly events: string[];
  readonly starts: (boolean | null)[];
}

function recordResumeSockets(page: Page): ResumeSocket[] {
  const sockets: ResumeSocket[] = [];
  page.on("websocket", (socket) => {
    if (!isLiveSocket(socket)) return;
    const seen: ResumeSocket = { events: [], socket, starts: [] };
    sockets.push(seen);
    socket.on("framereceived", ({ payload }) => {
      const frame: unknown = JSON.parse(String(payload));
      if (field(frame, "type") === "event") seen.events.push(String(field(frame, "id")));
      if (field(frame, "type") === "events_start") {
        const complete = field(frame, "replay_complete");
        seen.starts.push(typeof complete === "boolean" ? complete : null);
      }
    });
  });
  return sockets;
}

async function openResumePage(browser: Browser, olderAnswers: boolean) {
  const world = await seedQuestionPage(true);
  const pending = await createComment(world.a.key, {
    body: `Future decisions: ${RESUME_BLOCKS.map((block) => `#${block}`).join(" ")}.`,
  });
  const b = await createIssue({
    force: true,
    project: "CORE",
    spec: specOf("Issue B", 1_024, [B_BLOCK]),
    title: "Issue B",
  });
  const bComment = await createComment(b.key, { body: "B's decisions: #qb and #qb2." });
  const bLinks = await settledQuestions(b.primary_artifact_id, [B_BLOCK]);
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  await page.clock.install();
  const requests = recordMapRequests(page);
  const events = recordFeedEvents(page);
  const sockets = recordResumeSockets(page);
  const traffic = watchTraffic(page);
  await uncachedQuestionMaps(page);
  const stripped = await stripQuestionDocuments(
    page,
    olderAnswers ? SOURCE_KINDS : strippedKinds()
  );
  const control = { aboveHead: false, rewrites: 0 };
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    const rewrite = control.aboveHead;
    const server = route.connectToServer();
    // Preserve 1012: a 4001 rotation marks no gap and cannot exercise recovery.
    server.onClose((code, reason) => route.close({ code, reason }));
    route.onMessage((message) => {
      const frame = JSON.parse(String(message));
      if (
        rewrite &&
        frame.type === "subscribe" &&
        frame.view?.kind === "events" &&
        frame.resume?.since !== undefined
      ) {
        control.rewrites += 1;
        server.send(JSON.stringify({ ...frame, resume: { since: "999999999999" } }));
      } else server.send(message);
    });
  });
  await page.goto(`/issues/${b.key}/conversation`);
  await expect(
    page.locator(`[data-turn="comment:${bComment.id}"] a[data-dispatch-ref="${bLinks.qb}"]`)
  ).toHaveAttribute("href", askHref(b.key, bLinks.qb));
  await expect
    .poll(
      () =>
        requests.some(
          (request) =>
            request.kind === "artifact" && request.id === b.primary_artifact_id && request.answered
        ),
      { message: "B's document map is cached before navigating away" }
    )
    .toBe(true);
  await everyMapAnswered(requests, "B's preload");
  const bLoad = [...requests];
  await navigateInApp(page, `/issues/${world.a.key}/conversation`);
  await shownTexts(page, world.texts);
  await expect(page.locator(`[data-turn="comment:${pending.id}"]`)).toContainText(
    "#c1 #c2 #c3a #c3b"
  );
  for (const text of world.texts) {
    await expect(
      page.locator(`[data-turn="${text.kind}:${text.id}"] a[data-dispatch-ref="${text.reference}"]`)
    ).toHaveAttribute("href", text.href);
  }
  await expect
    .poll(() => traffic.quietFor(0), { message: "startup reads settle before pausing" })
    .toBe(true);
  await everyMapAnswered(requests, "A's startup");
  await page.clock.pauseAt((await page.evaluate(() => Date.now())) + SETTLE_MS);
  await drainMaps(page, requests, traffic.quietFor);
  await expect.poll(() => sockets[0]?.starts.length).toBe(1);
  const documents = {
    A_spec: world.a.primary_artifact_id,
    A_second: world.second.id,
    B_spec: b.primary_artifact_id,
  };
  expect(
    bLoad.some((request) => request.document === b.primary_artifact_id),
    "B's map was preloaded"
  ).toBe(true);
  await expect(page.locator(`[data-turn="comment:${bComment.id}"]`)).toHaveCount(0);
  return {
    ...world,
    alice,
    b,
    bComment,
    bLoad,
    control,
    documents,
    events,
    load: [...requests],
    page,
    pending,
    requests,
    sockets,
    stripped,
    traffic,
  };
}

interface ResumePage {
  readonly a: { readonly key: string; readonly primary_artifact_id: string };
  readonly b: { readonly key: string; readonly primary_artifact_id: string };
  readonly bComment: { readonly id: string };
  readonly pending: { readonly id: string };
  readonly alice: { close(): Promise<void> };
  readonly page: Page;
  readonly requests: MapRequest[];
  readonly events: FeedEvent[];
  readonly sockets: ResumeSocket[];
  readonly documents: Readonly<Record<string, string>>;
  readonly bLoad: MapRequest[];
  readonly load: MapRequest[];
  readonly control: { aboveHead: boolean; rewrites: number };
  readonly stripped: { fields: number };
  readonly traffic: { quietFor(ms: number): boolean };
}

interface ResumeWindow {
  readonly name: string;
  readonly block: string;
  readonly complete: boolean;
  readonly started_at: number;
  readonly drained_ms: number;
  readonly starts: (boolean | null)[];
  readonly socket_count: number;
  readonly gap_events: string[];
  readonly replayed_gap_events: string[];
  readonly documents: Record<string, number>;
  readonly kinds: Record<string, number>;
  readonly requests: number;
  readonly href: string;
  readonly drawn_href: string | null;
}

async function resumeWindow(
  world: ResumePage,
  name: string,
  block: string,
  complete: boolean,
  changeB = false
) {
  const { page, requests, sockets, a, b, control } = world;
  const first = sockets.at(-1);
  if (!first) throw new Error("no page live socket");
  const keys = changeB ? [a.key, b.key] : [a.key];
  const beforeEvents = (
    await Promise.all(keys.map((key) => getIssueEvents(key, { limit: 1, order: "desc" })))
  ).flat();
  const head = Math.max(0, ...beforeEvents.map((event) => event.id));
  const from = requests.length;
  const socketIndex = sockets.length;
  const fromEvent = world.events.length;
  control.aboveHead = !complete;
  const closed = first.socket.waitForEvent("close");
  await disconnectLiveSockets();
  await closed;
  await writeVersion(a.primary_artifact_id, questionBlock(block));
  if (changeB) await writeVersion(b.primary_artifact_id, questionBlock("qb2"));
  const links = await settledQuestions(a.primary_artifact_id, [block]);
  if (changeB) await settledQuestions(b.primary_artifact_id, ["qb2"]);
  const gap = (
    await Promise.all(keys.map((key) => getIssueEvents(key, { limit: 100, order: "desc" })))
  )
    .flat()
    .filter((event) => event.id > head)
    .map((event) => String(event.id));
  // Exactly one advance spends the reconnect draw. Replay/horizon waits below use real time
  // while the page clock stays paused, so a 45-second silence check cannot create another resume.
  await page.clock.fastForward(RECONNECT_SPREAD_MS);
  await expect.poll(() => sockets[socketIndex]?.starts.length, { timeout: 60_000 }).toBe(1);
  const resumed = sockets[socketIndex];
  if (!resumed) throw new Error("no resumed socket");
  const startedAt = await page.evaluate(() => performance.now());
  if (complete) {
    await expect
      .poll(() => gap.every((id) => resumed.events.includes(id)), {
        message: "the complete replay delivers every gap event before the page clock advances",
        timeout: 60_000,
      })
      .toBe(true);
  }
  const drainedMs = await drainMaps(page, requests, world.traffic.quietFor);
  const reference = links[block] ?? "";
  const href = askHref(a.key, reference);
  return {
    name,
    block,
    complete,
    started_at: startedAt,
    drained_ms: drainedMs,
    starts: [...resumed.starts],
    socket_count: sockets.length - socketIndex,
    gap_events: gap,
    replayed_gap_events: gap.filter((id) => resumed.events.includes(id)),
    events: world.events
      .slice(fromEvent)
      .map((event) => ({ type: event.type, document: event.document ?? null })),
    ...mapCounts(requests.slice(from), world.documents),
    href,
    drawn_href: await drawnHref(page, `comment:${world.pending.id}`, reference),
  };
}

function expectResumeWindow(window: ResumeWindow) {
  expect.soft(window.starts, `${window.name}: replay_complete`).toEqual([window.complete]);
  expect.soft(window.socket_count, `${window.name}: exactly one resumed socket`).toBe(1);
  expect
    .soft(window.gap_events.length, `${window.name}: the gap contains committed events`)
    .toBeGreaterThan(0);
  // A complete window has already waited for every gap event (`resumeWindow`'s poll), so only an
  // incomplete one checks that none was replayed.
  if (!window.complete) {
    expect.soft(window.replayed_gap_events, `${window.name}: gap-event replay`).toEqual([]);
  }
  expect.soft(window.documents.A_spec, `${window.name}: requests counted against A's spec`).toBe(1);
  for (const [document, count] of Object.entries(window.documents)) {
    const bound = document === "A_spec" || (!window.complete && document === "A_second") ? 1 : 0;
    expect
      .soft(count, `${window.name}: ${document} question-map requests`)
      .toBeLessThanOrEqual(bound);
  }
  if (window.complete) {
    for (const kind of SOURCE_KINDS) {
      expect.soft(window.kinds[kind], `${window.name}: ${kind} source reads`).toBe(0);
    }
  }
  expect
    .soft(window.drawn_href, `${window.name}: #${window.block} draws its changed ask link`)
    .toBe(window.href);
}

// SLOW(>=2s): seeds the ci issue, caches B in-app, then measures four real 1012 reconnects with
// server settlement and a full five-second recovery/throttle observation after every start.
test("a resumed live socket reads each shown question map at most once", async ({ browser }) => {
  test.setTimeout(240_000);
  const world = await openResumePage(browser, false);
  try {
    const windows = [];
    windows.push(await resumeWindow(world, "case1", "c1", true, true));
    windows.push(await resumeWindow(world, "case2", "c2", false));
    windows.push(await resumeWindow(world, "case3a", "c3a", false));
    windows.push(await resumeWindow(world, "case3b", "c3b", false));
    const bLinks = await settledQuestions(world.b.primary_artifact_id, ["qb2"]);
    const remountFrom = world.requests.length;
    await navigateInApp(world.page, `/issues/${world.b.key}/conversation`);
    await expect(world.page.locator(`[data-turn="comment:${world.bComment.id}"]`)).toContainText(
      "B's decisions:"
    );
    await drainMaps(world.page, world.requests, world.traffic.quietFor);
    const remount = {
      ...mapCounts(world.requests.slice(remountFrom), world.documents),
      drawn_href: await drawnHref(world.page, `comment:${world.bComment.id}`, bLinks.qb2 ?? ""),
      href: askHref(world.b.key, bLinks.qb2),
    };
    const line = {
      shape: "ci",
      older_answers: false,
      ids: world.documents,
      initial_start: world.sockets[0]?.starts,
      b_preload: mapCounts(world.bLoad, world.documents),
      load: mapCounts(world.load, world.documents),
      rewrites: world.control.rewrites,
      windows,
      remount,
    };
    console.log(`question-map-load-resume ${JSON.stringify(line)}`);
    await writeFile(
      test.info().outputPath("question-map-load-resume.json"),
      JSON.stringify(line, null, 2)
    );
    await world.page.screenshot({ path: test.info().outputPath("question-map-load-resume.png") });
    expect.soft(line.initial_start, "the initial start replays completely").toEqual([true]);
    for (const window of windows) expectResumeWindow(window);
    expect
      .soft(remount.drawn_href, "B's invalidated cached map is fresh when remounted")
      .toBe(remount.href);
  } finally {
    await world.alice.close();
  }
});

// SLOW(>=2s): repeats the real incomplete replay with all source-bearing answers stripped, then
// drains the whole recovery interval to measure the old-server fallback during a mixed-build roll.
test("a resumed live socket keeps document bounds with older source answers", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const world = await openResumePage(browser, true);
  try {
    const window = await resumeWindow(world, "older-case2", "c2", false);
    const line = {
      shape: "ci",
      older_answers: true,
      ids: world.documents,
      initial_start: world.sockets[0]?.starts,
      load: mapCounts(world.load, world.documents),
      stripped_fields: world.stripped.fields,
      rewrites: world.control.rewrites,
      windows: [window],
    };
    console.log(`question-map-load-resume ${JSON.stringify(line)}`);
    await writeFile(
      test.info().outputPath("question-map-load-resume-older.json"),
      JSON.stringify(line, null, 2)
    );
    await world.page.screenshot({
      path: test.info().outputPath("question-map-load-resume-older.png"),
    });
    expect.soft(line.initial_start, "the initial start replays completely").toEqual([true]);
    for (const kind of SOURCE_KINDS) {
      expect
        .soft(line.load.kinds[kind], `older answers load the ${kind} source fallback`)
        .toBeGreaterThan(0);
    }
    expectResumeWindow(window);
  } finally {
    await world.alice.close();
  }
});
