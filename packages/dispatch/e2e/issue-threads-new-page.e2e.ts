/** @stack real
 *  The Threads view of the new issue page draws the real Threads tab. Which threads it lists and
 *  in what order are the server's: its paged thread reads (`order=activity`, narrowed by `author`
 *  and `person`), each thread's last activity, the reader's unread replies and their read marks,
 *  the reader's last read of the issue and the event log past it, its single reads of an ask, a
 *  comment and a message, and the record each write stores, which a recording would freeze. */

import { randomUUID } from "node:crypto";

import type { Locator, Page, Response } from "@playwright/test";

import { conversationItemId, pinnedItemMarker } from "../web/src/features/issue/pins";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  CONTROL_LABELS,
  DECLARED_WORDS,
  PRESET_NAMES,
  wordsIn,
} from "../web/src/features/issue-page/page-words";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { compareTimestamps } from "../web/src/lib/timestamps";
import {
  answerAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  getAsk,
  getComment,
  getMessage,
  listComments,
  listMyReplies,
  putIssueState,
} from "./api";
import { literal } from "./dashboard-support";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { afterPress, holdEnter } from "./held-press";
import { replyRowId } from "./inbox-threads";
import {
  contentsPane,
  gotoIssue,
  issuePage,
  marginShell,
  openDetails,
  openMenu,
  phase,
  presetChooser,
  presetCount,
  presetMenu,
  presetMenuItem,
  presetRow,
  presetToggle,
  presetToggles,
  viewportAt,
} from "./issue-page";
import {
  expectIssuePageDrawn,
  expectOpeningLanded,
  focusRow,
  focusThePage,
  nodeRow,
  parentOfRow,
  rowAct,
  tree,
  unfoldEveryBranch,
} from "./issue-page-g";
import { pinsList } from "./issue-page-h";
import { childrenSection, expectActivePreset, focusedNodeId, focusInside } from "./issue-page-i";
import { composer, composerTarget, outlineEnd, panelEntry, replyFromRow } from "./issue-page-l";
import { historyItem } from "./issue-page-m";
import {
  allThreads,
  chooserParties,
  isDaemon,
  PLANNER,
  READER,
  REVIEWER,
  readRoutePage,
  type ServerThread,
  seedParties,
  seedThreads,
  type ThreadsSeed,
} from "./issue-page-threads";
import {
  backToThreads,
  chooseIssuePage,
  newThreadButton,
  newThreadPane,
  openedThread,
  pickThreadsSection,
  threadKind,
  threadPane,
  threadPaneNote,
  threadReplyBox,
  threadRow,
  threadsAt,
  threadsBox,
  threadsHead,
  threadsList,
  threadsMore,
  threadsSection,
} from "./issue-threads-pages";
import { settingsDrawn } from "./settings-drawn";
import { expect, test } from "./test";
import {
  type ApiRequests,
  expectNothingLater,
  expectQueriesSettled,
  watchApiRequests,
  watchLoad,
} from "./traffic";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

const DESKTOP_WIDTH = 1440;
const PHONE_WIDTH = 390;
const TOOLBAR_FROM = 1280;
const SIDE_BY_SIDE_FROM = 1024;

const SCROLL_WIDTHS = [320, 390, 1024, 1440, 1920] as const;

const COLD_LOAD_AT_MOST = 40;

const NEW_REPLIES = "with new replies to you";

const REPLY_KEY = replyRowId("");

const EARLIER_REPLIES = /^Show \d+ earlier repl(?:y|ies)$/;

function rowWidths(): number[] {
  return test.info().project.name === "iphone" ? [PHONE_WIDTH] : [DESKTOP_WIDTH, PHONE_WIDTH];
}

function seedWithResolved(): Promise<ThreadsSeed> {
  return seedThreads({ resolved: true });
}

async function seedWithParties(): Promise<ThreadsSeed> {
  const seed = await seedThreads();
  await seedParties(seed);
  return seed;
}

function endsWith(path: string): RegExp {
  return new RegExp(`${literal(path)}(?:\\?[^/]*)?$`);
}

function threadsPathOf(key: string, record?: string): string {
  return buildIssuePath({ key, kind: "threads", record });
}

function threadIdOf(rowKey: string): string {
  return rowKey.startsWith(REPLY_KEY) ? rowKey.slice(REPLY_KEY.length) : rowKey;
}

function listedRows(page: Page): Locator {
  return threadsList(page).locator("[data-inbox-row]");
}

async function drawnIds(page: Page): Promise<string[]> {
  const keys = await listedRows(page).evaluateAll((rows) =>
    rows.map((row) => row.getAttribute("data-inbox-row") ?? "")
  );
  return keys.map(threadIdOf);
}

function rowOf(page: Page, id: string, asks: ReadonlySet<string>): Locator {
  return threadRow(page, id, asks.has(id) ? { ask: id } : undefined);
}

async function expectListDrawn(page: Page, where: string): Promise<void> {
  await expect(
    listedRows(page).first().or(threadsBox(page).locator("[data-issue-threads-empty]")),
    `${where} draws no row and no empty line`
  ).toBeVisible();
}

async function drawEveryPage(
  page: Page,
  where: string
): Promise<{ readonly pages: string[][]; readonly words: string[] }> {
  const pages: string[][] = [];
  const words: string[] = [];
  let seen = 0;
  await expectListDrawn(page, where);
  for (;;) {
    const ids = await drawnIds(page);
    pages.push(ids.slice(seen));
    seen = ids.length;
    if ((await threadsMore(page).count()) === 0) return { pages, words };
    words.push(((await threadsMore(page).textContent()) ?? "").replace(/\s+/g, " ").trim());
    await threadsMore(page).click();
    await expect
      .poll(() => listedRows(page).count(), {
        message: `${where}: Show more drew no next row`,
      })
      .toBeGreaterThan(seen);
  }
}

async function openThread(
  page: Page,
  key: string,
  id: string,
  asks: ReadonlySet<string> = new Set()
): Promise<void> {
  const row = rowOf(page, id, asks);
  await expect(row, `the list draws no row of ${id}`).toHaveCount(1);
  await row.locator("time").first().click();
  await expect
    .poll(() => new URL(page.url()).pathname, {
      message: `the row of ${id} opened another address`,
    })
    .toBe(threadsPathOf(key, id));
  await expect(openedThread(page, id).first(), `the row of ${id} opened no thread`).toBeVisible();
}

async function unfoldTurns(page: Page): Promise<void> {
  const earlier = threadPane(page).getByRole("button", { name: EARLIER_REPLIES });
  while ((await earlier.count()) > 0) {
    await earlier.first().click();
  }
}

async function turnIds(page: Page): Promise<string[]> {
  return threadPane(page)
    .locator("[data-inbox-thread-turn]")
    .evaluateAll((turns) => turns.map((turn) => turn.getAttribute("data-inbox-thread-turn") ?? ""));
}

function byActivity(threads: readonly ServerThread[]): string[] {
  return [...threads]
    .sort(
      (one, two) =>
        compareTimestamps(two.lastActivity, one.lastActivity) ||
        (two.id > one.id ? 1 : two.id < one.id ? -1 : 0)
    )
    .map((thread) => thread.id);
}

async function routeThreads(
  key: string,
  route: "asks" | "comments" | "messages",
  query: { readonly author?: string; readonly person?: "in" | "none" }
): Promise<ServerThread[]> {
  const threads: ServerThread[] = [];
  for (let before: string | undefined; ; ) {
    const page = await readRoutePage(key, route, { ...query, before });
    threads.push(...page.threads);
    if (page.before === null) return threads;
    before = page.before;
  }
}

async function sectionOrder(key: string, project: string, author?: string): Promise<string[]> {
  const threads = [
    ...(await routeThreads(key, "comments", { author, person: "in" })),
    ...(await routeThreads(key, "messages", { author, person: "in" })),
    ...(await routeThreads(key, "asks", { author })),
  ];
  return byActivity(
    threads.filter(
      (thread) => !(thread.route === "comments" && isDaemon(thread.entries[0]?.author, project))
    )
  );
}

async function askIds(key: string): Promise<ReadonlySet<string>> {
  return new Set((await routeThreads(key, "asks", {})).map((thread) => thread.id));
}

function answerTo(page: Page, method: string, path: string): Promise<Response> {
  return page.waitForResponse(
    (response) =>
      response.request().method() === method && new URL(response.url()).pathname === path
  );
}

async function createdId(response: Response): Promise<string> {
  const body: unknown = await response.json();
  if (typeof body !== "object" || body === null || !("id" in body) || typeof body.id !== "string") {
    throw new Error(`the write answered no id: ${JSON.stringify(body)}`);
  }
  return body.id;
}

async function sendReply(
  page: Page,
  words: string,
  path: string
): Promise<{ readonly id: string; readonly sent: Record<string, unknown> }> {
  await threadReplyBox(page).fill(words);
  const answered = answerTo(page, "POST", path);
  await threadPane(page).getByRole("button", { exact: true, name: "Send" }).click();
  const response = await answered;
  expect(response.status(), `the reply answered ${response.status()}`).toBe(201);
  const sent: Record<string, unknown> = response.request().postDataJSON();
  return { id: await createdId(response), sent };
}

async function viewRowNames(page: Page): Promise<string[]> {
  await presetRow(page).waitFor();
  if ((await presetChooser(page).count()) === 0) {
    return (await presetToggles(page).locator("[data-preset-name]").allTextContents()).map((name) =>
      name.trim()
    );
  }
  await presetChooser(page).click();
  const names = await presetMenu(page).evaluate((menu) =>
    [...menu.querySelectorAll('input[type="radio"]')].map((radio) => {
      const choice = radio.closest("label")?.cloneNode(true);
      if (!(choice instanceof Element)) return "";
      for (const signal of choice.querySelectorAll("[data-signal]")) signal.remove();
      return (choice.textContent ?? "").trim();
    })
  );
  await page.keyboard.press("Escape");
  return names;
}

async function pressThreadsView(page: Page): Promise<void> {
  await presetRow(page).waitFor();
  if ((await presetChooser(page).count()) > 0) {
    await presetChooser(page).click();
    await presetMenuItem(page, "threads").click();
    return;
  }
  await presetToggle(page, "threads").click();
}

async function expectThreadsCount(page: Page, width: number, count: number): Promise<void> {
  const at = `at ${width} px`;
  if (width >= TOOLBAR_FROM) {
    await expect(presetCount(page, "threads"), `the Threads control ${at}`).toHaveText(
      String(count)
    );
    await expect(
      presetToggle(page, "threads"),
      `the Threads control's count ${at} is not the rows of Waiting on me`
    ).toHaveAccessibleDescription(`${count} ${NEW_REPLIES}`);
    return;
  }
  await presetChooser(page).click();
  await expect(
    presetMenuItem(page, "threads"),
    `the Threads item's count ${at} is not the rows of Waiting on me`
  ).toHaveAccessibleName(`${PRESET_NAMES.threads} ${count} ${NEW_REPLIES}`);
  await page.keyboard.press("Escape");
  await expect(openMenu(page)).toHaveCount(0);
}

async function expectOnlyThreads(page: Page, where: string): Promise<void> {
  await expect(tree(page), `${where} draws the outline`).toHaveCount(0);
  await expect(contentsPane(page), `${where} draws the Contents pane`).toHaveCount(0);
  await expect(childrenSection(page), `${where} draws a children's section`).toHaveCount(0);
  for (const label of [
    CONTROL_LABELS.in_short,
    CONTROL_LABELS.in_short_what,
    CONTROL_LABELS.in_short_why,
    CONTROL_LABELS.in_short_done,
  ]) {
    await expect(
      issuePage(page).getByText(label, { exact: true }),
      `${where} draws the three sentences' "${label}"`
    ).toHaveCount(0);
  }
  await expect(
    issuePage(page).getByLabel(CONTROL_LABELS.version, { exact: true }),
    `${where} draws a version control`
  ).toHaveCount(0);
  await expect(composer(page), `${where} draws the box at the foot`).toBeHidden();
  await expect(outlineEnd(page), `${where} draws the issue's read mark`).toHaveCount(0);
}

async function chordTT(page: Page): Promise<void> {
  await focusThePage(page);
  await page.keyboard.press("t");
  await page.keyboard.press("t");
}

async function expectOneDirection(page: Page, where: string): Promise<void> {
  const sideways = await threadsBox(page).evaluate((box) =>
    [box, ...box.querySelectorAll("*")]
      .filter((element) => {
        const style = getComputedStyle(element);
        return (
          (style.overflowX === "auto" || style.overflowX === "scroll") &&
          element.scrollWidth > element.clientWidth + 1
        );
      })
      .map((element) => `${element.tagName}: ${element.scrollWidth} in ${element.clientWidth}`)
  );
  expect(sideways, `${where}: part of Threads scrolls sideways`).toEqual([]);
  await assertPageFits(page);
}

async function waitingIds(page: Page): Promise<string[]> {
  await pickThreadsSection(page, /^Waiting on me/);
  const drawn = (await drawEveryPage(page, "Waiting on me")).pages.flat();
  await pickThreadsSection(page, "All");
  return drawn;
}

// SLOW(>=2s): the whole seed, then at each width three loads with the view row's presses and t t,
// and every waiting thread opened and its read mark written.
test("on the new page Threads is the view after Decisions: a press or t t opens the Threads tab alone with All on and leaves it for Conversation, and its control counts the rows of Waiting on me until the reader has read them @phone", async ({
  browser,
}) => {
  test.setTimeout(420_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    for (const width of rowWidths()) {
      const at = `at ${width} px`;
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, presetPath(key, "conversation"));
      await expectOpeningLanded(page);
      const names = await viewRowNames(page);
      const decisions = names.indexOf(PRESET_NAMES.decisions);
      expect(
        names.slice(decisions, decisions + 2),
        `the view row ${at} holds no control named Threads right after Decisions`
      ).toEqual([PRESET_NAMES.decisions, PRESET_NAMES.threads]);

      await pressThreadsView(page);
      await expect(page, `the Threads control ${at} did not open /threads`).toHaveURL(
        endsWith(presetPath(key, "threads"))
      );
      await expect(threadsBox(page), `the Threads control ${at} drew no Threads tab`).toBeVisible();
      await expectActivePreset(page, PRESET_NAMES.threads);
      expect(
        new URL(page.url()).searchParams.get("section"),
        `Threads ${at} opens with another section than All`
      ).toBeNull();
      await expectListDrawn(page, `Threads ${at}`);
      await expectOnlyThreads(page, `Threads at rest ${at}`);
      const waiting = await waitingIds(page);
      expect(waiting.length, "the seed leaves nothing waiting on the reader").toBeGreaterThan(0);

      if (width >= TOOLBAR_FROM) {
        await presetToggle(page, "threads").click();
      } else {
        await presetChooser(page).click();
        await presetMenuItem(page, "conversation").click();
      }
      await expect(page, `the press that leaves Threads ${at} did not open Conversation`).toHaveURL(
        endsWith(presetPath(key, "conversation"))
      );
      await expect(threadsBox(page), `Conversation ${at} draws Threads`).toHaveCount(0);
      await expectThreadsCount(page, width, waiting.length);

      if (width >= TOOLBAR_FROM) await expectOpeningLanded(page);
      await chordTT(page);
      await expect(page, `t t did not open Threads ${at}`).toHaveURL(
        endsWith(presetPath(key, "threads"))
      );
      await expect(threadsBox(page)).toBeVisible();
      await chordTT(page);
      await expect(page, `t t in Threads did not return to Conversation ${at}`).toHaveURL(
        endsWith(presetPath(key, "conversation"))
      );

      await gotoIssue(page, presetPath(key, "dashboard"));
      await expectActivePreset(page, PRESET_NAMES.dashboard);
      await expect(composer(page), `Dashboard at rest draws the box ${at}`).toBeHidden();
      await expect(outlineEnd(page), `Dashboard at rest draws the read mark ${at}`).toHaveCount(0);
    }
    if (test.info().project.name === "iphone") return;
    await page.setViewportSize(viewportAt(DESKTOP_WIDTH));

    await gotoIssue(page, presetPath(key, "conversation"));
    await expectIssuePageDrawn(page);
    const remark = await focusRow(page, seed.comments.remark);
    await rowAct(remark, "reply").click();
    await expect(composerTarget(page), "Reply on the remark holds no target").toBeVisible();
    await pressThreadsView(page);
    await expect(threadsBox(page), "Threads with a held target").toBeVisible();
    await expect(
      composer(page),
      "Threads draws the box at the foot with a held target"
    ).toBeHidden();
    await expect(outlineEnd(page), "Threads draws the read mark with a held target").toHaveCount(0);

    await gotoIssue(page, threadsAt(key));
    const waiting = await waitingIds(page);
    const asks = await askIds(key);
    const answered: string[] = [];
    for (const id of waiting) {
      if (
        asks.has(id) &&
        !(await listMyReplies({ issue: key, state: "unread" })).rows?.some(
          (row) => row.thread_id === id
        )
      ) {
        answered.push(id);
        continue;
      }
      const marked = answerTo(page, "PUT", `/api/v1/me/threads/${id}/read`);
      await gotoIssue(page, threadsAt(key, id));
      await expect(openedThread(page, id).first()).toBeVisible();
      expect((await marked).status(), `the read mark of ${id} was not written`).toBeLessThan(300);
    }
    for (const id of answered) {
      await answerAsk(id, { expected_edited_at: null, selected: [], text: "Leave them out." });
    }
    await gotoIssue(page, presetPath(key, "conversation"));
    await expectIssuePageDrawn(page);
    await expect(
      presetCount(page, "threads"),
      "the Threads control draws a count at 0"
    ).toHaveCount(0);
    await expect(presetRow(page), "the Threads control draws its words at 0").not.toContainText(
      NEW_REPLIES
    );
  });
});

// SLOW(>=2s): the whole seed, then the list and a thread opened at five widths.
test("on the new page the Threads tab stands beside the open thread from 1024 px and alone below it with Back to the issue's threads, and neither the list nor an open thread scrolls sideways from 320 to 1920 px", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const opened = seed.messages.second;
    for (const width of SCROLL_WIDTHS) {
      const at = `at ${width} px`;
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, threadsAt(key));
      await expectListDrawn(page, `Threads ${at}`);
      await expectOneDirection(page, `the list ${at}`);
      await expect(threadPane(page), `Threads ${at} opens a thread with none chosen`).toHaveCount(
        0
      );
      await openThread(page, key, opened);
      await expect(threadsBox(page)).toHaveAttribute(
        "data-issue-threads",
        width >= SIDE_BY_SIDE_FROM ? "columns" : "single"
      );
      if (width >= SIDE_BY_SIDE_FROM) {
        await expect(threadsList(page), `the list leaves when a thread opens ${at}`).toBeVisible();
        const list = await threadsBox(page).locator("[data-issue-threads-scroller]").boundingBox();
        const pane = await threadsBox(page).locator("[data-issue-threads-pane]").boundingBox();
        expect(
          list !== null && pane !== null && list.x + list.width <= pane.x + 1,
          `the list does not stand at the left of the open thread ${at}`
        ).toBe(true);
      } else {
        await expect(
          threadsList(page),
          `the list and the thread both stand on screen ${at}`
        ).toHaveCount(0);
        await expect(backToThreads(page), `an open thread ${at} draws no Back`).toBeVisible();
      }
      await expectOneDirection(page, `an open thread ${at}`);
      if (width >= SIDE_BY_SIDE_FROM) {
        await page.goBack();
      } else {
        await backToThreads(page).click();
      }
      await expect(threadsList(page), `Back ${at} returns to no list`).toBeVisible();
      await expect(threadPane(page), `Back ${at} keeps the thread open`).toHaveCount(0);
    }
  });
});

// SLOW(>=2s): the whole seed, then every page of All drawn and read against the server's pages.
test("on the new page All merges the issue's comment, message and ask threads by last activity, 20 at a time under Show more, says how many are left once each kind is read to its end, and leaves out the daemon's threads and those between agents", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const expected = await sectionOrder(key, seed.project);
    expect(expected.length, "the seed gives All fewer than three pages").toBeGreaterThan(40);
    await gotoIssue(page, threadsAt(key));
    const drawn = await drawEveryPage(page, "All");
    expect(
      drawn.pages.flat(),
      "All's rows are not the server's threads in the order of their last activity"
    ).toEqual(expected);
    for (const [at, ids] of drawn.pages.entries()) {
      if (at < drawn.pages.length - 1) {
        expect(ids.length, `All's page ${at + 1} draws other than 20 rows`).toBe(20);
      }
    }
    expect(drawn.words[0], "the first Show more names a count while an older page is unread").toBe(
      "Show more"
    );
    let shown = 0;
    for (const [at, words] of drawn.words.entries()) {
      shown += drawn.pages[at]?.length ?? 0;
      const left = /^Show more \((\d+) left\)$/.exec(words)?.[1];
      if (left !== undefined) {
        expect(Number(left), `Show more under page ${at + 1} counts another number left`).toBe(
          expected.length - shown
        );
      } else {
        expect(words, `Show more under page ${at + 1}`).toBe("Show more");
      }
    }
    const every = drawn.pages.flat();
    expect(new Set(every).size, "All draws a thread twice").toBe(every.length);
    expect(every, "All draws no row of the open ask").toContain(seed.asks.open);
    expect(every.indexOf(seed.messages.second), "All puts the newest write first").toBeLessThan(
      every.indexOf(seed.messages.first)
    );
    for (const [id, what] of [
      [seed.messages.daemon, "the Legion daemon's thread"],
      [seed.comments.agentsTalk, "the agents' comments to each other"],
      [seed.comments.status, "the agent's status note"],
      [seed.messages.agents, "the thread between agents"],
    ] as const) {
      expect(every, `All draws ${what}`).not.toContain(id);
    }
  });
});

function readsOf(requests: ApiRequests, path: RegExp): URL[] {
  return requests.requests
    .filter((sent) => sent.method === "GET")
    .map((sent) => new URL(sent.path, "http://dispatch"))
    .filter((url) => path.test(url.pathname));
}

// SLOW(>=2s): the whole seed with the resolved question, then every page of each section drawn.
test("on the new page the Threads section is All, Mine, Waiting on me or Agents, and each lists its own threads from its own reads", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedWithResolved, async (page, seed) => {
    const key = seed.key;
    const resolved = seed.asks.resolved ?? "";
    const reads = watchApiRequests(page);
    await gotoIssue(page, threadsAt(key));
    await expectListDrawn(page, "All");
    const names = await threadsHead(page)
      .getByRole("group", { name: "Threads section" })
      .getByRole("button")
      .allTextContents();
    expect(
      names.map((name) => name.replace(/\s*\d+$/, "").trim()),
      "the sections are not drawn in the tab's order"
    ).toEqual(["All", "Mine", "Waiting on me", "Agents"]);
    await expect(threadsSection(page, "All")).toHaveAttribute("aria-pressed", "true");

    const unread = ((await listMyReplies({ issue: key, state: "unread" })).rows ?? []).filter(
      (row) => !isDaemon(row.root_author, seed.project)
    );
    reads.reset();
    await pickThreadsSection(page, /^Waiting on me/);
    const waiting = (await drawEveryPage(page, "Waiting on me")).pages.flat();
    const replyRows = await listedRows(page).evaluateAll(
      (rows, prefix) =>
        rows
          .map((row) => row.getAttribute("data-inbox-row") ?? "")
          .filter((id) => id.startsWith(prefix))
          .map((id) => id.slice(prefix.length)),
      REPLY_KEY
    );
    expect(
      [...replyRows].sort(),
      "Waiting on me's reply rows are not the reader's unread replies"
    ).toEqual(unread.map((row) => row.thread_id).sort());
    for (const id of waiting.filter((one) => !replyRows.includes(one))) {
      expect((await getAsk(id)).ask.state, `Waiting on me draws ${id}, which is no open ask`).toBe(
        "open"
      );
    }
    expect(waiting, "Waiting on me draws no row of the reader's remark").toContain(
      seed.comments.remark
    );
    expect(
      waiting.indexOf(seed.comments.remark),
      "Waiting on me draws the resolved question above the reader's remark"
    ).toBeLessThan(waiting.indexOf(resolved));
    expect(waiting, "Waiting on me draws no row of the first message thread").toContain(
      seed.messages.first
    );
    expect(waiting, "Waiting on me draws the third message thread").not.toContain(
      seed.messages.third
    );
    expect(waiting, "Waiting on me draws the Legion daemon's thread").not.toContain(
      seed.messages.daemon
    );

    const mine = await sectionOrder(key, seed.project, READER);
    reads.reset();
    await pickThreadsSection(page, "Mine");
    const mineDrawn = await drawEveryPage(page, "Mine");
    expect(
      mineDrawn.pages.flat(),
      "Mine is not the threads the reader wrote in, by last activity"
    ).toEqual(mine);
    expect(mine.length, "the seed gives Mine fewer than two pages").toBeGreaterThan(20);
    for (const [id, what] of [
      [seed.messages.first, "the first message thread"],
      [seed.messages.second, "the second message thread"],
      [seed.messages.fourth, "the fourth message thread"],
      [seed.comments.remark, "the reader's remark"],
    ] as const) {
      expect(mine, `Mine draws no row of ${what}`).toContain(id);
    }
    expect(mine, "Mine draws the thread another person began").not.toContain(seed.messages.third);
    const authored = readsOf(reads, /\/issues\/[^/]+\/(comments|messages|asks)$/);
    expect(
      authored.length > 0 && authored.every((url) => url.searchParams.get("author") === READER),
      "Mine reads a page with no author="
    ).toBe(true);

    const agents = (await routeThreads(key, "messages", { person: "none" })).map(
      (thread) => thread.id
    );
    reads.reset();
    await pickThreadsSection(page, "Agents");
    const agentsDrawn = (await drawEveryPage(page, "Agents")).pages.flat();
    expect(agentsDrawn, "Agents is not the server's threads between agents").toEqual(agents);
    expect(agentsDrawn, "Agents holds other than the thread between agents").toEqual([
      seed.messages.agents,
    ]);
    const routes = readsOf(reads, /\/issues\/[^/]+\/(comments|messages|asks)$/);
    expect(
      routes.some(
        (url) => url.pathname.endsWith("/messages") && url.searchParams.get("person") === "none"
      ),
      "Agents sends no read with person=none"
    ).toBe(true);
    expect(
      routes
        .filter((url) => !url.pathname.endsWith("/messages"))
        .filter((url) => url.searchParams.get("person") === "none")
        .map(String),
      "a read of comments or asks carries person=none"
    ).toEqual([]);
  });
});

// SLOW(>=2s): the whole seed, then at each width every page of All drawn and two threads opened.
test("on the new page each Threads row names its thread's first line and links to the thread, marks a thread with writes the reader has not read, and drops the mark once the reader opens a thread they wrote in @phone", async ({
  browser,
}) => {
  test.setTimeout(420_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const threads = await allThreads(key);
    const asks = await askIds(key);
    const unread = (row: Locator) => row.locator('[aria-label="Unread"]');
    for (const width of rowWidths()) {
      const at = `at ${width} px`;
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, threadsAt(key));
      const drawn = (await drawEveryPage(page, `All ${at}`)).pages.flat();
      for (const id of drawn) {
        const thread = threads.get(id);
        expect(thread, `${id} ${at} is no thread of the server's pages`).toBeDefined();
        if (thread === undefined || asks.has(id)) continue;
        const row = rowOf(page, id, asks);
        const where = `the row of ${id} ${at}`;
        const title = row.locator("a[data-inbox-owner]");
        await expect(title, `${where} is not one link to its thread`).toHaveCount(1);
        const kind = thread.route === "comments" ? "comment" : "message";
        await expect(title, `${where} links elsewhere`).toHaveAttribute(
          "href",
          endsWith(buildIssuePath({ id, key, kind }))
        );
        const root = thread.entries[0]?.body ?? "";
        const firstLine =
          root
            .split("\n")
            .map((line) => line.trim())
            .find((line) => line !== "") ?? "";
        await expect(title, `${where} draws another first line`).toHaveText(firstLine);
      }
      await expect(threadsList(page), `a row ${at} names a session by its id`).not.toContainText(
        "legion-daemon:"
      );

      const first = rowOf(page, seed.messages.first, asks);
      await expect(
        unread(first),
        `the first message thread ${at} draws no mark of the replies the reader has not read`
      ).toHaveCount(1);
      await expect(
        unread(rowOf(page, seed.messages.note, asks)),
        `the agent's note ${at}, read before the last writes, draws a mark`
      ).toHaveCount(0);
      if (width === rowWidths()[0]) {
        const marked = answerTo(page, "PUT", `/api/v1/me/threads/${seed.messages.first}/read`);
        await openThread(page, key, seed.messages.first);
        await marked;
        await gotoIssue(page, threadsAt(key));
        await expectListDrawn(page, `All ${at}`);
        await expect(
          unread(rowOf(page, seed.messages.first, asks)),
          `the first message thread keeps its mark ${at} once opened`
        ).toHaveCount(0);
      }
    }

    await putIssueState(key, { last_read_seq: 0 });
    await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
    const third = rowOf(page, seed.messages.third, asks);
    await gotoIssue(page, `${threadsAt(key)}&q=${encodeURIComponent("How many rows")}`);
    await expect(third, "the search lists no third message thread").toHaveCount(1);
    await expect(
      unread(third),
      "a thread the reader took no part in draws no mark of the writes since the issue was read"
    ).toHaveCount(1);
  });
});

// SLOW(>=2s): the whole seed, then every page of All drawn, four threads opened and one reply sent.
test("on the new page a reply with a quote is a turn of its post's thread with no row of its own, and an open thread of Conversation links to it there", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const { comments, messages } = seed;
    await gotoIssue(page, threadsAt(key));
    const every = (await drawEveryPage(page, "All")).pages.flat();
    for (const [quote, post] of [
      [comments.postQuote, comments.post],
      [messages.quotingReply, messages.quoting],
      [comments.textQuote, comments.text],
    ] as const) {
      expect(every, `the reply with a quote ${quote} begins a row`).not.toContain(quote);
      expect(every, `the thread ${post} of the reply with a quote draws no row`).toContain(post);
    }

    const threads = await allThreads(key);
    for (const [id, link] of [
      [comments.post, `${buildIssuePath({ key, kind: "issue" })}?comment=${comments.post}`],
      [messages.quoting, `${buildIssuePath({ key, kind: "issue" })}?message=${messages.quoting}`],
      [comments.text, undefined],
    ] as const) {
      await gotoIssue(page, threadsAt(key, id));
      await expect(openedThread(page, id).first()).toBeVisible();
      await unfoldTurns(page);
      const written = threads.get(id)?.entries.map((entry) => entry.id) ?? [];
      expect(written.length, `${id} is no thread of the server's pages`).toBeGreaterThan(0);
      await expect
        .poll(async () => [...(await turnIds(page))].sort(), {
          message: `the thread ${id} draws other turns than its root and every reply`,
        })
        .toEqual([...written].sort());
      const conversation = threadsBox(page).locator("[data-thread-conversation-link]");
      if (link === undefined) {
        await expect(conversation, `the thread on text ${id} links to Conversation`).toHaveCount(0);
        await expect(
          threadPane(page),
          `the thread on text ${id} draws no words it quotes`
        ).toContainText("merges them by last activity");
      } else {
        await expect(conversation, `the thread ${id} draws no link to Conversation`).toHaveText(
          "Open in Conversation"
        );
        await expect(conversation).toHaveAttribute("href", link);
      }
    }

    await gotoIssue(page, threadsAt(key, comments.post));
    await expect(openedThread(page, comments.post).first()).toBeVisible();
    const reply = await sendReply(page, "Fifty would scroll.", `/api/v1/issues/${key}/comments`);
    await page.reload();
    await unfoldTurns(page);
    await expect(
      openedThread(page, reply.id),
      "the reply sent in the post's thread is not drawn in it after a reload"
    ).toBeVisible();
    const stored = (await getComment(comments.post)).replies?.find((one) => one.id === reply.id);
    expect(stored, "the reply is stored in another thread").toBeDefined();

    for (const post of [comments.post, messages.quoting]) {
      await gotoIssue(page, threadsAt(key, post));
      await threadsBox(page).locator("[data-thread-conversation-link]").click();
      await expectActivePreset(page, PRESET_NAMES.conversation);
      await expectOpeningLanded(page);
      await expect(
        nodeRow(page, post).first(),
        `the link of ${post} opens no view that draws it`
      ).toBeVisible();
      await expect
        .poll(() => focusedNodeId(page), {
          message: `the link of the thread ${post} does not focus it in Conversation`,
        })
        .toBe(post);
    }
  });
});

// SLOW(>=2s): the whole seed, then at each width two threads opened and a reply sent from the box.
test("on the new page an open thread draws every turn once in time order with one reply box at its foot, Edit only on the reader's own comments, and marks only that thread read @phone", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const { first } = seed.messages;
    const reads = watchApiRequests(page);
    for (const width of rowWidths()) {
      const at = `at ${width} px`;
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, threadsAt(key));
      await expectListDrawn(page, `All ${at}`);
      const opened = new Set<string>();
      const thread = (await allThreads(key)).get(first);
      expect(thread, "the first message thread is in no page of All").toBeDefined();
      if (thread === undefined) return;
      const marked =
        width === rowWidths()[0] ? answerTo(page, "PUT", `/api/v1/me/threads/${first}/read`) : null;
      await openThread(page, key, first);
      opened.add(first);
      if (width < SIDE_BY_SIDE_FROM) {
        await expect(threadsList(page), `the thread ${at} stands beside the list`).toHaveCount(0);
      }
      await unfoldTurns(page);
      const inTime = [...thread.entries]
        .sort((one, two) => compareTimestamps(one.at, two.at))
        .map((entry) => entry.id);
      await expect
        .poll(() => turnIds(page), {
          message: `the thread ${at} draws its turns out of time order`,
        })
        .toEqual(inTime);
      await expect(
        threadReplyBox(page),
        `the thread ${at} draws other than one reply box`
      ).toHaveCount(1);
      await expect(
        threadPane(page).locator("[data-comment-edit]"),
        `a message ${at} carries Edit`
      ).toHaveCount(0);
      if (marked !== null) await marked;

      const atFoot = await sendReply(page, `At the foot ${at}.`, `/api/v1/issues/${key}/messages`);
      expect(atFoot.sent.in_reply_to, `the box at the foot ${at} answers another entry`).toBe(
        first
      );
      await page.reload();
      await unfoldTurns(page);
      await expect(openedThread(page, atFoot.id)).toBeVisible();
      expect((await turnIds(page)).at(-1), `the reply ${at} is not drawn last`).toBe(atFoot.id);
      const stored = (await getMessage(key, first)).replies ?? [];
      expect(
        stored.find((one) => one.id === atFoot.id)?.in_reply_to,
        "the reply is stored answering another entry"
      ).toBe(first);

      await gotoIssue(page, threadsAt(key, seed.comments.remark));
      await expect(openedThread(page, seed.comments.remark).first()).toBeVisible();
      opened.add(seed.comments.remark);
      await unfoldTurns(page);
      await expect
        .poll(
          () =>
            threadPane(page)
              .locator("[data-comment-edit]")
              .evaluateAll((edits) => edits.map((edit) => edit.getAttribute("data-comment-edit"))),
          { message: `Edit ${at} stands on other comments than the reader's remark` }
        )
        .toEqual([seed.comments.remark]);

      const puts = reads.requests
        .filter((sent) => sent.method === "PUT")
        .map(
          (sent) =>
            /^\/api\/v1\/me\/threads\/([^/]+)\/read$/.exec(
              new URL(sent.path, "http://dispatch").pathname
            )?.[1]
        )
        .filter((id) => id !== undefined);
      expect(
        puts.filter((id) => !opened.has(id)),
        `Threads ${at} writes a read mark for a thread it did not open`
      ).toEqual([]);
      if (marked !== null) {
        expect(puts, "opening the first message thread writes no read mark").toContain(first);
      }
      reads.reset();
    }
  });
});

// SLOW(>=2s): the whole seed, then the open ask opened and answered in its card.
test("on the new page an open ask opened in Threads draws its card with its replies and one answer box, and the answered ask keeps one reply box", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const ask = seed.asks.open;
    const asks = await askIds(key);
    const thread = (await allThreads(key)).get(ask);
    expect(thread, "the open ask is in no page of All").toBeDefined();
    await gotoIssue(page, threadsAt(key));
    await expectListDrawn(page, "All");
    await openThread(page, key, ask, asks);
    const card = threadPane(page).locator(`article[data-ask-card="${ask}"]`);
    await expect(card, "the open ask is drawn by no card").toHaveCount(1);
    for (const entry of thread?.entries.slice(1) ?? []) {
      await expect(
        threadPane(page).getByText(entry.body, { exact: true }).first(),
        `the open ask draws no reply ${entry.id}`
      ).toBeVisible();
    }
    await expect(
      threadPane(page).locator("[data-ask-answer]"),
      "the open ask draws other than one answer box"
    ).toHaveCount(1);
    await card.locator("[data-ask-answer]").fill("Yes, leave them out.");
    await card.locator("[data-ask-action]").click();
    await expect
      .poll(async () => (await getAsk(ask)).ask.state, {
        message: "the answer did not settle the ask",
      })
      .not.toBe("open");
    await expect(
      threadReplyBox(page),
      "the answered ask's thread draws other than one reply box"
    ).toHaveCount(1);
  });
});

// SLOW(>=2s): the whole seed with two parties, then New thread opened twice, each send read back.
test("on the new page New thread sends a message to an agent it chooses, and the agent's reply comes back in that thread @phone", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  await phase(browser, seedWithParties, async (page, seed) => {
    const key = seed.key;
    const width = rowWidths()[0] ?? DESKTOP_WIDTH;
    await page.setViewportSize(viewportAt(width));
    const parties = await chooserParties(key);
    const live = parties.find((party) => party.target === "role:planner");
    const stopped = parties.find(
      (party) => party.target.startsWith("role:") && party.capabilities.length === 0
    );
    expect(live, "the seed's live planner holds no role the chooser offers").toBeDefined();
    expect(stopped, "the seed holds no role that no live session holds").toBeDefined();
    if (live === undefined || stopped === undefined) return;
    await gotoIssue(page, threadsAt(key));
    await expectListDrawn(page, "All");

    for (const [party, delivery] of [
      [live, "steer"],
      [stopped, "aside"],
    ] as const) {
      const words = `A new thread to ${party.title}.`;
      if (width < SIDE_BY_SIDE_FROM && (await backToThreads(page).count()) > 0) {
        await backToThreads(page).click();
      }
      await expect(newThreadButton(page), "Threads draws no New thread").toBeVisible();
      await newThreadButton(page).click();
      await expect(newThreadPane(page), "New thread opens nothing").toBeVisible();
      await expect(threadKind(page, "Comment")).toHaveAttribute("aria-pressed", "true");
      await threadKind(page, "Message").click();
      const box = newThreadPane(page).getByRole("textbox", { exact: true, name: "Message" });
      await expect(box, "Message puts no caret in its box").toBeFocused();

      const chooser = newThreadPane(page).getByRole("listbox", { exact: true, name: "Agent" });
      await expect(chooser.getByRole("option").first()).toBeVisible();
      const offered = await chooser
        .getByRole("option")
        .evaluateAll((options) =>
          options.map((option) => option.getAttribute("data-thread-party") ?? "")
        );
      expect(
        offered.filter((target) => !/^(role|session):/.test(target)),
        "New thread offers a choice that is not an agent"
      ).toEqual([]);
      expect(
        [...offered].sort(),
        "New thread's chooser lists other parties than the picker"
      ).toEqual(parties.map((one) => one.target).sort());
      const filter = newThreadPane(page).getByRole("combobox", {
        exact: true,
        name: "Filter agents",
      });
      await filter.fill(live.title);
      await expect
        .poll(
          async () => {
            const names = await chooser.getByRole("option").allTextContents();
            return (
              names.length > 0 &&
              names.every((name) => name.toLowerCase().includes(live.title.toLowerCase()))
            );
          },
          { message: "the chooser's filter keeps a party it does not match" }
        )
        .toBe(true);
      await filter.fill("");
      const send = newThreadPane(page).getByRole("button", { exact: true, name: "Send" });
      await expect(send, "Send is offered with no agent chosen").toBeDisabled();
      const option = chooser.locator(`[data-thread-party="${party.target}"]`);
      await option.click();
      await expect(option).toHaveAttribute("aria-selected", "true");
      await expect(send, "Send is offered with no words").toBeDisabled();
      await box.fill(words);
      await expect(send, "Send is not offered once an agent and words are there").toBeEnabled();

      const answered = answerTo(page, "POST", `/api/v1/issues/${key}/messages`);
      await send.click();
      const response = await answered;
      expect(response.status(), "New thread's send was not stored").toBe(201);
      const sent: Record<string, unknown> = response.request().postDataJSON();
      expect(sent, "New thread sent another message").toMatchObject({
        body: words,
        target: party.target,
      });
      expect(sent.in_reply_to ?? null, "New thread's message answers a thread").toBeNull();
      const id = await createdId(response);
      await expect
        .poll(() => new URL(page.url()).pathname, {
          message: "the new thread is not opened at its address",
        })
        .toBe(threadsPathOf(key, id));
      await expect(openedThread(page, id).first()).toBeVisible();
      const stored = await getMessage(key, id);
      expect(stored.message.target, "the stored message names another target").toBe(party.target);
      if (party === stopped) {
        expect(
          stored.message.deliveries?.find((attempt) => attempt.attempt === 1)?.delivery,
          "the stored message carries another delivery"
        ).toBe(delivery);
      }

      const reply = await createMessage(
        key,
        { body: "On my way.", in_reply_to: id },
        { actor: PLANNER, as: "agent" }
      );
      await expect(
        openedThread(page, reply.id),
        "the agent's reply is not drawn in the thread"
      ).toBeVisible();

      if (width < SIDE_BY_SIDE_FROM) await backToThreads(page).click();
      for (const section of ["All", "Mine"] as const) {
        await pickThreadsSection(page, section);
        await expect
          .poll(async () => (await drawnIds(page))[0], {
            message: `the new thread is not the first row of ${section}`,
          })
          .toBe(id);
      }
      await pickThreadsSection(page, "All");
      if (party === live) {
        await page.goto("/");
        await expect(
          page.locator(`[data-inbox-row="${replyRowId(id)}"]`),
          "the new thread with the agent's reply is not on the reader's Inbox"
        ).toBeVisible();
        await gotoIssue(page, threadsAt(key));
        await expectListDrawn(page, "All");
      }
    }
  });
});

test.skip("on the new page New thread sends a message to an agent it chooses, and the agent's reply comes back in that thread: the new thread is no row of the outline @owed", {
  annotation: {
    description:
      "Owed on INFRA-1196: on main the outline can draw a new thread's message as one of its rows.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedWithParties, async (page, seed) => {
    await gotoIssue(page, threadsAt(seed.key));
    await expectListDrawn(page, "All");
    await newThreadButton(page).click();
    await threadKind(page, "Message").click();
    await newThreadPane(page)
      .getByRole("listbox", { exact: true, name: "Agent" })
      .locator('[data-thread-party="role:planner"]')
      .click();
    await newThreadPane(page)
      .getByRole("textbox", { exact: true, name: "Message" })
      .fill("No row of the outline.");
    const answered = answerTo(page, "POST", `/api/v1/issues/${seed.key}/messages`);
    await newThreadPane(page).getByRole("button", { exact: true, name: "Send" }).click();
    const id = await createdId(await answered);
    await gotoIssue(page, presetPath(seed.key, "conversation"));
    await expectIssuePageDrawn(page);
    await expect(nodeRow(page, id), "New thread's message is a row of the outline").toHaveCount(0);
  });
});

// SLOW(>=2s): the whole seed and one more issue, then eleven loads of thread addresses and a thread
// closed by Back and by Escape.
test("on the new page /threads, /threads/<id> and the address of a message only Threads draws open Threads at that thread, another issue's or an unknown thread says so, and Back and Escape act as in the Inbox", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const seedWithElsewhere = async () => {
    const seed = await seedThreads();
    const there = await createIssue({ project: seed.project, title: "Another issue's thread" });
    const elsewhere = await createComment(there.key, { body: "A thread of another issue." });
    return { elsewhere: elsewhere.id, seed, there: there.key };
  };
  await phase(browser, seedWithElsewhere, async (page, { elsewhere, seed, there }) => {
    const key = seed.key;
    const reads = watchApiRequests(page);
    await gotoIssue(page, threadsAt(key));
    await expect(threadsBox(page)).toBeVisible();
    expect(
      new URL(page.url()).searchParams.get("section"),
      "/threads opens with All off"
    ).toBeNull();
    await expect(threadPane(page), "/threads opens a thread").toHaveCount(0);

    for (const { address, record } of [
      { address: threadsAt(key, seed.asks.open), record: seed.asks.open },
      { address: threadsAt(key, seed.comments.remark), record: seed.comments.remark },
      { address: threadsAt(key, seed.messages.first), record: seed.messages.first },
      { address: threadsAt(key, seed.comments.postQuote), record: seed.comments.post },
      { address: threadsAt(key, seed.messages.agents), record: seed.messages.agents },
      { address: threadsAt(key, seed.messages.note), record: seed.messages.note },
    ]) {
      await gotoIssue(page, address);
      await expect
        .poll(() => new URL(page.url()).pathname, { message: `${address} opens another address` })
        .toBe(threadsPathOf(key, record));
      await expect(
        openedThread(page, record).first(),
        `${address} opens another thread`
      ).toBeVisible();
    }
    for (const { focus, record } of [
      { focus: seed.messages.agentsReply, record: seed.messages.agents },
      { focus: seed.messages.note, record: seed.messages.note },
    ]) {
      const address = buildIssuePath({ id: focus, key, kind: "message" });
      await gotoIssue(page, address);
      await expect
        .poll(() => new URL(page.url()).pathname, { message: `${address} opens no thread` })
        .toBe(threadsPathOf(key, record));
      await expect(openedThread(page, focus).first()).toBeVisible();
      await expect
        .poll(() => focusInside(openedThread(page, focus).first()), {
          message: `${address} does not focus its message`,
        })
        .toBe(true);
    }

    const outlinePath = buildIssuePath({ id: seed.messages.first, key, kind: "message" });
    await gotoIssue(page, outlinePath);
    await expect(
      threadsBox(page),
      `${outlinePath} opens Threads where the outline draws it`
    ).toHaveCount(0);
    await expectActivePreset(page, PRESET_NAMES.conversation);
    await expectOpeningLanded(page);
    await expect
      .poll(() => focusedNodeId(page), {
        message: `${outlinePath} does not focus its row in the outline`,
      })
      .toBe(seed.messages.first);
    const daemonPath = buildIssuePath({ id: seed.messages.daemon, key, kind: "message" });
    await gotoIssue(page, daemonPath);
    await expect(
      threadsBox(page),
      `${daemonPath} opens Threads where the history draws it`
    ).toHaveCount(0);
    await expect(marginShell(page), `${daemonPath} does not open Details`).toBeVisible();
    const turn = historyItem(page, seed.messages.daemon);
    await expect(turn, `${daemonPath} does not mark its turn in the history`).toHaveAttribute(
      "aria-current",
      "true"
    );
    await expect(turn, `${daemonPath} leaves its turn off screen`).toBeInViewport();

    await gotoIssue(page, threadsAt(key, elsewhere));
    await expect(threadPaneNote(page)).toHaveText(
      `That thread is not on this issue. It is on ${there}.`
    );
    await expect(threadReplyBox(page)).toHaveCount(0);
    await gotoIssue(page, threadsAt(key, "00000000-0000-4000-8000-000000000000"));
    await expect(threadPaneNote(page)).toHaveText("That thread is not on this issue.");
    reads.reset();
    await gotoIssue(page, threadsAt(key, "not-a-thread"));
    await expect(threadsBox(page)).toBeVisible();
    await expect(threadReplyBox(page), "/threads/not-a-thread opens a thread").toHaveCount(0);
    await expectListDrawn(page, "/threads/not-a-thread");
    expect(
      reads.requests.filter((sent) => sent.path.includes("/not-a-thread")).map((sent) => sent.path),
      "an id that is no UUID is looked up"
    ).toEqual([]);

    const target = seed.comments.remark;
    await gotoIssue(page, threadsAt(key));
    await expectListDrawn(page, "All");
    await openThread(page, key, target);
    await page.goBack();
    await expect
      .poll(() => new URL(page.url()).pathname, { message: "Back does not return to the list" })
      .toBe(threadsPathOf(key));
    await expect(threadPane(page)).toHaveCount(0);

    await openThread(page, key, target);
    const scroller = threadPane(page).getByTestId("inbox-pane-scroller");
    await threadReplyBox(page).click();
    await threadReplyBox(page).pressSequentially("Words kept.");
    await page.keyboard.press("Escape");
    await expect(threadReplyBox(page), "Escape in a box takes the caret out").toBeFocused();
    await expect(threadReplyBox(page), "Escape in a box loses its words").toHaveValue(
      "Words kept."
    );
    await scroller.focus();
    await page.keyboard.press("Escape");
    await expect(
      threadRow(page, target),
      "Escape beside the list gives the focus to the open thread's row"
    ).toBeFocused();
    await expect(scroller, "Escape beside the list closes the thread").toBeVisible();

    await page.setViewportSize(viewportAt(PHONE_WIDTH));
    await gotoIssue(page, threadsAt(key));
    await expectListDrawn(page, "All on a phone");
    await openThread(page, key, target);
    await scroller.focus();
    await page.keyboard.press("Escape");
    await expect
      .poll(() => new URL(page.url()).pathname, {
        message: "Escape on a phone does not return to the list",
      })
      .toBe(threadsPathOf(key));
    await expect(threadRow(page, target), "the closed thread's row takes the focus").toBeFocused();
  });
});

test.skip("on the new page /threads, /threads/<id> and the address of a message only Threads draws open Threads at that thread: a message's context row opens its thread in Threads @owed", {
  annotation: {
    description: "Owed on INFRA-1196: on main the outline draws no context row for a message.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedThreads, async (page, seed) => {
    await gotoIssue(page, presetPath(seed.key, "conversation"));
    await expectIssuePageDrawn(page);
    const context = issuePage(page).locator("[data-node-row][data-node-context]").first();
    await expect(context, "the outline draws no context row of a message").toBeVisible();
    const id = (await context.getAttribute("data-node-id")) ?? "";
    await context.getByRole("link").first().click();
    await expect(threadsBox(page), "a message's context row opens no Threads").toBeVisible();
    await expect(
      openedThread(page, id),
      "the context row opens no thread holding its message"
    ).toHaveCount(1);
  });
});

test.skip("on the new page /threads, /threads/<id> and the address of a message only Threads draws open Threads at that thread: a comment on text opens by INFRA-5706's rule @owed", {
  annotation: {
    description:
      "Owed on INFRA-1196: on main the address of a comment on text opens no margin thread of that comment.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedThreads, async (page, seed) => {
    const path = buildIssuePath({ id: seed.comments.text, key: seed.key, kind: "comment" });
    await gotoIssue(page, path);
    await expect(threadsBox(page), `${path} opens Threads where a view draws its node`).toHaveCount(
      0
    );
    await expect(
      issuePage(page).locator("[data-text-margin]").getByText("Is a tie broken by the id?"),
      `${path} opens no margin thread of the comment`
    ).toBeVisible();
  });
});

// SLOW(>=2s): the whole seed, then every page of each section drawn, and the outline read.
test("on the new page an agent's note and a thread between agents are drawn in Threads and nowhere else on the page", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const { comments, messages } = seed;
    await gotoIssue(page, threadsAt(key));
    const drawn = new Map<string, string[]>();
    for (const section of ["All", "Mine", "Waiting on me", "Agents"] as const) {
      await pickThreadsSection(page, section === "Waiting on me" ? /^Waiting on me/ : section);
      drawn.set(section, (await drawEveryPage(page, section)).pages.flat());
    }
    expect(drawn.get("All"), "All draws no row of the agent's note").toContain(messages.note);
    expect(drawn.get("Agents"), "Agents draws no row of the thread between agents").toContain(
      messages.agents
    );
    for (const [section, ids] of drawn) {
      if (section !== "All") {
        expect(ids, `${section} draws the agent's note`).not.toContain(messages.note);
      }
      if (section !== "Agents") {
        expect(ids, `${section} draws the thread between agents`).not.toContain(messages.agents);
      }
      for (const [id, what] of [
        [messages.daemon, "the Legion daemon's thread"],
        [comments.agentsTalk, "the agents' comments to each other"],
        [comments.status, "the agent's status note"],
      ] as const) {
        expect(ids, `${section} draws ${what}`).not.toContain(id);
      }
    }
    await gotoIssue(page, presetPath(key, "conversation"));
    await expectIssuePageDrawn(page);
    await expect(nodeRow(page, messages.note), "the outline draws the agent's note").toHaveCount(0);
    await expect(
      nodeRow(page, messages.agents),
      "the outline draws the thread between agents"
    ).toHaveCount(0);
  });
});

test("an agent's note and a thread between agents are drawn in Threads and nowhere else on the page: the history in Details", async ({
  browser,
}) => {
  await phase(browser, seedThreads, async (page, seed) => {
    await gotoIssue(page, presetPath(seed.key, "conversation"));
    await expectIssuePageDrawn(page);
    await openDetails(page);
    await expect(
      panelEntry(page, "Planning started."),
      "the history holds no daemon's thread"
    ).toBeVisible();
    await expect(
      panelEntry(page, "Status: the plan is written."),
      "the history holds no agents' post"
    ).toBeVisible();
    await expect(
      panelEntry(page, "The planner reads the spec before it writes the plan."),
      "the history holds the agent's note"
    ).toHaveCount(0);
    await expect(
      panelEntry(page, "Which reads does the list send?"),
      "the history holds the thread between agents"
    ).toHaveCount(0);
  });
});

const ROWS_SEEN = "threadsRowsSeen";

interface RowsSeen {
  readonly observer: MutationObserver;
  readonly seen: string[][];
}

async function watchListRows(page: Page): Promise<void> {
  await page.evaluate((key) => {
    const seen: string[][] = [];
    const read = () =>
      [...document.querySelectorAll("[data-issue-threads] [data-inbox-row]")].map(
        (element) => element.getAttribute("data-inbox-row") ?? ""
      );
    const observer = new MutationObserver(() => seen.push(read()));
    observer.observe(document.body, { characterData: true, childList: true, subtree: true });
    const held = window as unknown as Record<string, RowsSeen>;
    held[key] = { observer, seen };
  }, ROWS_SEEN);
}

async function seenListRows(page: Page): Promise<string[][]> {
  const keys = await page.evaluate((key) => {
    const held = window as unknown as Record<string, RowsSeen | undefined>;
    held[key]?.observer.disconnect();
    return held[key]?.seen ?? [];
  }, ROWS_SEEN);
  return keys.map((drawn) => drawn.map(threadIdOf));
}

// SLOW(>=2s): the whole seed, then All's second page drawn, a thread of it opened, an agent's
// reply written under it and one of the reader's sent.
test("on the new page a write that lands while Threads is open is drawn with no reload, and the rows paged to stay", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const threads = await allThreads(key);
    const expected = await sectionOrder(key, seed.project);
    const target = expected
      .slice(20, 40)
      .find((id) => threads.get(id)?.route === "comments" && id !== seed.comments.remark);
    expect(target, "the seed puts no comment thread on All's second page").toBeDefined();
    if (target === undefined) return;
    await gotoIssue(page, threadsAt(key));
    await expectListDrawn(page, "All");
    await threadsMore(page).click();
    await expect.poll(() => listedRows(page).count()).toBeGreaterThanOrEqual(40);
    const paged = await drawnIds(page);
    expect(paged, "All's second page is not the server's").toEqual(expected.slice(0, 40));
    await openThread(page, key, target);
    const secondPage = paged.slice(20);
    let replyId = "";
    let seen: string[][] = [];
    await watchListRows(page);
    try {
      const reply = await createComment(
        key,
        { body: "A reply while the list is open.", reply_to: target },
        { actor: REVIEWER, as: "agent" }
      );
      replyId = reply.id;
      await expect
        .poll(async () => (await drawnIds(page))[0], {
          message: "the thread of an agent's new reply does not move to the list's top",
        })
        .toBe(target);
    } finally {
      seen = await seenListRows(page);
    }
    expect(seen.length, "the list drew nothing as the agent's reply landed").toBeGreaterThan(0);
    for (const drawn of seen) {
      expect(
        secondPage.filter((id) => !drawn.includes(id)),
        "a row of the second page left the list while the agent's reply landed"
      ).toEqual([]);
    }
    await unfoldTurns(page);
    await expect(openedThread(page, replyId), "the open thread draws no new reply").toBeVisible();

    const own = await sendReply(page, "My own reply.", `/api/v1/issues/${key}/comments`);
    await unfoldTurns(page);
    await expect(
      openedThread(page, own.id),
      "the open thread draws no reply of the reader's"
    ).toBeVisible();
    await expect.poll(async () => (await drawnIds(page))[0]).toBe(target);
    const afterOwn = await drawnIds(page);
    expect(
      paged.filter((id) => !afterOwn.includes(id)),
      "the rows paged to are gone after the reader's write"
    ).toEqual([]);
  });
});

function threadLookups(requests: ApiRequests, key: string, ids: ReadonlySet<string>): string[] {
  return requests.requests
    .filter((sent) => sent.method === "GET")
    .map((sent) => new URL(sent.path, "http://dispatch").pathname)
    .filter((path) => {
      const id =
        /^\/api\/v1\/(?:asks|comments|messages)\/([^/]+)$/.exec(path)?.[1] ??
        new RegExp(`^/api/v1/issues/${literal(key)}/(?:comments|messages)/([^/]+)$`).exec(
          path
        )?.[1];
      return id !== undefined && ids.has(id);
    });
}

// SLOW(>=2s): the whole seed, then a cold load of /threads read until it settles and two rows opened.
test("on the new page a cold load of Threads reads one page of each kind of thread and none for each row, in at most 40 requests, and opening a row reads only that thread", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const cold = await page.context().newPage();
    const reads = await watchLoad(cold);
    await expectNothingLater(cold, reads, async () => {
      await gotoIssue(cold, threadsAt(key));
      await expectListDrawn(cold, "a cold load of /threads");
    });
    const lists = readsOf(reads, /^\/api\/v1\/issues\/[^/]+\/(asks|comments|messages)$/);
    for (const kind of ["asks", "comments", "messages"]) {
      const firstPages = lists.filter(
        (url) =>
          url.pathname.endsWith(`/${kind}`) &&
          url.searchParams.get("limit") === "20" &&
          !url.searchParams.has("before")
      );
      expect(firstPages.length, `a cold load of /threads sends other than one ${kind} page`).toBe(
        1
      );
    }
    expect(
      lists.filter((url) => url.searchParams.has("before")).map(String),
      "a cold load of /threads reads an older page"
    ).toEqual([]);
    const rows = new Set(await drawnIds(cold));
    expect(threadLookups(reads, key, rows), "a cold load of /threads reads a row's thread").toEqual(
      []
    );
    expect(
      reads.total(),
      `a cold load of /threads sent more than ${COLD_LOAD_AT_MOST} requests under /api/: ${JSON.stringify(reads.byRoute())}`
    ).toBeLessThanOrEqual(COLD_LOAD_AT_MOST);

    for (const thread of [seed.messages.first, seed.comments.remark]) {
      reads.reset();
      await openThread(cold, key, thread);
      await cold.clock.runFor(2_000);
      const others = new Set([...rows].filter((id) => id !== thread));
      expect(
        threadLookups(reads, key, others),
        `opening ${thread} reads another row's thread`
      ).toEqual([]);
      expect(
        reads.requests
          .filter((sent) => sent.method === "PUT")
          .map((sent) => new URL(sent.path, "http://dispatch").pathname)
          .filter((path) => path !== `/api/v1/me/threads/${thread}/read`),
        `opening ${thread} writes another mark than its own read mark`
      ).toEqual([]);
      await cold.goBack();
      await expect(threadPane(cold)).toHaveCount(0);
    }
    await cold.close();
  });
});

// SLOW(>=2s): the whole seed and one more issue opened on today's page, then two loads of
// /threads addresses and the Dashboard.
test("with the setting off, today's page draws for /threads what main draws", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const seed = await seedThreads();
  const earlier = await createIssue({ project: seed.project, title: "An issue opened before" });
  const context = await asUser(browser, READER);
  try {
    const first = await context.newPage();
    await first.setViewportSize(viewportAt(DESKTOP_WIDTH));
    const firstTraffic = watchApiRequests(first);
    await first.goto(`/issues/${earlier.key}`);
    await expectQueriesSettled(first, firstTraffic, () =>
      expect(
        first.getByTestId("margin-sheet"),
        "the earlier issue's page draws no review column"
      ).toBeVisible()
    );
    await first.close();
    for (const path of [threadsPathOf(seed.key), threadsPathOf(seed.key, seed.messages.first)]) {
      const page = await context.newPage();
      await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
      const traffic = watchApiRequests(page);
      const margin = page.getByTestId("margin-sheet");
      const bar = page.getByRole("dialog", { name: "Search" });
      const recent = bar.getByRole("group", { name: "Recent" });
      await page.goto(path);
      await expect(
        page.getByRole("heading", { level: 1 }),
        `today's page draws for ${path} other than main's page not found`
      ).toHaveText("Page not found");
      await expect(page.locator("[data-issue-page]"), `${path} draws the new page`).toHaveCount(0);
      await expectQueriesSettled(page, traffic, () =>
        expect(page.getByRole("heading", { level: 1 })).toHaveText("Page not found")
      );
      await expect(
        margin,
        "the shell draws the margin column beside the not-found page of a /threads address"
      ).toHaveCount(0);
      await page.keyboard.press("Control+k");
      await expect(
        recent.getByRole("option", { name: new RegExp(`^${earlier.key}(?:\\s|$)`) }),
        `the bar over ${path} lists no earlier recent item`
      ).toHaveCount(1);
      await expect(
        recent.getByRole("option", { name: new RegExp(`^${seed.key}(?:\\s|$)`) }),
        `${path} adds ${seed.key} to Recents`
      ).toHaveCount(0);
      await expect(
        bar.getByTestId("search-scope"),
        `the search bar opened over ${path} acts on an issue`
      ).toHaveCount(0);
      await page.keyboard.press("Escape");
      await expect(bar, "Escape leaves the search bar open").toHaveCount(0);
      await page.close();
    }

    const page = await context.newPage();
    await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
    await page.goto(`/issues/${seed.key}/dashboard`);
    const panel = page.locator("#issue-dashboard-panel");
    await expect(panel, "today's page draws no Dashboard panel").toBeVisible();
    const waiting = panel.getByRole("region", { exact: true, name: "Waiting on you" });
    await expect(waiting).toBeVisible();
    const next = waiting.getByRole("button", { name: /^Show the next five/ });
    while ((await next.count()) > 0) {
      await next.click();
    }
    for (const [id, kind] of [
      [seed.messages.first, "message"],
      [seed.comments.remark, "comment"],
    ] as const) {
      const address = buildIssuePath({ id, key: seed.key, kind });
      await expect(
        waiting.getByTestId(`dashboard-item-thread-${id}`).locator(`a[href$="${address}"]`),
        `today's Dashboard does not link ${id} to its own address`
      ).not.toHaveCount(0);
    }
    await expect(
      panel.locator('a[href*="/threads/"]'),
      "today's Dashboard links to /threads/"
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the whole seed, then three cold loads of /threads/<id>, each read until it settles.
test("on the new page a cold load of /threads/<id> stays within 40 requests and looks its thread up once, for a thread past All's first pages, for a reply inside a thread and for an id that names no thread", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const first = new Set((await sectionOrder(key, seed.project)).slice(0, 20));
    expect(
      first.has(seed.comments.oldestFiller),
      "the seed puts the oldest comment thread on All's first page"
    ).toBe(false);
    const nobody = "00000000-0000-4000-8000-000000000000";
    for (const load of [
      {
        id: seed.comments.oldestFiller,
        opens: seed.comments.oldestFiller,
        what: "a thread past All's first page",
      },
      { id: seed.comments.postQuote, opens: seed.comments.post, what: "a reply inside a thread" },
      { id: nobody, opens: null, what: "an id that names no thread" },
    ]) {
      const cold = await page.context().newPage();
      const reads = await watchLoad(cold);
      await expectNothingLater(cold, reads, async () => {
        await gotoIssue(cold, threadsAt(key, load.id));
        if (load.opens === null) {
          await expect(
            threadPaneNote(cold),
            `a cold load of ${load.what} draws no line for an address it cannot find`
          ).toHaveText("That thread is not on this issue.");
        } else {
          await expect(
            openedThread(cold, load.opens).first(),
            `a cold load of ${load.what} opens no thread`
          ).toBeVisible();
        }
      });
      const lookups = threadLookups(reads, key, new Set([load.id]));
      expect(
        lookups.length,
        `a cold load of ${load.what} looks its id up other than once or more than once a kind: ${lookups.join(", ")}`
      ).toBeGreaterThan(0);
      expect(
        lookups.length,
        `a cold load of ${load.what} looks its id up more than once a kind: ${lookups.join(", ")}`
      ).toBe(new Set(lookups).size);
      expect(
        reads.total(),
        `a cold load of ${load.what} sent more than ${COLD_LOAD_AT_MOST} requests under /api/: ${JSON.stringify(reads.byRoute())}`
      ).toBeLessThanOrEqual(COLD_LOAD_AT_MOST);
      await cold.close();
    }
  });
});

function viewWords(page: Page): Promise<string[]> {
  return threadsBox(page).evaluate((box) => {
    const found: string[] = [];
    const walker = document.createTreeWalker(box, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const parent = node.parentElement;
      const text = (node.textContent ?? "").replace(/\s+/g, " ").trim();
      if (parent === null || text === "" || !parent.checkVisibility()) continue;
      if (
        parent.closest(
          "[data-author-text], time, [data-inbox-owner], [data-inbox-thread-turn] .dispatch-markdown"
        ) !== null
      ) {
        continue;
      }
      found.push(text);
    }
    for (const field of box.querySelectorAll("[placeholder]")) {
      if (field.checkVisibility()) found.push(field.getAttribute("placeholder") ?? "");
    }
    return found;
  });
}

// SLOW(>=2s): the whole seed with the parties, then at each width every section drawn, a thread
// opened and New thread opened.
test("on the new page every word that Threads draws outside the text of a thread is in the page's declared list @phone", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedWithParties, async (page, seed) => {
    const key = seed.key;
    const parties = await chooserParties(key);
    const names = new Set([...seed.names, ...parties.map((party) => party.title)].flatMap(wordsIn));
    const undeclared = (texts: readonly string[]) => [
      ...new Set(
        texts
          .flatMap(wordsIn)
          .filter(
            (word) => !DECLARED_WORDS.includes(word) && !/^\d+$/.test(word) && !names.has(word)
          )
      ),
    ];
    for (const width of rowWidths()) {
      const at = `at ${width} px`;
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, threadsAt(key));
      for (const section of ["All", "Mine", "Waiting on me", "Agents"] as const) {
        await pickThreadsSection(page, section === "Waiting on me" ? /^Waiting on me/ : section);
        await expectListDrawn(page, `${section} ${at}`);
        expect(
          undeclared(await viewWords(page)),
          `Threads under ${section} ${at} draws words the page's list does not declare`
        ).toEqual([]);
      }
      await pickThreadsSection(page, "All");
      await openThread(page, key, seed.comments.remark);
      expect(
        undeclared(await viewWords(page)),
        `an open thread ${at} draws words the page's list does not declare`
      ).toEqual([]);
      if (width < SIDE_BY_SIDE_FROM) await backToThreads(page).click();
      await newThreadButton(page).click();
      await expect(newThreadPane(page)).toBeVisible();
      await threadKind(page, "Message").click();
      expect(
        undeclared(await viewWords(page)),
        `New thread ${at} draws words the page's list does not declare`
      ).toEqual([]);
    }
  });
});

// SLOW(>=2s): the whole seed, then a reply sent in Threads read in Conversation, and one sent in
// Conversation read in Threads.
test("on the new page a thread is one record: a reply sent in Threads is drawn in Conversation, and one sent in Conversation is drawn in Threads", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    await gotoIssue(page, threadsAt(key));
    await expectListDrawn(page, "All");
    await openThread(page, key, seed.comments.remark);
    const toRemark = await sendReply(
      page,
      "A reply from Threads to the remark.",
      `/api/v1/issues/${key}/comments`
    );
    expect(
      (await getComment(seed.comments.remark)).replies?.find((one) => one.id === toRemark.id)
        ?.answers ?? seed.comments.remark,
      "the reply to the remark is stored answering another entry"
    ).toBe(seed.comments.remark);

    await gotoIssue(page, presetPath(key, "conversation"));
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await unfoldEveryBranch(page);
    await expect(
      nodeRow(page, toRemark.id).first(),
      `Conversation draws no row of ${toRemark.id}`
    ).toBeVisible();
    await expect
      .poll(() => parentOfRow(page, toRemark.id), {
        message: `Conversation draws ${toRemark.id} under another entry than the remark`,
      })
      .toBe(seed.comments.remark);

    const words = "A reply from Conversation to the remark.";
    await replyFromRow(page, seed.comments.remark, words);
    await expect
      .poll(async () => (await listComments(key)).find((one) => one.body === words)?.id, {
        message: "the reply sent in Conversation is not stored",
      })
      .toBeDefined();
    const fromConversation = (await listComments(key)).find((one) => one.body === words)?.id ?? "";
    await gotoIssue(page, threadsAt(key, seed.comments.remark));
    await unfoldTurns(page);
    await expect(
      openedThread(page, fromConversation),
      "the reply sent in Conversation is not drawn in the thread in Threads"
    ).toBeVisible();
  });
});

test.skip("on the new page a thread is one record: a reply sent in Threads is drawn in Conversation, and one sent in Conversation is drawn in Threads: the margin @owed", {
  annotation: {
    description:
      "Owed on INFRA-5706: the margin beside a node draws a thread on text only once that part is on the base, so this reading is skipped until then.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedThreads, async (page, seed) => {
    await gotoIssue(page, threadsAt(seed.key, seed.comments.text));
    await expect(openedThread(page, seed.comments.text).first()).toBeVisible();
    const reply = await sendReply(
      page,
      "A reply from Threads on the spec's words.",
      `/api/v1/issues/${seed.key}/comments`
    );
    await gotoIssue(page, presetPath(seed.key, "spec"));
    await expect(
      issuePage(page)
        .locator("[data-text-margin]")
        .getByText("A reply from Threads on the spec's words."),
      `the margin beside the node draws no reply ${reply.id} sent in Threads`
    ).toBeVisible();
  });
});

// SLOW(>=2s): seeds the thread matrix and holds the message read through the reader's first Tab.
test("on the new page a message address whose thread opens after Tab keeps the focus on the reader's control", async ({
  browser,
}) => {
  const seed = await seedThreads();
  const note = seed.messages.note;
  const reader = await asUser(browser, READER);
  try {
    await chooseIssuePage(reader, READER, "the new page");
    const page = await reader.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const released = Promise.withResolvers<void>();
    let held = 0;
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${seed.key}/messages`,
      async (route) => {
        if (route.request().method() === "GET") {
          held += 1;
          await released.promise;
        }
        await route.continue();
      }
    );
    const address = buildIssuePath({ id: note, key: seed.key, kind: "message" });
    await gotoIssue(page, address);
    await expect.poll(() => held).toBeGreaterThan(0);
    expect(new URL(page.url()).pathname).toBe(address);
    await expect(threadsBox(page)).toHaveCount(0);
    const skip = page.getByRole("link", { exact: true, name: "Skip to content" });
    await skip.focus();
    await expect(skip).toBeFocused();
    await page.keyboard.press("Tab");
    await page.evaluate(() => document.activeElement?.setAttribute("data-reader-placed", ""));
    const placed = page.locator("[data-reader-placed]");
    await expect(placed).toHaveCount(1);
    await expect(placed).toBeFocused();
    await expect(issuePage(page).locator("[data-reader-placed]")).toHaveCount(0);
    released.resolve();
    await expect.poll(() => new URL(page.url()).pathname).toBe(threadsPathOf(seed.key, note));
    await expect(openedThread(page, note).first()).toBeVisible();
    await nextFrames(page);
    await expect(placed).toBeFocused();
    await nextFrames(page);
    await expect(placed).toBeFocused();
  } finally {
    await reader.close();
  }
});

// SLOW(>=2s): seeds an issue, loads Threads, then turns off the new issue page in a second tab.
test("on the new page an issue page choice another tab stores, under the focus at a Threads address, leaves the focus on the body and scrolls nothing @webkit", async ({
  browser,
}) => {
  const project = `P${randomUUID().replaceAll("-", "").slice(0, 8).toUpperCase()}`;
  await createProject({ key: project, name: "Issue page choice" });
  const { key } = await createIssue({ project, title: "A page identity another tab moves" });
  const alice = await asUser(browser, "alice");
  try {
    await chooseIssuePage(alice, "alice", "the new page");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await gotoIssue(page, threadsAt(key));
    await expect(threadsBox(page)).toBeVisible();
    await newThreadButton(page).focus();
    await expect(newThreadButton(page), "New thread took no focus").toBeFocused();
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    const second = await alice.newPage();
    await second.setViewportSize({ height: 900, width: 1440 });
    await second.goto("/settings");
    await settingsDrawn(second);
    const choice = second
      .getByRole("region", { name: "Preview" })
      .getByRole("checkbox", { exact: true, name: "New issue page" });
    await expect(choice, "Settings says the new issue page is off").toBeChecked();
    await choice.uncheck();
    await expect(choice, "Settings kept the new issue page on").not.toBeChecked();

    await expect(issuePage(page), "the first tab still draws the new issue page").toHaveCount(0);
    await expect(
      page.locator("#issue-threads-panel"),
      "the first tab draws no Threads tab of today's page at the Threads address"
    ).toBeVisible();
    await expectStillOnBody(
      page,
      offsets,
      before,
      "another tab's issue page choice redrew the Threads address under the focus"
    );
  } finally {
    await alice.close();
  }
});

async function seedClosings(): Promise<{ key: string; twelfth: string }> {
  const project = `C${randomUUID().replaceAll("-", "").slice(0, 8).toUpperCase()}`;
  await createProject({ key: project, name: "Closed threads" });
  const { key } = await createIssue({ project, title: "Threads the reader closes" });
  const ids: string[] = [];
  for (let index = 1; index <= 15; index += 1) {
    ids.push((await createComment(key, { body: `Thread ${index}.` })).id);
  }
  return { key, twelfth: ids.at(-12) ?? "" };
}

// SLOW(>=2s): fifteen threads seeded, then Threads read at two widths.
test("on the new page a thread the reader closes by key gives the focus to its row in the list", async ({
  browser,
}) => {
  await phase(browser, seedClosings, async (page, { key, twelfth }) => {
    const row = threadRow(page, twelfth);
    const open = async () => {
      await gotoIssue(page, threadsAt(key));
      await expectListDrawn(page, "Threads");
      await openThread(page, key, twelfth);
    };
    const expectOnRow = async (what: string) => {
      await afterPress(page);
      await expect(row, `${what}: the row of the thread has the focus`).toBeFocused();
      await expect(row, `${what}: the row is whole in the window`).toBeInViewport({ ratio: 1 });
    };
    for (const width of [PHONE_WIDTH, DESKTOP_WIDTH]) {
      await page.setViewportSize(viewportAt(width));
      const scroller = threadPane(page).getByTestId("inbox-pane-scroller");
      if (width === PHONE_WIDTH) {
        await open();
        await holdEnter(page, backToThreads(page));
        await expect(threadPane(page), "Back to the list: the thread closes").toHaveCount(0);
        await expectOnRow("Back to the list");
        await newThreadButton(page).press("Enter");
        await holdEnter(page, backToThreads(page));
        await afterPress(page);
        await expect(
          newThreadButton(page),
          "Back from a new thread: New thread has the focus"
        ).toBeFocused();
        await open();
        await scroller.focus();
        await page.keyboard.press("Escape");
        await expect(threadPane(page), `Escape at ${width} px: the thread closes`).toHaveCount(0);
        await expectOnRow(`Escape at ${width} px`);
        continue;
      }
      await open();
      await scroller.focus();
      await page.keyboard.press("Escape");
      await expect(
        scroller,
        `Escape at ${width} px: the thread stays beside the list`
      ).toBeVisible();
      await expectOnRow(`Escape at ${width} px`);
    }
  });
});

async function expectHeadlineCopy(timestamp: Locator, utc: string): Promise<void> {
  const page = timestamp.page();
  await page.evaluate(() => navigator.clipboard.writeText("pending headline copy"));
  const selected = await timestamp.evaluate((time) => {
    const selection = document.getSelection();
    selection?.selectAllChildren(time);
    return selection?.toString();
  });
  expect(selected).toBe("3/8/2026, 1:30:00 AM EST");
  await page.keyboard.press("ControlOrMeta+C");
  await expect
    .poll(() =>
      page.evaluate(async () => {
        const [item] = await navigator.clipboard.read();
        const plain = await navigator.clipboard.readText();
        if (!item?.types.includes("text/html")) return { plain, rich: undefined };
        const html = await (await item.getType("text/html")).text();
        const time = new DOMParser().parseFromString(html, "text/html").querySelector("time");
        return { plain, rich: time?.textContent };
      })
    )
    .toEqual({ plain: utc, rich: utc });
  await page.evaluate(() => document.getSelection()?.removeAllRanges());
}

// SLOW(>=2s): real message and pin writes, then signed-in loads of the thread, the list and Details.
test("on the new page Threads localizes the stored session reply and keeps the human message as written", async ({
  browser,
}) => {
  const utc = "2026-03-08T06:30:00Z";
  const project = `L${randomUUID().replaceAll("-", "").slice(0, 8).toUpperCase()}`;
  await createProject({ key: project, name: "Core" });
  const issue = await createIssue({ project, title: "Deployment window" });
  const human = await createMessage(issue.key, { body: `The window opens at ${utc}.` });
  const session = await createMessage(
    issue.key,
    { body: `I will check it at ${utc}.`, in_reply_to: human.id },
    { actor: PLANNER, as: "agent" }
  );
  const sessionRoot = await createMessage(
    issue.key,
    { body: `Window ${utc} with \`${utc}\` and [${utc}](https://example.test).` },
    { actor: PLANNER, as: "agent" }
  );
  const context = await asUser(browser, READER, {
    locale: "en-US",
    timezoneId: "America/New_York",
  });
  try {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    await chooseIssuePage(context, READER, "the new page");
    const page = await context.newPage();
    await page.setViewportSize({ width: DESKTOP_WIDTH, height: 900 });
    await gotoIssue(page, threadsAt(issue.key, human.id));
    await expect(openedThread(page, human.id).first()).toBeVisible();

    const stamp = `time[datetime="${utc}"]`;
    const replyBody = openedThread(page, session.id).locator(".dispatch-markdown");
    await expect(replyBody.locator(stamp)).toHaveText("3/8/2026, 1:30:00 AM EST");
    const rootBody = openedThread(page, human.id).locator(".dispatch-markdown");
    await expect(rootBody).toHaveText(`The window opens at ${utc}.`);
    await expect(rootBody.locator(stamp)).toHaveCount(0);

    await gotoIssue(page, threadsAt(issue.key));
    const sessionLine = threadRow(page, sessionRoot.id).locator("a[data-inbox-owner]");
    const humanLine = threadRow(page, human.id).locator("a[data-inbox-owner]");
    await expect(sessionLine.locator(stamp)).toHaveText("3/8/2026, 1:30:00 AM EST");
    await expect(sessionLine).toHaveText(`Window 3/8/2026, 1:30:00 AM EST with ${utc} and ${utc}.`);
    await expect(humanLine).toHaveText(`The window opens at ${utc}.`);
    await expect(humanLine.locator(stamp)).toHaveCount(0);
    await expectHeadlineCopy(sessionLine.locator(stamp), utc);

    const pinnedSession = conversationItemId("message", sessionRoot.id);
    const pinnedHuman = conversationItemId("message", human.id);
    await putIssueState(issue.key, {
      dismissed: [pinnedItemMarker(pinnedSession), pinnedItemMarker(pinnedHuman)],
    });
    await gotoIssue(page, `/issues/${issue.key}/conversation`);
    await openDetails(page);
    const pins = pinsList(page);
    const sessionPin = pins.locator(`[data-pin="${pinnedSession}"]`).getByRole("link");
    const humanPin = pins.locator(`[data-pin="${pinnedHuman}"]`).getByRole("link");
    await expect(sessionPin.locator(stamp)).toHaveText("3/8/2026, 1:30:00 AM EST");
    await expect(sessionPin).toHaveText(`Window 3/8/2026, 1:30:00 AM EST with ${utc} and ${utc}.`);
    await expect(humanPin).toHaveText(`The window opens at ${utc}.`);
    await expect(humanPin.locator(stamp)).toHaveCount(0);
    await expectHeadlineCopy(sessionPin.locator(stamp), utc);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): it seeds the thread matrix and goes Back while the Inbox is loading.
test("on the new page a thread drawn again after the shell's fallback focuses the address's message", async ({
  browser,
}) => {
  await phase(browser, seedThreads, async (page, seed) => {
    const message = seed.messages.agentsReply;
    const address = buildIssuePath({ id: message, key: seed.key, kind: "message" });
    const inboxCode = Promise.withResolvers<void>();
    const inboxResponses: Promise<Response | null>[] = [];
    let asked = 0;
    await page.route(
      (url) => /\/assets\/inbox-surface-[^/]*\.js$/.test(url.pathname),
      async (route) => {
        asked += 1;
        inboxResponses.push(route.request().response());
        await inboxCode.promise;
        await route.continue();
      }
    );
    try {
      await gotoIssue(page, address);
      await expect
        .poll(() => focusInside(openedThread(page, message).first()), {
          message: "the message's address does not focus its turn",
        })
        .toBe(true);

      await page
        .getByTestId("icon-rail")
        .getByRole("link", { exact: true, name: "Dispatch" })
        .click();
      await expect
        .poll(() => asked, { message: "the press on Dispatch asked for no Inbox code" })
        .toBeGreaterThan(0);
      await expect(
        page.locator("main [aria-busy='true']"),
        "the shell took the page away rather than hiding it under its fallback"
      ).toHaveCount(1);
      await page.goBack();
      await expect
        .poll(() => new URL(page.url()).pathname, { message: "Back opened no thread again" })
        .toBe(threadsPathOf(seed.key, seed.messages.agents));
      await expect(
        openedThread(page, message),
        "the shell drew another turn rather than the message's own"
      ).toHaveCount(1);
      await expect
        .poll(() => focusInside(openedThread(page, message)), {
          message: "the thread drawn again leaves the focus off the address's message",
        })
        .toBe(true);
    } finally {
      inboxCode.resolve();
    }
    const inboxResponse = await inboxResponses[0];
    expect(inboxResponse?.ok(), "the held Inbox code loads after Back").toBe(true);
    expect(await inboxResponse?.finished()).toBeNull();
    await nextFrames(page);
    await expect
      .poll(() => focusInside(openedThread(page, message)), {
        message: "the addressed message keeps no focus after the Inbox code loads",
      })
      .toBe(true);
  });
});
