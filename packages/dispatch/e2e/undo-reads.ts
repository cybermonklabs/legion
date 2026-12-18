/** The read rows of `textarea-undo.e2e.ts`: a read between two keys takes a node out of view with
 *  no press of the reader's, and the run typed across it stays whole (`typeAcrossRead`). Each
 *  scene seeds what the read takes out of view and says how the row lets the read go. */
import { CONTROL } from "../web/src/components/control-names";
import {
  agentGroupToggle,
  agentRow,
  listedSession,
  openAgents,
  seedUnreadReply,
  setLiveSessions,
  setSessionLive,
  toggleAgentGroup,
} from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  listMyReplies,
  markThreadRead,
  putAgentState,
} from "./api";
import { countOf, itemOf, waitingOf } from "./dashboard-support";
import { control, controlRow } from "./filters";
import { holdFirstRequest } from "./hold-first-request";
import { inboxPane, selectRow } from "./inbox-pane";
import {
  asSession,
  COMPACT_VIEWPORT_WIDTH,
  replyRowId,
  seedAskThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { withIssuePage } from "./issue-page-option";
import {
  choiceButton,
  loadThreads,
  openRow,
  pickChoice,
  recordBox,
  threadRow,
} from "./issue-page-threads";
import { type Browser, expect, type Locator, type Page } from "./test";
import { at } from "./undo-reading";
import { type ClaimedRun, settled, typeWhileLanding, withinRunPause } from "./undo-timing";
import { typeThroughList } from "./undo-writing";

/** The page's read mark of one thread (`useMarkThreadRead`). */
const THREAD_READ = /\/api\/v1\/me\/threads\/[^/?]+\/read(?:\?|$)/;

/** The width the Inbox draws its reading column and its wide bar at. */
const WIDE = { height: 720, width: COMPACT_VIEWPORT_WIDTH };

/** Holds the page's first thread read mark, installed before the page loads. Answers a wait for
 *  the mark's route once the page has sent it, which the row lets through between two keys: a
 *  function, since an async function answering the promise itself would wait for it here. */
async function holdThreadRead(page: Page) {
  const { held } = await holdFirstRequest(page, THREAD_READ, { method: "PUT" });
  return () => held;
}

/** One issue on a project of its own, with the session that answers every seeded thread live. */
export async function readIssue(title: string): Promise<string> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  return (await createIssue({ project: "CORE", title })).key;
}

/** The unread rows `me/replies` lists for the reader, of `issue` where one is named. */
async function unreadRows(issue?: string) {
  const rows = await listMyReplies(
    issue === undefined ? { state: "unread" } : { issue, state: "unread" }
  );
  return rows.rows ?? [];
}

/** Fails the row unless `me/replies` lists each of `threads` unread for the reader: what decides
 *  the row's scope, a thread its read takes out of a list. */
async function expectUnread(threads: readonly string[], issue?: string): Promise<void> {
  await expect
    .poll(
      async () => {
        const rows = await unreadRows(issue);
        return threads.every((thread) => rows.some((row) => row.thread_id === thread));
      },
      { message: `me/replies never listed ${threads.join(", ")} unread` }
    )
    .toBe(true);
}

/** What a read row's read takes out of view, and how. */
interface ReadScene {
  /** The box the keys go to. */
  readonly field: Locator;
  /** The node the read takes out of view, which is in view before the keys. */
  readonly target: Locator;
  /** Lets the read go: the page's held mark, or another session's read through the API. */
  readonly read: () => Promise<unknown>;
  /** Waits for any further page state that shows the read has taken effect, alongside the node
   *  leaving view while the row keeps typing (`typeWhileLanding`). */
  readonly landed?: () => Promise<void>;
}

/** The typed runs of a read row: `abc`, and `Ze` with the letters typed while the read lands. */
const READ_RUNS: readonly ClaimedRun[] = [
  [0, 0],
  [2, 3],
];

/** The read row's run: `abc` a key at a time, End, `Z`, the read let go and letters typed until
 *  the node is out of view (`typeWhileLanding`), `e`, then two undos, in a play of the scene
 *  `setUp` draws whose typed runs each came within a run's pause (`withinRunPause`). */
export async function typeAcrossRead(
  browser: Browser,
  page: Page,
  setUp: (page: Page) => Promise<ReadScene>
): Promise<void> {
  const run = await withinRunPause(browser, page, READ_RUNS, async (page) => {
    const scene = await setUp(page);
    const { field, target } = scene;
    await expect(field).toBeVisible();
    await field.click();
    await expect(field).toBeFocused();
    await expect(field).toHaveValue("");
    await expect(target.first(), "the node is not in view before the keys").toBeVisible();
    const shown = target.filter({ visible: true });
    let landing = "";
    const run = await typeThroughList(
      field,
      [
        { keys: "abc" },
        { by: "press", keys: "End" },
        {
          keys: "Z",
          until: async () => {
            landing = await typeWhileLanding(page, async () => {
              await scene.read();
              await settled((within) => expect(shown).toHaveCount(0, within));
              await scene.landed?.();
            });
          },
        },
        { keys: "e" },
      ],
      2
    );
    expect(run.steps).toEqual([at("abc"), at("abc"), at("abcZ"), at(`abcZ${landing}e`)]);
    return { ...run, landing };
  });
  expect(run.readings).toEqual([at(`abcZ${run.landing}e`), at("abc"), at("")]);
}

/** Three replies of one thread, oldest first: once the thread is read the oldest folds. */
const THREAD_REPLIES = [
  "Reply one: the replay goes back an hour.",
  "Reply two: then it gives up.",
  "Reply three: and says so in the log.",
] as const;

/** The scene of the Inbox thread's fold row: a thread of three unread replies open in the Inbox's
 *  pane, whose held read mark folds the oldest reply. */
export async function foldedThreadReply(page: Page): Promise<ReadScene> {
  const issue = await readIssue("Replay window");
  const [oldest, ...later] = THREAD_REPLIES;
  const root = await seedCommentThread(issue, "How far back does a replay go?", oldest);
  for (const body of later) await createComment(issue, { body, reply_to: root }, asSession());
  await expectUnread([root]);
  await page.setViewportSize(WIDE);
  const held = await holdThreadRead(page);
  await page.goto("/");
  await selectRow(page, replyRowId(root));
  const pane = inboxPane(page);
  const target = pane.locator("[data-inbox-thread-turn]").filter({ hasText: oldest });
  await expect(target).toBeVisible();
  const route = await held();
  const earlier = pane.getByRole("button", { name: "Show 1 earlier reply" });
  return {
    field: pane.getByRole("textbox", { name: "Reply" }),
    landed: () => settled((within) => expect(earlier).toBeVisible(within)),
    read: () => route.continue(),
    target,
  };
}

/** The scene of the answered ask's fold row: an answered ask with three unread replies open in
 *  the Inbox's pane, whose held read mark folds the oldest reply. */
export async function foldedAskReply(page: Page): Promise<ReadScene> {
  const issue = await readIssue("Replay change");
  const [oldest, ...later] = THREAD_REPLIES;
  const ask = await seedAskThread(issue, "Ship the replay change?", oldest);
  for (const body of later) await createComment(issue, { ask_id: ask, body }, asSession());
  await expectUnread([ask]);
  await page.setViewportSize(WIDE);
  const held = await holdThreadRead(page);
  await page.goto("/");
  await selectRow(page, replyRowId(ask));
  const thread = inboxPane(page).getByTestId(`thread-${ask}`);
  const target = thread.locator("[data-reply]").filter({ hasText: oldest });
  await expect(target).toBeVisible();
  const route = await held();
  const earlier = thread.getByRole("button", { name: "Show 1 earlier reply" });
  return {
    field: thread.getByRole("textbox", { exact: true, name: "Reply" }),
    landed: () => settled((within) => expect(earlier).toBeVisible(within)),
    read: () => route.continue(),
    target,
  };
}

/** The Agents page's sessions of the read rows, each a UUID, which Dispatch's agent routes
 *  require. */
const HOLDER = "01a03326-0c07-7000-8000-000000000003";
const LEAVER = "01a03326-0c07-7000-8000-000000000004";
const KEEPER = "01a03326-0c07-7000-8000-000000000011";
const REPLIER = "01a03326-0c07-7000-8000-000000000012";

/** The scene of the ended agent's row: an ended session with an unread reply under Replied, no
 *  longer connected, and a live session's composer open on the Agents page. */
export async function endedAgentReply(page: Page): Promise<ReadScene> {
  const holder = listedSession(HOLDER, "Holder");
  await setLiveSessions([holder, listedSession(LEAVER, "Leaver")]);
  const readThrough = await seedUnreadReply(LEAVER);
  await setSessionLive(LEAVER, false);
  await openAgents(page);
  const target = page
    .getByRole("region", { name: "Replied, no longer connected" })
    .locator("article")
    .filter({ has: page.locator(`[data-agent-name="${LEAVER}"]`) });
  await expect(target).toBeVisible();
  const holderRow = agentRow(page, HOLDER);
  await holderRow.getByRole("button", { exact: true, name: holder.title }).click();
  return {
    field: holderRow.getByRole("textbox", { name: "Comment" }),
    read: () => putAgentState(LEAVER, { read_through: readThrough }),
    target,
  };
}

/** The scene of the Dashboard row: two unread threads of one issue on today's Dashboard, the keys
 *  going to one item's box while another session reads the other item's thread. */
export async function dashboardThreadRead(page: Page): Promise<ReadScene> {
  const issue = await readIssue("Ledger rollout");
  const kept = await seedCommentThread(
    issue,
    "Which build ships first?",
    "The ledger ships first."
  );
  const read = await seedCommentThread(issue, "And the mirror?", "The mirror ships after it.");
  await expectUnread([kept, read], issue);
  const readThrough = (await unreadRows(issue)).find((row) => row.thread_id === read)?.reply
    .created_at;
  if (readThrough === undefined) throw new Error("me/replies lists no unread row of the thread");
  await page.goto(`/issues/${issue}/dashboard`);
  const waiting = waitingOf(page.locator("#issue-dashboard-panel"));
  await expect(countOf(waiting)).toHaveText("2");
  return {
    field: itemOf(waiting, { id: kept, kind: "thread" }).getByRole("textbox", { name: "Reply" }),
    landed: () => settled((within) => expect(countOf(waiting)).toHaveText("1", within)),
    read: () => markThreadRead(read, readThrough),
    target: itemOf(waiting, { id: read, kind: "thread" }),
  };
}

/** The scene of the Threads record row: an unread thread opened from Waiting on me in the new
 *  page's Threads view, whose held read mark takes its row out of Waiting on me. */
export async function recordThreadRead(page: Page): Promise<ReadScene> {
  const issue = await readIssue("Mirror replay");
  const root = await seedCommentThread(
    issue,
    "Does the mirror replay on a cold start?",
    "Yes, window by window."
  );
  await expectUnread([root], issue);
  await withIssuePage(page.context(), "alice");
  const held = await holdThreadRead(page);
  await loadThreads(page, issue);
  await pickChoice(page, "waiting");
  const target = threadRow(page, root);
  await expect(target).toBeVisible();
  await openRow(page, issue, root);
  await expect(choiceButton(page, "waiting")).toHaveAttribute("aria-pressed", "true");
  const route = await held();
  return {
    field: recordBox(page, "foot").getByRole("textbox", { exact: true, name: "Reply" }),
    read: () => route.continue(),
    target,
  };
}

/** The scene of the wide bar's row: one unread thread open in the Inbox's pane at 1280x720, whose
 *  held read mark empties the wide bar's More. */
export async function wideBarRead(page: Page): Promise<ReadScene> {
  const issue = await readIssue("Replay budget");
  const root = await seedCommentThread(
    issue,
    "How many attempts does a lease get?",
    "Three attempts per lease."
  );
  await expectUnread([root]);
  await page.setViewportSize(WIDE);
  const held = await holdThreadRead(page);
  await page.goto("/");
  await selectRow(page, replyRowId(root));
  const route = await held();
  const unread = page.locator("[data-inbox-row] [aria-label='Unread']");
  return {
    field: inboxPane(page).getByRole("textbox", { name: "Reply" }),
    landed: () => settled((within) => expect(unread).toHaveCount(0, within)),
    read: () => route.continue(),
    target: control(controlRow(page), CONTROL.moreMenu),
  };
}

/** How many sessions stand in Active before the Replier once it leaves Needs you: enough that its
 *  new place is past the rows the window draws under a 720 px screen, the screen's rows and the
 *  twelve past its edge (`features/delivery/lib/rowWindow.ts`'s `OVERSCAN_ROWS`). */
const WORKERS = 32;

/** The Keeper, first in Needs you for its question waiting on the reader; the Replier after it
 *  for its unread reply; and `WORKERS` sessions in Active, each heard from after that reply, so
 *  the Replier's place in Active once its reply is read is after all of them. Answers the reply's
 *  time, which the read names. */
async function seedNeedsYouMove(): Promise<string> {
  const workers = Array.from({ length: WORKERS }, (_, index) =>
    listedSession(
      `01a03326-0c08-7000-8000-${String(index).padStart(12, "0")}`,
      `Worker ${String(index).padStart(2, "0")}`
    )
  );
  const keeper = listedSession(KEEPER, "Keeper");
  await setLiveSessions([keeper, listedSession(REPLIER, "Replier"), ...workers]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ledger rollout" });
  await createAsk(issue.key, { question: "Which build ships first?" }, asSession(keeper));
  const readThrough = await seedUnreadReply(REPLIER, "Halfway through the ledger.");
  await Promise.all(
    workers.map((worker) =>
      createComment(issue.key, { body: `${worker.title} checking in.` }, asSession(worker))
    )
  );
  return readThrough;
}

/** The scene of the row of `place`: thirty-four sessions on the Agents page and the Keeper's
 *  composer open, where another session's read of the Replier's reply moves the Replier's row out
 *  of Needs you, past the window or into a closed group. */
export function movedOutOfNeedsYou(
  place: "past the window" | "into a closed group"
): (page: Page) => Promise<ReadScene> {
  return async (page) => {
    const readThrough = await seedNeedsYouMove();
    await page.setViewportSize(WIDE);
    await openAgents(page);
    const needsYou = agentGroupToggle(page, "needs-you");
    const keeperRow = agentRow(page, KEEPER);
    const replierRow = agentRow(page, REPLIER);
    await expect(needsYou).toHaveAccessibleName(/^Needs you \(2[,)]/);
    await expect(keeperRow).toHaveAttribute("data-agent-section", "needs-you");
    await expect(replierRow).toHaveAttribute("data-agent-section", "needs-you");
    if (place === "into a closed group") await toggleAgentGroup(page, "active");
    await keeperRow.getByRole("button", { exact: true, name: "Keeper" }).click();
    return {
      field: keeperRow.getByRole("textbox", { name: "Comment" }),
      // What decides the row's scope: the moved row is in no part of the page - past the rows the
      // window draws, or in its closed group - once Needs you counts one.
      landed: () =>
        settled(async (within) => {
          await expect(needsYou).toHaveAccessibleName(/^Needs you \(1[,)]/, within);
          await expect(replierRow).toHaveCount(0, within);
        }),
      read: () => putAgentState(REPLIER, { read_through: readThrough }),
      target: replierRow,
    };
  };
}
