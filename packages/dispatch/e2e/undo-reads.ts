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
import { holdFirstRequest } from "./editor";
import { control, controlRow } from "./filters";
import { inboxPane, inboxRow, openFootConversation, selectRow } from "./inbox-pane";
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

const THREAD_READ = /\/api\/v1\/me\/threads\/[^/?]+\/read(?:\?|$)/;

const WIDE = { height: 720, width: COMPACT_VIEWPORT_WIDTH };

async function holdThreadRead(page: Page) {
  const { held } = await holdFirstRequest(page, THREAD_READ, { method: "PUT" });
  return () => held;
}

export async function readIssue(title: string): Promise<string> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  return (await createIssue({ project: "CORE", title })).key;
}

async function unreadRows(issue?: string) {
  const rows = await listMyReplies(
    issue === undefined ? { state: "unread" } : { issue, state: "unread" }
  );
  return rows.rows ?? [];
}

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

interface ReadScene {
  readonly field: Locator;
  readonly target: Locator;
  readonly read: () => Promise<unknown>;
  readonly landed?: () => Promise<void>;
}

const READ_RUNS: readonly ClaimedRun[] = [
  [0, 0],
  [2, 3],
];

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

const THREAD_REPLIES = [
  "Reply one: the replay goes back an hour.",
  "Reply two: then it gives up.",
  "Reply three: and says so in the log.",
] as const;

const THREAD_FOLD = /^Show (?:\d+ earlier repl(?:y|ies)|fewer replies)$/;

function foldKept(thread: Locator, oldest: Locator): () => Promise<void> {
  return () =>
    settled(async (within) => {
      await expect(oldest, "the read folded the oldest reply away").toBeVisible(within);
      await expect(thread.getByRole("button", { name: THREAD_FOLD })).toHaveCount(0, within);
    });
}

export async function threadReadClearsTurns(page: Page): Promise<ReadScene> {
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
  const turns = pane.locator("[data-inbox-thread-turn]");
  const reply = turns.filter({ hasText: oldest });
  await expect(reply).toBeVisible();
  const route = await held();
  return {
    field: pane.getByRole("textbox", { name: "Reply" }),
    landed: foldKept(pane, reply),
    read: () => route.continue(),
    target: turns.getByRole("img", { exact: true, name: "Unread" }),
  };
}

export async function askReadClearsRow(page: Page): Promise<ReadScene> {
  const issue = await readIssue("Replay change");
  const [oldest, ...later] = THREAD_REPLIES;
  const ask = await seedAskThread(issue, "Ship the replay change?", oldest);
  for (const body of later) await createComment(issue, { ask_id: ask, body }, asSession());
  await expectUnread([ask]);
  await page.setViewportSize(WIDE);
  const held = await holdThreadRead(page);
  await page.goto("/");
  await selectRow(page, replyRowId(ask));
  const card = inboxPane(page).locator(`article[data-ask-card="${ask}"]`);
  await openFootConversation(card);
  const thread = card.locator("[data-held-foot]").getByTestId(`thread-${ask}`);
  const reply = thread.locator("[data-foot-replies] [data-reply]").filter({ hasText: oldest });
  await expect(reply).toBeVisible();
  await thread
    .locator("[data-foot-replies] [data-reply]")
    .filter({ hasText: later.at(-1) ?? "" })
    .scrollIntoViewIfNeeded();
  const route = await held();
  return {
    field: card.locator("[data-held-foot]").getByRole("textbox", { exact: true, name: "Reply" }),
    landed: foldKept(thread, reply),
    read: () => route.continue(),
    target: inboxRow(page, replyRowId(ask)).getByRole("img", { exact: true, name: "Unread" }),
  };
}

const HOLDER = "01a03326-0c07-7000-8000-000000000003";
const LEAVER = "01a03326-0c07-7000-8000-000000000004";
const KEEPER = "01a03326-0c07-7000-8000-000000000011";
const REPLIER = "01a03326-0c07-7000-8000-000000000012";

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

const WORKERS = 32;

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
    await expect(needsYou).toHaveAccessibleName(/^Waiting on you \(2[,)]/);
    await expect(keeperRow).toHaveAttribute("data-agent-section", "needs-you");
    await expect(replierRow).toHaveAttribute("data-agent-section", "needs-you");
    if (place === "into a closed group") await toggleAgentGroup(page, "active");
    await keeperRow.getByRole("button", { exact: true, name: "Keeper" }).click();
    return {
      field: keeperRow.getByRole("textbox", { name: "Comment" }),
      landed: () =>
        settled(async (within) => {
          await expect(needsYou).toHaveAccessibleName(/^Waiting on you \(1[,)]/, within);
          await expect(replierRow).toHaveCount(0, within);
        }),
      read: () => putAgentState(REPLIER, { read_through: readThrough }),
      target: replierRow,
    };
  };
}
