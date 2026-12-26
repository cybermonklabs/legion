/** @stack real Real document settlement, live-event replay and compressed assets determine the reads and links these rows measure. */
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
  createMessage,
  createPriority,
  createProject,
  disconnectLiveSockets,
  editArtifact,
  getAsk,
  getIssue,
  getIssueEvents,
  patchIssue,
  putIssueState,
  rotateLiveSockets,
} from "./api";
import { expectTimeout } from "./expect-timeout";
import { isLiveSocket, isLiveSocketUrl } from "./live-socket-watch";
import {
  A_BLOCKS,
  askHref,
  commentBody,
  drawnHref,
  field,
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
import { issueReferenceName } from "./reference-surfaces";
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

// SLOW(>=2s): real server writes and independent credential polling must cross eight browser-clock windows.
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
    const changedReference = (title: string) =>
      turns.getByRole("link", { exact: true, name: issueReferenceName({ ...changed, title }) });
    await expect(changedReference(changed.title)).toBeVisible();
    for (const citation of [
      `${unrelated.key} · question by alice`,
      `${unrelated.key} · comment by alice`,
    ])
      await expect(turns.getByRole("link", { exact: true, name: citation })).toBeVisible();
    await expect(turns).toContainText("Unrelated cached block.");
    await expect
      .poll(() => gets.includes(`/api/v1/issues/${shown.key}/events?limit=1&order=desc`))
      .toBe(true);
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
    // TanStack restarts its poll interval when the answer lands, so synchronize before opening a window.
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
    await createPriority(
      { id: "compatibility-unscoped", title: "Compatibility unscoped event" },
      BOB
    );
    await expect.poll(() => unscoped.length).toBe(1);
    await page.clock.runFor(SETTLE_MS);
    await page.clock.resume();
    await expect(page.getByRole("button", { name: "Reload", exact: true })).toBeVisible();
    await expect.poll(() => quietFor(0)).toBe(true);
    expect(gets, "an unknown event with no identifiers starts no reads").toEqual([]);
    const summary = `/api/v1/issues/${changed.key}/summary`;
    const rows: { event: number; at: number; reads: string[] }[] = [];
    for (let index = 0; index < 8; index += 1) {
      const due = polledAt + (index + 1) * cadenceMs;
      expect(
        await page.evaluate(() => Date.now()),
        `the window before event ${index} closed inside the cadence`
      ).toBeLessThan(due);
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
      await page.clock.runFor(SETTLE_MS);
      await page.clock.resume();
      await expect(changedReference(`Changed reference ${index}`)).toBeVisible();
      await expect.poll(() => quietFor(0)).toBe(true);
      const row = { event: index, at, reads: gets.slice(start) };
      rows.push(row);
      console.log(JSON.stringify({ compatibility: shapeName, id: rewritten[index], ...row }));
      expect(row.reads, `event ${index}'s window reads ${summary} and nothing else`).toEqual([
        summary,
      ]);
    }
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

const SOURCE_KINDS: readonly SourceKind[] = ["comment", "ask", "message"];
const RESUME_BLOCKS = ["c1", "c2", "c3a", "c3b"] as const;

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

// Routing disables the browser's HTTP cache, so source-map cache headers cannot hide query fetches.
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

// Answers must drain between clock advances or a dependent read can escape the observation window.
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
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    const rewrite = control.aboveHead;
    const server = route.connectToServer();
    // A 4001 close marks no gap; recovery needs the server's original 1012 close.
    server.onClose((code, reason) =>
      route.close({
        ...(code === undefined ? {} : { code }),
        ...(reason === undefined ? {} : { reason }),
      })
    );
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
  // Keeping the clock paused during replay prevents the silence timer from making another resume.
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

// SLOW(>=2s): real block settlement and four restart reconnects need full recovery observation windows.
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

// SLOW(>=2s): real source fallbacks and an incomplete replay need the complete recovery window.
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
