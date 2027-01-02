import type { InboxRow } from "@legion/contracts";
import { expect, type Page } from "@playwright/test";
import { COLUMN_LIMIT_MS } from "../web/src/features/inbox/column-limit";
import {
  answerAsk,
  createArtifactComment,
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  disconnectLiveSockets,
  editArtifact,
  getInbox,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { replyRowId } from "./inbox-threads";
import { isLiveSocketUrl } from "./live-socket-watch";

export const session = {
  actor: { id: "e2e-pane-scroll", kind: "session" as const },
  as: "agent" as const,
};

const PROJECT = { key: "SCROLL", name: "Scroll rollout" };

export function inboxAt(item: string): string {
  return `/?item=${encodeURIComponent(item)}&assignee=everyone`;
}

const DIAGRAM = [
  "```mermaid",
  "flowchart TD",
  "  ledger[Ledger] --> mirror[Mirror]",
  "  mirror --> ledger",
  "```",
].join("\n");

function notes(prefix: string, count: number): string[] {
  return Array.from(
    { length: count },
    (_, index) =>
      `${prefix} note ${index + 1}: the ledger and the mirror each keep a clock of their own.`
  );
}

function body(blocks: readonly string[]): string {
  return `${blocks.join("\n\n")}\n`;
}

function askBlock(id: string, question: string): string {
  return [
    `:::ask{#${id} urgency="med" multiple="false" state="open"}`,
    question,
    "",
    "- The last hour",
    "- The last day",
    ":::",
  ].join("\n");
}

export const DOCUMENT_FOOT = "Window note 24: the replay budget is three attempts per lease.";
export const SECTION_HEADING = "Replay window";
export const INSERTED_HEADING = "Cold start order";
const INSERTED_NOTE = "Inserted note: the lease moves with the ledger, never the mirror.";
export const FAILING_NOTE = "Failing note: the ledger asked for its clock under a refusal.";
export const RECOVERY_NOTE = "Recovery note: the ledger wrote its clock again.";
export const SECOND_NOTE = "Second note: the mirror read the clock after the ledger wrote it.";

const INTRO = "The mirror replays what the ledger wrote while it was away.";
const RUNBOOK_HEADING = "Mirror runbook";

const INDEX_PROBE = { intervals: [50, 50, 100, 200, 500] };

async function indexedRow(match: (row: InboxRow) => boolean): Promise<InboxRow> {
  let found: InboxRow | undefined;
  await expect
    .poll(async () => {
      found = (await getInbox()).find(match);
      return found !== undefined;
    }, INDEX_PROBE)
    .toBe(true);
  if (found === undefined) {
    throw new Error("the seeded question never reached the Inbox");
  }
  return found;
}

async function otherIssue(): Promise<string> {
  const issue = await createIssue({ force: true, project: PROJECT.key, title: "Lease handover" });
  await patchIssue(issue.key, { priority: 3 });
  return issue.key;
}

const APPROVAL_NAME = "Ledger rollout";
export const APPROVAL_FOOT = "Rollout note 80: the mirror hands the lease back when asked.";

const approvalSpec = body([`# ${APPROVAL_NAME}`, ...notes("Rollout", 79), APPROVAL_FOOT]);

export interface ApprovalPlaceSeed {
  approvalAskId: string;
  otherIssueKey: string;
}

export async function seedApprovalPlace(): Promise<ApprovalPlaceSeed> {
  await createProject(PROJECT);
  const issue = await createIssue({
    force: true,
    project: PROJECT.key,
    spec: approvalSpec,
    title: APPROVAL_NAME,
  });
  await patchIssue(issue.key, { priority: 2 });
  const other = await otherIssue();
  const requested = withOpenedAsk(
    await requestApproval(
      issue.primary_artifact_id,
      { summary: "The ledger-first rollout." },
      session
    )
  );
  expect(requested.version).toBe(1);
  return { approvalAskId: requested.ask.id, otherIssueKey: other };
}

export type QuestionRun = "heading" | "plain" | "thread";

export const QUESTION_BLOCK = "replay-window";
export const QUESTION = "Which window does the mirror replay?";
export const PLAIN_BLOCK = "lease-window";
const PLAIN_QUESTION = "Should the mirror keep retrying after a refused lease?";
export const ANCHORED_LINE = "The mirror replays the ledger on a cold start, window by window.";
const ANCHOR_QUOTE = "replays the ledger";
const THREAD_ROOT = "How far back does a cold start replay?";
export const THREAD_REPLY = "One hour, then it gives up.";
export const LATE_REPLY = Array.from(
  { length: 14 },
  (_, index) => `Cold start line ${index + 1}: the replay reads one window and then the next.`
).join("\n\n");
export const LATE_REPLY_FIRST_LINE =
  "Cold start line 1: the replay reads one window and then the next.";

const headingDocument = body([
  `# ${RUNBOOK_HEADING}`,
  INTRO,
  DIAGRAM,
  ...notes("Runbook", 40),
  `## ${SECTION_HEADING}`,
  ...notes("Section", 6),
  askBlock(QUESTION_BLOCK, QUESTION),
  ...notes("Window", 23),
  DOCUMENT_FOOT,
]);

const plainDocument = body([
  INTRO,
  DIAGRAM,
  ...notes("Runbook", 40),
  askBlock(PLAIN_BLOCK, PLAIN_QUESTION),
  ...notes("Window", 23),
  DOCUMENT_FOOT,
]);

const threadDocument = body([
  `# ${RUNBOOK_HEADING}`,
  INTRO,
  DIAGRAM,
  ...notes("Runbook", 40),
  `## ${SECTION_HEADING}`,
  ANCHORED_LINE,
  ...notes("Window", 23),
  DOCUMENT_FOOT,
]);

export interface QuestionColumnSeed {
  artifactId: string;
  blockId: string;
  insertedMarkdown: string;
  insertedText: string;
  insertedBefore: string;
  item: string;
  otherIssueKey: string;
  threadId?: string;
}

export async function seedQuestionColumn(run: QuestionRun): Promise<QuestionColumnSeed> {
  await createProject(PROJECT);
  const other = await otherIssue();

  if (run === "thread") {
    const created = await createProjectDocument(PROJECT.key, {
      content: threadDocument,
      name: "cold-start-runbook.md",
    });
    const root = await createArtifactComment(created.artifact.id, {
      anchor: { artifact: created.artifact.slug, quote: ANCHOR_QUOTE },
      body: THREAD_ROOT,
    });
    const blockId = root.anchor?.block_id;
    if (blockId === undefined || blockId === null) {
      throw new Error("the seeded thread was anchored to no block");
    }
    await createArtifactComment(
      created.artifact.id,
      { body: THREAD_REPLY, reply_to: root.id },
      session
    );
    return {
      artifactId: created.artifact.id,
      blockId,
      insertedBefore: ANCHORED_LINE,
      insertedMarkdown: `### ${INSERTED_HEADING}\n`,
      insertedText: INSERTED_HEADING,
      item: replyRowId(root.id),
      otherIssueKey: other,
      threadId: root.id,
    };
  }

  const underHeading = run === "heading";
  const created = await createProjectDocument(PROJECT.key, {
    content: underHeading ? headingDocument : plainDocument,
    name: underHeading ? "mirror-runbook.md" : "lease-runbook.md",
  });
  const blockId = underHeading ? QUESTION_BLOCK : PLAIN_BLOCK;
  const row = await indexedRow((indexed) => indexed.block_id === blockId);
  return {
    artifactId: created.artifact.id,
    blockId,
    insertedBefore: `block:${blockId}`,
    insertedMarkdown: underHeading ? `### ${INSERTED_HEADING}\n` : `${INSERTED_NOTE}\n`,
    insertedText: underHeading ? INSERTED_HEADING : INSERTED_NOTE,
    item: row.id,
    otherIssueKey: other,
  };
}

export const SECOND_HEADING = "Retry budget";
export const SECOND_BLOCK = "retry-budget";
export const SECOND_QUESTION = "How many attempts does one lease get?";

const questionsDocument = body([
  INTRO,
  askBlock(PLAIN_BLOCK, PLAIN_QUESTION),
  DIAGRAM,
  ...notes("Runbook", 40),
  `## ${SECTION_HEADING}`,
  ...notes("Section", 6),
  askBlock(QUESTION_BLOCK, QUESTION),
  ...notes("Window", 20),
  `## ${SECOND_HEADING}`,
  ...notes("Budget", 6),
  askBlock(SECOND_BLOCK, SECOND_QUESTION),
  ...notes("Window", 23),
  DOCUMENT_FOOT,
]);

export interface QuestionsSeed {
  artifactId: string;
  firstAskId: string;
  plainAskId: string;
  secondAskId: string;
}

export async function seedQuestions(): Promise<QuestionsSeed> {
  await createProject(PROJECT);
  const created = await createProjectDocument(PROJECT.key, {
    content: questionsDocument,
    name: "mirror-runbook.md",
  });
  const [first, plain, second] = await Promise.all([
    indexedRow((row) => row.block_id === QUESTION_BLOCK),
    indexedRow((row) => row.block_id === PLAIN_BLOCK),
    indexedRow((row) => row.block_id === SECOND_BLOCK),
  ]);
  return {
    artifactId: created.artifact.id,
    firstAskId: first.id,
    plainAskId: plain.id,
    secondAskId: second.id,
  };
}

const SHARED_LINE =
  "The mirror replays the ledger on a cold start, and hands the lease back when it is done.";
const SECOND_QUOTE = "hands the lease back";
export const SECOND_THREAD_ROOT = "Who holds the lease while the replay runs?";

const twoThreadsDocument = body([
  `# ${RUNBOOK_HEADING}`,
  INTRO,
  DIAGRAM,
  ...notes("Runbook", 40),
  `## ${SECTION_HEADING}`,
  SHARED_LINE,
  ...notes("Window", 23),
  DOCUMENT_FOOT,
]);

export interface TwoThreadsSeed {
  blockId: string;
  firstItem: string;
  secondItem: string;
}

export async function seedTwoThreads(): Promise<TwoThreadsSeed> {
  await createProject(PROJECT);
  const created = await createProjectDocument(PROJECT.key, {
    content: twoThreadsDocument,
    name: "mirror-runbook.md",
  });
  const first = await createArtifactComment(created.artifact.id, {
    anchor: { artifact: created.artifact.slug, quote: ANCHOR_QUOTE },
    body: THREAD_ROOT,
  });
  const second = await createArtifactComment(created.artifact.id, {
    anchor: { artifact: created.artifact.slug, quote: SECOND_QUOTE },
    body: SECOND_THREAD_ROOT,
  });
  const blockId = first.anchor?.block_id;
  expect(second.anchor?.block_id).toBe(blockId);
  if (blockId === undefined || blockId === null) {
    throw new Error("the seeded threads were anchored to no block");
  }
  for (const root of [first, second]) {
    await createArtifactComment(
      created.artifact.id,
      { body: THREAD_REPLY, reply_to: root.id },
      session
    );
  }
  return { blockId, firstItem: replyRowId(first.id), secondItem: replyRowId(second.id) };
}

export const CHANGED_STEP = "Step 1:";
const CHANGED_STEPS = 6;
const steps = Array.from({ length: CHANGED_STEPS }, (_, index) => ({
  after: `Step ${index + 1}: the mirror reads the clock before the ledger writes it.`,
  before: `Step ${index + 1}: the ledger writes the clock before the mirror reads it.`,
}));

const baselineSpec = body([
  "# Ledger rollout",
  ...notes("Rollout", 40),
  ...steps.map((step) => step.before),
  ...notes("Window", 30),
]);

export interface ApprovalMarksSeed {
  approvalAskId: string;
  changedBlocks: number;
}

export async function seedApprovalWithMarks(): Promise<ApprovalMarksSeed> {
  await createProject(PROJECT);
  const issue = await createIssue({
    force: true,
    project: PROJECT.key,
    spec: baselineSpec,
    title: "Ledger rollout",
  });
  await patchIssue(issue.key, { priority: 1 });
  const artifactId = issue.primary_artifact_id;
  const atOne = withOpenedAsk(
    await requestApproval(artifactId, { summary: "The ledger-first rollout." }, session)
  );
  expect(atOne.version).toBe(1);
  await answerAsk(
    atOne.ask.id,
    { expected_edited_at: null, selected: ["Approve"] },
    { login: "alice" }
  );
  await editArtifact(
    artifactId,
    {
      ops: steps.map((step) => ({ find: step.before, op: "replace" as const, with: step.after })),
      summary: "The mirror-first rollout",
    },
    session
  );
  const atTwo = withOpenedAsk(
    await requestApproval(artifactId, { summary: "The mirror-first rollout." }, session)
  );
  expect(atTwo.version).toBe(2);
  return { approvalAskId: atTwo.ask.id, changedBlocks: CHANGED_STEPS };
}

const ADDED_QUESTION = "Which service hands the lease over first?";

export async function addRowAbove(): Promise<string> {
  const issue = await createIssue({ force: true, project: PROJECT.key, title: "Refused lease" });
  await patchIssue(issue.key, { priority: 0 });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: ADDED_QUESTION },
    session
  );
  return ask.id;
}

export async function commitEventElsewhere(issueKey: string, note: string): Promise<void> {
  await createComment(issueKey, { body: note }, session);
}

const BUDGET_WORDS = "Budget note 3: the ledger and the mirror";
export const REWORDED_BUDGET = "Budget note 3: the mirror and the ledger";

export async function rewordBelow(artifactId: string): Promise<void> {
  await editArtifact(
    artifactId,
    {
      ops: [{ find: BUDGET_WORDS, op: "replace", with: REWORDED_BUDGET }],
      summary: "Two words of a line change places",
    },
    session
  );
}

export function watchLiveEvents(page: Page): () => number {
  let seen = 0;
  page.on("websocket", (socket) => {
    if (new URL(socket.url()).pathname !== "/ws/live") return;
    socket.on("framereceived", ({ payload }) => {
      const frame = JSON.parse(String(payload)) as { readonly type?: string };
      if (frame.type === "event") seen += 1;
    });
  });
  return () => seen;
}

export function watchWhoAmI(page: Page): () => number {
  let reads = 0;
  page.on("response", (response) => {
    if (new URL(response.url()).pathname === "/auth/whoami") reads += 1;
  });
  return () => reads;
}

export interface LiveGap {
  readonly open: () => Promise<void>;
  readonly starts: () => readonly boolean[];
}

export async function watchLiveGap(page: Page): Promise<LiveGap> {
  let force = false;
  let opens = 0;
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    opens += 1;
    const rewrite = force && opens > 1;
    const server = route.connectToServer();
    route.onMessage((message) => {
      const frame = JSON.parse(String(message)) as {
        readonly type?: string;
        readonly view?: { readonly kind?: string };
        readonly resume?: { readonly since?: string };
      };
      if (
        rewrite &&
        frame.type === "subscribe" &&
        frame.view?.kind === "events" &&
        frame.resume?.since !== undefined
      ) {
        server.send(JSON.stringify({ ...frame, resume: { since: "999999999999" } }));
        return;
      }
      server.send(message);
    });
  });
  const starts: boolean[] = [];
  page.on("websocket", (socket) => {
    if (new URL(socket.url()).pathname !== "/ws/live") return;
    socket.on("framereceived", ({ payload }) => {
      const frame = JSON.parse(String(payload)) as {
        readonly type?: string;
        readonly replay_complete?: boolean;
      };
      if (frame.type === "events_start") starts.push(frame.replay_complete === true);
    });
  });
  return {
    open: async () => {
      force = true;
      await disconnectLiveSockets();
    },
    starts: () => starts,
  };
}

const PAST_STALENESS_MS = 31_000;

export async function focusAfterStaleness(page: Page): Promise<void> {
  await page.evaluate((ahead) => {
    const reading = Date.now.bind(Date);
    Date.now = () => reading() + ahead;
    const visibility = (state: "hidden" | "visible") => {
      Object.defineProperty(document, "visibilityState", { configurable: true, value: state });
      document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
    };
    visibility("hidden");
    visibility("visible");
    window.dispatchEvent(new Event("focus"));
  }, PAST_STALENESS_MS);
}

export interface DocumentTextRead {
  readonly refuse: () => Promise<void>;
  readonly refused: () => boolean;
  readonly serve: () => Promise<void>;
}

export function documentTextRead(page: Page, artifactId: string): DocumentTextRead {
  const read = `**/api/v1/artifacts/${artifactId}/text`;
  let refused = false;
  return {
    refuse: async () => {
      await page.route(read, async (route) => {
        await route.fulfill({
          body: JSON.stringify({
            code: "DOCUMENT_UNLOADABLE",
            error: "the stored history cannot load",
          }),
          contentType: "application/json",
          status: 409,
        });
        refused = true;
      });
    },
    refused: () => refused,
    serve: () => page.unroute(read),
  };
}

export async function holdThreadReplies(page: Page, threadId: string) {
  const read = `**/api/v1/comments/${threadId}`;
  const held = Promise.withResolvers<void>();
  let requested = false;
  await page.route(read, async (route) => {
    if (route.request().method() !== "GET") {
      await route.fallback();
      return;
    }
    requested = true;
    await held.promise;
    await route.continue();
  });
  return {
    requested: () => requested,
    release: async () => {
      held.resolve();
      await page.unroute(read);
    },
  };
}

export async function runOutPlacement(page: Page): Promise<void> {
  await page.clock.runFor(COLUMN_LIMIT_MS + 500);
}

export interface ColumnPlace {
  readonly block: string | null;
  readonly top: number;
}

export function restingColumn(page: Page): Promise<ColumnPlace> {
  return page.evaluate(() => {
    const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
    if (column === null) {
      throw new Error("the reading column has no scroller");
    }
    const read = (): { block: string | null; top: number } => {
      const edge = column.getBoundingClientRect().top;
      for (const block of column.querySelectorAll<HTMLElement>("[data-block-id]")) {
        if (block.getBoundingClientRect().bottom > edge + 2) {
          return { block: block.dataset.blockId ?? null, top: column.scrollTop };
        }
      }
      return { block: null, top: column.scrollTop };
    };
    const settled = Promise.withResolvers<{ block: string | null; top: number }>();
    let last = read();
    let still = 0;
    const again = () => {
      const now = read();
      still = now.block === last.block && now.top === last.top ? still + 1 : 0;
      last = now;
      if (still >= 10) {
        settled.resolve(now);
        return;
      }
      requestAnimationFrame(again);
    };
    requestAnimationFrame(again);
    return settled.promise;
  });
}

export async function moveColumnTo(page: Page, top: number): Promise<void> {
  await page.evaluate((to) => {
    const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
    if (column === null) {
      throw new Error("the reading column has no scroller");
    }
    column.scrollTop = to;
  }, top);
}

export async function moveColumnBelow(page: Page, blockId: string, below: number): Promise<void> {
  await page.evaluate(
    ({ by, id }) => {
      const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
      if (column === null) {
        throw new Error("the reading column has no scroller");
      }
      const block = column.querySelector<HTMLElement>(`[data-block-id="${CSS.escape(id)}"]`);
      if (block === null) {
        throw new Error(`the column has not drawn the block ${id}`);
      }
      const edge = column.getBoundingClientRect().top;
      column.scrollTop += block.getBoundingClientRect().bottom - edge + by;
    },
    { by: below, id: blockId }
  );
}

export function blockOffset(page: Page, blockId: string): Promise<number> {
  return page.evaluate((id) => {
    const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
    const block = column?.querySelector<HTMLElement>(`[data-block-id="${CSS.escape(id)}"]`);
    if (column === null || block === null || block === undefined) {
      throw new Error(`the column has not drawn the block ${id}`);
    }
    return block.getBoundingClientRect().top - column.getBoundingClientRect().top;
  }, blockId);
}

export function headingOffset(page: Page, text: string): Promise<number> {
  return page.evaluate((wanted) => {
    const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
    if (column === null) {
      throw new Error("the reading column has no scroller");
    }
    const headings = [...column.querySelectorAll<HTMLElement>("h1, h2, h3, h4, h5, h6")];
    const found = headings.find((node) => (node.textContent ?? "").trim() === wanted);
    if (found === undefined) {
      throw new Error(`the column has not drawn the heading ${wanted}`);
    }
    return found.getBoundingClientRect().top - column.getBoundingClientRect().top;
  }, text);
}

export function offsetInColumn(page: Page, selector: string): Promise<number> {
  return page.evaluate((css) => {
    const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
    const found = column?.querySelector<HTMLElement>(css);
    if (column === null || found === null || found === undefined) {
      throw new Error(`the column has drawn nothing matching ${css}`);
    }
    let drawn: HTMLElement = found;
    while (getComputedStyle(drawn).display === "contents") {
      const first = drawn.firstElementChild;
      if (!(first instanceof HTMLElement)) {
        throw new Error(`${css} stands around the column's parts and draws no box of its own`);
      }
      drawn = first;
    }
    return drawn.getBoundingClientRect().top - column.getBoundingClientRect().top;
  }, selector);
}

export function headRoom(page: Page): Promise<number> {
  return page.evaluate(() => {
    const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
    const lines =
      column?.querySelectorAll<HTMLElement>("[data-pane-head-line], [data-pane-stuck-line]") ?? [];
    const strip =
      column === null ? 0 : Number.parseFloat(getComputedStyle(column).scrollPaddingTop);
    return Array.from(lines).reduce(
      (room, line) => room + line.getBoundingClientRect().height,
      Number.isNaN(strip) ? 0 : strip
    );
  });
}

export async function belowHeadLine(page: Page, offset: Promise<number>): Promise<number> {
  const [top, room] = await Promise.all([offset, headRoom(page)]);
  return top - room;
}

export function sectionBarTop(page: Page): Promise<number> {
  return page.evaluate(() => {
    const bar = document.querySelector<HTMLElement>('[data-testid="pane-section-bar"]');
    if (bar === null) {
      throw new Error("the column has drawn no section bar");
    }
    return Number.parseFloat(bar.style.top);
  });
}

export async function watchBlockPlaces(page: Page, blockId: string): Promise<void> {
  await page.addInitScript((id) => {
    const places: { block: number; heading: number | null }[] = [];
    Object.assign(window, { blockPlaces: places });
    const read = () => {
      const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
      const block = column?.querySelector<HTMLElement>(`[data-dispatch-ask-block="${id}"]`);
      if (column != null && block?.checkVisibility({ visibilityProperty: true }) === true) {
        const headings = [...column.querySelectorAll("h1[data-block-id], h2[data-block-id]")];
        const heading = headings
          .filter((one) => one.compareDocumentPosition(block) & Node.DOCUMENT_POSITION_FOLLOWING)
          .at(-1);
        places.push({
          block: Math.round(block.getBoundingClientRect().top),
          heading: heading === undefined ? null : Math.round(heading.getBoundingClientRect().top),
        });
      }
      requestAnimationFrame(read);
    };
    requestAnimationFrame(read);
  }, blockId);
}

export async function blockPlaces(
  page: Page
): Promise<readonly { block: number; heading: number | null }[]> {
  const places = await page.evaluate(() => Reflect.get(window, "blockPlaces") as unknown);
  if (!Array.isArray(places) || places.length === 0) {
    throw new Error("the column drew no question block to follow");
  }
  const seen = new Map(places.map((place) => [JSON.stringify(place), place]));
  return [...seen.values()];
}
