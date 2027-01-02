/** @stack real
 *  What each thread of an issue lists under is the server's decision: which threads a person wrote
 *  in or no person wrote in (`person=`), each thread's last activity and its page position
 *  (`order=activity`, `before`, `remaining`), which threads the reader wrote in and has not read
 *  (`me/replies` and its read marks), the reader's last read of the issue and the event log past
 *  it, and the records each write the rows send is stored as, which a recording would freeze. */

import { randomUUID } from "node:crypto";

import { DISPATCH_WRITING_BOXES } from "@legion/contracts";
import type { Locator, Page, Response, Route } from "@playwright/test";

import type { LiveServerFrame } from "../web/src/api/types";
import { plainDelivery } from "../web/src/features/conversation/delivery";
import { conversationItemId, pinnedItemMarker } from "../web/src/features/issue/pins";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  CONTROL_LABELS,
  DECLARED_WORDS,
  PRESET_NAMES,
  wordsIn,
} from "../web/src/features/issue-page/page-words";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { DWELL_MS } from "../web/src/features/shell/useDwell";
import { compareTimestamps } from "../web/src/lib/timestamps";
import {
  changeIssueStatus,
  createComment,
  createIssue,
  createMessage,
  createProject,
  deleteComment,
  editArtifact,
  editComment,
  getAsk,
  getComment,
  getIssue,
  getMessage,
  listComments,
  putIssueState,
  resolveComment,
} from "./api";
import { literal } from "./dashboard-support";
import { documentEditor, expectMark, markSpan } from "./editor";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { afterPress, holdEnter, holdRequests, untilRoutesSeeRequests } from "./held-press";
import { replyRowId } from "./inbox-threads";
import {
  closeDetails,
  contentsPane,
  gotoIssue,
  issuePage,
  marginShell,
  openDetails,
  openMenu,
  phase,
  presetChooser,
  presetMenu,
  presetMenuItem,
  presetRow,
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
import { withIssuePage } from "./issue-page-option";
import {
  agentsPages,
  allFirstPages,
  allPages,
  allThreads,
  backToList,
  CHOICE_ORDER,
  CHOICES,
  CHOOSER,
  CHOOSER_FILTER,
  type Choice,
  type ChoicePage,
  choiceButton,
  chooserParties,
  cutAtWord,
  daemonName,
  drawEveryPage,
  drawnEntries,
  drawnRows,
  EDIT,
  expectedRow,
  expectRowsDrawn,
  expectThreadsDrawn,
  GONE_NODE,
  LIVE_PLANNER,
  loadThreads,
  MAIN_LINE,
  markReads,
  minePages,
  NEW_REPLIES,
  NEW_THREAD,
  NEW_THREAD_BOX,
  NOT_FOUND_LINE,
  newThreadPanel,
  OPEN_IN_CONVERSATION,
  openedRecord,
  openRow,
  PLANNER,
  pickChoice,
  pressThreads,
  READER,
  REPLY,
  REPLY_BOX,
  REVIEWER,
  readAs,
  recordBox,
  recordEntry,
  SELECTORS,
  SEND,
  type ServerThread,
  seedParties,
  seedThreads,
  showNextControl,
  TESTER,
  THREADS,
  type ThreadRecord,
  type ThreadsSeed,
  threadRow,
  threadRows,
  threadsCount,
  threadsList,
  threadsMain,
  threadsMenuItem,
  threadsPath,
  threadsToggle,
  threadsView,
  waitingPages,
} from "./issue-page-threads";
import { isLiveSocket } from "./live-socket-watch";
import { refPicker } from "./ref-picker";
import { settingsDrawn } from "./settings-drawn";
import { settledState } from "./settled";
import { expect, test } from "./test";
import {
  type ApiRequest,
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

function rowWidths(): number[] {
  return test.info().project.name === "iphone" ? [PHONE_WIDTH] : [DESKTOP_WIDTH, PHONE_WIDTH];
}

function seedWithSecond(): Promise<ThreadsSeed> {
  return seedThreads({ second: true });
}

async function seedWithParties(): Promise<ThreadsSeed> {
  const seed = await seedThreads();
  await seedParties(seed);
  return seed;
}

function endsWith(path: string): RegExp {
  return new RegExp(`${literal(path)}$`);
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

async function expectThreadsCount(page: Page, width: number, count: number): Promise<void> {
  const at = `at ${width} px`;
  if (width >= TOOLBAR_FROM) {
    await expect(threadsCount(page), `the Threads control draws no count ${at}`).toHaveText(
      String(count)
    );
    await expect(
      threadsToggle(page),
      `the Threads control's count ${at} is not the rows of Waiting on me`
    ).toHaveAccessibleDescription(`${count} ${NEW_REPLIES}`);
    return;
  }
  await presetChooser(page).click();
  await expect(
    threadsMenuItem(page),
    `the Threads item's count ${at} is not the rows of Waiting on me`
  ).toHaveAccessibleName(`${THREADS} ${count} ${NEW_REPLIES}`);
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

async function expectLayout(page: Page, key: string, width: number, id: string): Promise<void> {
  const at = `at ${width} px`;
  await expect(threadsList(page), `Threads draws no list ${at}`).toBeVisible();
  if (width >= SIDE_BY_SIDE_FROM) {
    await expect(
      threadsMain(page).getByText(MAIN_LINE, { exact: true }),
      `the main column draws no line with no record open ${at}`
    ).toBeVisible();
    const list = await threadsList(page).boundingBox();
    const main = await threadsMain(page).boundingBox();
    expect(
      list !== null && main !== null && list.x + list.width <= main.x + 1,
      `the list does not stand at the left of the main column ${at}`
    ).toBe(true);
    await openRow(page, key, id);
    await expect(threadsList(page), `the list leaves when a record opens ${at}`).toBeVisible();
    await expect(openedRecord(page)).toBeVisible();
    await page.goBack();
    await expect(openedRecord(page)).toHaveCount(0);
    return;
  }
  await expect(
    threadsMain(page).getByText(MAIN_LINE, { exact: true }),
    `the main column's line stands beside the list ${at}`
  ).toBeHidden();
  await openRow(page, key, id);
  await expect(openedRecord(page)).toBeVisible();
  await expect(
    threadsList(page),
    `the list and the record both stand on screen ${at}`
  ).toBeHidden();
  await expect(
    backToList(page),
    `an opened record draws no control back to the list ${at}`
  ).toBeVisible();
  await backToList(page).click();
  await expect(threadsList(page)).toBeVisible();
  await expect(openedRecord(page)).toHaveCount(0);
}

async function createdId(response: Response): Promise<string> {
  const body: unknown = await response.json();
  if (typeof body !== "object" || body === null || !("id" in body) || typeof body.id !== "string") {
    throw new Error(`the write answered no id: ${JSON.stringify(body)}`);
  }
  return body.id;
}

async function expectOneDirection(page: Page, where: string): Promise<void> {
  const sideways = await threadsView(page).evaluate((view) =>
    [view, ...view.querySelectorAll("*")]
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

async function chordTT(page: Page): Promise<void> {
  await focusThePage(page);
  await page.keyboard.press("t");
  await page.keyboard.press("t");
}

async function recordsById(
  key: string
): Promise<ReadonlyMap<string, { readonly record: ThreadRecord; readonly thread: ServerThread }>> {
  const records = new Map<string, { record: ThreadRecord; thread: ServerThread }>();
  for (const thread of (await allThreads(key)).values()) {
    for (const record of thread.records) records.set(record.id, { record, thread });
  }
  return records;
}

function pageIds(pages: readonly ChoicePage[]): string[][] {
  return pages.map((page) => page.rows.map((record) => record.id));
}

function answerTo(page: Page, method: string, path: string) {
  return page.waitForResponse(
    (response) =>
      response.request().method() === method && new URL(response.url()).pathname === path
  );
}

async function sendFromBox(
  page: Page,
  box: Locator,
  words: string,
  path: string,
  field: string = REPLY_BOX
): Promise<{ readonly id: string; readonly sent: Record<string, unknown> }> {
  await box.getByRole("textbox", { exact: true, name: field }).fill(words);
  const answered = answerTo(page, "POST", path);
  await box.getByRole("button", { exact: true, name: SEND }).click();
  const response = await answered;
  expect(response.status(), `the send from the box answered ${response.status()}`).toBe(201);
  const sent: Record<string, unknown> = response.request().postDataJSON();
  return { id: await createdId(response), sent };
}

function threadReads(
  requests: readonly ApiRequest[],
  key: string,
  ids: ReadonlySet<string>
): string[] {
  return requests
    .filter((sent) => sent.method === "GET")
    .map((sent) => new URL(sent.path, "http://dispatch").pathname)
    .filter((path) => {
      const id =
        /^\/api\/v1\/(?:asks|comments)\/([^/]+)$/.exec(path)?.[1] ??
        new RegExp(`^/api/v1/issues/${literal(key)}/messages/([^/]+)$`).exec(path)?.[1];
      return id !== undefined && ids.has(id);
    });
}

function preorder(record: ThreadRecord): { readonly id: string; readonly depth: number }[] {
  const children = new Map<string, ThreadRecord["entries"][number][]>();
  for (const entry of record.entries.slice(1)) {
    const parent =
      entry.answers !== null && record.ids.has(entry.answers) ? entry.answers : record.root.id;
    children.set(parent, [...(children.get(parent) ?? []), entry]);
  }
  const order: { id: string; depth: number }[] = [];
  const walk = (id: string, depth: number) => {
    order.push({ depth, id });
    for (const child of children.get(id) ?? []) walk(child.id, depth + 1);
  };
  walk(record.root.id, 0);
  return order.filter((entry) => !entry.id.includes("#"));
}

async function expectEntriesDrawn(page: Page, record: ThreadRecord, where: string): Promise<void> {
  const expected = preorder(record);
  const drawn = await drawnEntries(page);
  expect(
    drawn.map(({ depth, id }) => ({ depth, id })),
    `${where}: the record draws its entries out of the order and depth R9 gives`
  ).toEqual(expected);
  const left = new Map(drawn.map((entry) => [entry.id, entry.left]));
  for (const entry of record.entries.slice(1)) {
    if (entry.answers === null || !record.ids.has(entry.answers)) continue;
    expect(
      (left.get(entry.id) ?? 0) > (left.get(entry.answers) ?? 0),
      `${where}: the reply ${entry.id} stands at the indent of the entry it answers`
    ).toBe(true);
  }
  for (const entry of record.entries) {
    const shown = drawn.find((one) => one.id === entry.id);
    if (shown === undefined) continue;
    expect(
      shown.time !== null && Date.parse(shown.time) === Date.parse(entry.at),
      `${where}: the entry ${entry.id} draws no time of its creation`
    ).toBe(true);
  }
}

function viewWords(page: Page): Promise<string[]> {
  return threadsView(page).evaluate((view) => {
    const found: string[] = [];
    const walker = document.createTreeWalker(view, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const parent = node.parentElement;
      const text = (node.textContent ?? "").replace(/\s+/g, " ").trim();
      if (parent === null || text === "" || !parent.checkVisibility()) continue;
      if (parent.closest("[data-author-text], time") !== null) continue;
      found.push(text);
    }
    for (const field of view.querySelectorAll("[placeholder]")) {
      if (field.checkVisibility()) found.push(field.getAttribute("placeholder") ?? "");
    }
    return found;
  });
}

// SLOW(>=2s): the whole seed, then at each width four loads with the view row's presses and
test("Threads is the control after Decisions, a press or t t opens and closes it, and its count is the rows of Waiting on me @phone", async ({
  browser,
}) => {
  test.setTimeout(420_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const waiting = await waitingPages(key, seed.project);
    const counted = waiting.rows.length;
    const firstRecord = (await allPages(key))[0]?.rows[0]?.id ?? "";
    for (const width of rowWidths()) {
      const at = `at ${width} px`;
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, presetPath(key, "conversation"));
      await expectOpeningLanded(page);

      const names = await viewRowNames(page);
      expect(
        names.slice(
          names.indexOf(PRESET_NAMES.decisions),
          names.indexOf(PRESET_NAMES.decisions) + 2
        ),
        `the view row ${at} holds no control named Threads right after Decisions`
      ).toEqual([PRESET_NAMES.decisions, THREADS]);

      await expectThreadsCount(page, width, counted);

      await pressThreads(page);
      await expect(page, `the Threads control ${at} did not open /threads`).toHaveURL(
        endsWith(threadsPath(key))
      );
      await expectThreadsDrawn(page, `the Threads control ${at}`);
      await expectActivePreset(page, THREADS);
      await expect(
        choiceButton(page, "all"),
        `All is not on when Threads opens ${at}`
      ).toHaveAttribute("aria-pressed", "true");
      await expectRowsDrawn(page, `Threads ${at}`);
      await expectOnlyThreads(page, `Threads at rest ${at}`);

      await expectLayout(page, key, width, firstRecord);

      if (width >= TOOLBAR_FROM) {
        await threadsToggle(page).click();
      } else {
        await presetChooser(page).click();
        await presetMenuItem(page, "conversation").click();
      }
      await expect(page, `the press that leaves Threads ${at} did not open Conversation`).toHaveURL(
        endsWith(presetPath(key, "conversation"))
      );
      await expect(threadsView(page), `Conversation ${at} draws Threads`).toHaveCount(0);

      if (width >= TOOLBAR_FROM) await expectOpeningLanded(page);
      await chordTT(page);
      await expect(page, `t t did not open Threads ${at}`).toHaveURL(endsWith(threadsPath(key)));
      await expectThreadsDrawn(page, `t t ${at}`);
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
    await pressThreads(page);
    await expectThreadsDrawn(page, "Threads with a held target");
    await expect(
      composer(page),
      "Threads draws the box at the foot with a held target"
    ).toBeHidden();
    await expect(outlineEnd(page), "Threads draws the read mark with a held target").toHaveCount(0);

    for (const width of SCROLL_WIDTHS) {
      await page.setViewportSize(viewportAt(width));
      await loadThreads(page, key);
      await expectRowsDrawn(page, `Threads at ${width} px`);
      await expectOneDirection(page, `the list at ${width} px`);
      await loadThreads(page, key, seed.messages.second);
      await expect(openedRecord(page)).toBeVisible();
      await expectOneDirection(page, `an opened record at ${width} px`);
    }
    await page.setViewportSize(viewportAt(DESKTOP_WIDTH));

    await page.clock.install();
    const records = await recordsById(key);
    const threads = new Map([...records.values()].map(({ thread }) => [thread.id, thread]));
    for (const row of waiting.rows) {
      const newest = threads.get(row.thread_id)?.records[0];
      expect(newest, `${row.thread_id} of Waiting on me is in no page of All`).toBeDefined();
      let answered = false;
      const marked = answerTo(page, "PUT", `/api/v1/me/threads/${row.thread_id}/read`).then(
        (response) => {
          answered = true;
          return response;
        }
      );
      await loadThreads(page, key, newest?.id);
      await expect(openedRecord(page).locator("[data-thread-read]").first()).toBeAttached();
      await expect
        .poll(
          async () => {
            if (!answered) await page.clock.runFor(DWELL_MS);
            return answered;
          },
          {
            intervals: [50, 50, 100, 100, 250],
            message: `the read mark of ${row.thread_id} was not written`,
          }
        )
        .toBe(true);
      await marked;
    }
    await gotoIssue(page, presetPath(key, "conversation"));
    await expectIssuePageDrawn(page);
    await expect(threadsCount(page), "the Threads control draws a count at 0").toHaveCount(0);
    await expect(presetRow(page), "the Threads control draws its words at 0").not.toContainText(
      NEW_REPLIES
    );
  });
});

// SLOW(>=2s): the whole seed, then every page of All drawn and read against every page of the
test("All merges the three pages by last activity, 20 at a time, and says how many are left", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const expected = await allPages(key);
    await loadThreads(page, key);
    await expect(choiceButton(page, "all"), "All is not on when Threads opens").toHaveAttribute(
      "aria-pressed",
      "true"
    );
    const drawn = await drawEveryPage(page, "All");
    expect(
      drawn.pages,
      "All's pages are not the server's records in R3's order, 20 rows a page"
    ).toEqual(pageIds(expected));
    expect(drawn.left, "the control under All's rows does not say how many R3 leaves").toEqual(
      expected.map((one) => one.left)
    );
    expect(expected.length, "the seed gives All fewer than three pages").toBeGreaterThanOrEqual(3);
    for (const [at, ids] of drawn.pages.entries()) {
      if (at < drawn.pages.length - 1) {
        expect(ids.length, `All's page ${at + 1} draws other than 20 rows`).toBe(20);
      }
    }
    const every = drawn.pages.flat();
    expect(new Set(every).size, "All draws a record on two pages").toBe(every.length);

    expect(every, "All draws no row of the open ask").toContain(seed.asks.open);
    expect(every.indexOf(seed.messages.second), "All puts the unread first").toBeLessThan(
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

// SLOW(>=2s): the whole seed with the resolved question, then every page of Waiting on me, Mine
test("Mine, Waiting on me and Agents each list their own threads from their own reads", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  const seedWithResolvedQuestion = () => seedThreads({ resolved: true });
  await phase(browser, seedWithResolvedQuestion, async (page, seed) => {
    const key = seed.key;
    const reads = await watchLoad(page);
    await loadThreads(page, key);
    await expectRowsDrawn(page, "All");
    expect(
      await threadsView(page).locator(SELECTORS.choices).getByRole("button").allTextContents(),
      "the four choices are not drawn in R2's order"
    ).toEqual(CHOICE_ORDER.map((choice) => CHOICES[choice]));
    await expectNothingLater(page, reads, () => expectRowsDrawn(page, "All"));
    const held = await allFirstPages(key);

    const waiting = await waitingPages(key, seed.project);
    const resolved = seed.asks.resolved ?? "";
    const routeOrder = waiting.rows.map((row) => row.thread_id);
    expect(routeOrder, "the route lists no row of the reader's remark").toContain(
      seed.comments.remark
    );
    expect(
      routeOrder.indexOf(seed.comments.remark),
      "the route lists the resolved question above the reader's remark"
    ).toBeLessThan(routeOrder.indexOf(resolved));
    const threads = await allThreads(key);
    const question = threads.get(resolved);
    const remark = threads.get(seed.comments.remark);
    const resolution = question?.entries.find((entry) => entry.id === `${resolved}#resolution`);
    if (question === undefined || remark === undefined || resolution === undefined) {
      throw new Error("All holds no resolved question with its resolution, or no remark");
    }
    expect(
      [...question.entries, ...remark.entries]
        .filter((entry) => entry !== resolution && compareTimestamps(entry.at, resolution.at) >= 0)
        .map((entry) => entry.id),
      "an entry of the question or of the remark is no older than the question's resolution"
    ).toEqual([]);
    reads.reset();
    await pickChoice(page, "waiting");
    const waitingDrawn = await drawEveryPage(page, "Waiting on me");
    const waitingIds = waitingDrawn.pages.flat();
    expect(waitingIds, "Waiting on me draws no row of the reader's remark").toContain(
      seed.comments.remark
    );
    expect(
      waitingIds.indexOf(seed.comments.remark),
      "Waiting on me draws the resolved question above the reader's remark"
    ).toBeLessThan(waitingIds.indexOf(resolved));
    expect(waitingDrawn.pages, "Waiting on me is not the route's rows in its order").toEqual(
      pageIds(waiting.pages)
    );
    expect(waitingDrawn.left).toEqual(waiting.pages.map((one) => one.left));
    expect(waitingIds, "Waiting on me draws no row of the first message thread").toContain(
      seed.messages.first
    );
    expect(waitingIds, "Waiting on me draws the third message thread").not.toContain(
      seed.messages.third
    );
    expect(waitingIds, "Waiting on me draws the Legion daemon's thread").not.toContain(
      seed.messages.daemon
    );
    await expectNothingLater(page, reads, () =>
      expect(threadsView(page).locator(SELECTORS.choices)).toBeVisible()
    );
    const unheld = new Set(
      waiting.rows.map((row) => row.thread_id).filter((thread) => !held.has(thread))
    );
    expect(
      threadReads(reads.requests, key, new Set(waiting.rows.map((row) => row.thread_id))).sort(),
      "Waiting on me reads a thread a page of All holds, or reads a thread twice"
    ).toEqual(threadReads(reads.requests, key, unheld).sort());
    expect(
      threadReads(reads.requests, key, unheld).length,
      "Waiting on me does not read each thread no page holds once"
    ).toBe(Math.min(unheld.size, 20));

    const mine = await minePages(key);
    reads.reset();
    await pickChoice(page, "mine");
    const mineDrawn = await drawEveryPage(page, "Mine");
    expect(mineDrawn.pages, "Mine is not the records the reader wrote in, in R3's order").toEqual(
      pageIds(mine)
    );
    expect(mineDrawn.left).toEqual(mine.map((one) => one.left));
    expect(mine.length, "the seed gives Mine fewer than two pages").toBeGreaterThanOrEqual(2);
    for (const [at, ids] of mineDrawn.pages.entries()) {
      if (at < mineDrawn.pages.length - 1) {
        expect(ids.length, `Mine's page ${at + 1} draws other than 20 rows`).toBe(20);
      }
    }
    const mineIds = mineDrawn.pages.flat();
    for (const [id, what] of [
      [seed.messages.first, "the first message thread"],
      [seed.messages.second, "the second message thread"],
      [seed.messages.fourth, "the fourth message thread"],
      [seed.comments.remark, "the reader's remark"],
    ] as const) {
      expect(mineIds, `Mine draws no row of ${what}`).toContain(id);
    }
    expect(mineIds, "Mine draws the thread another person began").not.toContain(
      seed.messages.third
    );
    expect(mineIds, "Mine draws a record the reader did not write in").not.toContain(
      seed.messages.quotingReply
    );
    const authored = reads.requests
      .filter((sent) => sent.method === "GET")
      .map((sent) => new URL(sent.path, "http://dispatch"))
      .filter((url) => /\/(comments|messages|asks)$/.test(url.pathname));
    expect(
      authored.length > 0 && authored.every((url) => url.searchParams.get("author") === READER),
      "Mine reads a page with no author="
    ).toBe(true);

    const agents = await agentsPages(key);
    reads.reset();
    await pickChoice(page, "agents");
    const agentsDrawn = await drawEveryPage(page, "Agents");
    expect(agentsDrawn.pages, "Agents is not the route's threads between agents").toEqual(
      pageIds(agents)
    );
    expect(agentsDrawn.pages.flat(), "Agents holds other than the thread between agents").toEqual([
      seed.messages.agents,
    ]);
    const routes = reads.requests
      .filter((sent) => sent.method === "GET")
      .map((sent) => new URL(sent.path, "http://dispatch"));
    expect(
      routes.some(
        (url) =>
          url.pathname === `/api/v1/issues/${key}/messages` &&
          url.searchParams.get("person") === "none"
      ),
      "Agents sends no read with person=none"
    ).toBe(true);
    expect(
      routes.filter(
        (url) =>
          /\/(comments|asks)$/.test(url.pathname) && url.searchParams.get("person") === "none"
      ),
      "a read of comments or asks carries person=none"
    ).toEqual([]);
  });
});

// SLOW(>=2s): the whole seed with the second issue's 205 events, then at each width every page of
test("each row draws its kind, its first line, who is in it, its last activity and its count of new writes @phone", async ({
  browser,
}) => {
  test.setTimeout(420_000);
  await phase(browser, seedWithSecond, async (page, seed) => {
    const key = seed.key;
    for (const width of rowWidths()) {
      const at = `at ${width} px`;
      await page.setViewportSize(viewportAt(width));
      await loadThreads(page, key);
      await drawEveryPage(page, `All ${at}`);
      const [records, reads] = await Promise.all([recordsById(key), markReads(key)]);
      const drawn = await drawnRows(page);
      for (const row of drawn) {
        const known = records.get(row.id);
        expect(known, `${row.id} ${at} is no record of the server's pages`).toBeDefined();
        if (known === undefined) continue;
        const expected = expectedRow(known.record, known.thread, reads, key, seed.project);
        const where = `the row of ${row.id} ${at}`;
        expect(row.hrefs, `${where} is not one link to its record`).toHaveLength(1);
        expect(row.hrefs[0] ?? "", `${where} links elsewhere`).toMatch(endsWith(expected.href));
        expect(row.kind, `${where} names another kind`).toBe(expected.kind);
        expect(
          cutAtWord(row.firstLine, expected.firstLine),
          `${where} draws "${row.firstLine}", not its first line "${expected.firstLine}" cut at a word`
        ).toBe(true);
        expect(row.people, `${where} names other people`).toEqual(expected.people);
        expect(
          row.activity !== null && Date.parse(row.activity) === Date.parse(expected.activity),
          `${where} draws ${row.activity}, not its last activity ${expected.activity}`
        ).toBe(true);
        expect(row.mark, `${where} counts other than its new writes`).toBe(expected.mark);
      }

      const markOfRow = (id: string) => drawn.find((row) => row.id === id)?.mark ?? null;
      if (width === rowWidths()[0]) {
        expect(markOfRow(seed.messages.first), "the first message thread's mark").toBe("2");
      }
      expect(markOfRow(seed.messages.third), "the third message thread's mark").toBe("1");
      expect(markOfRow(seed.asks.open), "the open ask's mark").toBe("1");
      expect(markOfRow(seed.messages.note), "the agent's note carries a mark").toBeNull();
      expect(
        drawn.find((row) => row.id === seed.comments.remark)?.people,
        `the remark's row ${at} does not name the Legion daemon by its words and key`
      ).toContain(daemonName(seed.project));
      await expect(threadsList(page), `a row ${at} names a session by its id`).not.toContainText(
        "legion-daemon:"
      );
      await expect(threadsList(page), `a row ${at} draws "Waits on you"`).not.toContainText(
        "Waits on you"
      );

      const long = threadRow(page, seed.messages.second).locator(SELECTORS.firstLine);
      const longText = ((await long.textContent()) ?? "").replace(/\s+/g, " ").trim();
      expect(longText.endsWith("…"), `the long first line ${at} is drawn whole in the DOM`).toBe(
        true
      );
      const styled = await long.evaluate((line) =>
        [line, ...line.querySelectorAll("*")].some((element) => {
          const style = getComputedStyle(element);
          return style.textOverflow === "ellipsis" || style.webkitLineClamp !== "none";
        })
      );
      expect(styled, `the long first line ${at} is cut by a style`).toBe(false);

      if (width === rowWidths()[0]) {
        const marked = answerTo(page, "PUT", `/api/v1/me/threads/${seed.messages.first}/read`);
        await openRow(page, key, seed.messages.first);
        await marked;
        await loadThreads(page, key);
        await expectRowsDrawn(page, `All ${at}`);
        await expect(
          threadRow(page, seed.messages.first).locator(SELECTORS.mark),
          `the first message thread keeps its mark ${at} once opened`
        ).toHaveCount(0);
      }
    }

    const second = seed.second;
    expect(second, "the seed wrote no second issue").not.toBeNull();
    if (second === null) return;
    const [secondRecords, secondReads] = await Promise.all([
      recordsById(second.key),
      markReads(second.key),
    ]);
    const note = secondRecords.get(second.note);
    expect(note, "the second issue's note is in no page of All").toBeDefined();
    if (note === undefined) return;
    const expected = expectedRow(note.record, note.thread, secondReads, second.key, seed.project);
    expect(expected.mark ?? "", "the server's records give the note no + mark").toMatch(/^\d+\+$/);
    await loadThreads(page, second.key);
    await expectRowsDrawn(page, `All of ${second.key}`);
    await expect(
      threadRow(page, second.note).locator(SELECTORS.mark),
      "the note's mark past the newest 200 events draws no +"
    ).toHaveText(expected.mark ?? "");
  });
});

// SLOW(>=2s): the whole seed, then every page of All drawn, four records opened, one reply sent
test("a reply with a quote begins its own record, and a thread on a deleted node keeps its row with a mark", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const { comments, messages } = seed;
    const linked = [
      { id: comments.postQuote, post: comments.post, segment: "comments" },
      { id: messages.quotingReply, post: messages.quoting, segment: "messages" },
    ] as const;
    const [records, reads] = await Promise.all([recordsById(key), markReads(key)]);
    await loadThreads(page, key);
    await drawEveryPage(page, "All");

    for (const { id: quote, post } of linked) {
      await expect(
        threadRow(page, quote),
        `the reply with a quote ${quote} begins no row`
      ).toHaveCount(1);
      await expect(threadRow(page, post), `the post ${post} keeps no row of its own`).toHaveCount(
        1
      );
      for (const id of [post, quote]) {
        const known = records.get(id);
        expect(known, `${id} is no record of the server's pages`).toBeDefined();
        if (known === undefined) continue;
        const expected = expectedRow(known.record, known.thread, reads, key, seed.project);
        await expect(
          threadRow(page, id).locator(SELECTORS.mark),
          `the row of ${id} counts writes of another record`
        ).toHaveCount(expected.mark === null ? 0 : 1);
        if (expected.mark !== null) {
          await expect(threadRow(page, id).locator(SELECTORS.mark)).toHaveText(expected.mark);
        }
      }
    }
    await expect(
      threadRow(page, comments.textQuote),
      "the reply with a quote inside a record on text begins a row of its own"
    ).toHaveCount(0);

    const nodeLinks = new Map(
      linked.map(({ id, post, segment }) => [id, `/issues/${key}/${segment}/${post}`] as const)
    );
    for (const id of [comments.postQuote, comments.post, messages.quotingReply, comments.text]) {
      const known = records.get(id);
      if (known === undefined) continue;
      await openRow(page, key, id);
      await expectEntriesDrawn(page, known.record, `the record ${id}`);
      if (known.record.quote !== null) {
        await expect(
          openedRecord(page).locator(SELECTORS.quote),
          `the record on text ${id} draws no words it quotes above its root`
        ).toHaveText(known.record.quote);
      }
      const link = openedRecord(page).locator(SELECTORS.nodeLink);
      const href = nodeLinks.get(id);
      if (href === undefined) {
        await expect(
          link,
          `the record ${id}, on no text or with its link owed, draws a link to a node`
        ).toHaveCount(0);
      } else {
        await expect(link, `the record on text ${id} draws no link to its node`).toHaveText(
          OPEN_IN_CONVERSATION
        );
        await expect(link, `the link of ${id} goes elsewhere than its node`).toHaveAttribute(
          "href",
          href
        );
      }
      await page.goBack();
      await expect(openedRecord(page)).toHaveCount(0);
    }

    await openRow(page, key, comments.postQuote);
    const reply = await sendFromBox(
      page,
      recordBox(page, "foot"),
      "Fifty would scroll.",
      `/api/v1/issues/${key}/comments`
    );
    await page.reload();
    await expect(
      recordEntry(page, reply.id),
      "the reply sent in the quoting record is not drawn in it after a reload"
    ).toBeVisible();
    const stored = (await getComment(comments.post)).replies?.find((one) => one.id === reply.id);
    expect(stored?.answers, "the reply is stored answering another entry").toBe(comments.postQuote);

    for (const { id, post } of linked) {
      await loadThreads(page, key, id);
      await openedRecord(page).locator(SELECTORS.nodeLink).click();
      await expectActivePreset(page, PRESET_NAMES.conversation);
      await expectOpeningLanded(page);
      await expect(
        nodeRow(page, post).first(),
        `the link of ${id} opens no view that draws its node`
      ).toBeVisible();
      await expect
        .poll(() => focusedNodeId(page), {
          message: `the link of the record ${id} does not focus its node ${post} in Conversation`,
        })
        .toBe(post);
    }
  });
});

test.skip("a reply with a quote begins its own record, and a thread on a deleted node keeps its row with a mark: the deleted node's words and the node anchor @owed", {
  annotation: {
    description:
      "Owed on dispatch://INFRA-1253: the comments read carries node_anchor, and a node can be deleted in Graph, only once that part's node anchor is on the base, so this reading is skipped until then.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedThreads, async (page, seed) => {
    const page1 = await readAs<{
      readonly threads: readonly {
        readonly comment: {
          readonly id: string;
          readonly node_anchor?: { readonly node?: { readonly state?: string } };
        };
      }[];
    }>(`/api/v1/issues/${seed.key}/comments?order=activity&person=in&limit=20&node_anchor=true`);
    const gone = page1.threads.filter((row) => row.comment.node_anchor?.node?.state === "gone");
    expect(gone.length, "the seed holds no thread on a node deleted in Graph").toBeGreaterThan(0);
    await loadThreads(page, seed.key);
    await drawEveryPage(page, "All");
    for (const { comment } of gone) {
      const row = threadRow(page, comment.id);
      await expect(
        row.locator(SELECTORS.gone),
        "a row on a deleted node draws no words for it"
      ).toHaveText(GONE_NODE);
      await expect(
        row.locator(SELECTORS.mark),
        "a row on a deleted node draws no mark"
      ).toHaveCount(1);
      await openRow(page, seed.key, comment.id);
      await expect(openedRecord(page).locator(SELECTORS.gone)).toHaveText(GONE_NODE);
      await expect(openedRecord(page).locator(SELECTORS.nodeLink)).toHaveCount(0);
      await page.goBack();
    }
    await openRow(page, seed.key, seed.comments.text);
    await expect(
      openedRecord(page).locator(SELECTORS.nodeLink),
      "the record on text draws no link to its node"
    ).toHaveCount(1);
  });
});

// SLOW(>=2s): the whole seed, then at each width two records opened, two replies sent from the
test("an opened thread draws each reply under the entry it answers, with one box at its foot, and marks the thread read @phone", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const { first, firstAgentReply } = seed.messages;
    const reads = watchApiRequests(page);
    for (const width of rowWidths()) {
      const at = `at ${width} px`;
      await page.setViewportSize(viewportAt(width));
      await loadThreads(page, key);
      await expectRowsDrawn(page, `All ${at}`);
      const opened = new Set<string>();

      const records = await recordsById(key);
      const record = records.get(first)?.record;
      expect(record, "the first message thread is in no page of All").toBeDefined();
      if (record === undefined) return;
      const marked =
        width === rowWidths()[0] ? answerTo(page, "PUT", `/api/v1/me/threads/${first}/read`) : null;
      await openRow(page, key, first);
      opened.add(first);
      if (width < SIDE_BY_SIDE_FROM) {
        await expect(threadsList(page), `the record ${at} stands beside the list`).toBeHidden();
      }
      await expectEntriesDrawn(page, record, `the first message thread ${at}`);
      await expect(
        openedRecord(page).locator(SELECTORS.box),
        `the record ${at} draws other than one box at rest`
      ).toHaveCount(1);
      await expect(
        recordBox(page, "foot"),
        `the record ${at} draws no box at its foot`
      ).toHaveCount(1);
      expect(
        (await drawnEntries(page)).filter((entry) => entry.edit),
        `a message ${at} carries Edit`
      ).toEqual([]);

      if (marked !== null) {
        await marked;
        await loadThreads(page, key);
        await expectRowsDrawn(page, `All ${at}`);
        await expect(
          threadRow(page, first).locator(SELECTORS.mark),
          "the first message thread keeps its mark after its read mark was written"
        ).toHaveCount(0);
        await openRow(page, key, first);
      }

      await recordEntry(page, first).getByRole("button", { exact: true, name: REPLY }).click();
      await expect(recordBox(page, first)).toHaveCount(1);
      await recordEntry(page, firstAgentReply)
        .getByRole("button", { exact: true, name: REPLY })
        .click();
      await expect(
        recordBox(page, firstAgentReply),
        `the reply control ${at} opens no box under its entry`
      ).toHaveCount(1);
      await expect(recordBox(page, first), `two reply boxes ${at} stand open`).toHaveCount(0);
      const underEntry = await sendFromBox(
        page,
        recordBox(page, firstAgentReply),
        `Under the agent's reply ${at}.`,
        `/api/v1/issues/${key}/messages`
      );
      expect(
        underEntry.sent.in_reply_to,
        `the reply control's box ${at} answers another entry`
      ).toBe(firstAgentReply);
      const atFoot = await sendFromBox(
        page,
        recordBox(page, "foot"),
        `At the foot ${at}.`,
        `/api/v1/issues/${key}/messages`
      );
      expect(
        atFoot.sent.in_reply_to,
        `the box at the foot ${at} answers another entry than the root`
      ).toBe(first);
      await page.reload();
      await expect(recordEntry(page, atFoot.id)).toBeVisible();
      const entries = await drawnEntries(page);
      const parent = entries.findIndex((entry) => entry.id === firstAgentReply);
      const under = entries.findIndex((entry) => entry.id === underEntry.id);
      expect(under, `the reply control's reply ${at} is not drawn under its entry`).toBeGreaterThan(
        parent
      );
      expect(
        entries
          .slice(parent + 1, under)
          .every((entry) => entry.depth > (entries[parent]?.depth ?? 0)),
        `the reply control's reply ${at} is drawn outside its entry's replies`
      ).toBe(true);
      expect(entries[under]?.depth, `the reply control's reply ${at} stands at another depth`).toBe(
        (entries[parent]?.depth ?? 0) + 1
      );
      expect(entries.at(-1)?.id, `the foot's reply ${at} is not drawn at the record's foot`).toBe(
        atFoot.id
      );
      const stored = (await getMessage(key, first)).replies ?? [];
      expect(
        stored.find((one) => one.id === underEntry.id)?.in_reply_to,
        "the reply control's reply is stored answering another entry"
      ).toBe(firstAgentReply);
      expect(
        stored.find((one) => one.id === atFoot.id)?.in_reply_to,
        "the foot's reply is stored answering another entry"
      ).toBe(first);

      await loadThreads(page, key);
      await expectRowsDrawn(page, `All ${at}`);
      await openRow(page, key, seed.comments.remark);
      opened.add(seed.comments.remark);
      await expect(
        recordEntry(page, seed.comments.remark).getByRole("button", { exact: true, name: EDIT }),
        `the reader's own comment ${at} carries no Edit`
      ).toHaveCount(1);
      expect(
        (await drawnEntries(page)).filter((entry) => entry.edit).map((entry) => entry.id),
        `an entry ${at} that is not the reader's carries Edit`
      ).toEqual([seed.comments.remark]);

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

test.skip("an opened thread draws each reply under the entry it answers, with one box at its foot, and marks the thread read: the selection control in the opened record @owed", {
  annotation: {
    description:
      "Owed on INFRA-1196: on main the Threads list draws no row for the thread this test writes in.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedThreads, async (page, seed) => {
    await loadThreads(page, seed.key);
    await expectRowsDrawn(page, "All");
    await openRow(page, seed.key, seed.comments.text);
    const root = recordEntry(page, seed.comments.text);
    await root.evaluate((entry) => {
      const range = document.createRange();
      range.selectNodeContents(entry.querySelector("[data-author-text]") ?? entry);
      const selection = window.getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
    });
    await expect(
      page.getByRole("button", { exact: true, name: "Comment" }),
      "selected words of an opened record draw no selection control"
    ).toBeVisible();
  });
});

// SLOW(>=2s): the whole seed, then the open ask opened, answered in its ask body, and read until
test("an open ask opened in Threads draws the ask body, its replies and one box", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const ask = seed.asks.open;
    const record = (await recordsById(key)).get(ask)?.record;
    expect(record, "the open ask is in no page of All").toBeDefined();
    if (record === undefined) return;
    const reads = await watchLoad(page);
    await loadThreads(page, key);
    await expectRowsDrawn(page, "All");
    await openRow(page, key, ask);
    const body = openedRecord(page).locator("[data-ask-body]");
    await expect(body, "the open ask is drawn by no ask body").toHaveCount(1);
    await expectEntriesDrawn(page, record, "the open ask");
    await expect(
      openedRecord(page).locator(`${SELECTORS.box}, [data-ask-answer]`),
      "the open ask draws other than one box"
    ).toHaveCount(1);
    await expectNothingLater(page, reads, () =>
      expect(body.locator("[data-ask-answer]"), "the ask body draws no answer box").toHaveCount(1)
    );
    expect(
      reads.requests.filter(
        (sent) =>
          sent.method === "GET" &&
          new URL(sent.path, "http://dispatch").pathname === `/api/v1/asks/${ask}`
      ),
      "the open ask's replies are read through GET /api/v1/asks/{id}"
    ).toEqual([]);

    await body.locator("[data-ask-answer]").fill("Yes, leave them out.");
    await body.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect
      .poll(async () => (await getAsk(ask)).ask.state, {
        message: "the answer did not settle the ask",
      })
      .not.toBe("open");
    await expect(
      recordBox(page, "foot"),
      "the settled ask's record draws no box at its foot"
    ).toHaveCount(1);
    await expect(openedRecord(page).locator(SELECTORS.box)).toHaveCount(1);
  });
});

// The shell rereads the pending credential requests, and the agent registry the states of the
// agents that it names, every 15 s, with New thread open or not.
const SHELL_POLLS: ReadonlySet<string> = new Set([
  "/api/v1/agents/states",
  "/api/v1/credential-requests",
]);

// SLOW(>=2s): the whole seed with two parties, then New thread opened twice, each send read back
test("New thread sends a message to an agent, and the agent's reply comes back in that thread @phone", async ({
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
    const reads = watchApiRequests(page);
    await loadThreads(page, key);
    await expectQueriesSettled(page, reads, () => expectRowsDrawn(page, "All"));

    for (const [party, delivery] of [
      [live, plainDelivery([live.capabilities])],
      [stopped, "aside"],
    ] as const) {
      const words = `A new thread to ${party.title}.`;
      if (width < SIDE_BY_SIDE_FROM && (await backToList(page).count()) > 0) {
        await backToList(page).click();
      }
      reads.reset();
      await expect(
        threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }),
        "Threads draws no New thread under its rows"
      ).toBeVisible();
      await threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }).click();
      const panel = newThreadPanel(page);
      await expect(panel, "New thread opens nothing").toBeVisible();
      const box = panel.getByRole("textbox", { exact: true, name: NEW_THREAD_BOX });
      await expect(box, "New thread puts no caret in its box").toBeFocused();

      const chooser = panel.getByRole("listbox", { exact: true, name: CHOOSER });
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
      const filter = panel.getByRole("combobox", { exact: true, name: CHOOSER_FILTER });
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
      const send = panel.getByRole("button", { exact: true, name: SEND });
      await expect(send, "Send is offered with no agent chosen").toBeDisabled();
      const option = chooser.locator(`[data-thread-party="${party.target}"]`);
      await option.click();
      await expect(option).toHaveAttribute("aria-selected", "true");
      await expect(send, "Send is offered with no words").toBeDisabled();
      await box.fill(words);
      await expect(send, "Send is not offered once an agent and words are there").toBeEnabled();
      expect(
        reads.requests
          .filter((sent) => sent.method === "GET")
          .map((sent) => new URL(sent.path, "http://dispatch").pathname)
          .filter(
            (path) =>
              path !== "/api/v1/agents" &&
              path !== `/api/v1/issues/${key}/collaborators` &&
              !SHELL_POLLS.has(path)
          ),
        "New thread's chooser reads what the @ picker does not"
      ).toEqual([]);

      const answered = answerTo(page, "POST", `/api/v1/issues/${key}/messages`);
      await send.click();
      const response = await answered;
      expect(response.status(), "New thread's send was not stored").toBe(201);
      const sent: Record<string, unknown> = response.request().postDataJSON();
      expect(sent, "New thread sent another message").toMatchObject({
        body: words,
        delivery,
        target: party.target,
      });
      expect(sent.in_reply_to ?? null, "New thread's message answers a thread").toBeNull();
      const id = await createdId(response);
      await expect(page, "the new thread is not opened at its address").toHaveURL(
        endsWith(threadsPath(key, id))
      );
      await expect(openedRecord(page)).toHaveAttribute("data-thread-record", id);
      const stored = await getMessage(key, id);
      expect(stored.message.target, "the stored message names another target").toBe(party.target);
      expect(
        stored.message.deliveries?.find((attempt) => attempt.attempt === 1)?.delivery,
        "the stored message carries another delivery"
      ).toBe(delivery);

      const reply = await createMessage(
        key,
        { body: "On my way.", in_reply_to: id },
        { actor: PLANNER, as: "agent" }
      );
      await expect(
        recordEntry(page, reply.id),
        "the agent's reply is not drawn in the thread"
      ).toBeVisible();

      if (width < SIDE_BY_SIDE_FROM) await backToList(page).click();
      for (const choice of ["all", "mine"] as const) {
        await pickChoice(page, choice);
        await expect
          .poll(async () => (await drawnRows(page))[0]?.id, {
            message: `the new thread is not the first row of ${CHOICES[choice]}`,
          })
          .toBe(id);
      }
      if (party === live) {
        await page.goto("/");
        await expect(
          page.locator(`[data-inbox-row="${replyRowId(id)}"]`),
          "the new thread with the agent's reply is not on the reader's Inbox"
        ).toBeVisible();
        await loadThreads(page, key);
        await expectRowsDrawn(page, "All");
      }
    }
  });
});

test.skip("New thread sends a message to an agent, and the agent's reply comes back in that thread: the new thread is no row of the outline @owed", {
  annotation: {
    description:
      "Owed on INFRA-1196: on main the outline can draw a new thread's message as one of its rows.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedWithParties, async (page, seed) => {
    await loadThreads(page, seed.key);
    await expectRowsDrawn(page, "All");
    await threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }).click();
    const panel = newThreadPanel(page);
    await panel
      .getByRole("listbox", { exact: true, name: CHOOSER })
      .locator('[data-thread-party="role:planner"]')
      .click();
    const sent = await sendFromBox(
      page,
      panel,
      "No row of the outline.",
      `/api/v1/issues/${seed.key}/messages`,
      NEW_THREAD_BOX
    );
    await gotoIssue(page, presetPath(seed.key, "conversation"));
    await expectIssuePageDrawn(page);
    await expect(
      nodeRow(page, sent.id),
      "New thread's message is a row of the outline"
    ).toHaveCount(0);
  });
});

// SLOW(>=2s): the whole seed with the live planner, then each box of Threads the writing list
test("@ in a box that writes a comment names an agent, and a box that writes a message offers no @", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedWithParties, async (page, seed) => {
    const key = seed.key;
    await loadThreads(page, key);
    await expectRowsDrawn(page, "All");

    await openRow(page, key, seed.comments.remark);
    const commentBox = recordBox(page, "foot");
    await commentBox.getByRole("textbox", { exact: true, name: REPLY_BOX }).fill("@");
    const picker = refPicker(page);
    await expect(picker, "@ in a comment box of Threads opens no picker").toBeVisible();
    await picker
      .getByRole("option", { name: /^planner\b/ })
      .first()
      .click();
    const field = commentBox.getByRole("textbox", { exact: true, name: REPLY_BOX });
    await field.press("End");
    await field.pressSequentially(" can you check the list?");
    const answered = answerTo(page, "POST", `/api/v1/issues/${key}/comments`);
    await commentBox.getByRole("button", { exact: true, name: SEND }).click();
    const id = await createdId(await answered);
    const stored = (await getComment(seed.comments.remark)).replies?.find((one) => one.id === id);
    expect(
      (stored?.mentions ?? []).map((mention) => mention.target),
      "the comment sent from Threads stores no mention of the agent chosen"
    ).toContain("role:planner");

    await page.goBack();
    await openRow(page, key, seed.messages.first);
    await recordBox(page, "foot").getByRole("textbox", { exact: true, name: REPLY_BOX }).fill("@");
    await nextFrames(page);
    await expect(refPicker(page), "@ in a message box of Threads opens the picker").toHaveCount(0);

    await loadThreads(page, key);
    await threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }).click();
    await newThreadPanel(page)
      .getByRole("textbox", { exact: true, name: NEW_THREAD_BOX })
      .fill("@");
    await expect(refPicker(page), "@ in New thread's box opens the picker").toHaveCount(0);

    const rows = DISPATCH_WRITING_BOXES.filter((row) =>
      row.files.some((file) => file.includes("/features/issue-page/threads/"))
    );
    expect(rows.length, "the writing boxes' list names no box of Threads").toBeGreaterThan(0);
    for (const row of rows) {
      const write: string = row.write;
      expect(
        row.covered,
        `the box ${row.box} writing ${write} carries the picker where it writes a message, or none where it writes a comment's words, a comment or its edit`
      ).toBe(write === "comment" || write === "comment-edit");
      await loadThreads(page, key);
      await expectRowsDrawn(page, "All");
      let scope: Locator;
      if (write === "comment") {
        await openRow(page, key, seed.comments.remark);
        scope = openedRecord(page);
      } else if (write === "comment-edit") {
        await openRow(page, key, seed.comments.remark);
        await recordEntry(page, seed.comments.remark)
          .getByRole("button", { exact: true, name: EDIT })
          .click();
        scope = openedRecord(page);
      } else if (write === "message-reply") {
        await openRow(page, key, seed.messages.first);
        scope = openedRecord(page);
      } else {
        await threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }).click();
        scope = newThreadPanel(page);
      }
      const reached = row.reach.startsWith("[")
        ? scope.locator(row.reach)
        : scope.getByRole("textbox", { exact: true, name: row.reach });
      await expect(reached.first(), `the box ${row.box} is not where its row says`).toBeVisible();
      for (const trigger of ["@", "#", "[["]) {
        await reached.first().fill(trigger);
        if (row.covered) {
          await expect(
            refPicker(page),
            `${trigger} in the box ${row.box} opens no picker`
          ).toBeVisible();
        } else {
          await nextFrames(page);
          await expect(
            refPicker(page),
            `${trigger} in the box ${row.box} opens the picker`
          ).toHaveCount(0);
        }
      }
    }
  });
});

interface Address {
  readonly path: string;
  readonly record: string;
  readonly under: Choice;
  readonly focus?: string;
}

// SLOW(>=2s): the whole seed with the second issue, then eleven loads of R12's addresses, six
test("/threads, /threads/<id> and the address of a message only Threads draws open Threads, and Back and Escape return to the list", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  await phase(browser, seedWithSecond, async (page, seed) => {
    const key = seed.key;
    const reads = await watchLoad(page);
    const [allFirst, agentsFirst] = await Promise.all([allPages(key), agentsPages(key)]);
    const heldRows = {
      agents: new Set(pageIds(agentsFirst.slice(0, 1)).flat()),
      all: new Set(pageIds(allFirst.slice(0, 1)).flat()),
    };

    await gotoIssue(page, threadsPath(key));
    await expectThreadsDrawn(page, "/threads");
    await expect(choiceButton(page, "all"), "/threads opens with All off").toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await expect(openedRecord(page), "/threads opens a record").toHaveCount(0);

    const addresses: Address[] = [
      { path: threadsPath(key, seed.asks.open), record: seed.asks.open, under: "all" },
      { path: threadsPath(key, seed.comments.remark), record: seed.comments.remark, under: "all" },
      { path: threadsPath(key, seed.messages.first), record: seed.messages.first, under: "all" },
      {
        path: threadsPath(key, seed.comments.postQuote),
        record: seed.comments.postQuote,
        under: "all",
      },
      {
        path: threadsPath(key, seed.messages.agents),
        record: seed.messages.agents,
        under: "agents",
      },
      { path: threadsPath(key, seed.messages.note), record: seed.messages.note, under: "all" },
      {
        focus: seed.messages.agentsReply,
        path: buildIssuePath({ id: seed.messages.agentsReply, key, kind: "message" }),
        record: seed.messages.agents,
        under: "agents",
      },
      {
        focus: seed.messages.note,
        path: buildIssuePath({ id: seed.messages.note, key, kind: "message" }),
        record: seed.messages.note,
        under: "all",
      },
    ];
    for (const address of addresses) {
      await gotoIssue(page, address.path);
      await expectThreadsDrawn(page, address.path);
      await expect(openedRecord(page), `${address.path} opens another record`).toHaveAttribute(
        "data-thread-record",
        address.record
      );
      await expect(
        choiceButton(page, address.under),
        `${address.path} opens with ${CHOICES[address.under]} off`
      ).toHaveAttribute("aria-pressed", "true");
      if (
        address.under !== "mine" &&
        address.under !== "waiting" &&
        heldRows[address.under].has(address.record)
      ) {
        await expect(
          threadRow(page, address.record),
          `${address.path} draws no row of its record`
        ).toHaveCount(1);
      }
      if (address.focus !== undefined) {
        await expect
          .poll(() => focusInside(recordEntry(page, address.focus ?? "")), {
            message: `${address.path} does not focus its message`,
          })
          .toBe(true);
      }
    }

    let opened = 0;
    for (const address of addresses.slice(0, 6)) {
      await loadThreads(page, key);
      await pickChoice(page, address.under);
      if (!heldRows[address.under === "agents" ? "agents" : "all"].has(address.record)) continue;
      await openRow(page, key, address.record);
      opened += 1;
    }
    expect(
      opened,
      `row 10 opened ${opened} held records by their rows' links, expected at least 1`
    ).toBeGreaterThan(0);

    const outlinePath = buildIssuePath({ id: seed.messages.first, key, kind: "message" });
    await gotoIssue(page, outlinePath);
    await expect(
      threadsView(page),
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
      threadsView(page),
      `${daemonPath} opens Threads where the history draws it`
    ).toHaveCount(0);
    await expect(marginShell(page), `${daemonPath} does not open Details`).toBeVisible();
    const turn = historyItem(page, seed.messages.daemon);
    await expect(turn, `${daemonPath} does not mark its turn in the history`).toHaveAttribute(
      "aria-current",
      "true"
    );
    await expect(turn, `${daemonPath} leaves its turn off screen`).toBeInViewport();

    const second = seed.second;
    expect(second, "the seed wrote no second issue").not.toBeNull();
    for (const id of [second?.note ?? "", "not-a-thread"]) {
      reads.reset();
      await gotoIssue(page, threadsPath(key, id));
      await expectThreadsDrawn(page, threadsPath(key, id));
      await expect(
        threadsMain(page).getByText(NOT_FOUND_LINE, { exact: true }),
        `/threads/${id} draws no line for an address it cannot find`
      ).toBeVisible();
      await expect(openedRecord(page), `/threads/${id} opens a record`).toHaveCount(0);
    }
    await expectNothingLater(page, reads, () =>
      expect(threadsMain(page).getByText(NOT_FOUND_LINE, { exact: true })).toBeVisible()
    );
    expect(
      reads.requests.filter((sent) => sent.path.includes("/not-a-thread")),
      "an id that is no UUID is looked up"
    ).toEqual([]);

    const target = [...heldRows.all][0] ?? "";
    await loadThreads(page, key);
    await expectRowsDrawn(page, "All");
    await openRow(page, key, target);
    await page.goBack();
    await expect(page, "Back does not return to the list").toHaveURL(endsWith(threadsPath(key)));
    await expect(openedRecord(page)).toHaveCount(0);
    await expect(choiceButton(page, "all")).toHaveAttribute("aria-pressed", "true");
    await openRow(page, key, target);
    await focusThePage(page);
    await page.keyboard.press("Escape");
    await expect(page, "Escape does not return to the list").toHaveURL(endsWith(threadsPath(key)));
    await expect(openedRecord(page)).toHaveCount(0);
    await openRow(page, key, target);
    const box = recordBox(page, "foot").getByRole("textbox", { exact: true, name: REPLY_BOX });
    await box.click();
    await box.pressSequentially("Words kept.");
    await page.keyboard.press("Escape");
    await expect(openedRecord(page), "Escape in a box closes the record").toHaveAttribute(
      "data-thread-record",
      target
    );
    await expect(box, "Escape in a box keeps the caret there").not.toBeFocused();
    await expect(box, "Escape in a box loses its words").toHaveValue("Words kept.");
  });
});

test.skip("/threads, /threads/<id> and the address of a message only Threads draws open Threads, and Back and Escape return to the list: a message's context row opens its record in Threads @owed", {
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
    await expectThreadsDrawn(page, "a message's context row");
    await expect(
      recordEntry(page, id),
      "the context row opens no record holding its message"
    ).toHaveCount(1);
  });
});


const focusNow = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    const card = own.getAttribute("data-margin-item");
    const where = own.closest("[data-failed-read]") === null ? "" : "LINE ";
    return `${card === null ? "" : "CARD "}${where}${own.tagName} ${own.closest("[data-node-id]")?.getAttribute("data-node-id") ?? ""} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 40)}`;
  });

const WAYS = [
  ["by mouse", "mouse", undefined],
  ["by key", "key", undefined],
  ["by key, then Tab before the card comes", "key", "Tab"],
  ["by mouse, then Tab before the card comes", "mouse", "Tab"],
  ["by key, and the read fails again", "key", "fails"],
] as const;

for (const [words, way, then] of WAYS) {
  // SLOW(>=2s): seeds the thread matrix and retries a failed position read.
  test(`own position retry ${words}: ${then === "Tab" ? "the focus stays where the reader put it" : then === "fails" ? "the focus stays on Retry" : "the card has the focus"}`, async ({ browser }) => {
    test.setTimeout(120_000);
    await phase(browser, seedThreads, async (page, seed) => {
      const { text } = seed.comments;
      const read = await page.request.get(`/api/v1/comments/${text}`);
      const { comment: { anchor_block: _position, ...comment }, ...envelope } = await read.json();
      const readsPosition = (url: URL) => url.pathname === `/api/v1/comments/${text}`;
      const fail = (route: Route) => route.fulfill({ json: { ...envelope, comment: { ...comment, anchor_block_error: "DOC_SERVICE_UNAVAILABLE" } } });
      await page.route(readsPosition, fail);
      await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
      await gotoIssue(page, `/issues/${seed.key}/comments/${text}`);
      const failure = issuePage(page).locator("[data-issue-body] [data-failed-read]");
      await expect(failure, "STEP the line is drawn").toBeVisible();
      const addressed = tree(page).locator(`[data-node-row][data-issue-comment-result="${text}"]`);
      await expect(addressed, "STEP the row of the comment has the focus").toBeFocused();
      await page.waitForTimeout(600);
      const answer = Promise.withResolvers<void>();
      let asked = 0;
      await page.unroute(readsPosition, fail);
      await page.route(readsPosition, async (route) => {
        asked += 1;
        await answer.promise;
        if (then === "fails") await fail(route);
        else await route.continue();
      });
      await untilRoutesSeeRequests(page);
      const retry = failure.getByRole("button", { name: /^Retry(ing…)?$/u });
      if (way === "key") {
        await retry.focus();
        await page.keyboard.press("Enter");
      } else await retry.click();
      await expect.poll(() => asked, { message: "STEP Retry asks the read again" }).toBeGreaterThan(0);
      await page.waitForTimeout(400);
      const held = await focusNow(page);
      if (then === "Tab") await page.keyboard.press("Tab");
      const put = await focusNow(page);
      const seen: string[] = [];
      await page.evaluate(() => {
        const noted: string[] = [];
        (window as Window & { ownMoves?: string[] }).ownMoves = noted;
        for (const type of ["focusin", "focusout"])
          window.addEventListener(type, (event) => {
            const node = event.target as Element;
            noted.push(`${performance.now().toFixed(0)} ${type} ${node.tagName}${node.hasAttribute("data-margin-item") ? " CARD" : ""} ${node.closest("[data-node-id]")?.getAttribute("data-node-id") ?? ""} ${(node.getAttribute("aria-label") ?? node.textContent ?? "").trim().slice(0, 30)}`);
          }, true);
      });
      answer.resolve();
      const until = Date.now() + 4000;
      while (Date.now() < until) {
        const now = await focusNow(page);
        if (seen.at(-1) !== now) seen.push(now);
        await page.waitForTimeout(16);
      }
      const moves = await page.evaluate(() => (window as Window & { ownMoves?: string[] }).ownMoves ?? []);
      console.log(`POSITION ${words}: while out ${held} | put ${put} | then ${JSON.stringify(seen)} | moves ${JSON.stringify(moves)}`);
      expect.soft(held, "the focus stays on Retry while its read is out").toContain("LINE BUTTON");
      if (then === "fails") {
        await expect(failure).toBeVisible();
        expect.soft(seen.at(-1)).toContain("LINE BUTTON");
        return;
      }
      await expect(failure, "STEP the line goes").toHaveCount(0);
      const card = nodeRow(page, "spec#b-r1").locator(`[data-text-margin] [data-margin-item="${text}"]`);
      await expect(card, "STEP the card is drawn").toBeVisible();
      if (then === "Tab") {
        expect.soft(put, "STEP Tab moves the focus off Retry").not.toContain("LINE");
        const node = (each: string) => each.split(" ").slice(0, 2).join(" ");
        expect.soft(seen.filter((each) => node(each) !== node(put)), "nothing moves the focus that the reader put").toEqual([]);
        expect.soft(moves, "no focus event after the reader's Tab").toEqual([]);
      } else {
        expect.soft(seen.at(-1), "the card has the focus").toContain("CARD");
        expect.soft(seen.filter((each) => each === "BODY").length, "the focus is not long on the page body").toBeLessThanOrEqual(1);
      }
    });
  });
}
