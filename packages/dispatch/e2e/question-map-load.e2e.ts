/** @stack real
 * The question-map load of one open issue, measured in a real browser on the real server: how
 * many question maps the page reads for each event, by event class, each read a
 * `GET /api/v1/references/questions` or a member of a read of several records
 * (`GET /api/v1/reference-reads`), which the margin's open-ask cards send (`recordMapRequests`).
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
 * The row prints one line, `question-map-load {json}`, before it asserts any bound, so a build
 * that breaks a bound prints its counts too; only the load's own checks, that the shown spec's map
 * was read and that each comment draws its `#` link, come before it. The bounds are the one above
 * for each event; for a hidden page, no request while it is hidden and one read of A's spec once
 * it shows; and for the entry chunk, `br`, with a `Vary` that names `Accept-Encoding`.
 *
 * The separate compatibility row writes eight future-type events at a 7.5-second cadence on the
 * page's clock, which carries every page timer between them. Each event's window counts every GET
 * from the write until its refresh has landed: the write and its frame with the clock held still,
 * then `SETTLE_MS` run on it. The app's credential poll is the one read no event starts, and
 * TanStack restarts its interval at every update of its query, so the row has one poll answered
 * at a page time it chose and places every window between the ticks that follow. It prints the
 * real event ids and each window's reads before checking their exact scope.
 *
 * The page-load row counts uncached map reads for all three source kinds and an anchored comment
 * on a second document. The resume rows keep the page clock paused through real socket replay,
 * count full and incomplete recovery separately, and repeat incomplete recovery with old answers.
 */

import { writeFile } from "node:fs/promises";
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
  disconnectLiveSockets,
  editArtifact,
  getAsk,
  getDocumentQuestions,
  getIssue,
  getIssueEvents,
  patchIssue,
  putIssueState,
  rotateLiveSockets,
} from "./api";
import { expectTimeout } from "./expect-timeout";
import { isLiveSocket, isLiveSocketUrl } from "./live-socket-watch";
import { issueReferenceName } from "./reference-surfaces";
import { navigateInApp } from "./sends";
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

/** The route of a question-map read. */
const QUESTIONS_PATH = "/api/v1/references/questions";

/** The read of several records a page's gathered reads send
 *  (`web/src/features/refs/reference-reads-together.ts`): the margin's open-ask cards read a
 *  question map as one member of it, beside their asks (`MarginReadTogether`). */
const READ_SEVERAL_PATH = "/api/v1/reference-reads";

/** One question-map read the page sent, a `GET /api/v1/references/questions` or a member of a
 *  read of several records that names one, and, once it has its answer, the document it counts
 *  against: its own `id` for a `kind=artifact` read, the `document` its answer names for a read of
 *  a source, and null for a read whose answer names none (a failed request, a refusal, or a source
 *  whose text belongs to no document). A text in the Conversation and an open ask's card in the
 *  margin read one map under one query key, so either form can carry the read: the observer that
 *  fetches first, or whose options the query took last, sends it. */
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

/** Every question-map read `page` sends, in order, each marked once it has its answer and the
 *  document it counts against has been read from that answer: a member of a read of several
 *  records by its own status and body, which the answer holds under the read as it was asked. */
function recordMapRequests(page: Page): MapRequest[] {
  const sent: MapRequest[] = [];
  const byRequest = new Map<
    Request,
    {
      readonly gathered: boolean;
      readonly reads: readonly { readonly entry: MapRequest; readonly read: string }[];
    }
  >();
  page.on("request", (request) => {
    if (request.method() !== "GET") return;
    const url = new URL(request.url());
    const gathered = url.pathname === READ_SEVERAL_PATH;
    if (!gathered && url.pathname !== QUESTIONS_PATH) return;
    const reads = (gathered ? url.searchParams.getAll("read") : [`${url.pathname}${url.search}`])
      .map((read) => ({ member: new URL(read, url), read }))
      .filter(({ member }) => member.pathname === QUESTIONS_PATH)
      .map(({ member, read }) => {
        const entry: MapRequest = {
          answered: false,
          document: null,
          id: member.searchParams.get("id") ?? "",
          kind: member.searchParams.get("kind") ?? "",
        };
        sent.push(entry);
        return { entry, read };
      });
    if (reads.length > 0) byRequest.set(request, { gathered, reads });
  });
  page.on("requestfinished", async (request) => {
    const asked = byRequest.get(request);
    if (asked === undefined) return;
    const response = await request.response();
    const ok = response?.ok() === true;
    const answer: unknown = ok ? await response?.json().catch(() => undefined) : undefined;
    const items = asked.gathered ? field(answer, "items") : undefined;
    const members: unknown[] = Array.isArray(items) ? items : [];
    for (const { entry, read } of asked.reads) {
      if (asked.gathered) {
        const member = members.find((one) => field(one, "read") === read);
        const status = field(member, "status");
        const answered = typeof status === "number" && status >= 200 && status < 300;
        entry.document = documentOf(entry, answered, field(member, "body"));
      } else {
        entry.document = documentOf(entry, ok, answer);
      }
      entry.answered = true;
    }
  });
  page.on("requestfailed", (request) => {
    for (const { entry } of byRequest.get(request)?.reads ?? []) entry.answered = true;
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

    /** Opens a window: the page clock moves `SETTLE_MS` on, past the interval of every fetch
     *  before it, and then stands still, so every event that reaches the page until the close
     *  runs the clock lands in one batch (the head comment). */
    const openWindow = async () => {
      const pageNow = await page.evaluate(() => Date.now());
      await page.clock.pauseAt(pageNow + SETTLE_MS);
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
      await page.clock.runFor(SETTLE_MS);
      await page.clock.resume();
      await expect(
        page.locator(`[data-turn="comment:${closing.id}"]`),
        `${when}'s closing comment`
      ).toBeVisible();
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

// SLOW(>=2s): seeds the selected issue shape (24 comments at `ci`), loads it, and makes nine real
// server writes, each waiting for its `/ws/live` frame and the page's refresh; the 7.5-second
// cadence between them and the credential poll run on the page's clock.
test("unknown event types refresh only their issue over eight events per minute", async ({
  browser,
}) => {
  const { shape, shapeName } = selectedShape();
  const cadenceMs = 7_500;
  expect(
    CREDENTIAL_POLL_INTERVAL_MS >= cadenceMs &&
      CREDENTIAL_POLL_INTERVAL_MS % cadenceMs === 0 &&
      cadenceMs > SETTLE_MS,
    `Credential polling (${CREDENTIAL_POLL_INTERVAL_MS} ms) must be a positive multiple of ` +
      `the event cadence (${cadenceMs} ms), with that cadence longer than the ` +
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
    // Before the first load, so every timer the page arms runs on the clock the row moves.
    await page.clock.install();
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
    // The page's clock runs past the normal refresh window and then stands still, so
    // reader-startup work cannot enter a measured event row.
    const loadedAt = (await page.evaluate(() => Date.now())) + SETTLE_MS;
    await page.clock.pauseAt(loadedAt);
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
    // The broker poll is the page's one read no event starts. TanStack restarts its interval at
    // every update of the query (`refetchInterval`, `features/credentials/pending.ts`), so with
    // the clock held still since the load, its next tick is due within one interval: the jump
    // to `polledAt` fires it there, and it is answered with the clock still there. Every later
    // tick then falls a whole interval after the one before.
    const credentialPoll = () =>
      page.waitForResponse(
        (response) =>
          response.request().method() === "GET" &&
          new URL(response.url()).pathname === "/api/v1/credential-requests" &&
          new URL(response.url()).searchParams.get("approver") === "me",
        { timeout: expectTimeout }
      );
    const polledAt = loadedAt + CREDENTIAL_POLL_INTERVAL_MS;
    const synced = credentialPoll();
    await page.clock.pauseAt(polledAt);
    expect((await synced).ok(), "the independent credential poll must complete normally").toBe(
      true
    );
    await expect.poll(() => quietFor(0)).toBe(true);
    gets.length = 0;
    // A real workspace-level priority event carries no issue, document or project id.
    await createPriority(
      { id: "compatibility-unscoped", title: "Compatibility unscoped event" },
      BOB
    );
    await expect.poll(() => unscoped.length).toBe(1);
    // A whole refresh window runs on the page's clock for forbidden reads before it flows again;
    // an empty synchronous queue alone cannot prove the event starts none.
    await page.clock.runFor(SETTLE_MS);
    await page.clock.resume();
    await expect(page.getByRole("button", { name: "Reload", exact: true })).toBeVisible();
    await expect.poll(() => quietFor(0)).toBe(true);
    expect(gets, "an unknown event with no identifiers starts no reads").toEqual([]);
    const summary = `/api/v1/issues/${changed.key}/summary`;
    const rows: { event: number; at: number; reads: string[] }[] = [];
    for (let index = 0; index < 8; index += 1) {
      // Each write lands seven and a half seconds after the one before on the page's clock,
      // which jumps there and fires every page timer due by then, once; the window before it
      // must have closed inside the cadence.
      const due = polledAt + (index + 1) * cadenceMs;
      expect(
        await page.evaluate(() => Date.now()),
        `the window before event ${index} closed inside the cadence`
      ).toBeLessThan(due);
      // Every second write falls on the next credential tick, which the jump fires and which is
      // answered before the window opens. A tick that is not due there says a read updated the
      // credential query since the last one, which no event may start.
      const poll =
        (due - polledAt) % CREDENTIAL_POLL_INTERVAL_MS === 0
          ? credentialPoll().catch((cause: unknown) => {
              throw new Error(
                `no credential poll fell due at event ${index}'s write; reads so far: ${JSON.stringify(gets)}`,
                { cause }
              );
            })
          : null;
      await page.clock.pauseAt(due);
      if (poll !== null) {
        expect((await poll).ok(), `the credential poll at event ${index}`).toBe(true);
      }
      await expect.poll(() => quietFor(0)).toBe(true);
      const start = gets.length;
      const at = await page.evaluate(() => Date.now());
      await patchIssue(changed.key, { title: `Changed reference ${index}` }, BOB);
      await expect.poll(() => rewritten.length).toBe(index + 1);
      // The entire refresh window on the page's clock, including delayed family reads, rather
      // than ending when the first reference text changes; then the clock flows for the page
      // to draw what the reads brought.
      await page.clock.runFor(SETTLE_MS);
      await page.clock.resume();
      await expect(changedReference(`Changed reference ${index}`)).toBeVisible();
      await expect.poll(() => quietFor(0)).toBe(true);
      const row = { event: index, at, reads: gets.slice(start) };
      rows.push(row);
      // Printed before it is checked, so a build that reads more prints what it read.
      console.log(JSON.stringify({ compatibility: shapeName, id: rewritten[index], ...row }));
      expect(row.reads, `event ${index}'s window reads ${summary} and nothing else`).toEqual([
        summary,
      ]);
    }
    // The page's own clock, which its refresh timers read, saw the writes at the cadence.
    for (let index = 1; index < rows.length; index += 1) {
      expect(rows[index].at - rows[index - 1].at).toBe(cadenceMs);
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
    expect(gets.filter((path) => path === summary)).toHaveLength(8);
    await expect(page.getByRole("button", { name: "Reload", exact: true })).toBeVisible();
    await page.screenshot({ path: test.info().outputPath("unknown-event-reload.png") });
    // A rotation resumes from the unchanged real server id. A subsequent known event still lands.
    control = true;
    const lastId = rewritten.at(-1);
    await rotateLiveSockets();
    await expect.poll(() => resumes).toContain(lastId);
    await patchIssue(changed.key, { title: "Known correction after resume" }, BOB);
    await expect(changedReference("Known correction after resume")).toBeVisible();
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
 *  60-second source-map cache headers. Counts therefore cover every query fetch on either build,
 *  alone or in a read of several records. */
async function uncachedQuestionMaps(page: Page): Promise<void> {
  await page.route(`**${QUESTIONS_PATH}?*`, (route) => route.continue());
  await page.route(`**${READ_SEVERAL_PATH}?*`, (route) => route.continue());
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
    if (request.method() !== "GET" || path === QUESTIONS_PATH || !selected) {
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

/** The page clock stays paused between steps. Drain answers between advances so dependent reads
 *  and a second refresh delayed by the five-second throttle cannot escape the count window. */
async function drainMaps(
  page: Page,
  requests: readonly MapRequest[],
  quietFor: (ms: number) => boolean
) {
  let elapsed = 0;
  let stable = 0;
  while (elapsed < WHOLE_CACHE_REFRESH_MS + SETTLE_MS || stable < 2) {
    const before = requests.length;
    const step = elapsed < WHOLE_CACHE_REFRESH_MS + SETTLE_MS ? SETTLE_MS : 1;
    await page.clock.runFor(step);
    elapsed += step;
    await expect.poll(() => quietFor(0), { message: "all issued page reads answer" }).toBe(true);
    await everyMapAnswered(requests, "the count window");
    stable = before === requests.length ? stable + 1 : 0;
  }
  return elapsed;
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
