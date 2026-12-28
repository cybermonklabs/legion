/** @stack real Chromium's own Element Timing paints of an Inbox open's result, the real server's
 *  threads, documents, asks, pictures and snippets, and the built web app's own marks, which no
 *  recording replays.
 *
 *  Each row opens a result of alice's Inbox and reads, from the page's first script on, every
 *  Element Timing entry, every insertion into the page and the result in the call that marks the
 *  open (`inbox-open-completion-page.ts`). It holds the mark to the application's own end rule
 *  (`web/src/lib/inbox-open-end.ts`) read over that record: the latest `renderTime` among the
 *  valid entries of the demanded elements in view at completion, a valid entry being one of the
 *  open's identifier, painted in view after the element's latest insertion. Then it holds the case
 *  its title names. A row that cannot make its case fails with a message that starts "cannot
 *  decide", so it never passes on a case it did not make. */
import { writeFile } from "node:fs/promises";
import { DISPATCH_TIMING_GET_ROUTES } from "@legion/contracts/dispatch-api-limits";
import { DISPATCH_BLOCK_UNITS } from "@legion/contracts/dispatch-tools";

import { markdownWorkerThreshold } from "../web/src/features/refs/markdown-worker-threshold";
import { DWELL_MS } from "../web/src/features/shell/useDwell";
import { userPreferenceStorageKey } from "../web/src/features/shell/userPreference";
import { INBOX_OPEN_MISSING } from "../web/src/lib/inbox-open-end";
import {
  INBOX_OPEN_INCOMPLETE,
  type InboxOpenMissedPaint,
  PRESS_LIMIT_MS,
} from "../web/src/lib/timing-contract";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssueArtifact,
  editComment,
  getInbox,
} from "./api";
import { nextFrames } from "./frames";
import {
  agentTarget,
  aim,
  askTarget,
  awaitListed,
  awaitMark,
  type Checkpoint,
  checkpoint,
  checkpointDifferences,
  type Decision,
  endOf,
  expectCounted,
  expectElementEnd,
  expectEndedOn,
  expectEndNoEarlierThan,
  expectTagsWrittenAtBuild,
  expectTimedFromPress,
  expectWholeHolders,
  holdExternalPicture,
  holdGets,
  holdMarkdownEngine,
  holdParseWorker,
  holdRegistry,
  instrument,
  type Judgement,
  judge,
  leaveRow,
  type OpenEvidence,
  type OpenTarget,
  openInbox,
  openRow,
  recordDraws,
  type SeededThread,
  seedIssue,
  seedPicture,
  seedSnippet,
  seedThread,
  setPageHidden,
  shownOf,
  snippetWords,
  tapLiveSocket,
  threadTarget,
  watchGets,
  withoutApplicationTags,
  withoutStoredTree,
} from "./inbox-open-completion-page";
import { inboxPane, paneScroller, readingView, readingViewOf, selectRow } from "./inbox-pane";
import { decisionBlock } from "./inbox-reading-pane";
import { enableOpenMarks, isReadinessRead } from "./inbox-thread-parity-snapshot";
import {
  asSession,
  holdReadMarks,
  OTHER_SESSION,
  replyRowId,
  seedAgentThread,
  seedMessageThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { holdMermaidWorkers } from "./mermaid-helpers";
import { sql } from "./psql";
import { isPhone } from "./reading-pane";
import { sqlLiteral } from "./seed";
import { settledState, settledValue } from "./settled";
import { type Browser, expect, type Page, test } from "./test";
import { signIn } from "./users";

test.describe.configure({ retries: 0 });
test.use({ trace: "off" });
test.setTimeout(240_000);

function turnOf(id: string): string {
  return `[data-inbox-thread-turn="${id}"]`;
}

function filler(count: number, label: string): string {
  return Array.from(
    { length: count },
    (_, index) =>
      `${label} paragraph ${index + 1}: the runbook keeps its words in order, line after line, so a reader finds each one where it was.`
  ).join("\n\n");
}

function specWith(quotes: readonly string[]): string {
  return [
    "# Completion runbook",
    "",
    ...quotes.flatMap((quote, index) => [
      filler(10, `Section ${index + 1}`),
      "",
      `The runbook says ${quote} in this section.`,
      "",
    ]),
  ].join("\n");
}

function tableRows(rows: number, columns: number, label = "c"): string[][] {
  const row = (index: number) => String(index + 1).padStart(String(rows).length, "0");
  const column = (index: number) => String(index + 1).padStart(String(columns).length, "0");
  return [
    Array.from({ length: columns }, (_, at) => `${label}${column(at)}`),
    ...Array.from({ length: rows }, (_, at) =>
      Array.from({ length: columns }, (_, cell) => `r${row(at)}${column(cell)}`)
    ),
  ];
}

function wideTable(rows: number, columns: number, label = "c"): string {
  const [header, ...body] = tableRows(rows, columns, label);
  const line = (cells: readonly string[]) => `| ${cells.join(" | ")} |`;
  const table = [line(header), line(header.map(() => "---")), ...body.map(line)].join("\n");
  if (table.length > DISPATCH_BLOCK_UNITS) {
    throw new Error(
      `wideTable(${rows}, ${columns}) is ${table.length} characters, over the ${DISPATCH_BLOCK_UNITS}-character block cap`
    );
  }
  return table;
}

const MERMAID_SOURCE = ["graph TD", "  Start[Start] --> Finish[Finish]"];

const MERMAID = ["```mermaid", ...MERMAID_SOURCE, "```"].join("\n");

const LONG_REPLY = `Words above the long reply's footer.\n\n<!-- legion: ${"the footer an agent appends, which formats as nothing, ".repeat(72)}-->`;

async function readyPage(page: Page): Promise<void> {
  await holdReadMarks(page);
  await enableOpenMarks(page);
  await instrument(page);
}

function insertedAt(page: Page, selector: string): Promise<number> {
  return page.evaluate((selector) => {
    const state = window.__completion;
    const element = document.querySelector(selector);
    if (state === undefined || element === null) throw new Error(`${selector} is not drawn`);
    state.flush();
    return state.latestOf(element) ?? Number.NaN;
  }, selector);
}

async function paintedAfterInsertion(
  page: Page,
  selector: string,
  after = Number.NEGATIVE_INFINITY
): Promise<number> {
  const handle = await page
    .waitForFunction(
      ({ after, selector }) => {
        const state = window.__completion;
        if (state === undefined) return null;
        state.flush();
        for (const element of document.querySelectorAll(selector)) {
          const number = state.idOf(element);
          const from = Math.max(state.latestOf(element) ?? Number.NEGATIVE_INFINITY, after);
          const paint = state.entries.find(
            (entry) =>
              entry.element === number &&
              entry.renderTime > from &&
              entry.rect !== null &&
              entry.rect.width > 0 &&
              entry.rect.height > 0
          );
          if (paint !== undefined) return paint.renderTime;
        }
        return null;
      },
      { after, selector },
      { timeout: 15_000 }
    )
    .catch((error: unknown) => {
      if (!(error instanceof Error && error.name === "TimeoutError")) throw error;
      throw new Error(
        `${selector} got no entry painted in view after its latest insertion and ${after}`,
        {
          cause: error,
        }
      );
    });
  return (await handle.jsonValue()) as number;
}

async function readAll(root: string): Promise<void> {
  await sql(
    `update user_threads set read_through = now() where login = 'alice' and thread_id = ${sqlLiteral(root)}::uuid`
  );
}

function generationOf(decision: Decision | null | undefined): number {
  return Number(decision?.prefix?.split(":")[1] ?? Number.NaN);
}

function expectNoneOutOfView(evidence: OpenEvidence, what: string): void {
  const decision = evidence.mark?.decision;
  const shown = new Set(decision?.shown.map((element) => element.element) ?? []);
  const empty = evidence.entries.filter(
    (entry) =>
      entry.element !== null &&
      shown.has(entry.element) &&
      entry.identifier.startsWith(decision?.prefix ?? "\u0000") &&
      entry.arrival <= (decision?.moment ?? 0) &&
      (entry.rect === null || entry.rect.width <= 0 || entry.rect.height <= 0)
  );
  expect(empty, `${what}: entries with an empty intersection among the elements in view`).toEqual(
    []
  );
}

function expectNameAtFirstPaint(evidence: OpenEvidence, what: string): void {
  expect(evidence.words.length, `cannot decide: ${what}: the paragraph never went in once`).toBe(1);
  const [paragraph] = evidence.words;
  expect(paragraph.connected, `${what}: the paragraph is still on the page`).toBe(true);
  expect(paragraph.first, `${what}: the paragraph's words when it went in`).toBe(paragraph.now);
  expect(paragraph.first, `${what}: the reference reads as a name`).toMatch(
    /^Words before \S.* and words after\.$/
  );
  expect(paragraph.first, `${what}: the reference reads as a name, not its address`).not.toContain(
    "dispatch://"
  );
}

async function decisionAsks(blocks: readonly string[]): Promise<string[]> {
  let asks: string[] = [];
  await expect
    .poll(
      async () => {
        const rows = await getInbox();
        asks = blocks.flatMap((block) => rows.find((row) => row.block_id === block)?.id ?? []);
        return asks.length;
      },
      { message: "the decision blocks open their asks", timeout: 60_000 }
    )
    .toBe(blocks.length);
  return asks;
}

// SLOW(>=2s): a thread whose root holds a list of four hundred items, drawn in slices, opened once.
test("a long body drawn in slices ends at the latest valid entry of its holders in view at completion, and its mark is sent only after its last slice attaches", async ({
  page,
}) => {
  const issue = await seedIssue();
  const opening = "The long body opens here.";
  const items = Array.from({ length: 400 }, (_, index) => `Item ${index + 1} of the long body.`);
  const long = await seedThread(
    issue,
    `${opening}\n\n${items.map((item) => `- ${item}`).join("\n")}`,
    [{ body: "A short reply under the long body." }]
  );
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await awaitListed([long.root, other.root]);
  await readyPage(page);
  await openInbox(page);
  const opened = await openRow(
    page,
    threadTarget(long.root, {
      kinds: { root: turnOf(long.root) },
      slices: `${turnOf(long.root)} ul`,
    })
  );
  const judged = expectElementEnd(opened, "the long body");
  expect(
    opened.insertionMoments,
    "cannot decide: the long body's holders went into the page at one moment, so it was not drawn in slices"
  ).toBeGreaterThan(1);
  expect(
    opened.mark?.decision?.pending,
    "the result holds a body still formatting at the mark"
  ).toBe(false);
  expect(opened.insertedAfterMark, "holders of the long body put in after its mark").toBe(0);
  expectCounted(judged, "root", "the long body");
  expectWholeHolders(judged, "root", [opening, ...items], "the long body");
  expectTagsWrittenAtBuild(opened, "the long body");
});

// SLOW(>=2s): a thread whose root holds a table of twelve rows of two hundred and forty cells, in view.
test("a slice that attaches inside the view after the in-view holders first painted moves the end to that slice's paint", async ({
  page,
}) => {
  const issue = await seedIssue();
  const sliced = await seedThread(issue, `The table follows.\n\n${wideTable(12, 240)}`, [
    { body: "A reply below the table." },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await awaitListed([sliced.root, other.root]);
  await page.setViewportSize({ height: 1400, width: 1280 });
  await readyPage(page);
  await openInbox(page);
  const opened = await openRow(
    page,
    threadTarget(sliced.root, {
      kinds: { root: `${turnOf(sliced.root)} table` },
      slices: `${turnOf(sliced.root)} table`,
    })
  );
  const judged = expectElementEnd(opened, "the table in view");
  expectLastSliceCounted(judged);
  expectWholeHolders(judged, "root", tableRows(12, 240).flat(), "the table in view");
  expect(opened.insertedAfterMark, "holders of the table put in after its mark").toBe(0);
});

function expectLastSliceCounted(judged: Judgement): void {
  const root = judged.shown.filter((element) => element.kinds.includes("root"));
  const lastSlice = Math.max(
    ...root.map((element) => element.inserted ?? Number.NEGATIVE_INFINITY)
  );
  const firstPaint = Math.min(...root.map((element) => endOf(judged.own[element.element])));
  expect(
    firstPaint < lastSlice,
    `cannot decide: every slice went in (last at ${lastSlice}) before the first holder in view painted (${firstPaint})`
  ).toBe(true);
  const last = root.filter((element) => element.inserted === lastSlice);
  const lastPaint = Math.max(...last.map((element) => endOf(judged.own[element.element])));
  expect(lastPaint, "the last slice's holders in view have valid entries").not.toBeNaN();
  expect(endOf(judged.rule), "the end against the last slice's paint").toBeGreaterThanOrEqual(
    lastPaint
  );
  expect(endOf(judged.rule), "the end against the first holder's paint").toBeGreaterThan(
    firstPaint
  );
}

// SLOW(>=2s): an anchored thread whose document read and picture are held while its host moves.
test("a document thread whose placement moves its host before a body completes ends on entries painted after that move", async ({
  page,
}) => {
  const quotes = ["the first anchor stands here", "the second anchor stands here"];
  const issue = await seedIssue(specWith(quotes));
  const picture = await seedPicture(issue, "placed.png", 240, 160);
  const words = ["Words before the picture.", "Words after the picture."];
  const placed = await seedThread(
    issue,
    `${words[0]}\n\n${picture.markdown}\n\n${words[1]}`,
    [{ body: "The session's reply to the anchored thread." }],
    quotes[0]
  );
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await awaitListed([placed.root, other.root]);
  expect(placed.artifact, "the root anchors to a block of the spec").not.toBeNull();
  await readyPage(page);
  const documentRead = await holdGets(
    page,
    (url) => url.pathname === `/api/v1/artifacts/${placed.artifact}`
  );
  const pictureRead = await holdGets(page, (url) => url.pathname === picture.bytes);
  await openInbox(page);
  const target = threadTarget(placed.root, {
    kinds: { picture: `${turnOf(placed.root)} img`, root: turnOf(placed.root) },
  });
  const pane = inboxPane(page);
  await leaveRow(page, target.row);
  const from = await aim(page, target);
  await selectRow(page, target.row);
  await expect(pane.locator(`[data-inbox-pane-early] ${target.scope}`)).toContainText(words[0]);
  await paintedAfterInsertion(page, `${turnOf(placed.root)} p`);
  documentRead.release();
  const host = `[data-dispatch-thread-anchor] ${target.scope}`;
  await expect(pane.locator(host)).toBeVisible();
  const moved = await insertedAt(page, host);
  pictureRead.release();
  const opened = await awaitMark(page, from, target);
  const judged = expectElementEnd(opened, "the placed thread");
  expect(
    moved,
    "cannot decide: the placement did not move the thread's host after the press"
  ).toBeGreaterThan(from.at);
  expect(moved, "cannot decide: the host moved after the open completed").toBeLessThan(
    opened.mark?.decision?.moment ?? Number.NEGATIVE_INFINITY
  );
  expect(
    judged.shown.filter((element) => (element.inserted ?? Number.NEGATIVE_INFINITY) < moved),
    "elements in view whose latest insertion is before the host's move"
  ).toEqual([]);
  expect(endOf(judged.rule), "the end against the host's move").toBeGreaterThan(moved);
  expectCounted(judged, "root", "the placed thread");
  expectCounted(judged, "picture", "the placed thread");
  expectWholeHolders(judged, "root", words, "the placed thread");
});

// SLOW(>=2s): a document of two open decisions, one with a picture in its thread, opened A, B, A.
test("a reselection in one document (A, then B, then A) with an open ask and a Dispatch picture ends on a new entry, and the card and its option rows keep their elements", async ({
  page,
}) => {
  const issue = await seedIssue();
  const picture = await seedPicture(issue, "decision.png", 240, 160);
  await createIssueArtifact(issue, {
    content: [
      "# Completion decisions",
      "",
      filler(3, "Decisions"),
      "",
      ...decisionBlock("completion-first", "Which reading ships first?", [
        "The list",
        "The thread",
      ]),
      ...decisionBlock("completion-second", "Which reading ships second?", [
        "The short",
        "The long",
      ]),
    ].join("\n"),
    name: "completion-decisions.md",
  });
  const [first, second] = await decisionAsks(["completion-first", "completion-second"]);
  await createComment(
    issue,
    { ask_id: first, body: `The picture for the first decision:\n\n${picture.markdown}` },
    asSession(OTHER_SESSION)
  );
  await readyPage(page);
  await openInbox(page);
  const a = askTarget(first, { kinds: { picture: "img" } });
  const opened = await openRow(page, a);
  expectElementEnd(opened, "the first open of decision A");
  const pictureShown = inboxPane(page).locator(`${a.scope} img`).first();
  await pictureShown.scrollIntoViewIfNeeded();
  await expect
    .poll(() => pictureShown.evaluate((image: HTMLImageElement) => image.naturalWidth))
    .toBeGreaterThan(0);
  const kept = await page.evaluate((ask) => {
    const card = document.querySelector(`[data-inbox-decision="${ask}"], [data-ask-card="${ask}"]`);
    const inputs = [
      ...document.querySelectorAll(
        `:is([data-inbox-decision-footer="${ask}"], [data-ask-card="${ask}"]) :is(input[type="radio"], input[type="checkbox"])`
      ),
    ];
    Reflect.set(window, "__kept", {
      card,
      inputs,
      rows: inputs.map((input) => input.closest("label")),
    });
    return { card: card !== null, options: inputs.length };
  }, first);
  expect(kept.card, "cannot decide: decision A draws no card").toBe(true);
  expect(
    kept.options,
    "cannot decide: decision A's card draws no option rows"
  ).toBeGreaterThanOrEqual(2);
  await openRow(page, askTarget(second));
  const reopened = await openRow(page, a);
  const judged = expectElementEnd(reopened, "the reopen of decision A");
  expect(
    generationOf(reopened.mark?.decision),
    "the reopen's identifiers are a newer selection's than the first open's"
  ).toBeGreaterThan(generationOf(opened.mark?.decision));
  expect(endOf(judged.rule), "the reopen ends on a paint after its own press").toBeGreaterThan(
    judged.press ?? Number.POSITIVE_INFINITY
  );
  const stillKept = await page.evaluate((ask) => {
    const held = Reflect.get(window, "__kept") as {
      card: Element;
      inputs: Element[];
      rows: (Element | null)[];
    };
    const inputs = [
      ...document.querySelectorAll(
        `:is([data-inbox-decision-footer="${ask}"], [data-ask-card="${ask}"]) :is(input[type="radio"], input[type="checkbox"])`
      ),
    ];
    return {
      card: held.card.isConnected,
      inputs:
        inputs.length === held.inputs.length &&
        inputs.every((input, at) => input === held.inputs[at]),
      rows: held.rows.every((row) => row?.isConnected === true),
    };
  }, first);
  expect(stillKept, "the card, its option inputs and its option rows after the reopen").toEqual({
    card: true,
    inputs: true,
    rows: true,
  });
  expectTagsWrittenAtBuild(reopened, "the reopen of decision A");
});

async function watchTurnFrames(page: Page, turns: readonly string[]): Promise<void> {
  await page.evaluate((turns) => {
    const frames: TurnFrame[] = [];
    let stopped = false;
    Reflect.set(window, "__turnFrames", frames);
    Reflect.set(window, "__stopTurnFrames", () => {
      stopped = true;
    });
    const read = () => {
      const at = performance.now();
      for (const turn of turns) {
        const element = document.querySelector(turn);
        frames.push({
          at,
          code: element?.querySelector("pre > code .proof-code-token") != null,
          diagram:
            element?.querySelector(".dispatch-mermaid-preview")?.shadowRoot?.querySelector("svg") !=
            null,
          height: element?.getBoundingClientRect().height ?? 0,
          links: [...(element?.querySelectorAll("a[href]") ?? [])]
            .map((link) => (link.textContent ?? "").trim())
            .join(" | "),
          picture: [...(element?.querySelectorAll("img") ?? [])].some(
            (image) => image instanceof HTMLImageElement && image.complete && image.naturalWidth > 0
          ),
          snippet:
            (element?.querySelector("figure[data-github-snippet] pre code")?.textContent ?? "") !==
            "",
          turn,
        });
      }
      if (!stopped) requestAnimationFrame(read);
    };
    read();
  }, turns);
}

interface TurnFrame {
  readonly at: number;
  readonly code: boolean;
  readonly diagram: boolean;
  readonly height: number;
  readonly links: string;
  readonly picture: boolean;
  readonly snippet: boolean;
  readonly turn: string;
}

function stopTurnFrames(page: Page): Promise<TurnFrame[]> {
  return page.evaluate(() => {
    (Reflect.get(window, "__stopTurnFrames") as () => void)();
    return Reflect.get(window, "__turnFrames") as TurnFrame[];
  });
}

function expectNoFrameLost(
  frames: readonly TurnFrame[],
  turn: string,
  press: number,
  completion: number,
  what: string
): void {
  const own = frames.filter((frame) => frame.turn === turn);
  const [before] = own;
  expect(before, `cannot decide: ${what}: no frame before the press`).toMatchObject({
    code: true,
    diagram: true,
    picture: true,
    snippet: true,
  });
  const during = own.filter((frame) => frame.at >= press && frame.at <= completion);
  expect(
    during.length,
    `cannot decide: ${what}: no frame between the press and completion`
  ).toBeGreaterThan(0);
  expect(
    during.filter(
      (frame) =>
        frame.height < before.height - 0.5 ||
        !frame.code ||
        !frame.diagram ||
        !frame.picture ||
        !frame.snippet ||
        frame.links !== before.links
    ),
    `${what}: frames shorter than before, or with a part undrawn, against ${JSON.stringify(before)}`
  ).toEqual([]);
}

async function expectPartsDrawn(page: Page, turn: string): Promise<void> {
  const shown = inboxPane(page).locator(turn);
  await shown.locator("img").first().scrollIntoViewIfNeeded();
  await expect
    .poll(() =>
      shown
        .locator("img")
        .first()
        .evaluate((image: HTMLImageElement) => image.naturalWidth)
    )
    .toBeGreaterThan(0);
  await expect(shown.locator(".dispatch-mermaid svg")).toHaveCount(1);
  await expect(shown.locator("figure[data-github-snippet] pre code")).toHaveText(/\S/);
  await expect(shown.locator("pre > code .proof-code-token").first()).toBeAttached();
  await expect(shown.locator("p", { hasText: "Words before" })).not.toContainText("dispatch://");
}

// SLOW(>=2s): two anchored threads in one spec, A's root and its unread reply each drawing a picture, a diagram, a snippet, code and a reference, opened A, B, A.
test("a reselected body that holds a loaded picture, a drawn diagram, an expanded snippet, coloured code and a reference link, above and inside the view, is in no frame from the press to completion shorter than before, and none of those parts is undrawn in any frame", async ({
  page,
}) => {
  const quotes = ["the first anchor stands here", "the second anchor stands here"];
  const issue = await seedIssue(specWith(quotes));
  const link = await seedSnippet(10, 12);
  const picture = await seedPicture(issue, "drawn.png", 320, 200);
  const b = await seedThread(issue, "Thread B's root.", [{ body: "Thread B's reply." }], quotes[1]);
  const code = 'func main() { fmt.Println("coloured") }';
  const parts = [
    picture.markdown,
    MERMAID,
    link,
    ["```go", code, "```"].join("\n"),
    `Words before dispatch://${issue}/comment/${b.root} and words after.`,
  ];
  const opening = "Thread A's unread reply draws the same parts.";
  const a = await seedThread(
    issue,
    [
      "Thread A opens with its parts.",
      ...parts.slice(0, 2),
      filler(14, "Thread A"),
      ...parts.slice(2),
    ].join("\n\n"),
    [{ body: [opening, ...parts].join("\n\n") }],
    quotes[0]
  );
  await awaitListed([a.root, b.root]);
  await readyPage(page);
  await openInbox(page);
  const root = turnOf(a.root);
  const reply = turnOf(a.replies[0]);
  const targetA = threadTarget(a.root, { kinds: { reply, root } });
  await openRow(page, threadTarget(b.root));
  expectElementEnd(await openRow(page, targetA), "the first open of A");
  await expectPartsDrawn(page, reply);
  await expectPartsDrawn(page, root);
  await watchTurnFrames(page, [root, reply]);
  await openRow(page, threadTarget(b.root));
  const reopened = await openRow(page, targetA);
  const frames = await stopTurnFrames(page);
  const judged = expectElementEnd(reopened, "the reopen of A");
  expectCounted(judged, "reply", "the reopen of A");
  expectWholeHolders(
    judged,
    "reply",
    [
      THREAD_SESSION.title,
      opening,
      MERMAID_SOURCE.join("\n"),
      "Mermaid source",
      ...snippetWords(10, 12),
      code,
      `Words before ${issue} · comment by alice and words after.`,
    ],
    "the reopen of A"
  );
  const press = judged.press ?? Number.NaN;
  const completion = reopened.mark?.decision?.moment ?? Number.NaN;
  expectNoFrameLost(frames, root, press, completion, "the reopen of A, its root");
  expectNoFrameLost(frames, reply, press, completion, "the reopen of A, its reply");
  expectTagsWrittenAtBuild(reopened, "the reopen of A");
});

// SLOW(>=2s): two anchored threads in one spec, A's picture below the fold never answered, opened A, B, A.
test("a reselected body with a picture below the fold that never loaded still swaps and completes", async ({
  page,
}) => {
  const quotes = ["the first anchor stands here", "the second anchor stands here"];
  const issue = await seedIssue(specWith(quotes));
  const picture = await seedPicture(issue, "never.png", 240, 160);
  const opening = filler(30, "Thread A");
  const a = await seedThread(
    issue,
    [opening, picture.markdown].join("\n\n"),
    [{ body: "Thread A's reply." }],
    quotes[0]
  );
  const b = await seedThread(issue, "Thread B's root.", [{ body: "Thread B's reply." }], quotes[1]);
  await readAll(a.root);
  await awaitListed([a.root, b.root]);
  await readyPage(page);
  const never = await holdGets(page, (url) => url.pathname === picture.bytes);
  try {
    await openInbox(page);
    const targetA = threadTarget(a.root, { kinds: { root: turnOf(a.root) } });
    const first = await openRow(page, targetA);
    expectElementEnd(first, "the first open of A");
    await openRow(page, threadTarget(b.root));
    const reopened = await openRow(page, targetA);
    const judged = expectElementEnd(reopened, "the reopen of A");
    expect(
      generationOf(reopened.mark?.decision),
      "the reopen swapped in holders of a newer selection"
    ).toBeGreaterThan(generationOf(first.mark?.decision));
    expectCounted(judged, "root", "the reopen of A");
    expectWholeHolders(judged, "root", opening.split("\n\n"), "the reopen of A");
    await expect
      .poll(() =>
        inboxPane(page)
          .locator(`${turnOf(a.root)} img`)
          .evaluateAll((images) =>
            images.map((image) => (image instanceof HTMLImageElement ? image.naturalWidth : -1))
          )
      )
      .toEqual([0]);
  } finally {
    never.release();
  }
});

async function openOnPlaced(page: Page, standing: string): Promise<void> {
  const row = replyRowId(standing);
  if (isPhone(page)) {
    await page.goto(`/?assignee=everyone&item=${encodeURIComponent(row)}`);
    await expect(readingViewOf(page, row)).toBeVisible({ timeout: 60_000 });
  } else {
    await openInbox(page, row);
  }
  await expect(
    inboxPane(page).locator(`[data-dispatch-thread-anchor] [data-inbox-thread="${standing}"]`),
    `cannot decide: ${standing} never stood under its block`
  ).toBeAttached({ timeout: 60_000 });
}

async function stepTo(page: Page, target: OpenTarget): Promise<OpenEvidence> {
  if (!isPhone(page)) return openRow(page, target);
  const strip = readingView(page).locator("[data-inbox-reading-bar]");
  const way = await settledState(`cannot decide: the reading view's one step to ${target.row}`, [
    ["Next item", strip.locator("[data-inbox-previous]:disabled + [data-inbox-next]:enabled")],
    ["Previous item", strip.locator("[data-inbox-previous]:enabled + [data-inbox-next]:disabled")],
  ]);
  const from = await aim(page, target);
  await strip.getByRole("button", { exact: true, name: way }).click();
  return awaitMark(page, from, target);
}

// SLOW(>=2s): two anchored threads in one spec, the page opened on B until B stands under its block, then A pressed before any read of A.
test("a thread pressed in a document the column already placed for another thread, its read landing after the selection, opens with its first turn in the column's view and ends at that turn's paint @phone", async ({
  page,
}) => {
  const quotes = ["the first anchor stands here", "the second anchor stands here"];
  const issue = await seedIssue(specWith(quotes));
  const a = await seedThread(issue, "Thread A's root.", [{ body: "Thread A's reply." }], quotes[0]);
  const b = await seedThread(issue, "Thread B's root.", [{ body: "Thread B's reply." }], quotes[1]);
  await readAll(a.root);
  await awaitListed([a.root, b.root]);
  await readyPage(page);
  await openOnPlaced(page, b.root);
  const root = turnOf(a.root);
  const opened = await stepTo(page, threadTarget(a.root, { kinds: { root } }));
  await expect(
    inboxPane(page).locator(`[data-dispatch-thread-anchor] [data-inbox-thread="${a.root}"]`),
    "A under its block in the document placed for B"
  ).toBeAttached();
  const judged = expectElementEnd(opened, "the open of A");
  expectCounted(judged, "root", "the open of A");
  const turn = await placeInColumn(page, root);
  expect(turn.top, "A's first turn's start against the column's top").toBeGreaterThanOrEqual(0);
  expect(turn.top, "A's first turn's start against the column's foot").toBeLessThan(turn.height);
});

// SLOW(>=2s): a thread with a picture reply, opened, then refreshed by a reply bob writes.
test("a reply that holds a Dispatch picture, refreshed while no open waits, keeps the same img element", async ({
  page,
}) => {
  const issue = await seedIssue();
  const picture = await seedPicture(issue, "kept.png", 240, 160);
  const thread = await seedThread(issue, "A thread whose reply holds a picture.", [
    { body: `The picture:\n\n${picture.markdown}` },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await awaitListed([thread.root, other.root]);
  await readyPage(page);
  await openInbox(page);
  const target = threadTarget(thread.root);
  expectElementEnd(await openRow(page, target), "the open of the picture's thread");
  const image = inboxPane(page).locator(`${turnOf(thread.replies[0])} img`);
  await expect
    .poll(() => image.evaluate((element: HTMLImageElement) => element.naturalWidth))
    .toBeGreaterThan(0);
  await image.evaluate((element) => Reflect.set(element, "__keptPicture", true));
  const marks = await page.evaluate(() => window.__completion?.marks.length ?? 0);
  await createComment(
    issue,
    { body: "Bob's reply refreshes the thread.", reply_to: thread.root },
    { login: "bob" }
  );
  await expect(inboxPane(page).getByText("Bob's reply refreshes the thread.")).toBeVisible();
  await expect
    .poll(() => image.evaluate((element) => Reflect.get(element, "__keptPicture") === true))
    .toBe(true);
  expect(
    await page.evaluate(() => window.__completion?.marks.length ?? 0),
    "the refresh is a live update, which marks no open"
  ).toBe(marks);
});

// SLOW(>=2s): a thread of ten long read replies and one unread reply below the fold.
test("an open whose first unread reply is below the fold ends on entries painted at the placed scroll, none with an empty intersection", async ({
  page,
}) => {
  const issue = await seedIssue();
  const newest = "The first unread reply, which the open places in view.";
  const thread = await seedThread(issue, "The root of a long thread.", [
    ...Array.from({ length: 10 }, (_, index) => ({ body: filler(5, `Read reply ${index + 1}`) })),
    { body: newest },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await sql(
    `update user_threads set read_through = (select created_at from comments where id = ${sqlLiteral(thread.replies[9])}::uuid) where login = 'alice' and thread_id = ${sqlLiteral(thread.root)}::uuid`
  );
  await awaitListed([thread.root, other.root]);
  await readyPage(page);
  await openInbox(page);
  const unread = thread.replies[10];
  const opened = await openRow(
    page,
    threadTarget(thread.root, { kinds: { unread: turnOf(unread) } })
  );
  const judged = expectElementEnd(opened, "the open at its first unread reply");
  expect(
    opened.mark?.decision?.scrollTop,
    "cannot decide: the open did not scroll to its first unread reply"
  ).toBeGreaterThan(0);
  expectCounted(judged, "unread", "the open at its first unread reply");
  expectWholeHolders(
    judged,
    "unread",
    [THREAD_SESSION.title, newest],
    "the open at its first unread reply"
  );
  expectNoneOutOfView(opened, "the open at its first unread reply");
});

// SLOW(>=2s): a thread answered by a session whose registry read is held until its body painted.
test("a byline that settles after its body painted ends the open on the entry of its shown name, inside a link that kept its element and focus", async ({
  page,
}) => {
  const issue = await seedIssue();
  const thread = await seedThread(issue, "A thread a second session answers.", [
    { body: "The reviewer's reply, whose byline settles late.", by: "other" },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await awaitListed([thread.root, other.root]);
  await readyPage(page);
  const registry = await holdRegistry(page, OTHER_SESSION.session_id);
  await openInbox(page);
  const reply = thread.replies[0];
  const byline = `${turnOf(reply)} [data-agent-name]`;
  const target = threadTarget(thread.root, { kinds: { name: byline } });
  await leaveRow(page, target.row);
  const from = await aim(page, target);
  await selectRow(page, target.row);
  const pane = inboxPane(page);
  await expect(
    pane.locator(`${byline}[data-inbox-open-naming]`),
    "cannot decide: the byline never stood unsettled"
  ).toHaveCount(1);
  await paintedAfterInsertion(page, `${turnOf(reply)} p`);
  expect(
    registry.seen(),
    "cannot decide: the page read the byline's session elsewhere"
  ).toBeGreaterThan(0);
  const link = pane.locator(`${byline} a`).first();
  await link.focus();
  const focused = await page.evaluate(() => {
    const state = window.__completion;
    const active = document.activeElement;
    if (state === undefined || active === null) throw new Error("nothing holds the focus");
    return { element: state.idOf(active), released: performance.now() };
  });
  registry.release();
  const opened = await awaitMark(page, from, target);
  const judged = expectElementEnd(opened, "the open whose byline settled late");
  expect(opened.mark?.decision?.naming, "a byline still naming at the mark").toBe(false);
  expectEndedOn(judged, "name", "the open whose byline settled late");
  const names = shownOf(judged, "name").filter(({ element }) => element.textBox);
  expect(
    names.map(({ end }) => end > focused.released),
    "the shown name's box painted after the registry answered"
  ).toEqual(names.map(() => true));
  expect(opened.mark?.decision?.active, "the link that held the focus at the mark").toBe(
    focused.element
  );
  expect(
    await page.evaluate((number) => {
      const element = window.__completion?.elements[number];
      return element?.isConnected === true && document.activeElement === element;
    }, focused.element),
    "the focused link is the same element, and holds the focus"
  ).toBe(true);
});

// SLOW(>=2s): a thread whose root is only a picture, opened once.
test("a picture-only body ends at its picture's paint", async ({ page }) => {
  const issue = await seedIssue();
  const picture = await seedPicture(issue, "only.png", 240, 160);
  const thread = await seedThread(issue, picture.markdown, [
    { body: "The reply under a picture." },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await awaitListed([thread.root, other.root]);
  await readyPage(page);
  await openInbox(page);
  const image = `${turnOf(thread.root)} img`;
  const opened = await openRow(page, threadTarget(thread.root, { kinds: { picture: image } }));
  const judged = expectElementEnd(opened, "the picture-only body");
  expectEndNoEarlierThan(
    judged,
    await paintedAfterInsertion(page, image),
    "the picture-only body, against its picture's first paint in view"
  );
  expectEndedOn(judged, "picture", "the picture-only body");
});

// SLOW(>=2s): a thread whose root is only a picture of a version that does not exist, opened once.
test("a body whose only content is a picture that fails to load ends on its fallback box's entry", async ({
  page,
}) => {
  const issue = await seedIssue();
  const picture = await seedPicture(issue, "failed.png", 240, 160);
  const thread = await seedThread(
    issue,
    `![failed.png](dispatch://${issue}/artifact/${picture.slug}@v9)`,
    [{ body: "The reply under a picture that fails." }]
  );
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await awaitListed([thread.root, other.root]);
  await readyPage(page);
  await openInbox(page);
  const opened = await openRow(
    page,
    threadTarget(thread.root, {
      kinds: { fallback: `${turnOf(thread.root)} [data-inbox-open-text]` },
    })
  );
  const judged = expectElementEnd(opened, "the failed picture");
  expectEndedOn(judged, "fallback", "the failed picture");
  await expect(inboxPane(page).locator(`${turnOf(thread.root)} img`)).toHaveCount(0);
});

// SLOW(>=2s): a thread whose root opens with another website's picture, answered only once the root's words painted.
test("a picture from another website at the top of a body, answered after the body's words painted, ends the open at or after its own paint in view, counted", async ({
  page,
}) => {
  const issue = await seedIssue();
  const url = "https://completion-picture.test/top.png";
  const thread = await seedThread(
    issue,
    `![External picture](${url})\n\nWords below the external picture.`,
    [{ body: "The session's reply under the external picture." }]
  );
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await readAll(thread.root);
  await awaitListed([thread.root, other.root]);
  await readyPage(page);
  const picture = await holdExternalPicture(page, url, 240, 160);
  await openInbox(page);
  const image = `${turnOf(thread.root)} img`;
  const target = threadTarget(thread.root, {
    kinds: { picture: image, root: turnOf(thread.root) },
  });
  await leaveRow(page, target.row);
  const from = await aim(page, target);
  await selectRow(page, target.row);
  await paintedAfterInsertion(page, `${turnOf(thread.root)} p`);
  const loading = await inboxPane(page)
    .locator(image)
    .evaluate((element: HTMLImageElement) => {
      const box = element.getBoundingClientRect();
      const column = element.closest("[data-inbox-pane-scroller]");
      const outer = column?.getBoundingClientRect();
      const port =
        column === null || outer === undefined
          ? null
          : {
              bottom: outer.top + column.clientTop + column.clientHeight,
              left: outer.left + column.clientLeft,
              right: outer.left + column.clientLeft + column.clientWidth,
              top: outer.top + column.clientTop,
            };
      return {
        complete: element.complete,
        height: box.height,
        inside:
          port !== null &&
          box.left >= port.left &&
          box.left < port.right &&
          box.top >= port.top &&
          box.top < port.bottom,
        left: box.left,
        port,
        top: box.top,
        width: box.width,
      };
    });
  expect(
    picture.seen(),
    "cannot decide: the page asked for no picture before the body's words painted"
  ).toBeGreaterThan(0);
  expect(
    loading.complete,
    "cannot decide: the picture had loaded before the body's words painted"
  ).toBe(false);
  expect(
    loading.width * loading.height,
    `cannot decide: while it loads, the picture lays out at ${loading.width} x ${loading.height} px, not at no size`
  ).toBe(0);
  expect(
    loading.inside,
    `cannot decide: the loading picture's top-left (${loading.left}, ${loading.top}) stands outside the pane's view ${JSON.stringify(loading.port)}, so its box is out of view whatever its size`
  ).toBe(true);
  const released = await page.evaluate(() => performance.now());
  picture.release();
  const opened = await awaitMark(page, from, target);
  const judged = expectElementEnd(opened, "the open of the external picture");
  const why = `while it loads, the picture has no size of its own and lays out at ${loading.width} x ${loading.height} px; a box of no area reads as out of view (inboxOpenInView), so no pass holds for it (picture_loading), and the open ends at the words' paints before the picture shows`;
  expect(
    opened.mark?.decision?.moment ?? Number.NEGATIVE_INFINITY,
    `the open ended after the driver answered the picture, not before: ${why}`
  ).toBeGreaterThan(released);
  expectEndNoEarlierThan(
    judged,
    await paintedAfterInsertion(page, image),
    "the open of the external picture, against the picture's first paint in view"
  );
  expect(
    shownOf(judged, "picture").length,
    `the picture at the body's top is in view and demanded at the mark: ${why}`
  ).toBe(1);
  expectCounted(judged, "picture", "the open of the external picture");
  expectCounted(judged, "root", "the open of the external picture");
});

function standing(page: Page, body: string, moved: string) {
  return page.evaluate(
    ({ body, moved }) => {
      const state = window.__completion;
      const column = document.querySelector("[data-inbox-pane-scroller]");
      const box = document.querySelector(body);
      const element = document.querySelector(moved);
      if (state === undefined || column === null || box === null || element === null) {
        throw new Error(`${body} or ${moved} is not drawn in the column`);
      }
      state.flush();
      return {
        columnHeight: column.clientHeight,
        element: state.idOf(element),
        height: box.getBoundingClientRect().height,
        inView: state.inView(element),
        top:
          element.getBoundingClientRect().top -
          (column.getBoundingClientRect().top + column.clientTop),
      };
    },
    { body, moved }
  );
}

interface CreditedMove {
  readonly id: string;
  readonly entered_ms: number;
  readonly paint_id: string;
  readonly render_ms: number;
}

function expectCreditedMove(
  evidence: OpenEvidence,
  judged: Judgement,
  moved: number,
  what: string
): void {
  const entries = evidence.entries.filter((entry) => entry.element === moved);
  expect(entries.length, `cannot decide: ${what}: the moved reply has no entry`).toBeGreaterThan(0);
  expect(
    entries
      .filter(({ rect }) => rect !== null && rect.width > 0 && rect.height > 0)
      .map(({ renderTime }) => renderTime),
    `cannot decide: ${what}: entries of the moved reply painted in view, which end the open with no credit`
  ).toEqual([]);
  const credit =
    judged.rule !== null && "end" in judged.rule
      ? judged.rule.credited.find(({ element }) => element === moved)
      : undefined;
  expect(
    credit,
    `${what}: the end rule over the record credits the reply the layout moved into view (${JSON.stringify(judged.rule)})`
  ).toBeDefined();
  expect(
    endOf(judged.own[moved]),
    `${what}: the moved reply's own end, against the presentation of the frame that moved it`
  ).toBe(credit?.entry.renderTime ?? Number.NaN);
  const prefix = evidence.mark?.decision?.prefix ?? "";
  const id = judged.shown.find(({ element }) => element === moved)?.identifier.slice(prefix.length);
  const named = (evidence.mark?.context.moved_into_view ?? []) as readonly CreditedMove[];
  expect(
    named.map((item) => item.id),
    `${what}: the elements the mark credits (moved_into_view)`
  ).toContain(id);
  const withheld = judge({ ...evidence, moves: null });
  expect(
    withheld.own[moved],
    `${what}: the moved reply, with the record's frames and entering records withheld from the rule`
  ).toEqual({ missing: [{ element: moved, reason: INBOX_OPEN_MISSING.paintedOutOfView }] });
  expect(
    withheld.rule,
    `${what}: the open, with the credit withheld: a missing observation`
  ).toHaveProperty("missing");
}

function visibilityIn(page: Page, selector: string): Promise<string> {
  return inboxPane(page)
    .locator(selector)
    .first()
    .evaluate((element) => getComputedStyle(element).visibility);
}

async function expectPaintedOutOfView(page: Page, selector: string, what: string): Promise<void> {
  await expect
    .poll(async () => (await firstPaints(page, selector)).outOfView, {
      message: `cannot decide: ${what} was never first painted out of view`,
    })
    .toBe(1);
}

// SLOW(>=2s): a thread whose first reply, over 2,000 characters with no stored tree, formats only once the parse worker's chunk is let through.
test("a long reply with no stored tree at the column's top, formatted after its raw text painted into a shorter body, ends natively at the frame that moved the reply below it into view, crediting that reply", async ({
  page,
}) => {
  const issue = await seedIssue();
  expect(
    LONG_REPLY.length,
    "cannot decide: the long reply is short enough to be parsed on the page's own thread"
  ).toBeGreaterThan(markdownWorkerThreshold);
  const thread = await seedThread(issue, "The root above a long reply.", [
    { body: LONG_REPLY },
    { body: "The reply under the long one, which its formatting moves up." },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await readAll(thread.root);
  await awaitListed([thread.root, other.root]);
  await readyPage(page);
  const [formatted, moved] = thread.replies;
  await withoutStoredTree(page, formatted);
  const worker = await holdParseWorker(page);
  await openInbox(page);
  const body = `${turnOf(formatted)} [data-inbox-open-body]`;
  const below = `${turnOf(moved)} [data-inbox-open-body] p`;
  const target = threadTarget(thread.root, { kinds: { moved: below } });
  await leaveRow(page, target.row);
  const from = await aim(page, target);
  await selectRow(page, target.row);
  const pane = inboxPane(page);
  await expect(
    pane.locator(turnOf(formatted)),
    "cannot decide: the thread did not draw the long reply, as it folds a read reply older than its two newest"
  ).toBeAttached();
  await expect(
    pane.locator(`${body}[data-markdown-pending]`),
    "cannot decide: the long reply never stood as its raw text, waiting for its parse"
  ).toHaveCount(1);
  await expect
    .poll(() => worker.seen(), {
      message: "cannot decide: the page never asked for the parse worker's chunk",
    })
    .toBeGreaterThan(0);
  await expect(pane.locator(below)).toBeAttached();
  expect(
    await visibilityIn(page, below),
    "the reply below the long one while the raw text above it waits for its parse"
  ).toBe("visible");
  await expectPaintedOutOfView(page, below, "the reply below the long one");
  const before = await standing(page, body, below);
  expect(
    before.top,
    `cannot decide: the reply below the long one stood inside the column's view (${before.columnHeight} px tall) while the raw text stood above it`
  ).toBeGreaterThanOrEqual(before.columnHeight);
  const released = await page.evaluate(() => performance.now());
  worker.release();
  const opened = await awaitMark(page, from, target);
  const after = await standing(page, body, below);
  expect(
    after.height,
    "cannot decide: the formatted body is no shorter than the raw text it replaced"
  ).toBeLessThan(before.height);
  expect(after.top, "cannot decide: the reply below the long one did not move up").toBeLessThan(
    before.top
  );
  expect(
    opened.mark?.decision?.moment ?? Number.NEGATIVE_INFINITY,
    "cannot decide: the open was marked before the parse worker answered"
  ).toBeGreaterThan(released);
  const judged = judge(opened);
  expect(
    judged.shown.map(({ element }) => element),
    "cannot decide: the reply the formatting moved up was not in view at the mark"
  ).toContain(before.element);
  const why =
    "Chromium paints the reply below the long one while the raw text holds it out of view, and the shorter formatted body then moves it up into view with no new entry of it; the open ends at its paint only where the end rule credits the frame that moved it, and with the credit removed the open is a missing observation, a frame estimate whose missed_paint names that reply";
  expect(judged.renderSource, `the open ends at an element's paint: ${why}`).toBe("element");
  expect(judged.missedPaint, `the open names no missed paint: ${why}`).toBeNull();
  expectElementEnd(opened, "the open of the long reply");
  expectCounted(judged, "moved", "the open of the long reply");
  expectCreditedMove(opened, judged, before.element, "the open of the long reply");
});

// SLOW(>=2s): a thread standing alone whose first reply is a Mermaid block, drawn only once its worker is let through while that reply's byline holds the open.
test("a Mermaid block at the column's top in a thread standing alone, drawn after its code painted into a shorter diagram, ends natively at the frame that moved the reply below it into view, crediting that reply", async ({
  page,
}) => {
  const issue = await seedIssue();
  const chain = Array.from({ length: 40 }, (_, index) => `  S${index + 1} --> S${index + 2}`);
  const thread = await seedThread(issue, "The root above a diagram.", [
    { body: ["```mermaid", "graph LR", ...chain, "```"].join("\n"), by: "other" },
    { body: "The reply under the diagram, which its drawing moves up." },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await readAll(thread.root);
  await awaitListed([thread.root, other.root]);
  await readyPage(page);
  await holdMermaidWorkers(page);
  const registry = await holdRegistry(page, OTHER_SESSION.session_id);
  await openInbox(page);
  const [drawn, moved] = thread.replies;
  const body = `${turnOf(drawn)} [data-inbox-open-body]`;
  const below = `${turnOf(moved)} [data-inbox-open-body] p`;
  const target = threadTarget(thread.root, { kinds: { moved: below } });
  await leaveRow(page, target.row);
  const from = await aim(page, target);
  await selectRow(page, target.row);
  const pane = inboxPane(page);
  await expect(
    pane.locator(turnOf(drawn)),
    "cannot decide: the thread did not draw the diagram's reply, as it folds a read reply older than its two newest"
  ).toBeAttached();
  await expect(
    pane.locator(`${turnOf(drawn)} [data-agent-name][data-inbox-open-naming]`),
    "cannot decide: the diagram's byline never stood unsettled, holding the open"
  ).toHaveCount(1);
  await expect(
    pane.locator(`${body} pre[data-language="mermaid"]`),
    "cannot decide: the diagram never stood as its code"
  ).toHaveCount(1);
  await expect(
    pane.locator(`${body} .dispatch-mermaid svg`),
    "cannot decide: the diagram drew before its worker was let through"
  ).toHaveCount(0);
  await expect(pane.locator(below)).toBeAttached();
  expect(
    await visibilityIn(page, below),
    "the reply below the diagram while the diagram's code stands above it"
  ).toBe("visible");
  await expectPaintedOutOfView(page, below, "the reply below the diagram");
  const before = await standing(page, body, below);
  expect(
    before.top,
    `cannot decide: the reply below the diagram stood inside the column's view (${before.columnHeight} px tall) while its code stood above it`
  ).toBeGreaterThanOrEqual(before.columnHeight);
  await page.evaluate(() => window.__releaseMermaid?.());
  await expect(
    pane.locator(`${body} .dispatch-mermaid svg`),
    "cannot decide: the diagram never drew"
  ).toHaveCount(1);
  const after = await standing(page, body, below);
  const drawnAt = await page.evaluate(() => performance.now());
  expect(
    after.height,
    "cannot decide: the drawing is no shorter than the code it replaced"
  ).toBeLessThan(before.height);
  expect(after.inView, "cannot decide: the drawing did not move the reply below it into view").toBe(
    true
  );
  expect(
    registry.seen(),
    "cannot decide: the page read the byline's session elsewhere"
  ).toBeGreaterThan(0);
  registry.release();
  const opened = await awaitMark(page, from, target);
  expect(
    opened.mark?.decision?.moment ?? Number.NEGATIVE_INFINITY,
    "cannot decide: the open was marked before the diagram drew"
  ).toBeGreaterThan(drawnAt);
  const judged = judge(opened);
  expect(
    judged.shown.map(({ element }) => element),
    "cannot decide: the reply the drawing moved up was not in view at the mark"
  ).toContain(before.element);
  const why =
    "Chromium paints the reply below the diagram while its code holds it out of view, and the shorter drawing then moves it up into view with no new entry of it; the open ends at its paint only where the end rule credits the frame that moved it, and with the credit removed the open is a missing observation, a frame estimate whose missed_paint names that reply";
  expect(judged.renderSource, `the open ends at an element's paint: ${why}`).toBe("element");
  expect(judged.missedPaint, `the open names no missed paint: ${why}`).toBeNull();
  expectElementEnd(opened, "the open of the diagram's thread");
  expectCounted(judged, "moved", "the open of the diagram's thread");
  expectCreditedMove(opened, judged, before.element, "the open of the diagram's thread");
});

async function readUpTo(root: string, reply: string): Promise<void> {
  await sql(
    `update user_threads set read_through = (select created_at from comments where id = ${sqlLiteral(reply)}::uuid) where login = 'alice' and thread_id = ${sqlLiteral(root)}::uuid`
  );
}

const LINE_TOLERANCE_PX = 0.5;

const FRAMES_AFTER_PICTURE = 5;

interface LineFrame {
  readonly at: number;
  readonly turn: number;
  readonly reply: number;
  readonly replyInView: boolean;
  readonly entered: readonly string[];
  readonly drawn: boolean;
}

async function watchOpeningLine(
  page: Page,
  turn: string,
  reply: string,
  picture: string
): Promise<{ first: LineFrame; stop: () => Promise<LineFrame[]> }> {
  const first = await page.evaluate(
    ({ picture, reply, turn }) => {
      const state = window.__completion;
      const column = document.querySelector("[data-inbox-pane-scroller]");
      const around = document.querySelector(turn)?.closest("[data-inbox-thread]");
      if (state === undefined || column === null || around === null || around === undefined) {
        throw new Error(`${turn} is not drawn in the column`);
      }
      const outside = [...column.querySelectorAll("[elementtiming]")].filter(
        (element) => !state.inView(element)
      );
      const frames: LineFrame[] = [];
      let stopped = false;
      const readAt = (at: number): LineFrame => {
        const edge = column.getBoundingClientRect().top + column.clientTop;
        const watched = document.querySelector(reply);
        const image = document.querySelector(picture);
        return {
          at,
          drawn: image instanceof HTMLImageElement && image.complete && image.naturalWidth > 0,
          entered: outside
            .filter((element) => state.inView(element))
            .map(
              (element) => `${element.localName} ${(element.textContent ?? "").trim().slice(0, 60)}`
            ),
          reply: (watched?.getBoundingClientRect().top ?? Number.NaN) - edge,
          replyInView: watched !== null && state.inView(watched),
          turn: (document.querySelector(turn)?.getBoundingClientRect().top ?? Number.NaN) - edge,
        };
      };
      const sample = () => {
        frames.push(readAt(performance.now()));
        if (!stopped) requestAnimationFrame(sample);
      };
      const sizes = new ResizeObserver(() => {
        const last = frames.length - 1;
        if (last >= 0) frames[last] = readAt(frames[last].at);
      });
      sizes.observe(around);
      Reflect.set(window, "__openingLine", frames);
      Reflect.set(window, "__stopOpeningLine", () => {
        stopped = true;
        sizes.disconnect();
        return frames;
      });
      sample();
      return frames[0];
    },
    { picture, reply, turn }
  );
  return {
    first,
    stop: async () => {
      await page.waitForFunction(
        (after) =>
          (Reflect.get(window, "__openingLine") as LineFrame[]).filter((frame) => frame.drawn)
            .length >= after,
        FRAMES_AFTER_PICTURE,
        { timeout: 15_000 }
      );
      return page.evaluate(() => (Reflect.get(window, "__stopOpeningLine") as () => LineFrame[])());
    },
  };
}

function pictureStanding(page: Page, picture: string) {
  return page.evaluate((picture) => {
    const state = window.__completion;
    const column = document.querySelector("[data-inbox-pane-scroller]");
    const image = document.querySelector(picture);
    if (state === undefined || column === null || !(image instanceof HTMLImageElement)) {
      throw new Error(`${picture} is not drawn in the column`);
    }
    const edge = column.getBoundingClientRect().top + column.clientTop;
    const { bottom, height, top } = image.getBoundingClientRect();
    return {
      complete: image.complete,
      height,
      inView: bottom > edge && top < edge + column.clientHeight,
      timedAboveInView: [...column.querySelectorAll("[elementtiming]")].some((element) => {
        const position = image.compareDocumentPosition(element);
        return (
          (position & Node.DOCUMENT_POSITION_PRECEDING) !== 0 &&
          (position & Node.DOCUMENT_POSITION_CONTAINS) === 0 &&
          state.inView(element)
        );
      }),
    };
  }, picture);
}

function expectPlaceKept(frames: readonly LineFrame[], what: string): void {
  const [first] = frames;
  expect(first, `cannot decide: ${what}: no frame was read`).toBeDefined();
  expect(
    frames.filter((frame) => frame.entered.length > 0).map(({ at, entered }) => ({ at, entered })),
    `${what}: frames in which an element that stood out of the column's view stood in it`
  ).toEqual([]);
  expect(
    frames
      .filter((frame) => !(Math.abs(frame.turn - first.turn) <= LINE_TOLERANCE_PX))
      .map(({ at, turn }) => ({ at, turn })),
    `${what}: frames in which the turn the thread opened at stood off its line, ${first.turn} px under the column's top`
  ).toEqual([]);
}

function expectNoCredit(evidence: OpenEvidence, what: string): void {
  const judged = expectElementEnd(evidence, what);
  expect(judged.renderSource, `${what}: what timed the mark`).toBe("element");
  expect(judged.missedPaint, `${what}: the missed paint the mark names`).toBeNull();
  expect(
    evidence.mark?.context,
    `${what}: the elements the mark credits (moved_into_view)`
  ).not.toHaveProperty("moved_into_view");
  expect(judged.rule, `${what}: the elements the end rule over the record credits`).toHaveProperty(
    "credited",
    []
  );
}

// SLOW(>=2s): a thread opened at its unread reply, under a read reply standing above the column's view and a lazy picture above that, whose bytes are held while every frame is read and the unread reply's byline holds the open.
test("a lazy picture that loads above a read reply standing above the column's view moves nothing into view: the turn the thread opened at keeps its line in every frame, and the open ends at the paint of what is in view, crediting nothing", async ({
  page,
}) => {
  const issue = await seedIssue();
  const picture = await seedPicture(issue, "above.png", 240, 400);
  const thread = await seedThread(issue, picture.markdown, [
    { body: "The read reply above the column's view, under the picture." },
    { body: filler(20, "The first unread reply"), by: "other" },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  const [readReply, unread] = thread.replies;
  await readUpTo(thread.root, readReply);
  await awaitListed([thread.root, other.root]);
  await readyPage(page);
  const bytes = await holdGets(page, (url) => url.pathname === picture.bytes);
  const registry = await holdRegistry(page, OTHER_SESSION.session_id);
  await openInbox(page);
  const image = `${turnOf(thread.root)} [data-inbox-open-body] img`;
  const words = `${turnOf(readReply)} [data-inbox-open-body] p`;
  const target = threadTarget(thread.root);
  await leaveRow(page, target.row);
  const from = await aim(page, target);
  await selectRow(page, target.row);
  const pane = inboxPane(page);
  await expect(
    pane.locator(`${turnOf(unread)} [data-agent-name][data-inbox-open-naming]`),
    "cannot decide: the unread reply's byline never stood unsettled, holding the open"
  ).toHaveCount(1);
  await expect(pane.locator(words)).toBeAttached();
  expect(await visibilityIn(page, words), "the read reply while the picture above it loads").toBe(
    "visible"
  );
  await expectPaintedOutOfView(page, words, "the read reply above the column's view");
  await expect
    .poll(() => bytes.seen(), {
      message: "cannot decide: the page never asked for the picture's bytes",
    })
    .toBeGreaterThan(0);
  const loading = await pictureStanding(page, image);
  expect(
    loading.complete,
    "cannot decide: the picture loaded before its bytes were let through"
  ).toBe(false);
  expect(
    loading.inView,
    "cannot decide: the picture stood in the column's view, where the opening hold keeps the turn"
  ).toBe(false);
  await page.addStyleTag({
    content: "[data-inbox-pane-scroller] { overflow-anchor: none !important; }",
  });
  const { first, stop } = await watchOpeningLine(page, turnOf(unread), words, image);
  expect(
    first.reply,
    "cannot decide: the read reply did not stand above the column's view while the picture loaded"
  ).toBeLessThan(0);
  bytes.release();
  await expect(pane.locator(image), "cannot decide: the picture never loaded").toHaveJSProperty(
    "complete",
    true
  );
  const frames = await stop();
  const loaded = await pictureStanding(page, image);
  expect(
    loaded.height - loading.height,
    "cannot decide: the picture's load grew it by less than the read reply stood above the column's view, so the reply could not have entered it"
  ).toBeGreaterThan(-first.reply);
  expectPlaceKept(frames, "the open under the lazy picture");
  expect(
    frames.filter((frame) => frame.replyInView).map(({ at, reply }) => ({ at, reply })),
    "frames in which the read reply that stood above the column's view stood in it"
  ).toEqual([]);
  const drawnAt = await page.evaluate(() => performance.now());
  registry.release();
  const opened = await awaitMark(page, from, target);
  expect(
    opened.mark?.decision?.moment ?? Number.NEGATIVE_INFINITY,
    "cannot decide: the open was marked before the picture drew"
  ).toBeGreaterThan(drawnAt);
  expectNoCredit(opened, "the open under the lazy picture");
});

// SLOW(>=2s): a thread whose long root ends in a picture in view above a short read reply and a short unread reply the column cannot scroll to its top, whose bytes are held while every frame is read and the unread reply's byline holds the open.
test("a picture that loads in view above a turn the column cannot scroll to its top moves nothing into view: that turn and the read reply above it keep their lines in every frame, and the open ends at the paint of what is in view, crediting nothing", async ({
  page,
}) => {
  const issue = await seedIssue();
  const picture = await seedPicture(issue, "in-view.png", 240, 400);
  const thread = await seedThread(issue, `${filler(30, "The long root")}\n\n${picture.markdown}`, [
    { body: "The read reply under the picture." },
    { body: "The first unread reply, the thread's last.", by: "other" },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  const [readReply, unread] = thread.replies;
  await readUpTo(thread.root, readReply);
  await awaitListed([thread.root, other.root]);
  await page.setViewportSize({ height: 1000, width: 1280 });
  await readyPage(page);
  const bytes = await holdGets(page, (url) => url.pathname === picture.bytes);
  const registry = await holdRegistry(page, OTHER_SESSION.session_id);
  await openInbox(page);
  const image = `${turnOf(thread.root)} [data-inbox-open-body] img`;
  const words = `${turnOf(readReply)} [data-inbox-open-body] p`;
  const target = threadTarget(thread.root);
  await leaveRow(page, target.row);
  const from = await aim(page, target);
  await selectRow(page, target.row);
  const pane = inboxPane(page);
  await expect(
    pane.locator(`${turnOf(unread)} [data-agent-name][data-inbox-open-naming]`),
    "cannot decide: the unread reply's byline never stood unsettled, holding the open"
  ).toHaveCount(1);
  await expect(pane.locator(words)).toBeAttached();
  await expect(pane.locator(image), "cannot decide: the root drew no picture").toBeAttached();
  await expect
    .poll(() => bytes.seen(), {
      message: "cannot decide: the page never asked for the picture's bytes",
    })
    .toBeGreaterThan(0);
  const loading = await pictureStanding(page, image);
  expect(
    loading.complete,
    "cannot decide: the picture loaded before its bytes were let through"
  ).toBe(false);
  expect(
    loading.inView,
    "cannot decide: the picture did not stand in the column's view, where the opening hold leaves the turn to Chromium's own scroll anchoring"
  ).toBe(true);
  expect(
    loading.timedAboveInView,
    "cannot decide: nothing before the picture stood in the column's view, so Chromium's own scroll anchoring could keep the turn below it"
  ).toBe(true);
  const { first, stop } = await watchOpeningLine(page, turnOf(unread), words, image);
  expect(
    first.turn,
    "cannot decide: the column scrolled the turn the thread opened at to its top"
  ).toBeGreaterThan(0);
  bytes.release();
  await expect(pane.locator(image), "cannot decide: the picture never loaded").toHaveJSProperty(
    "complete",
    true
  );
  const frames = await stop();
  const loaded = await pictureStanding(page, image);
  expect(loaded.height, "cannot decide: the picture's load did not grow it").toBeGreaterThan(
    loading.height + LINE_TOLERANCE_PX
  );
  expectPlaceKept(frames, "the open under the picture in view");
  expect(
    frames
      .filter((frame) => !(Math.abs(frame.reply - first.reply) <= LINE_TOLERANCE_PX))
      .map(({ at, reply }) => ({ at, reply })),
    `frames in which the read reply stood off its line, ${first.reply} px under the column's top`
  ).toEqual([]);
  const drawnAt = await page.evaluate(() => performance.now());
  registry.release();
  const opened = await awaitMark(page, from, target);
  expect(
    opened.mark?.decision?.moment ?? Number.NEGATIVE_INFINITY,
    "cannot decide: the open was marked before the picture drew"
  ).toBeGreaterThan(drawnAt);
  expectNoCredit(opened, "the open under the picture in view");
});

async function watchReadMarks(page: Page, root: string): Promise<() => Promise<number[]>> {
  await page.addInitScript((path) => {
    const sent: number[] = [];
    Reflect.set(window, "__readMarks", sent);
    const send = window.fetch;
    const marked = (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : undefined;
      const method = (init?.method ?? request?.method ?? "GET").toUpperCase();
      const url = new URL(request?.url ?? String(input), location.href);
      if (method === "PUT" && url.pathname === path) sent.push(performance.now());
      return send(input, init);
    };
    window.fetch = marked as typeof window.fetch;
  }, `/api/v1/me/threads/${root}/read`);
  return () => page.evaluate(() => [...(Reflect.get(window, "__readMarks") as number[])]);
}

const DWELL_LEAD_MS = (2 * 1000) / 60;

// SLOW(>=2s): a thread whose read long reply stays raw while the parse worker's chunk is held, above its unread newest reply, through that reply's read dwell.
test("a newest reply under a body still parsing is marked read only once it was painted in view, and no sooner than one dwell after that paint", async ({
  page,
}) => {
  const issue = await seedIssue();
  expect(
    LONG_REPLY.length,
    "cannot decide: the long reply is short enough to be parsed on the page's own thread"
  ).toBeGreaterThan(markdownWorkerThreshold);
  const thread = await seedThread(issue, "The root above a long reply.", [
    { body: LONG_REPLY },
    { body: "The newest reply, unread, under the long one still parsing." },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  const [formatted, newest] = thread.replies;
  await sql(
    `update user_threads set read_through = (select created_at from comments where id = ${sqlLiteral(formatted)}::uuid) where login = 'alice' and thread_id = ${sqlLiteral(thread.root)}::uuid`
  );
  await awaitListed([thread.root, other.root]);
  await readyPage(page);
  const readMarks = await watchReadMarks(page, thread.root);
  await withoutStoredTree(page, formatted);
  const worker = await holdParseWorker(page);
  await openInbox(page);
  const target = threadTarget(thread.root);
  await leaveRow(page, target.row);
  await selectRow(page, target.row);
  const pane = inboxPane(page);
  const body = `${turnOf(formatted)} [data-inbox-open-body]`;
  const words = `${turnOf(newest)} [data-inbox-open-body] p`;
  await expect(
    pane.locator(`${body}[data-markdown-pending]`),
    "cannot decide: the long reply never stood as its raw text, waiting for its parse"
  ).toHaveCount(1);
  await expect
    .poll(readMarks, { message: "the newest reply's read mark", timeout: 15_000 })
    .not.toEqual([]);
  const [markedAt = Number.NaN] = await readMarks();
  await expect(
    pane.locator(`${body}[data-markdown-pending]`),
    "cannot decide: the long reply formatted before the read mark, so no body above the newest reply stood pending"
  ).toHaveCount(1);
  expect(
    worker.seen(),
    "cannot decide: the page never asked for the parse worker's chunk"
  ).toBeGreaterThan(0);
  const painted = await page.evaluate((selector) => {
    const state = window.__completion;
    if (state === undefined) throw new Error("the completion record is not on this page");
    state.flush();
    const numbers = new Set([...document.querySelectorAll(selector)].map(state.idOf));
    return state.entries
      .filter(
        ({ element, rect }) =>
          element !== null &&
          numbers.has(element) &&
          rect !== null &&
          rect.width > 0 &&
          rect.height > 0
      )
      .map(({ renderTime }) => renderTime);
  }, words);
  const seen = painted.filter((at) => at < markedAt);
  expect(
    seen,
    `the newest reply's paints in view before its read mark, sent at ${markedAt}: a reply hidden while a body above it parses is marked read unseen`
  ).not.toEqual([]);
  expect(
    markedAt - Math.min(...seen),
    "how long after the newest reply was first painted in view its read mark went, against the dwell"
  ).toBeGreaterThanOrEqual(DWELL_MS - DWELL_LEAD_MS);
});

interface ShownFrame {
  readonly at: number;
  readonly unsettled: number;
  readonly parts: Readonly<Record<string, string | null>>;
}

interface ShownWatch {
  readonly frames: readonly ShownFrame[];
  readonly hides: readonly { readonly at: number; readonly element: string }[];
}

async function watchShown(
  page: Page,
  thread: string,
  parts: Readonly<Record<string, string>>
): Promise<() => Promise<ShownWatch>> {
  await page.evaluate(
    ({ parts, thread }) => {
      const column = document.querySelector("[data-inbox-pane-scroller]");
      if (column === null || document.querySelector(thread) === null) {
        throw new Error(`${thread} is not drawn in the column`);
      }
      const unsettled = "[data-markdown-pending], [data-mermaid-pending]";
      const named = Object.entries(parts);
      const visibility = (selector: string) => {
        const element = document.querySelector(selector);
        return element === null ? null : getComputedStyle(element).visibility;
      };
      const frames: ShownFrame[] = [];
      const hides: { at: number; element: string }[] = [];
      let stopped = false;
      const sample = () => {
        frames.push({
          at: performance.now(),
          parts: Object.fromEntries(named.map(([name, selector]) => [name, visibility(selector)])),
          unsettled: document.querySelector(thread)?.querySelectorAll(unsettled).length ?? 0,
        });
        if (!stopped) requestAnimationFrame(sample);
      };
      const changes = new MutationObserver((records) => {
        for (const { target } of records) {
          if (
            target instanceof HTMLElement &&
            target.style.visibility === "hidden" &&
            target.closest(thread) !== null
          ) {
            hides.push({
              at: performance.now(),
              element: `${target.localName} ${(target.textContent ?? "").trim().slice(0, 60)}`,
            });
          }
        }
      });
      changes.observe(column, { attributeFilter: ["style"], attributes: true, subtree: true });
      Reflect.set(window, "__stopShownWatch", (): ShownWatch => {
        stopped = true;
        changes.disconnect();
        return { frames, hides };
      });
      sample();
    },
    { parts, thread }
  );
  return () => page.evaluate(() => (Reflect.get(window, "__stopShownWatch") as () => ShownWatch)());
}

// SLOW(>=2s): a thread whose diagrams' drawings are held past its opening, one of them in a reply that an edit gives a diagram after the opening ended.
test("a reply under a diagram still drawing, and the words after each diagram, show in every frame from the thread's opening, through a live edit that gives another reply a diagram, until both diagrams draw", async ({
  page,
}) => {
  const issue = await seedIssue();
  const diagram = (name: string) =>
    ["```mermaid", "graph TD", `  ${name}1[${name} starts] --> ${name}2[${name} ends]`, "```"].join(
      "\n"
    );
  const thread = await seedThread(issue, "The root above two diagrams.", [
    { body: `Words before diagram A.\n\n${diagram("A")}\n\nWords after diagram A.`, by: "other" },
    { body: "Bob's reply, which an edit gives a diagram.", by: "bob" },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await readAll(thread.root);
  await awaitListed([thread.root, other.root]);
  await readyPage(page);
  await holdMermaidWorkers(page);
  const registry = await holdRegistry(page, OTHER_SESSION.session_id);
  await openInbox(page);
  const [first, edited] = thread.replies;
  const target = threadTarget(thread.root);
  await leaveRow(page, target.row);
  await selectRow(page, target.row);
  const pane = inboxPane(page);
  const scope = `[data-testid="inbox-pane"] ${target.scope}`;
  await expect(
    pane.locator(turnOf(first)),
    "cannot decide: the thread did not draw diagram A's reply, as it folds a read reply older than its two newest"
  ).toBeAttached();
  const pendingA = pane.locator(`${turnOf(first)} pre[data-mermaid-pending]`);
  await expect(pendingA, "cannot decide: diagram A never stood pending").toHaveCount(1);
  await expect(
    pane.locator(`${turnOf(first)} [data-agent-name][data-inbox-open-naming]`),
    "cannot decide: diagram A's byline never stood unsettled, holding the open"
  ).toHaveCount(1);
  const stop = await watchShown(page, scope, {
    afterA: `${turnOf(first)} [data-inbox-open-body] p:last-of-type`,
    afterB: `${turnOf(edited)} [data-inbox-open-body] p:last-of-type`,
    underA: `${turnOf(edited)} [data-inbox-open-body] p`,
  });
  registry.release();
  await expect(pane.locator(`${turnOf(first)} [data-inbox-open-naming]`)).toHaveCount(0);
  await expect(
    pendingA,
    "cannot decide: diagram A drew before its worker was let through"
  ).toHaveCount(1);
  await editComment(
    edited,
    { body: `Words before diagram B.\n\n${diagram("B")}\n\nWords after diagram B.` },
    { login: "bob" }
  );
  await expect(
    pane.locator(`${turnOf(edited)} pre[data-mermaid-pending]`),
    "cannot decide: the edit's diagram B never stood pending"
  ).toHaveCount(1);
  await page.evaluate(() => window.__releaseMermaid?.());
  await expect(
    pane.locator(`${turnOf(first)} .dispatch-mermaid svg`),
    "cannot decide: diagram A never drew"
  ).toHaveCount(1);
  await expect(
    pane.locator(`${turnOf(edited)} .dispatch-mermaid svg`),
    "cannot decide: diagram B never drew"
  ).toHaveCount(1);
  await nextFrames(page);
  const seen = await stop();
  expect(
    seen.frames.filter((frame) => frame.unsettled > 0).length,
    "cannot decide: no frame read a diagram still to draw"
  ).toBeGreaterThan(0);
  expect(seen.hides, "writes that hid an element of the thread").toEqual([]);
  expect(
    seen.frames.filter((frame) =>
      Object.values(frame.parts).some((part) => part !== null && part !== "visible")
    ),
    "frames in which a reply, or the words after a diagram, were not shown"
  ).toEqual([]);
});

// SLOW(>=2s): a thread whose root is deleted, opened once.
test("a deleted root ends at its deletion line", async ({ page }) => {
  const issue = await seedIssue();
  const thread = await seedThread(issue, "A root that is deleted.", [
    { body: "The reply under a deleted root." },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await awaitListed([thread.root, other.root]);
  await sql(
    `update comments set deleted_at = now(), deleted_by = author, body = '' where id = ${sqlLiteral(thread.root)}::uuid`
  );
  await readyPage(page);
  await openInbox(page);
  const opened = await openRow(
    page,
    threadTarget(thread.root, { kinds: { deletion: `${turnOf(thread.root)} [data-post-deleted]` } })
  );
  const judged = expectElementEnd(opened, "the deleted root");
  expectEndedOn(judged, "deletion", "the deleted root");
});

// SLOW(>=2s): a thread whose reply's display tree the schema refuses, opened once.
test("a body shown as plain text by the fallback ends on its fallback element's entry", async ({
  page,
}) => {
  const issue = await seedIssue();
  const thread = await seedThread(issue, "A root drawn as Markdown.", [
    { body: "Literal **words** of the fallback." },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await awaitListed([thread.root, other.root]);
  const reply = thread.replies[0];
  await readyPage(page);
  await page.route(
    (url) => url.pathname.startsWith("/api/"),
    async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      const response = await route.fetch();
      if (!(response.headers()["content-type"] ?? "").includes("json")) {
        return route.fulfill({ response });
      }
      const refuse = (value: unknown): unknown => {
        if (Array.isArray(value)) return value.map(refuse);
        if (value === null || typeof value !== "object") return value;
        const object = Object.fromEntries(
          Object.entries(value).map(([key, inner]) => [key, refuse(inner)])
        );
        return object.id === reply && "body_tree" in object
          ? { ...object, body_tree: { type: "unknown_node" } }
          : object;
      };
      return route.fulfill({ json: refuse(await response.json()), response });
    }
  );
  try {
    await openInbox(page);
    const opened = await openRow(
      page,
      threadTarget(thread.root, { kinds: { fallback: `${turnOf(reply)} [data-markdown-source]` } })
    );
    const judged = expectElementEnd(opened, "the literal reply");
    expectEndedOn(judged, "fallback", "the literal reply");
    expect(
      shownOf(judged, "fallback").map(({ element }) => element.words),
      "the fallback's words"
    ).toEqual(["Literal **words** of the fallback."]);
  } finally {
    await page.unrouteAll({ behavior: "ignoreErrors" });
  }
});

// SLOW(>=2s): an open ask pressed on a cold page, its Markdown engine held past its options' first draw.
test("an option row whose text completes after its first paint ends on its rebuilt text box's entry", async ({
  page,
}) => {
  const issue = await seedIssue();
  const ask = await createAsk(
    issue,
    {
      options: [{ label: "Ship the **first** reading" }, { label: "Hold the *second* reading" }],
      question: "Which reading ships this week?",
    },
    asSession(OTHER_SESSION)
  );
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await awaitListed([other.root]);
  await readyPage(page);
  const engine = await holdMarkdownEngine(page);
  await openInbox(page);
  const option = "label > [data-inbox-open-text]";
  const target = askTarget(ask.id, { kinds: { option } });
  await leaveRow(page, target.row);
  const from = await aim(page, target);
  await selectRow(page, target.row);
  const firstBoxes = await page.waitForFunction(
    ({ option, scope }) => {
      const boxes = [...document.querySelectorAll(`${scope} ${option}`)];
      const state = window.__completion;
      if (state === undefined || boxes.length < 2) return null;
      return boxes.map((box) => ({
        element: state.idOf(box),
        unformatted:
          box.querySelector("[data-markdown-pending]") !== null ||
          (box.textContent ?? "").trim() === "",
      }));
    },
    { option, scope: target.scope },
    { timeout: 30_000 }
  );
  const first = (await firstBoxes.jsonValue()) as { element: number; unformatted: boolean }[];
  expect(
    engine.seen(),
    "cannot decide: the page never asked for the engine's serializer chunk"
  ).toBeGreaterThan(0);
  expect(
    first.map(({ unformatted }) => unformatted),
    "cannot decide: an option's text was already formatted when its box was first drawn"
  ).toEqual(first.map(() => true));
  engine.release();
  const opened = await awaitMark(page, from, target);
  const judged = expectElementEnd(opened, "the ask whose options formatted late");
  expectEndedOn(judged, "option", "the ask whose options formatted late");
  const rebuilt = shownOf(judged, "option").map(({ element }) => element.element);
  expect(rebuilt.length, "the option rows' text boxes in view at the mark").toBeGreaterThanOrEqual(
    2
  );
  expect(
    rebuilt.filter((element) => first.some((box) => box.element === element)),
    "option text boxes in view at the mark that are the boxes first painted"
  ).toEqual([]);
});

// SLOW(>=2s): two threads, the second's reply citing the first, opened on a page whose Markdown engine is held.
test("a paragraph that mixes words and a Dispatch reference with a cached name, first opened cold on the async parse, ends on an entry whose paint shows the name", async ({
  page,
}) => {
  const issue = await seedIssue();
  const cited = await seedThread(issue, "The cited thread's root.", [{ body: "Its reply." }]);
  const citing = await seedThread(issue, "The citing thread's root.", [
    { body: `Words before dispatch://${issue}/comment/${cited.root} and words after.` },
  ]);
  await awaitListed([cited.root, citing.root]);
  await readyPage(page);
  const engine = await holdMarkdownEngine(page);
  const citedRead = page.waitForResponse(
    (response) => new URL(response.url()).pathname === `/api/v1/comments/${cited.root}`
  );
  await openInbox(page);
  await leaveRow(page, threadTarget(cited.root).row);
  await selectRow(page, threadTarget(cited.root).row);
  await (await citedRead).finished();
  const paragraph = `${turnOf(citing.replies[0])} [data-inbox-open-body] p:has(a)`;
  const target = threadTarget(citing.root, { firstWords: paragraph, kinds: { paragraph } });
  const from = await aim(page, target);
  await selectRow(page, target.row);
  await expect(inboxPane(page).locator(target.scope)).toBeAttached();
  expect(
    engine.seen(),
    "cannot decide: the page never asked for the engine's serializer chunk"
  ).toBeGreaterThan(0);
  engine.release();
  const opened = await awaitMark(page, from, target);
  const judged = expectElementEnd(opened, "the cold paragraph");
  expectEndedOn(judged, "paragraph", "the cold paragraph");
  expectNameAtFirstPaint(opened, "the cold paragraph");
});

// SLOW(>=2s): two threads, the second's root a table of three rows of four hundred cells and a paragraph citing the first.
test("a paragraph that mixes words and a Dispatch reference with a cached name, as the last slice of a long body, ends on an entry whose paint shows the name", async ({
  page,
}) => {
  const issue = await seedIssue();
  const cited = await seedThread(issue, "The cited thread's root.", [{ body: "Its reply." }]);
  const citing = await seedThread(
    issue,
    [
      wideTable(3, 400),
      `Words before dispatch://${issue}/comment/${cited.root} and words after.`,
    ].join("\n\n"),
    [{ body: "The citing thread's reply." }]
  );
  await awaitListed([cited.root, citing.root]);
  await readyPage(page);
  await openInbox(page);
  expectElementEnd(await openRow(page, threadTarget(cited.root)), "the cited thread");
  const paragraph = `${turnOf(citing.root)} [data-inbox-open-body] p:has(a)`;
  const opened = await openRow(
    page,
    threadTarget(citing.root, {
      firstWords: paragraph,
      kinds: { paragraph, root: `${turnOf(citing.root)} [data-inbox-open-body] :is(table, p)` },
      slices: `${turnOf(citing.root)} table`,
    })
  );
  const judged = expectElementEnd(opened, "the last slice's paragraph");
  expect(
    opened.insertionMoments,
    "cannot decide: the citing body went into the page at one moment, so it was not drawn in slices"
  ).toBeGreaterThan(1);
  const [cites] = shownOf(judged, "paragraph");
  expect(
    cites,
    `cannot decide: ${paragraph} citing the thread is not in view at the mark`
  ).toBeDefined();
  expect(cites.element.inserted, "the paragraph went in with the body's last slice").toBe(
    Math.max(
      ...judged.shown
        .filter((element) => element.kinds.includes("root"))
        .map((element) => element.inserted ?? Number.NEGATIVE_INFINITY)
    )
  );
  expectEndedOn(judged, "paragraph", "the last slice's paragraph");
  expectWholeHolders(
    judged,
    "root",
    [...tableRows(3, 400).flat(), `Words before ${issue} · comment by alice and words after.`],
    "the last slice's paragraph"
  );
  expectNameAtFirstPaint(opened, "the last slice's paragraph");
});

function codeOverflows(page: Page, turn: string): Promise<boolean | null> {
  return page.evaluate((turn) => {
    const code = document.querySelector(`${turn} pre`);
    return code === null ? null : code.scrollWidth > code.clientWidth + 1;
  }, turn);
}

function expectCellsNotCounted(evidence: OpenEvidence, what: string): void {
  const outside = evidence.mark?.decision?.sidewaysOut ?? [];
  expect(
    outside.length,
    `cannot decide: ${what}: no cell stands outside its table's scroller`
  ).toBeGreaterThan(0);
  const shown = evidence.mark?.decision?.shown.map((element) => element.element) ?? [];
  expect(
    outside.filter((cell) => shown.includes(cell)),
    `${what}: cells outside the scroller taken as in view`
  ).toEqual([]);
  expect(
    evidence.entries.filter(
      (entry) =>
        entry.element !== null &&
        outside.includes(entry.element) &&
        entry.rect !== null &&
        entry.rect.width > 0 &&
        entry.rect.height > 0
    ),
    `${what}: entries painted in view of cells never scrolled into view`
  ).toEqual([]);
}

// SLOW(>=2s): an anchored thread whose root holds a wide table and a long code line, opened once.
test("table cells outside their table's sideways scroller at scroll 0, and their paragraphs, are not in view and not counted, and a code block, which wraps once its thread is placed in the document, is read by its own box: in view and counted", async ({
  page,
}) => {
  const quote = "the first anchor stands here";
  const issue = await seedIssue(specWith([quote]));
  const longLine = `const route = "${"wide/".repeat(80)}"; // the line runs past the column`;
  const a = await seedThread(
    issue,
    [
      "Thread A holds a wide table and a wide code block.",
      wideTable(3, 30, "column"),
      ["```ts", longLine, "```"].join("\n"),
    ].join("\n\n"),
    [{ body: "Thread A's reply." }],
    quote
  );
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await readAll(a.root);
  await awaitListed([a.root, other.root]);
  await readyPage(page);
  await openInbox(page);
  const opened = await openRow(
    page,
    threadTarget(a.root, { kinds: { code: `${turnOf(a.root)} pre` } })
  );
  const judged = expectElementEnd(opened, "the open of A");
  expectCellsNotCounted(opened, "cells right of the scroller at scroll 0");
  const placed = `[data-dispatch-thread-anchor] ${turnOf(a.root)}`;
  await expect(inboxPane(page).locator(placed)).toBeVisible();
  expect(
    await codeOverflows(page, placed),
    "the code block wraps its long line once the thread is placed in its document"
  ).toBe(false);
  expectCounted(judged, "code", "the open of A");
  expectWholeHolders(judged, "code", [longLine], "the open of A");
});

// SLOW(>=2s): a thread with no document whose reply, by a session the registry names late, holds a long code line scrolled sideways while the open waits.
test("a code block in a thread with no document, scrolled sideways while the open waits, is judged by its own box: in view and counted while any of it is in view, on an entry of its own, and the open ends on an element entry", async ({
  page,
}) => {
  const issue = await seedIssue();
  const longLine = `const route = "${"wide/".repeat(80)}"; // the line runs past the column`;
  const thread = await seedThread(issue, "A thread with no document.", [
    {
      body: ["The reviewer's reply holds a long code line.", "", "```ts", longLine, "```"].join(
        "\n"
      ),
      by: "other",
    },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await readAll(thread.root);
  await awaitListed([thread.root, other.root]);
  await readyPage(page);
  const registry = await holdRegistry(page, OTHER_SESSION.session_id);
  await openInbox(page);
  const reply = turnOf(thread.replies[0]);
  const target = threadTarget(thread.root, { kinds: { code: `${reply} pre` } });
  await leaveRow(page, target.row);
  const from = await aim(page, target);
  await selectRow(page, target.row);
  const pane = inboxPane(page);
  await expect(
    pane.locator(`${reply} [data-agent-name][data-inbox-open-naming]`),
    "cannot decide: the byline never stood unsettled"
  ).toHaveCount(1);
  await paintedAfterInsertion(page, `${reply} pre`);
  const scrolled = await pane.locator(`${reply} pre`).evaluate((pre) => {
    pre.scrollLeft = Math.floor((pre.scrollWidth - pre.clientWidth) / 2);
    return { at: performance.now(), offset: pre.scrollLeft };
  });
  expect(scrolled.offset, "cannot decide: the code block does not scroll sideways").toBeGreaterThan(
    0
  );
  registry.release();
  const opened = await awaitMark(page, from, target);
  expect(
    scrolled.at,
    "cannot decide: the open was marked before the code block was scrolled sideways"
  ).toBeLessThan(opened.mark?.decision?.moment ?? Number.NEGATIVE_INFINITY);
  const judged = expectElementEnd(opened, "the open with its code block scrolled sideways");
  expectCounted(judged, "code", "the open with its code block scrolled sideways");
  expect(
    shownOf(judged, "code")
      .filter(({ element }) => element.tag === "pre")
      .map(({ end }) => !Number.isNaN(end)),
    "the pre itself in view at the mark, with a valid entry of its own"
  ).toEqual([true]);
});

interface ReplyFrame {
  readonly at: number;
  readonly kept: boolean;
  readonly empty: boolean;
  readonly table: { readonly scrollLeft: number; readonly reach: number } | null;
}

function replyBody(reply: string): string {
  return `[data-inbox-ask-reply="${reply}"] .dispatch-markdown`;
}

function optionInputs(ask: string): string {
  return `:is([data-inbox-decision-footer="${ask}"], [data-ask-card="${ask}"]) :is(input[type="radio"], input[type="checkbox"])`;
}

async function watchDecisionReply(
  page: Page,
  ask: string,
  reply: string
): Promise<() => Promise<ReplyFrame[]>> {
  await page.evaluate(
    ({ body, card, inputs }) => {
      const kept = document.querySelector(body);
      const options = [...document.querySelectorAll(inputs)];
      Reflect.set(window, "__decisionKept", {
        body: kept,
        card: document.querySelector(card),
        holders: kept === null ? [] : [...kept.querySelectorAll("[elementtiming]")],
        inputs: options,
        rows: options.map((input) => input.closest("label")),
      });
      const frames: ReplyFrame[] = [];
      let stopped = false;
      Reflect.set(window, "__replyFrames", frames);
      Reflect.set(window, "__stopReplyFrames", () => {
        stopped = true;
      });
      const read = () => {
        const now = document.querySelector(body);
        const table = now?.querySelector("table") ?? null;
        frames.push({
          at: performance.now(),
          empty: now === null || now.childElementCount === 0,
          kept: now !== null && now === kept,
          table:
            table === null
              ? null
              : { reach: table.scrollWidth - table.clientWidth, scrollLeft: table.scrollLeft },
        });
        if (!stopped) requestAnimationFrame(read);
      };
      read();
    },
    {
      body: replyBody(reply),
      card: `[data-inbox-decision="${ask}"], [data-ask-card="${ask}"]`,
      inputs: optionInputs(ask),
    }
  );
  return () =>
    page.evaluate(() => {
      (Reflect.get(window, "__stopReplyFrames") as () => void)();
      return Reflect.get(window, "__replyFrames") as ReplyFrame[];
    });
}

function keptAfterReopen(page: Page, ask: string, reply: string) {
  return page.evaluate(
    ({ body, inputs }) => {
      const held = Reflect.get(window, "__decisionKept") as {
        body: Element | null;
        card: Element | null;
        holders: Element[];
        inputs: Element[];
        rows: (Element | null)[];
      };
      const now = document.querySelector(body);
      const options = [...document.querySelectorAll(inputs)];
      return {
        body: now !== null && now === held.body,
        card: held.card?.isConnected === true,
        holders:
          now === null
            ? []
            : [...now.querySelectorAll("[elementtiming]")].map((holder) => ({
                identifier: holder.getAttribute("elementtiming") ?? "",
                kept: held.holders.includes(holder),
              })),
        inputs:
          options.length === held.inputs.length &&
          options.every((input, at) => input === held.inputs[at]),
        rows: held.rows.every((row) => row?.isConnected === true),
      };
    },
    { body: replyBody(reply), inputs: optionInputs(ask) }
  );
}

async function reopenDecisionTable(
  page: Page,
  table: string,
  fewestNodes: number
): Promise<Judgement> {
  const issue = await seedIssue();
  await createIssueArtifact(issue, {
    content: [
      "# Completion decisions",
      "",
      filler(3, "Decisions"),
      "",
      ...decisionBlock("completion-first", "Which reading ships first?", [
        "The list",
        "The thread",
      ]),
      ...decisionBlock("completion-second", "Which reading ships second?", [
        "The short",
        "The long",
      ]),
    ].join("\n"),
    name: "completion-decisions.md",
  });
  const [first, second] = await decisionAsks(["completion-first", "completion-second"]);
  const reply = (
    await createComment(
      issue,
      { ask_id: first, body: `The table for the first decision:\n\n${table}` },
      asSession(OTHER_SESSION)
    )
  ).id;
  await readyPage(page);
  await openInbox(page);
  const shown = `[data-inbox-ask-reply="${reply}"] table`;
  const a = askTarget(first, { kinds: { table: shown } });
  const opened = await openRow(page, a);
  expectElementEnd(opened, "the first open of decision A");
  const drawn = inboxPane(page).locator(shown);
  await drawn.scrollIntoViewIfNeeded();
  const reach = await settledValue("the reply's table's sideways reach", () =>
    drawn.evaluate((element) => element.scrollWidth - element.clientWidth)
  );
  expect(reach, "cannot decide: the reply's table does not scroll sideways").toBeGreaterThan(1);
  const scrolled = await drawn.evaluate(
    (element, to) => {
      element.scrollLeft = to;
      const walker = document.createTreeWalker(element, NodeFilter.SHOW_ALL);
      let nodes = 0;
      while (walker.nextNode() !== null) nodes += 1;
      return { nodes, offset: element.scrollLeft };
    },
    Math.min(200, Math.floor(reach / 2))
  );
  expect(scrolled.offset, "cannot decide: the table took no sideways offset").toBeGreaterThan(0);
  expect(
    scrolled.nodes,
    `cannot decide: the table holds no more than ${fewestNodes} nodes`
  ).toBeGreaterThan(fewestNodes);
  const replyFrames = await watchDecisionReply(page, first, reply);
  await openRow(page, askTarget(second));
  const reopened = await openRow(page, a);
  const frames = await replyFrames();
  const judged = expectElementEnd(reopened, "the reopen of decision A");
  expect(
    generationOf(reopened.mark?.decision),
    "the reopen's identifiers are a newer selection's than the first open's"
  ).toBeGreaterThan(generationOf(opened.mark?.decision));
  const after = await keptAfterReopen(page, first, reply);
  expect(
    after.body,
    "a fresh draw: the reply's body element after the reopen is not the one the reader had before B"
  ).toBe(true);
  const press = judged.press ?? Number.NaN;
  expect(
    frames.filter((frame) => frame.at >= press && (frame.empty || !frame.kept)),
    "a fresh draw: frames of the reopen in which the reply's body was gone, another element or empty"
  ).toEqual([]);
  expect(
    { card: after.card, inputs: after.inputs, rows: after.rows },
    "the card, its option inputs and its option rows after the reopen"
  ).toEqual({ card: true, inputs: true, rows: true });
  expect(
    after.holders.length,
    "cannot decide: the reply's body holds no text holder after the reopen"
  ).toBeGreaterThan(0);
  const prefix = reopened.mark?.decision?.prefix ?? null;
  expect(
    after.holders.filter(
      (holder) => holder.kept || prefix === null || !holder.identifier.startsWith(prefix)
    ),
    `the reply's text holders after the reopen that are the reader's old elements or carry no identifier of the new selection (${prefix})`
  ).toEqual([]);
  const able = frames.filter(
    (frame) => frame.at >= press && frame.table !== null && frame.table.reach >= scrolled.offset
  );
  expect(
    able.length,
    "cannot decide: no frame of the reopen drew the table able to scroll that far"
  ).toBeGreaterThan(0);
  expect(
    able.filter((frame) => Math.abs((frame.table?.scrollLeft ?? 0) - scrolled.offset) > 1),
    `frames of the reopen in which the table could scroll ${scrolled.offset} px and stood elsewhere`
  ).toEqual([]);
  expect(frames.at(-1)?.table?.scrollLeft, "the table's offset in the last frame").toBe(
    scrolled.offset
  );
  expectCellsNotCounted(reopened, "cells scrolled out of the scroller, kept across the reopen");
  expectTagsWrittenAtBuild(reopened, "the reopen of decision A");
  return judged;
}

// SLOW(>=2s): a document of two open decisions, A's ask carrying a reply with a wide table scrolled sideways, opened A, B, A.
test("a wide table in a reply on a decision's ask, scrolled sideways, keeps the reader's offset through the reselection's swap (A, then B, then A): in every frame of the reopen in which it can scroll that far, and in the last, and its cells scrolled out are not in view and not counted", async ({
  page,
}) => {
  await reopenDecisionTable(page, wideTable(3, 30, "column"), 0);
});

// SLOW(>=2s): a document of two open decisions, A's ask carrying a reply with a table of sixty rows of ten cells scrolled sideways, opened A, B, A.
test("a table of more than one batch of nodes in a reply on a decision's ask, scrolled sideways, goes through the reselection's swap on the painter's shell path, ends on an element entry with its cells in view counted and those scrolled out not, and keeps the reader's offset in every frame of the reopen in which it can scroll that far", async ({
  page,
}) => {
  const judged = await reopenDecisionTable(page, wideTable(60, 10), 500);
  expectCounted(judged, "table", "the reopen of decision A");
});

async function openDiagramTwice(
  page: Page,
  between: (turn: string) => Promise<void>
): Promise<{ first: OpenEvidence; reopened: OpenEvidence; target: OpenTarget }> {
  const quotes = ["the first anchor stands here", "the second anchor stands here"];
  const issue = await seedIssue(specWith(quotes));
  const a = await seedThread(issue, MERMAID, [{ body: "Thread A's reply." }], quotes[0]);
  const b = await seedThread(issue, "Thread B's root.", [{ body: "Thread B's reply." }], quotes[1]);
  await awaitListed([a.root, b.root]);
  await readyPage(page);
  await openInbox(page);
  const target = threadTarget(a.root, {
    kinds: { diagram: `${turnOf(a.root)} [data-inbox-open-body]` },
  });
  const first = await openRow(page, target);
  await expect(inboxPane(page).locator(`${turnOf(a.root)} .dispatch-mermaid svg`)).toHaveCount(1);
  await between(turnOf(a.root));
  await openRow(page, threadTarget(b.root));
  return { first, reopened: await openRow(page, target), target };
}

// SLOW(>=2s): two anchored threads in one spec, A's root only a Mermaid diagram, opened A, B, A.
test("a body holding only a Mermaid diagram ends on an entry from inside it, never an estimate", async ({
  page,
}) => {
  const { first, reopened } = await openDiagramTwice(page, async () => {});
  expectEndedOn(
    expectElementEnd(first, "the diagram's first open"),
    "diagram",
    "the diagram's first open"
  );
  expectEndedOn(
    expectElementEnd(reopened, "the diagram's reopen"),
    "diagram",
    "the diagram's reopen"
  );
});

// SLOW(>=2s): two anchored threads in one spec, A's root only a Mermaid diagram whose source the reader opens, opened A, B, A.
test("a body holding only a Mermaid diagram with its source shown open ends on an entry from inside it, never an estimate", async ({
  page,
}) => {
  const { reopened, target } = await openDiagramTwice(page, async (turn) => {
    await inboxPane(page).locator(`${turn} .dispatch-mermaid-source > summary`).click();
    await expect(inboxPane(page).locator(`${turn} .dispatch-mermaid-source`)).toHaveAttribute(
      "open",
      ""
    );
  });
  expectEndedOn(
    expectElementEnd(reopened, "the open source's reopen"),
    "diagram",
    "the open source's reopen"
  );
  await expect(
    inboxPane(page).locator(`${turnOf(target.threadId)} .dispatch-mermaid-source`),
    "the source stays open across the reopen"
  ).toHaveAttribute("open", "");
});

// SLOW(>=2s): a thread whose reply is a GitHub line link alone, its snippet drawn and then withdrawn.
test("a paragraph put back after its snippet is withdrawn gets a new entry", async ({ page }) => {
  const issue = await seedIssue();
  const link = await seedSnippet(10, 12);
  const thread = await seedThread(issue, "A thread with a snippet.", [{ body: link }]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await awaitListed([thread.root, other.root]);
  await readyPage(page);
  const socket = await tapLiveSocket(page);
  await openInbox(page);
  const opened = await openRow(page, threadTarget(thread.root));
  expectElementEnd(opened, "the open of the snippet's thread");
  const reply = inboxPane(page).locator(turnOf(thread.replies[0]));
  await expect(reply.locator("figure[data-github-snippet] pre code")).toHaveText(/\S/);
  socket.withdrawSnippets();
  const paragraph = `${turnOf(thread.replies[0])} p:has(a[href^="https://github.com/"])`;
  await expect(inboxPane(page).locator(paragraph)).toBeVisible();
  await expect(reply.locator("figure[data-github-snippet]")).toHaveCount(0);
  const putBack = await insertedAt(page, paragraph);
  const painted = await paintedAfterInsertion(page, paragraph);
  expect(painted, "the put-back paragraph's new entry against its insertion").toBeGreaterThan(
    putBack
  );
  await expect(inboxPane(page).locator(paragraph)).toHaveAttribute(
    "elementtiming",
    new RegExp(`^${opened.mark?.decision?.prefix ?? "no open prefix"}`)
  );
});

// SLOW(>=2s): a thread whose first reply's byline the registry names late, scrolled by the reader's wheel while that byline holds the open.
test("a scroll by the reader before completion gives a missing observation carrying that scroll, its time and its lower bound", async ({
  page,
}) => {
  const issue = await seedIssue();
  const thread = await seedThread(issue, filler(4, "The root"), [
    { body: "The reviewer's reply, whose byline the registry names late.", by: "other" },
    { body: filler(30, "The long reply") },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await readAll(thread.root);
  await awaitListed([thread.root, other.root]);
  await readyPage(page);
  const registry = await holdRegistry(page, OTHER_SESSION.session_id);
  await openInbox(page);
  const target = threadTarget(thread.root);
  await leaveRow(page, target.row);
  const from = await aim(page, target);
  await selectRow(page, target.row);
  const naming = inboxPane(page).locator(
    `${turnOf(thread.replies[0])} [data-agent-name][data-inbox-open-naming]`
  );
  await expect(naming, "cannot decide: the byline never stood unsettled").toHaveCount(1);
  await page.waitForFunction(
    (selector) => {
      const state = window.__completion;
      if (state === undefined) return false;
      state.flush();
      const paragraphs = [...document.querySelectorAll(selector)];
      return (
        paragraphs.length > 0 &&
        paragraphs.every((paragraph) => {
          const number = state.idOf(paragraph);
          const inserted = state.latestOf(paragraph) ?? Number.NEGATIVE_INFINITY;
          return state.entries.some(
            (entry) => entry.element === number && entry.renderTime > inserted
          );
        })
      );
    },
    `${turnOf(thread.replies[1])} [data-inbox-open-body] p`,
    { timeout: 15_000 }
  );
  const room = await naming.evaluate((byline) => {
    const column = document.querySelector("[data-inbox-pane-scroller]");
    if (column === null) throw new Error("the column is not drawn");
    return byline.getBoundingClientRect().top - column.getBoundingClientRect().top;
  });
  const delta = Math.floor(Math.min(200, room - 40));
  expect(delta, "cannot decide: the held byline stands too near the column's top").toBeGreaterThan(
    20
  );
  const scroller = paneScroller(page);
  await scroller.hover();
  await page.mouse.wheel(0, delta);
  await expect.poll(() => scroller.evaluate((element) => element.scrollTop)).toBeGreaterThan(0);
  expect(
    await naming.evaluate((byline) => window.__completion?.inView(byline) ?? false),
    "cannot decide: the held byline left the view with the wheel"
  ).toBe(true);
  expect(
    registry.seen(),
    "cannot decide: the page read the byline's session elsewhere"
  ).toBeGreaterThan(0);
  registry.release();
  const opened = await awaitMark(page, from, target);
  const wheel = opened.inputs.find((input) => input.type === "wheel");
  expect(
    wheel?.at ?? Number.POSITIVE_INFINITY,
    "cannot decide: the open was marked before the reader's wheel"
  ).toBeLessThan(opened.mark?.decision?.moment ?? Number.NEGATIVE_INFINITY);
  expectReaderScroll(opened);
});

function expectReaderScroll(evidence: OpenEvidence): void {
  const judged = judge(evidence);
  expect(judged.renderSource, "the open's mark is a frame estimate").toBe("frame_bound");
  const missed = judged.missedPaint as InboxOpenMissedPaint | null;
  const wheel = evidence.inputs.find((input) => input.type === "wheel");
  const pressToMark = Number(evidence.mark?.context.press_to_mark_ms ?? Number.NaN);
  expect(wheel, "cannot decide: the reader's wheel never reached the page").toBeDefined();
  expect(missed?.reader_scroll, "the missed-paint record's reader scroll").toBeDefined();
  expect(missed?.lower_bound, "the missed-paint record's lower bound").toBeDefined();
  const wheelAt = (wheel?.at ?? Number.NaN) - (judged.press ?? Number.NaN);
  expect(
    missed?.reader_scroll?.at_ms,
    "the reader's scroll is no earlier than the wheel"
  ).toBeGreaterThanOrEqual(wheelAt - 1);
  expect(
    missed?.reader_scroll?.at_ms,
    "the reader's scroll is before the mark"
  ).toBeLessThanOrEqual(pressToMark);
  expect(missed?.lower_bound?.ms, "the lower bound is within the open").toBeGreaterThan(0);
  expect(missed?.lower_bound?.ms, "the lower bound is no later than the mark").toBeLessThanOrEqual(
    pressToMark
  );
  expect(
    Object.values(INBOX_OPEN_INCOMPLETE),
    "the hold that released last is one the watcher keeps"
  ).toContain(missed?.lower_bound?.hold);
  expect(
    typeof missed?.lower_bound?.kept_view,
    "whether that hold kept the view from being shown"
  ).toBe("boolean");
  const reasons =
    judged.rule !== null && "missing" in judged.rule
      ? [...new Set(judged.rule.missing.map(({ reason }) => reason))]
      : [];
  expect(reasons, "why the elements in view at the mark have no valid entry").toEqual([
    "painted_out_of_view",
  ]);
}

function placeInColumn(page: Page, selector: string) {
  return page.evaluate((selector) => {
    const column = document.querySelector("[data-inbox-pane-scroller]");
    const element = document.querySelector(selector);
    if (column === null || element === null) {
      throw new Error(`${selector} is not drawn in the column`);
    }
    const top = column.getBoundingClientRect().top + column.clientTop;
    const box = element.getBoundingClientRect();
    return {
      bottom: box.bottom - top,
      height: column.clientHeight,
      room: column.scrollHeight - column.clientHeight - column.scrollTop,
      top: box.top - top,
    };
  }, selector);
}

function firstPaints(page: Page, selector: string) {
  return page.evaluate((selector) => {
    const state = window.__completion;
    if (state === undefined) throw new Error("the completion record is not on this page");
    state.flush();
    const firsts = [...document.querySelectorAll(selector)].map((element) => {
      const number = state.idOf(element);
      const inserted = state.latestOf(element) ?? Number.NEGATIVE_INFINITY;
      return state.entries.find((entry) => entry.element === number && entry.renderTime > inserted);
    });
    return {
      elements: firsts.length,
      outOfView: firsts.filter(
        (entry) =>
          entry !== undefined &&
          (entry.rect === null || entry.rect.width <= 0 || entry.rect.height <= 0)
      ).length,
      unpainted: firsts.filter((entry) => entry === undefined).length,
    };
  }, selector);
}

function namingInView(page: Page, scope: string): Promise<boolean> {
  return page.evaluate(
    (scope) =>
      [...document.querySelectorAll(`${scope} [data-inbox-open-naming]`)].some(
        (byline) => window.__completion?.inView(byline) === true
      ),
    scope
  );
}

// SLOW(>=2s): an open question with two replies under its answer form, opened while the registry holds its session's name, its menu opened, the column wheeled past the split button and the menu closed by Escape before the open completes.
test("Escape from a question's More actions menu, its split button wheeled out of the reading column while the open waits, lands the focus on the chevron wholly in view, by a scroll the open's mark never names as the reader's", async ({
  page,
}) => {
  const issue = await seedIssue();
  const ask = await createAsk(
    issue,
    {
      options: [{ label: "Ship the list" }, { label: "Hold the thread" }],
      question: "Which reading ships this week?",
    },
    asSession(OTHER_SESSION)
  );
  const older = await createComment(
    issue,
    { ask_id: ask.id, body: filler(20, "The older reply") },
    asSession(OTHER_SESSION)
  );
  const newer = await createComment(
    issue,
    { ask_id: ask.id, body: "The newer reply, which stands right under the answer form." },
    asSession(OTHER_SESSION)
  );
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await awaitListed([other.root]);
  await page.addInitScript(
    (key) => localStorage.setItem(key, "newest"),
    userPreferenceStorageKey("alice", "inbox.thread-order")
  );
  await readyPage(page);
  const registry = await holdRegistry(page, OTHER_SESSION.session_id);
  await openInbox(page);
  const target = askTarget(ask.id);
  const card = `[data-testid="inbox-pane"] [data-testid="ask-${ask.id}"]`;
  const split = `${card} [data-control="split-button"]`;
  const chevron = inboxPane(page).getByTestId(`ask-${ask.id}`).locator("[data-ask-menu-button]");
  const focusedItem = page.locator('[data-ask-menu] [role="menuitem"]:focus');
  await leaveRow(page, target.row);
  const from = await aim(page, target);
  await selectRow(page, target.row);
  await expect(chevron, "cannot decide: the question's card drew no split button").toBeVisible();
  await expect(
    page.locator(`${card} [data-inbox-open-naming]`).first(),
    "cannot decide: no byline of the session stood unsettled, holding the open"
  ).toBeAttached();
  await expect(
    page.locator(`${card} [data-inbox-ask-reply="${newer.id}"]`),
    "cannot decide: the question's card drew no thread"
  ).toBeAttached();
  await expect(
    page.locator(`${card} [data-inbox-ask-reply="${older.id}"]`),
    "cannot decide: the question's card folded its older reply away"
  ).toBeAttached();
  const drawn = await settledValue(
    "where the split button and the newer reply stand",
    async () => ({
      reply: await placeInColumn(page, `${card} [data-inbox-ask-reply="${newer.id}"]`),
      split: await placeInColumn(page, split),
    })
  );
  expect(
    drawn.split.top >= 0 && drawn.split.bottom <= drawn.split.height,
    `cannot decide: the split button is not wholly in the column's view as the open draws (${JSON.stringify(drawn.split)})`
  ).toBe(true);
  expect(
    drawn.reply.top,
    "cannot decide: the ask's thread does not stand under its answer form, so it is not newest first"
  ).toBeGreaterThan(drawn.split.bottom);
  const olderHolders = `${card} [data-inbox-ask-reply="${older.id}"] .dispatch-markdown [elementtiming]`;
  await expect
    .poll(() => firstPaints(page, olderHolders), {
      message: "cannot decide: the older reply's holders never all painted before the wheel",
      timeout: 15_000,
    })
    .toMatchObject({ unpainted: 0 });
  const painted = await firstPaints(page, olderHolders);
  expect(
    painted.outOfView,
    `cannot decide: no holder of the older reply was painted out of view (${JSON.stringify(painted)})`
  ).toBeGreaterThan(0);
  await chevron.click();
  await expect(
    focusedItem,
    "cannot decide: the menu never opened with the focus on one of its items"
  ).toHaveCount(1);
  const shown = await placeInColumn(page, split);
  const delta = Math.ceil(shown.bottom) + 24;
  expect(
    shown.room,
    `cannot decide: the column cannot scroll the split button ${delta} px up, out of its view`
  ).toBeGreaterThanOrEqual(delta);
  const wheelAt = await page.evaluate(() => {
    const column = document.querySelector("[data-inbox-pane-scroller]");
    if (column === null) throw new Error("the column is not drawn");
    const outer = column.getBoundingClientRect();
    const x = outer.left + column.clientLeft + column.clientWidth - 16;
    const y = outer.top + column.clientTop + column.clientHeight - 16;
    const under = document.elementFromPoint(x, y);
    return { inColumn: under !== null && column.contains(under), x, y };
  });
  expect(
    wheelAt.inColumn,
    `cannot decide: the column's corner at (${wheelAt.x}, ${wheelAt.y}) is covered, so a wheel there would not turn the column`
  ).toBe(true);
  await page.mouse.move(wheelAt.x, wheelAt.y);
  await page.mouse.wheel(0, delta);
  await settledValue("the column's scroll after the wheel", () =>
    paneScroller(page).evaluate((column) => column.scrollTop)
  );
  const away = await placeInColumn(page, split);
  expect(
    away.bottom,
    `cannot decide: the wheel left the split button in the column's view (${JSON.stringify(away)})`
  ).toBeLessThanOrEqual(0);
  await expect(
    focusedItem,
    "cannot decide: the menu closed, or the focus left it, as the wheel turned"
  ).toHaveCount(1);
  expect(
    await namingInView(page, card),
    "cannot decide: no unsettled byline stands in view after the wheel, so nothing holds the open"
  ).toBe(true);
  expect(
    await page.evaluate(
      ({ from, row }) => {
        const state = window.__completion;
        if (state === undefined) throw new Error("the completion record is not on this page");
        return state.aimedMark(state.marks, from, row) ?? null;
      },
      { from, row: target.row }
    ),
    "cannot decide: the open was marked before Escape"
  ).toBeNull();
  await page.keyboard.press("Escape");
  await expect(page.locator("[data-ask-menu]"), "Escape closes the menu").toHaveCount(0);
  await expect(chevron, "the chevron takes the focus back from the menu").toBeFocused();
  const back = await settledValue("where the chevron stands after Escape", () =>
    placeInColumn(page, `${card} [data-ask-menu-button]`)
  );
  expect(
    back.top,
    `the chevron's top against the column's view after Escape (${JSON.stringify(back)})`
  ).toBeGreaterThanOrEqual(-1);
  expect(
    back.bottom,
    `the chevron's bottom against the column's view after Escape (${JSON.stringify(back)})`
  ).toBeLessThanOrEqual(back.height + 1);
  registry.release();
  const opened = await awaitMark(page, from, target);
  const escaped = opened.inputs.filter((input) => input.type === "keydown").at(-1);
  const wheel = opened.inputs.find((input) => input.type === "wheel");
  expect(escaped, "cannot decide: Escape never reached the page").toBeDefined();
  expect(wheel, "cannot decide: the wheel never reached the page").toBeDefined();
  expect(
    opened.mark?.decision?.moment ?? Number.NEGATIVE_INFINITY,
    "cannot decide: the open was marked before Escape"
  ).toBeGreaterThan(escaped?.at ?? Number.POSITIVE_INFINITY);
  const judged = judge(opened);
  expect(
    judged.renderSource,
    "cannot decide: the open ended at an element's paint, so its mark holds no missed-paint record that could name the scroll that brought the chevron back"
  ).toBe("frame_bound");
  const missed = judged.missedPaint as InboxOpenMissedPaint | null;
  const press = judged.press ?? Number.NaN;
  const wheelMs = (wheel?.at ?? Number.NaN) - press;
  const escapeMs = (escaped?.at ?? Number.NaN) - press;
  expect(
    missed?.reader_scroll?.at_ms ?? Number.NaN,
    `the reader's scroll the mark names, against the wheel at ${wheelMs} ms from the press, which brought into view what stands there at the mark, painted out of view (${JSON.stringify(missed)})`
  ).toBeGreaterThanOrEqual(wheelMs - 1);
  expect(
    missed?.reader_scroll?.at_ms ?? Number.NaN,
    `the reader's scroll the mark names, against Escape at ${escapeMs} ms from the press: the scroll that brought the chevron back is the page's own (landWhole), which the mark must not name as the reader's`
  ).toBeLessThan(escapeMs);
  expect(
    missed?.ambiguous_scroll?.at_ms ?? Number.NEGATIVE_INFINITY,
    `a scroll the mark could not tell from the page's, against Escape at ${escapeMs} ms from the press`
  ).toBeLessThan(escapeMs);
});

const READINESS_HOLD_MS = 500;

const EARLY_DECISION = '[data-inbox-pane-early] section[aria-label="Decision"]';

// SLOW(>=2s): a decision whose readiness read is held 500 ms from its press, and whose document read is held until its mark.
test("a decision whose readiness read is held past the open's target is timed from the original press: its duration covers the hold, and it ends on paints made after the readiness read was let go", async ({
  page,
}) => {
  const issue = await seedIssue();
  const created = await createIssueArtifact(issue, {
    content: [
      "# Completion readiness",
      "",
      filler(2, "Readiness"),
      "",
      ...decisionBlock("completion-readiness", "Which reading ships first?", [
        "The list",
        "The thread",
      ]),
    ].join("\n"),
    name: "completion-readiness.md",
  });
  const [ask] = await decisionAsks(["completion-readiness"]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await awaitListed([other.root]);
  await readyPage(page);
  const readiness = await holdGets(page, isReadinessRead);
  const documentRead = await holdGets(
    page,
    (url) => url.pathname === `/api/v1/artifacts/${created.artifact.id}`
  );
  try {
    await openInbox(page, replyRowId(other.root));
    const target = askTarget(ask, { kinds: { early: EARLY_DECISION } });
    await leaveRow(page, target.row);
    const from = await aim(page, target);
    await selectRow(page, target.row);
    await expect
      .poll(() => readiness.seen(), { message: "cannot decide: the press sent no readiness read" })
      .toBeGreaterThan(0);
    const clicked = await page.evaluate(
      () =>
        window.__completion?.inputs.filter((input) => input.type === "click").at(-1)?.at ??
        Number.NaN
    );
    await page.waitForFunction((until) => performance.now() >= until, clicked + READINESS_HOLD_MS);
    const released = await page.evaluate(
      ({ from, row }) => {
        const state = window.__completion;
        if (state === undefined) throw new Error("the completion record is not on this page");
        return { at: performance.now(), mark: state.aimedMark(state.marks, from, row) ?? null };
      },
      { from, row: target.row }
    );
    readiness.release();
    const opened = await awaitMark(page, from, target);
    await expect(
      inboxPane(page).locator(EARLY_DECISION),
      "cannot decide: the open did not end on the decision's early form"
    ).toContainText("Which reading ships first?");
    expect(released.mark, "the mark of the open before its readiness read was let go").toBeNull();
    const judged = expectElementEnd(opened, "the decision opened with its readiness held");
    const press = expectTimedFromPress(opened, "the decision opened with its readiness held");
    expect(
      released.at - press,
      "cannot decide: the readiness read was let go less than the hold after the press"
    ).toBeGreaterThanOrEqual(READINESS_HOLD_MS);
    expect(
      judged.markEnd ?? Number.NaN,
      "the mark's end, its press and duration_ms, against the moment the readiness read was let go"
    ).toBeGreaterThan(released.at);
    expectCounted(judged, "early", "the decision opened with its readiness held");
    expect(
      judged.shown
        .filter((element) => !(endOf(judged.own[element.element]) > released.at))
        .map((element) => `${element.tag} ${element.words.slice(0, 60)}`),
      "elements counted at the mark with no valid entry painted after the readiness read was let go"
    ).toEqual([]);
  } finally {
    readiness.release();
    documentRead.release();
  }
});

async function seedOwnRead(): Promise<{
  next: SeededThread;
  other: SeededThread;
  thread: SeededThread;
}> {
  const issue = await seedIssue();
  const thread = await seedThread(issue, "A thread whose own read the row answers.", [
    { body: "The session's reply to the thread." },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  const next = await seedThread(issue, "The thread a later press opens.", [
    { body: "Its own reply." },
  ]);
  await awaitListed([thread.root, other.root, next.root]);
  return { next, other, thread };
}

function ownReadOf(root: string): (url: URL) => boolean {
  return (url) => url.pathname === `/api/v1/comments/${root}`;
}

// SLOW(>=2s): a thread whose own read the server refuses once with 503 and answers on the page's retry.
test("a thread whose own read is refused once and answered on the page's retry is marked at its paint, timed from the original press, with the retry the press's own second attempt", async ({
  page,
}) => {
  const { other, thread } = await seedOwnRead();
  await readyPage(page);
  const read = await watchGets(page, ownReadOf(thread.root), (attempt) =>
    attempt === 0 ? 503 : undefined
  );
  await openInbox(page, replyRowId(other.root));
  const opened = await openRow(
    page,
    threadTarget(thread.root, { kinds: { root: turnOf(thread.root) } })
  );
  expect(
    read.timed().slice(0, 2),
    "the refused attempt of the thread's own read and its retry, by whether each asked for a timing ID"
  ).toEqual([true, true]);
  const judged = expectElementEnd(opened, "the open whose read was retried");
  expectTimedFromPress(opened, "the open whose read was retried");
  expect(opened.mark?.context, "the request the mark names").toMatchObject({
    request_attempts: 2,
    request_route: DISPATCH_TIMING_GET_ROUTES.comment,
  });
  expectCounted(judged, "root", "the open whose read was retried");
});

// SLOW(>=2s): a thread whose own read the server refuses with 500 on every attempt; the row waits out the open's bound and its grace.
test("a thread whose own read is refused on every attempt gives no mark, measured or over its bound, once the page has given the read up", async ({
  page,
}) => {
  const { other, thread } = await seedOwnRead();
  await readyPage(page);
  const read = await watchGets(page, ownReadOf(thread.root), () => 500);
  await openInbox(page, replyRowId(other.root));
  const opened = await openRow(page, threadTarget(thread.root));
  await expect(inboxPane(page).getByText("Could not load this thread.")).toBeVisible();
  expect(
    read.timed().slice(0, 3),
    "the thread's own read and the page's two retries, by whether each asked for a timing ID"
  ).toEqual([true, true, true]);
  expect(opened.mark, "the open's mark, measured or over its bound").toBeNull();
});

// SLOW(>=2s): a thread whose own read is held while the page is hidden and shown again; the row waits out the open's bound and its grace, then presses another thread.
test("an open whose page is hidden while its thread's read is held gives no mark, though the read answers once the page is shown again, and the next press marks", async ({
  page,
}) => {
  const { next, other, thread } = await seedOwnRead();
  await readyPage(page);
  const read = await holdGets(page, ownReadOf(thread.root));
  try {
    await openInbox(page, replyRowId(other.root));
    const target = threadTarget(thread.root);
    await leaveRow(page, target.row);
    const from = await aim(page, target);
    await selectRow(page, target.row);
    await expect
      .poll(() => read.seen(), { message: "cannot decide: the press sent no read of its thread" })
      .toBeGreaterThan(0);
    await setPageHidden(page, true);
    await setPageHidden(page, false);
    read.release();
    await expect(inboxPane(page).locator(turnOf(thread.root))).toBeVisible();
    const hidden = await awaitMark(page, from, target);
    expect(hidden.mark, "the mark of the open whose page was hidden while it waited").toBeNull();
    const later = await openRow(
      page,
      threadTarget(next.root, { kinds: { root: turnOf(next.root) } })
    );
    expectElementEnd(later, "the next press, on a shown page");
    expectTimedFromPress(later, "the next press, on a shown page");
  } finally {
    read.release();
  }
});

// SLOW(>=2s): a thread whose own read is held past the open's 15 s bound.
test("an open whose thread's read is held past its bound ends over its bound, timed from the original press, naming that read as still out", async ({
  page,
}) => {
  const { other, thread } = await seedOwnRead();
  await readyPage(page);
  const read = await holdGets(page, ownReadOf(thread.root));
  try {
    await openInbox(page, replyRowId(other.root));
    const opened = await openRow(page, threadTarget(thread.root));
    expect(read.seen(), "cannot decide: the press sent no read of its thread").toBeGreaterThan(0);
    expect(opened.mark, "the open's mark").not.toBeNull();
    expect(opened.mark?.context, "the open's over-bound mark").toMatchObject({
      over_bound_ms: PRESS_LIMIT_MS,
      request_pending: true,
      request_route: DISPATCH_TIMING_GET_ROUTES.comment,
    });
    expect(
      opened.mark?.context.render_source,
      "what timed the over-bound mark: nothing drawn"
    ).toBeUndefined();
    expectTimedFromPress(opened, "the open held past its bound");
    expect(
      Number(opened.mark?.context.press_to_mark_ms),
      "the over-bound mark's time from the press"
    ).toBeGreaterThanOrEqual(PRESS_LIMIT_MS);
  } finally {
    read.release();
  }
});

// SLOW(>=2s): an issue message conversation alice started, answered by the session, opened once.
test("an issue message conversation's open ends at the latest valid entry of its turns in view, each a holder the application times", async ({
  page,
}) => {
  const issue = await seedIssue();
  const message = "A message alice wrote on the issue.";
  const root = await seedMessageThread(issue, message, "The session's reply to the message.");
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await awaitListed([root, other.root]);
  await readyPage(page);
  await openInbox(page, replyRowId(other.root));
  const opened = await openRow(page, threadTarget(root, { kinds: { root: turnOf(root) } }));
  expect(
    opened.mark?.context.request_route,
    "cannot decide: the open timed no read of an issue message conversation"
  ).toBe(DISPATCH_TIMING_GET_ROUTES.issueMessage);
  const judged = expectElementEnd(opened, "the issue message conversation");
  expectCounted(judged, "root", "the issue message conversation");
  expectWholeHolders(judged, "root", [message], "the issue message conversation");
  expectTagsWrittenAtBuild(opened, "the issue message conversation");
});

// SLOW(>=2s): a one-off message alice sent the session, answered by it, opened once.
test("an Agent conversation's open ends at the latest valid entry of its turns in view, each a holder the application times", async ({
  page,
}) => {
  const issue = await seedIssue();
  const question = "A question alice sent the session.";
  const root = await seedAgentThread({
    body: question,
    replies: ["The session's answer to alice."],
  });
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await awaitListed([other.root]);
  await awaitListed([root], "agent");
  await readyPage(page);
  await openInbox(page, replyRowId(other.root));
  const opened = await openRow(page, agentTarget(root, { kinds: { root: turnOf(root) } }));
  expect(
    opened.mark?.context.request_route,
    "cannot decide: the open timed no read of an Agent conversation"
  ).toBe(DISPATCH_TIMING_GET_ROUTES.live);
  const judged = expectElementEnd(opened, "the Agent conversation");
  expectCounted(judged, "root", "the Agent conversation");
  expectWholeHolders(judged, "root", [question], "the Agent conversation");
  expectTagsWrittenAtBuild(opened, "the Agent conversation");
});

// SLOW(>=2s): a document of an open and an answered decision; the answered one's thread read is held in the page's gathered reads while its Reply row is pressed.
test("a decision's Reply row pressed while a document in the column holds its ask's read in the page's gathered reads sends its own timed read of the ask, and is marked at its native, complete paint while the gathered read is still held", async ({
  page,
}) => {
  const issue = await seedIssue();
  await createIssueArtifact(issue, {
    content: [
      "# Gathered decisions",
      "",
      ...decisionBlock("gathered-open", "Which reading ships first?", ["The list", "The thread"]),
      ...decisionBlock("gathered-answered", "Which list ships first?", ["The short", "The long"]),
    ].join("\n"),
    name: "gathered-decisions.md",
  });
  const [open, answered] = await decisionAsks(["gathered-open", "gathered-answered"]);
  await answerAsk(answered, { expected_edited_at: null, selected: ["The short"] });
  await createComment(
    issue,
    { ask_id: answered, body: "Noted, the short list ships first." },
    asSession()
  );
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  await awaitListed([answered, other.root]);
  await readyPage(page);
  const askPath = `/api/v1/asks/${answered}`;
  const gathered = await holdGets(
    page,
    (url) =>
      url.pathname === "/api/v1/reference-reads" &&
      url.searchParams.getAll("read").some((read) => read.split("?")[0] === askPath)
  );
  const own = await watchGets(page, (url) => url.pathname === askPath);
  try {
    await openInbox(page, replyRowId(other.root));
    await leaveRow(page, open);
    await selectRow(page, open);
    await expect
      .poll(() => gathered.seen(), {
        message: "cannot decide: no document in the column gathered the answered decision's read",
        timeout: 30_000,
      })
      .toBeGreaterThan(0);
    expect(
      own.timed(),
      "cannot decide: the answered decision's ask was read on its own before its press"
    ).toEqual([]);
    const opened = await openRow(page, askTarget(answered, { row: replyRowId(answered) }));
    expect(
      own.timed()[0],
      "the press's own read of the ask, by whether it asked for a timing ID"
    ).toBe(true);
    expectElementEnd(opened, "the decision pressed from its Reply row");
    expectTimedFromPress(opened, "the decision pressed from its Reply row");
  } finally {
    gathered.release();
  }
});

interface GuardSeed {
  readonly g: string;
  readonly h: string;
  readonly reviewer: string;
  readonly bob: string;
  readonly bobWords: string;
}

async function seedGuard(): Promise<GuardSeed> {
  const issue = await seedIssue();
  const link = await seedSnippet(10, 12);
  const bobWords = "Bob's words before the edit.";
  const g = await seedThread(
    issue,
    [
      "Thread G opens here.",
      wideTable(1, 10, "column "),
      wideTable(12, 120),
      ["```go", 'const drawn = "coloured"', "```"].join("\n"),
      MERMAID,
      link,
    ].join("\n\n"),
    [
      {
        body: [
          "The reviewer's reply, whose byline the registry names late.",
          ["```mermaid", "graph TD", "  Rev1[Review starts] --> Rev2[Review ends]", "```"].join(
            "\n"
          ),
          "Words after the reviewer's diagram.",
          ["```mermaid", "no-such-diagram-type", "  A --> B", "```"].join("\n"),
          "Words after the refused diagram.",
        ].join("\n\n"),
        by: "other",
      },
      { body: bobWords, by: "bob" },
    ]
  );
  const h = await seedThread(issue, "Thread H's root.", [{ body: "Thread H's reply." }]);
  await sql(
    `update comments set created_at = '2026-01-01T00:00:00Z'::timestamptz + (case when id = ${sqlLiteral(h.root)}::uuid or reply_to = ${sqlLiteral(h.root)}::uuid then interval '1 hour' else interval '0' end) + (case when reply_to is null then interval '0' else interval '1 minute' end) where issue_key = ${sqlLiteral(issue)}`
  );
  await awaitListed([g.root, h.root]);
  return { bob: g.replies[1], bobWords, g: g.root, h: h.root, reviewer: g.replies[0] };
}

async function guardRun(
  browser: Browser,
  seed: GuardSeed,
  armed: boolean
): Promise<{ checkpoints: Checkpoint[]; rum: boolean; marks: number }> {
  await sql(
    `update comments set body = ${sqlLiteral(seed.bobWords)}, edited_at = null where id = ${sqlLiteral(seed.bob)}::uuid`
  );
  const context = await browser.newContext({ viewport: { height: 900, width: 1280 } });
  try {
    await signIn(context, "alice");
    const page = await context.newPage();
    await holdReadMarks(page);
    if (armed) await enableOpenMarks(page);
    await instrument(page);
    await recordDraws(page);
    await holdMermaidWorkers(page);
    const registry = await holdRegistry(page, OTHER_SESSION.session_id);
    const snippet = await holdGets(page, (url) => url.pathname.endsWith("/snippet"));
    const socket = await tapLiveSocket(page);
    const pane = inboxPane(page);
    const g = pane.locator(`[data-inbox-thread="${seed.g}"]`);
    const checkpoints: Checkpoint[] = [];
    const take = async (name: string) => {
      await nextFrames(page);
      checkpoints.push(await checkpoint(page, name));
    };
    await page.goto(`/?assignee=everyone&item=${encodeURIComponent(replyRowId(seed.h))}`);
    await expect(pane.locator(`[data-inbox-thread="${seed.h}"]`)).toBeVisible({ timeout: 60_000 });
    await selectRow(page, replyRowId(seed.g));
    await expect(g.locator(`${turnOf(seed.g)} td`).first()).toBeVisible();
    await expect(g.locator(`${turnOf(seed.g)} [data-markdown-pending]`)).toHaveCount(0);
    await expect(
      g.locator(turnOf(seed.reviewer)),
      "cannot decide: thread G did not draw the reviewer's reply, as it folds a read reply older than its two newest"
    ).toBeAttached();
    await expect(
      g.locator("[data-inbox-open-naming]"),
      "cannot decide: the reviewer's byline never stood unsettled, holding the open"
    ).toHaveCount(1);
    await take("the sliced body complete");
    await page.evaluate(() => window.__releaseMermaid?.());
    await expect(g.locator(`${turnOf(seed.reviewer)} [role="status"]`)).toContainText(
      "Unable to render Mermaid diagram"
    );
    await expect(g.locator(".dispatch-mermaid svg")).toHaveCount(2);
    await expect(g.locator("pre > code .proof-code-token").first()).toBeAttached();
    await take("the refusal, the other diagrams drawn and the code coloured");
    registry.release();
    await expect(g.locator("[data-inbox-open-naming]")).toHaveCount(0);
    await take("the byline settled");
    snippet.release();
    await expect(g.locator("figure[data-github-snippet] pre code")).toHaveText(/\S/);
    await take("the snippet drawn");
    await page.evaluate((turn) => {
      const body = document.querySelector(`${turn} [data-inbox-open-body] p`);
      const words =
        body === null ? null : document.createTreeWalker(body, NodeFilter.SHOW_TEXT).nextNode();
      if (words === null || (words.nodeValue ?? "").length < 18) {
        throw new Error("the reviewer's reply has no words to select");
      }
      getSelection()?.setBaseAndExtent(words, 4, words, 18);
    }, turnOf(seed.reviewer));
    await editComment(seed.bob, { body: "Bob's words after the edit." }, { login: "bob" });
    await expect(g.getByText("Bob's words after the edit.")).toBeVisible();
    await take("the live edit");
    socket.withdrawSnippets();
    await expect(g.locator("figure[data-github-snippet]")).toHaveCount(0);
    await take("the snippet withdrawn");
    const narrow = g.locator(`${turnOf(seed.g)} [data-inbox-open-body] table`).first();
    await expect(
      narrow,
      "cannot decide: the ten-column table is not named as a scroller"
    ).toHaveAttribute("aria-label", /.+/);
    await page.setViewportSize({ height: 900, width: 2400 });
    await expect(
      narrow,
      "cannot decide: the ten-column table was never given back"
    ).not.toHaveAttribute("aria-label");
    await take("the scroller given back");
    await selectRow(page, replyRowId(seed.h));
    await expect(pane.locator(`[data-inbox-thread="${seed.h}"]`)).toBeVisible();
    await selectRow(page, replyRowId(seed.g));
    await expect(g.locator(`${turnOf(seed.g)} [data-markdown-pending]`)).toHaveCount(0);
    await expect(g.locator(".dispatch-mermaid svg")).toHaveCount(2);
    await expect(g.locator("figure[data-github-snippet] pre code")).toHaveText(/\S/);
    await take("the reselection");
    const timed = await page.evaluate(() => ({
      marks: window.__completion?.marks.length ?? 0,
      rum: window.DD_RUM !== undefined,
    }));
    return { checkpoints, ...timed };
  } finally {
    await context.close();
  }
}

// SLOW(>=2s): one script of a sliced body, add-on draws, a refused diagram, a byline, a live edit, a withdrawal, a give-back and a reselection, run three times.
test("guard (c): the same script run twice unarmed and once armed draws and tags the same at every checkpoint, so no draw or tag depends on whether an open is timed", async ({
  browser,
}, info) => {
  test.setTimeout(480_000);
  const seed = await seedGuard();
  const first = await guardRun(browser, seed, false);
  const second = await guardRun(browser, seed, false);
  const armed = await guardRun(browser, seed, true);
  const path = info.outputPath("guard-c.json");
  await writeFile(path, JSON.stringify({ armed, first, second }, null, 1));
  await info.attach("guard-c", { contentType: "application/json", path });
  expect(
    [first.rum, second.rum, armed.rum],
    "RUM loaded in the unarmed, unarmed and armed runs"
  ).toEqual([false, false, true]);
  expect(armed.marks, "cannot decide: the armed run timed no open").toBeGreaterThan(0);
  expect(
    checkpointDifferences(first.checkpoints, second.checkpoints),
    "cannot decide: the two unarmed runs of one script differ"
  ).toEqual([]);
  expect(
    checkpointDifferences(first.checkpoints, armed.checkpoints),
    "the armed run against the unarmed runs"
  ).toEqual([]);
});

// SLOW(>=2s): two threads opened on a page from which every elementtiming the application writes is taken.
test("the negative control: with no elementtiming from the application, no open is marked element", async ({
  page,
}) => {
  const issue = await seedIssue();
  const picture = await seedPicture(issue, "untimed.png", 240, 160);
  const plain = await seedThread(issue, "A plain thread.", [{ body: "Its plain reply." }]);
  const pictured = await seedThread(issue, picture.markdown, [{ body: "The reply to a picture." }]);
  await awaitListed([plain.root, pictured.root]);
  await withoutApplicationTags(page);
  await readyPage(page);
  await openInbox(page);
  for (const root of [plain.root, pictured.root]) {
    const opened = await openRow(page, threadTarget(root));
    expect(opened.mark, `cannot decide: the open of ${root} made no mark`).not.toBeNull();
    expect(
      opened.mark?.context.render_source,
      `the open of ${root} with no application elementtiming`
    ).not.toBe("element");
  }
});
