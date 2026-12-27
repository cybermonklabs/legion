/** @stack real Real document settlement, live-event replay and compressed assets determine the reads and links these rows measure. */
import { writeFile } from "node:fs/promises";
import { BATCH_WINDOW_MS, WHOLE_CACHE_REFRESH_MS } from "../web/src/api/event-feed";
import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import { FIRST_CARDS } from "../web/src/lib/near-cards";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  disconnectLiveSockets,
  editArtifact,
  getAsk,
  getIssue,
  getIssueEvents,
  patchIssue,
  rotateLiveSockets,
} from "./api";
import { expectTimeout } from "./expect-timeout";
import { holdRequests } from "./held-press";
import { isLiveSocket, isLiveSocketUrl } from "./live-socket-watch";
import {
  A_BLOCKS,
  askHref,
  commentBody,
  drawnHref,
  field,
  linkHref,
  type MapRequest,
  questionBlock,
  recordMapRequests,
  SHAPES,
  type Shape,
  type SourceKind,
  seedQuestionPage,
  settledQuestions,
  shownTexts,
  specOf,
} from "./question-map-fixture";
import { navigateInApp } from "./sends";
import { setHidden } from "./shell";
import { type Browser, expect, type Page, type Response, test, type WebSocket } from "./test";
import { watchTraffic } from "./traffic";
import { asUser } from "./users";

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

const SETTLE_MS = BATCH_WINDOW_MS + MIN_REFETCH_INTERVAL_MS + 1;
const BOB = { login: "bob" } as const;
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

interface FeedEvent {
  readonly type: string;
  readonly id: unknown;
  readonly document: unknown;
  readonly envelope: unknown;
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
      events.push({
        document: eventDocumentOf(type, body),
        envelope: event,
        id: field(body, "id"),
        type,
      });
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

// SLOW(>=2s): real API writes, block settlement and twelve event windows cannot use recorded answers.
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
    const requests = recordMapRequests(page, { includeCarried: true });
    const traffic = watchTraffic(page);
    const events = recordFeedEvents(page);
    const assets = recordAssets(page);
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
    await expect(
      page.getByRole("list", { name: "Conversation turns" }).locator('[data-turn^="comment:"]'),
      "the load draws every seeded comment before recording its list position"
    ).toHaveCount(comments.length);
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
    const loadedTurns = await page
      .getByRole("list", { name: "Conversation turns" })
      .locator("[data-turn]")
      .evaluateAll((turns) => turns.map((turn) => turn.getAttribute("data-turn")));
    const positioned = linkedComments.map((comment) => ({
      ...comment,
      position: loadedTurns.indexOf(`comment:${comment.id}`),
    }));
    expect(
      positioned.filter(({ position }) => position < 0),
      "every linked comment is a loaded turn"
    ).toEqual([]);
    const initial = positioned.filter(({ position }) => position < FIRST_CARDS);
    const deferred = positioned.filter(({ position }) => position >= FIRST_CARDS);
    const firstDeferred = deferred[0];
    if (firstDeferred === undefined) {
      throw new Error(
        `UNKNOWN: shape ${shapeName} draws no linked turn past the first ${FIRST_CARDS}`
      );
    }
    expect(
      deferred.filter(({ block }) => !initial.some((comment) => comment.block === block)),
      "each deferred link has a never-held turn that draws the same #id"
    ).toEqual([]);
    const loadedReference = (block: string) => {
      const ask = settledAsks.find((one) => one.block_id === block);
      if (ask === undefined) throw new Error(`no settled ask for ${block}`);
      return `dispatch://${a.key}/ask/${ask.id}`;
    };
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
    for (const { block, id } of initial) {
      const reference = loadedReference(block);
      await expect(
        page.locator(`[data-turn="comment:${id}"] a[data-dispatch-ref="${reference}"]`),
        `the load draws comment ${id}'s #${block} link`
      ).toHaveAttribute("href", askHref(a.key, reference));
    }
    const deferredAtLoad = await Promise.all(
      deferred.map(async ({ block, id, position }) => ({
        block,
        links: await page
          .locator(`[data-turn="comment:${id}"] a[data-dispatch-ref="${loadedReference(block)}"]`)
          .count(),
        position,
      }))
    );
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
    expect.soft(line.entry_chunk.content_encoding, `${entry}'s content-encoding`).toBe("br");
    expect
      .soft(
        (line.entry_chunk.vary ?? "").split(",").map((name) => name.trim().toLowerCase()),
        `${entry}'s vary`
      )
      .toContain("accept-encoding");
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
        if (name === "a_spec_version" || name === "a_block_ask_answer") {
          expect
            .soft(windows[name].a_spec_events[round], `${name} of round ${round}: A's map events`)
            .toBeGreaterThanOrEqual(1);
          expect
            .soft(documents.A_spec ?? 0, `${name} of round ${round}: A's changed map is read`)
            .toBeGreaterThanOrEqual(1);
        }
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
    const current = await settledQuestions(specA, A_BLOCKS);
    const revelationFrom = requests.length;
    const links: {
      block: string;
      deferred: boolean;
      drawn_href: string | null;
      href: string;
      id: string;
      position: number;
    }[] = [];
    for (const { block, id, position } of [...deferred, ...initial]) {
      const turn = page.locator(`[data-turn="comment:${id}"]`);
      const reference = current[block];
      await turn.scrollIntoViewIfNeeded();
      const drawn = await linkHref(turn, reference);
      if (drawn !== null) {
        await expect
          .soft(
            turn.locator(`a[data-dispatch-ref="${reference}"]`),
            `turn ${position}'s current #${block} link is on screen`
          )
          .toBeInViewport();
      }
      if (id === firstDeferred.id) {
        await page.screenshot({
          path: test.info().outputPath("question-map-load-revelation.png"),
        });
      }
      links.push({
        block,
        deferred: position >= FIRST_CARDS,
        drawn_href: drawn,
        href: askHref(a.key, reference),
        id,
        position,
      });
    }
    await page.clock.pauseAt((await page.evaluate(() => Date.now())) + SETTLE_MS);
    const drainedMs = await drainMaps(page, requests, traffic.quietFor);
    const documents = { A_spec: specA, B_spec: specB };
    const revelation = {
      shape: shapeName,
      first_cards: FIRST_CARDS,
      deferred_at_load: deferredAtLoad,
      before: mapCounts(requests.slice(0, revelationFrom), documents),
      after: mapCounts(requests.slice(revelationFrom), documents),
      drained_ms: drainedMs,
      links,
    };
    console.log(`question-map-load-revelation ${JSON.stringify(revelation)}`);
    await writeFile(
      test.info().outputPath("question-map-load-revelation.json"),
      JSON.stringify(revelation, null, 2)
    );
    for (const link of links) {
      const turn = link.deferred ? "a deferred turn" : "a never-held turn";
      expect
        .soft(link.drawn_href, `${turn} draws its settled #${link.block} link on screen`)
        .toBe(link.href);
      if (!link.deferred) continue;
      const neverHeld = links.find((other) => !other.deferred && other.block === link.block);
      expect
        .soft(link.drawn_href, `a deferred turn's #${link.block} link is a never-held turn's link`)
        .toBe(neverHeld?.drawn_href);
    }
    expect
      .soft(revelation.after.requests, "the deferred turns' release starts no question-map read")
      .toBe(0);
  } finally {
    await alice.close();
  }
});

const SOURCE_KINDS: readonly SourceKind[] = ["comment", "ask", "message"];
const RESUME_BLOCKS = ["c1", "r1", "c2", "c3a", "c3b"] as const;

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
  return {
    documents: byDocument,
    kinds: byKind,
    map_requests: requests,
    requests: requests.length,
  };
}

async function uncachedQuestionMaps(page: Page): Promise<void> {
  await page.route("**/api/v1/references/questions?*", (route) => route.continue());
}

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
          if (key === "question_document" || key === "ask_question_document") {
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

// SLOW(>=2s): real block settlement and the complete refresh window determine the map count.
test("a page load reads one question map for each shown document", async ({ browser }) => {
  test.setTimeout(120_000);
  const world = await seedQuestionPage(false);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const requests = recordMapRequests(page, { includeCarried: true });
    const traffic = watchTraffic(page);
    await uncachedQuestionMaps(page);
    const stripped = await stripQuestionDocuments(page, strippedKinds());
    await page.goto(`/issues/${world.a.key}/conversation`);
    await shownTexts(page, world.texts);
    await page.clock.pauseAt((await page.evaluate(() => Date.now())) + SETTLE_MS);
    await drainMaps(page, requests, traffic.quietFor);
    const documents = { A_spec: world.a.primary_artifact_id, A_second: world.second.id };
    const drawn = await Promise.all(
      world.texts.map((text) => drawnHref(page, `${text.kind}:${text.id}`, text.reference))
    );
    await everyMapAnswered(requests, "the rendered links");
    const links = world.texts.map((text, index) => ({
      ...text,
      drawn_href: drawn[index],
      source_reads: requests.filter(
        (request) => request.kind === text.kind && request.id === text.id
      ).length,
    }));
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

// SLOW(>=2s): a real live frame, its held log and the full refresh window decide the source reads.
test("a page load keeps live-frame ask links within the document bounds", async ({ browser }) => {
  test.setTimeout(120_000);
  const world = await seedQuestionPage(false);
  const cited = world.texts.find(({ kind }) => kind === "ask");
  if (cited === undefined) throw new Error("the page graph has no ask that cites a question");
  const documents = { A_spec: world.a.primary_artifact_id, A_second: world.second.id };
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const requests = recordMapRequests(page, { includeCarried: true });
    const events = recordFeedEvents(page);
    const traffic = watchTraffic(page);
    await uncachedQuestionMaps(page);
    await page.goto(`/issues/${world.a.key}/activity`);
    const activity = page.getByRole("list", { name: "Issue activity" });
    const loadedLine = activity.getByRole("listitem").filter({ hasText: cited.lead });
    await expect(loadedLine).toBeVisible();
    await page.clock.pauseAt((await page.evaluate(() => Date.now())) + SETTLE_MS);
    await drainMaps(page, requests, traffic.quietFor);
    const loadedHref = await linkHref(loadedLine, cited.reference);
    await everyMapAnswered(requests, "the loaded line's link");
    const loaded = [...requests];
    const heldReads: string[] = [];
    const held = await holdRequests(page, "GET", /\/api\//, (request) => {
      const url = new URL(request.url());
      if (
        url.pathname === "/api/v1/references/questions" ||
        url.pathname === "/api/v1/reference-reads"
      ) {
        return false;
      }
      heldReads.push(`${url.pathname}${url.search}`);
      return true;
    });
    await page.clock.resume();
    const logPath = `/api/v1/issues/${world.a.key}/events`;
    const getsFrom = traffic.gets.length;
    const arrivalFrom = requests.length;
    const arrivalEvents = events.length;
    const question = "Live reference: what does #q2 leave open?";
    const ask = await createAsk(world.a.key, { question }, BOB);
    await eventArrived(events, arrivalEvents, eventOf("ask.opened", ask.id, "the live ask"));
    const opened = events
      .slice(arrivalEvents)
      .find(({ id, type }) => type === "ask.opened" && id === ask.id)?.envelope;
    const liveQuestion = field(field(opened, "payload"), "question");
    expect(liveQuestion, "the live frame carries the question").toBe(question);
    expect(field(opened, "question_document"), "the live frame names no document").toBeUndefined();
    const liveLine = activity.locator(`[data-event-seq="${String(field(opened, "seq"))}"]`);
    const liveHref = await linkHref(liveLine, cited.reference);
    await expect
      .poll(() => heldReads.some((path) => path.startsWith(`${logPath}?`)), {
        message: "the page asks for its log again while the answer is held",
      })
      .toBe(true);
    await everyMapAnswered(requests, "the live ask's arrival");
    const arrival = requests.slice(arrivalFrom);
    const carriedEnrichment = traffic.gets
      .slice(getsFrom)
      .filter((path) => path.startsWith("/api/v1/reference-reads?"))
      .flatMap((path) => new URL(path, "http://dispatch.test").searchParams.getAll("read"))
      .filter((read) => read.startsWith(`/api/v1/asks/${ask.id}`));
    expect(carriedEnrichment, "no carried detail read enriches the live ask").toEqual([]);
    expect
      .soft(liveHref, "the live ask draws its settled link before a held answer")
      .toBe(cited.href);
    expect
      .soft(
        arrival.map(({ document, id, kind, status }) => ({ document, id, kind, status })),
        "the live ask reads its own source map once and no document's map"
      )
      .toEqual([{ document: documents.A_spec, id: ask.id, kind: "ask", status: 200 }]);
    await page.screenshot({ path: test.info().outputPath("question-map-load-live.png") });
    await Promise.all([
      page.waitForResponse(
        async (response) => {
          if (new URL(response.url()).pathname !== logPath) return false;
          const log: unknown = await response.json();
          return (
            Array.isArray(log) &&
            log.some(
              (event) =>
                field(field(event, "payload"), "id") === ask.id &&
                field(event, "question_document") === documents.A_spec
            )
          );
        },
        { timeout: expectTimeout }
      ),
      held.release(),
    ]);
    await page.clock.pauseAt((await page.evaluate(() => Date.now())) + SETTLE_MS);
    await drainMaps(page, requests, traffic.quietFor);
    const refreshFrom = requests.length;
    const refreshEvents = events.length;
    const released = requests.slice(arrivalFrom + arrival.length);
    await writeVersion(documents.A_spec, "A's version after the live ask.");
    await eventArrived(
      events,
      refreshEvents,
      versionOf(documents.A_spec, "A's version after the live ask")
    );
    const drainedMs = await drainMaps(page, requests, traffic.quietFor);
    const refreshedHref = await linkHref(liveLine, cited.reference);
    await everyMapAnswered(requests, "the refreshed line's link");
    const refreshed = requests.slice(refreshFrom);
    const versionEvents = events
      .slice(refreshEvents)
      .filter(({ document }) => document === documents.A_spec).length;
    const line = {
      ids: documents,
      live_ask: ask.id,
      href: cited.href,
      frame: opened,
      held_reads: [...heldReads],
      carried_enrichment: carriedEnrichment,
      load: { ...mapCounts(loaded, documents), drawn_href: loadedHref },
      arrival: { ...mapCounts(arrival, documents), drawn_href: liveHref },
      release: mapCounts(released, documents),
      refresh: {
        ...mapCounts(refreshed, documents),
        a_spec_events: versionEvents,
        drained_ms: drainedMs,
        drawn_href: refreshedHref,
      },
    };
    console.log(`question-map-load-live ${JSON.stringify(line)}`);
    await writeFile(
      test.info().outputPath("question-map-load-live.json"),
      JSON.stringify(line, null, 2)
    );
    for (const kind of SOURCE_KINDS) {
      expect.soft(line.load.kinds[kind], `the loaded log reads no ${kind}'s source map`).toBe(0);
    }
    expect.soft(loadedHref, "the loaded ask draws its settled link").toBe(cited.href);
    expect.soft(line.load.documents.A_spec, "the loaded ask caches its shown map").toBe(1);
    expect.soft(line.load.documents.A_second, "the log shows no second-document map").toBe(0);
    expect.soft(released, "the released answers start no question-map read").toEqual([]);
    expect
      .soft(line.refresh.documents.A_spec, "A's version reads its shown map again")
      .toBeGreaterThanOrEqual(1);
    expect
      .soft(line.refresh.documents.A_spec, "A's version reads its map at most once for each event")
      .toBeLessThanOrEqual(versionEvents);
    expect
      .soft(
        refreshed.filter(
          ({ document, kind }) => kind !== "artifact" || document !== documents.A_spec
        ),
        "A's version reads no source again and no other document"
      )
      .toEqual([]);
    expect
      .soft(
        requests.filter(({ document }) => document !== documents.A_spec),
        "the Activity log reads no wrong or unshown document"
      )
      .toEqual([]);
    expect
      .soft(refreshedHref, "the live ask keeps its settled link after the refresh")
      .toBe(cited.href);
  } finally {
    await alice.close();
  }
});

interface ResumeSocket {
  readonly socket: WebSocket;
  readonly events: string[];
  readonly resumes: string[];
  readonly starts: (boolean | null)[];
}

function recordResumeSockets(page: Page): ResumeSocket[] {
  const sockets: ResumeSocket[] = [];
  page.on("websocket", (socket) => {
    if (!isLiveSocket(socket)) return;
    const seen: ResumeSocket = { events: [], resumes: [], socket, starts: [] };
    sockets.push(seen);
    socket.on("framesent", ({ payload }) => {
      const frame: unknown = JSON.parse(String(payload));
      const since = field(field(frame, "resume"), "since");
      if (
        field(frame, "type") === "subscribe" &&
        field(field(frame, "view"), "kind") === "events" &&
        typeof since === "string"
      ) {
        seen.resumes.push(since);
      }
    });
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
  const decisions = RESUME_BLOCKS.map((block) => `#${block}`).join(" ");
  const pending = await createComment(world.a.key, { body: `Future decisions: ${decisions}.` });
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
  const requests = recordMapRequests(page, { includeCarried: true });
  const events = recordFeedEvents(page);
  const sockets = recordResumeSockets(page);
  const traffic = watchTraffic(page);
  await uncachedQuestionMaps(page);
  const stripped = await stripQuestionDocuments(
    page,
    olderAnswers ? SOURCE_KINDS : strippedKinds()
  );
  const control = { aboveHead: false, rewrites: 0 };
  const closes: (number | null)[] = [];
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    const rewrite = control.aboveHead;
    const server = route.connectToServer();
    server.onClose((code, reason) => {
      closes.push(code ?? null);
      return route.close({
        ...(code === undefined ? {} : { code }),
        ...(reason === undefined ? {} : { reason }),
      });
    });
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
  await expect(page.locator(`[data-turn="comment:${pending.id}"]`)).toContainText(decisions);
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
    closes,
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
  readonly closes: (number | null)[];
  readonly control: { aboveHead: boolean; rewrites: number };
  readonly stripped: { fields: number };
  readonly traffic: { quietFor(ms: number): boolean };
}

interface ResumedMaps {
  readonly name: string;
  readonly block: string;
  readonly complete: boolean;
  readonly starts: (boolean | null)[];
  readonly socket_count: number;
  readonly documents: Record<string, number>;
  readonly kinds: Record<string, number>;
  readonly requests: number;
  readonly href: string;
  readonly drawn_href: string | null;
}

interface ResumeWindow extends ResumedMaps {
  readonly started_at: number;
  readonly drained_ms: number;
  readonly gap_events: string[];
  readonly replayed_gap_events: string[];
}

interface RotationWindow extends ResumedMaps {
  readonly close_codes: (number | null)[];
  readonly last_received_event: string;
  readonly resume_cursors: string[];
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
  const drawn = await drawnHref(page, `comment:${world.pending.id}`, reference);
  await everyMapAnswered(requests, `${name}'s rendered link`);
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
    drawn_href: drawn,
  };
}

async function rotationWindow(world: ResumePage, block: string) {
  const { a, closes, control, page, requests, sockets } = world;
  const rotated = sockets.at(-1);
  if (!rotated) throw new Error("no page live socket");
  const from = requests.length;
  const closesFrom = closes.length;
  const socketIndex = sockets.length;
  control.aboveHead = false;
  const closed = rotated.socket.waitForEvent("close");
  await rotateLiveSockets();
  await closed;
  await expect
    .poll(() => sockets[socketIndex]?.starts.length, {
      message: "rotation: the page resumes its event feed",
      timeout: 60_000,
    })
    .toBe(1);
  const resumed = sockets[socketIndex];
  if (!resumed) throw new Error("no resumed socket");
  const received = sockets.slice(0, socketIndex).flatMap(({ events }) => events.map(Number));
  const [newest] = await getIssueEvents(a.key, { limit: 1, order: "desc" });
  if (newest === undefined) throw new Error("the shown issue has no event before rotation");
  await writeVersion(a.primary_artifact_id, questionBlock(block));
  const links = await settledQuestions(a.primary_artifact_id, [block]);
  const live = (await getIssueEvents(a.key, { limit: 100, order: "desc" }))
    .filter((event) => event.id > newest.id)
    .map((event) => String(event.id));
  await expect
    .poll(() => live.every((id) => resumed.events.includes(id)), {
      message: "rotation: the new socket delivers every later event before the page clock advances",
      timeout: 60_000,
    })
    .toBe(true);
  const drainedMs = await drainMaps(page, requests, world.traffic.quietFor);
  const reference = links[block] ?? "";
  const drawn = await drawnHref(page, `comment:${world.pending.id}`, reference);
  await everyMapAnswered(requests, "the rotation's rendered link");
  return {
    name: "rotation",
    block,
    complete: true,
    close_codes: closes.slice(closesFrom),
    last_received_event: String(Math.max(...received)),
    resume_cursors: [...resumed.resumes],
    drained_ms: drainedMs,
    starts: [...resumed.starts],
    socket_count: sockets.length - socketIndex,
    live_events: live,
    ...mapCounts(requests.slice(from), world.documents),
    href: askHref(a.key, reference),
    drawn_href: drawn,
  };
}

function expectResumedMaps(window: ResumedMaps) {
  expect.soft(window.starts, `${window.name}: replay_complete`).toEqual([window.complete]);
  expect.soft(window.socket_count, `${window.name}: exactly one resumed socket`).toBe(1);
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

function expectResumeWindow(window: ResumeWindow) {
  expect
    .soft(window.gap_events.length, `${window.name}: the gap contains committed events`)
    .toBeGreaterThan(0);
  if (!window.complete) {
    expect.soft(window.replayed_gap_events, `${window.name}: gap-event replay`).toEqual([]);
  }
  expectResumedMaps(window);
}

function expectRotationWindow(window: RotationWindow) {
  expect.soft(window.close_codes, "rotation: the server's close code").toEqual([4001]);
  expect
    .soft(window.resume_cursors, "rotation: the page resumes from its last received event")
    .toEqual([window.last_received_event]);
  expectResumedMaps(window);
}

// SLOW(>=2s): real block settlement, four restarts and a rotation need full recovery windows.
test("a resumed live socket reads each shown question map at most once", async ({ browser }) => {
  test.setTimeout(240_000);
  const world = await openResumePage(browser, false);
  try {
    const windows = [];
    windows.push(await resumeWindow(world, "case1", "c1", true, true));
    const rotation = await rotationWindow(world, "r1");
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
    const remountedHref = await drawnHref(
      world.page,
      `comment:${world.bComment.id}`,
      bLinks.qb2 ?? ""
    );
    await everyMapAnswered(world.requests, "B's remounted link");
    const remount = {
      ...mapCounts(world.requests.slice(remountFrom), world.documents),
      drawn_href: remountedHref,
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
      rotation,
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
    expectRotationWindow(rotation);
    expect
      .soft(remount.drawn_href, "B's invalidated cached map is fresh when remounted")
      .toBe(remount.href);
  } finally {
    await world.alice.close();
  }
});

// SLOW(>=2s): real source fallbacks and an incomplete replay need the complete recovery window.
test("a resumed live socket keeps document bounds with older source answers", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const world = await openResumePage(browser, true);
  try {
    const window = await resumeWindow(world, "older-case2", "c2", false);
    const sourceReads: Record<string, number> = {};
    for (const { id, kind } of world.requests) {
      if (kind === "artifact") continue;
      const source = `${kind}:${id}`;
      sourceReads[source] = (sourceReads[source] ?? 0) + 1;
    }
    const line = {
      shape: "ci",
      older_answers: true,
      ids: world.documents,
      initial_start: world.sockets[0]?.starts,
      load: mapCounts(world.load, world.documents),
      source_reads: sourceReads,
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
      expect
        .soft(window.kinds[kind], `older answers reuse the ${kind} source binding after resume`)
        .toBe(0);
    }
    expect
      .soft(
        Object.entries(sourceReads).filter(([, count]) => count > 1),
        "older answers read each text's source map at most once"
      )
      .toEqual([]);
    expectResumeWindow(window);
  } finally {
    await world.alice.close();
  }
});
