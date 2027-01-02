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
import { readsBlocks } from "./document-reads";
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
import { filesControl, openFilesList, pinsList } from "./issue-page-h";
import { childrenSection, expectActivePreset, focusedNodeId, focusInside } from "./issue-page-i";
import { composer, composerTarget, outlineEnd, panelEntry, replyFromRow } from "./issue-page-l";
import { historyItem, showWholeHistory } from "./issue-page-m";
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
import { pressChord } from "./keyboard";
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
  await pressChord(page, "t", "t");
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

// SLOW(>=2s): seeds the thread matrix, opens four comment addresses, and retries a failed position read.
test("addresses of a comment on Outline text open its thread and focus the named post", async ({
  browser,
}) => {
  await phase(browser, seedThreads, async (page, seed) => {
    const { text, textReply } = seed.comments;
    const read = await page.request.get(`/api/v1/comments/${text}`);
    expect(read.status()).toBe(200);
    const {
      comment: { anchor_block: position, ...comment },
      ...envelope
    } = await read.json();
    expect(comment.anchor?.quote).toBe("merges them by last activity");
    expect(position?.id).toBe(comment.anchor.block_id);
    expect(position?.id).not.toBe("r1");
    expect(position?.path.map(({ id }: { id: string }) => id)).toContain("r1");
    const lead = "The next paragraph gives the order of the list.";
    await editArtifact(
      comment.anchor.artifact_id,
      { ops: [{ before: `block:${position.id}`, markdown: lead, op: "insert" }] },
      OUTLINE_WRITER
    );

    const rootPath = `/issues/${seed.key}/comments/${text}`;

    const firstWidth = rowWidths()[0] ?? DESKTOP_WIDTH;
    for (const [path, named, width] of [
      [rootPath, text, firstWidth],
      [`/issues/${seed.key}/conversation?comment=${textReply}`, textReply, PHONE_WIDTH],
    ] as const) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, path);
      await expectIssuePageDrawn(page);
      await expectActivePreset(page, PRESET_NAMES.conversation);
      await expect(threadsView(page)).toHaveCount(0);
      const row = nodeRow(page, "spec#b-r1");
      await expect(
        row.locator("[data-node-words]").getByText("merges them by last activity", { exact: false })
      ).toBeVisible();
      const card = row.locator(`[data-text-margin] [data-margin-item="${text}"]`);
      await expect(card.getByText("Is a tie broken by the id?", { exact: true })).toBeVisible();
      await expect(
        card.getByText("Yes, the larger id comes first.", { exact: true })
      ).toBeVisible();
      const post = named === text ? card : card.locator(`[data-issue-comment-result="${named}"]`);
      await expect(post).toBeFocused();
      await expect(post).toBeInViewport();
      if (width === DESKTOP_WIDTH) {
        await closeDetails(page);
        const prose = row.locator("[data-node-words]");
        await expect(prose.getByText(lead, { exact: true })).toBeVisible();
        const paragraph = prose.getByText(COMMENTED_PARAGRAPH, { exact: true });
        await expect
          .poll(
            async () => {
              const line = await paragraph.evaluate((element) => {
                const quote = "merges them by last activity";
                const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
                for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
                  const start = node.textContent?.indexOf(quote) ?? -1;
                  if (start < 0) continue;
                  const range = document.createRange();
                  range.setStart(node, start);
                  range.setEnd(node, start + quote.length);
                  return range.getClientRects()[0]?.top ?? null;
                }
                return null;
              });
              const words = await prose.boundingBox();
              const margin = await card.boundingBox();
              return (
                line !== null &&
                words !== null &&
                margin !== null &&
                line - words.y >= 12 &&
                margin.x >= words.x + words.width &&
                Math.abs(margin.y - line) <= 3
              );
            },
            { message: "the wide comment is not beside the quoted line below the first paragraph" }
          )
          .toBe(true);
      }
      const composer = card.getByRole("form", { name: "Comment composer" });
      await expect(composer).toHaveCount(0);
      const reply = card.getByRole("button", { exact: true, name: "Reply" });
      await reply.click();
      const field = composer.getByRole("textbox");
      await expect(field).toBeFocused();
      await field.fill("Keep this draft in the margin");
      await composer.getByRole("button", { name: "Cancel reply" }).click();
      await expect(composer).toHaveCount(0);
      await expect(reply).toBeFocused();
      await expect(post).toBeVisible();
      await reply.click();
      await expect(field).toHaveValue("Keep this draft in the margin");
      await field.clear();
      await composer.getByRole("button", { name: "Cancel reply" }).click();
    }

    const readsPosition = (url: URL) => url.pathname === `/api/v1/comments/${text}`;
    const failPosition = (route: Route) =>
      route.fulfill({
        json: {
          ...envelope,
          comment: { ...comment, anchor_block_error: "DOC_SERVICE_UNAVAILABLE" },
        },
      });
    await page.route(readsPosition, failPosition);
    await untilRoutesSeeRequests(page);
    await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
    await gotoIssue(page, rootPath);
    await page.addStyleTag({ content: "[data-issue-body] { max-width: 720px; }" });
    const failure = issuePage(page).locator("[data-issue-body] [data-failed-read]");
    await expect(failure).toBeVisible();
    await expect(issuePage(page).locator("[data-text-margin]")).toHaveCount(0);
    const row = nodeRow(page, "spec#b-r1");
    const addressed = tree(page).locator(`[data-node-row][data-issue-comment-result="${text}"]`);
    await expect(tree(page)).toBeVisible();
    await expect(row.getByText("merges them by last activity", { exact: false })).toBeVisible();
    await expect(addressed.getByText("Is a tie broken by the id?", { exact: true })).toBeVisible();
    await expect(addressed).toBeFocused();
    await page.unroute(readsPosition, failPosition);
    await failure.getByRole("button", { exact: true, name: "Retry" }).click();
    await expect(failure).toHaveCount(0);
    const card = row.locator(`[data-text-margin] [data-margin-item="${text}"]`);
    await expect(card).toBeFocused();
    await expect(card.getByText("Is a tie broken by the id?", { exact: true })).toBeVisible();
    await expect
      .poll(async () => {
        const prose = await row.locator("[data-node-words]").boundingBox();
        const margin = await card.boundingBox();
        return prose !== null && margin !== null && margin.y >= prose.y + prose.height;
      })
      .toBe(true);

    await card.getByRole("button", { exact: true, name: "Reply" }).click();
    const replyField = card.getByRole("form", { name: "Comment composer" }).getByRole("textbox");
    await expect(replyField).toBeFocused();
    const draft = "A draft held through the position refresh.";
    await replyField.fill(draft);

    await page.route(readsPosition, failPosition);
    await untilRoutesSeeRequests(page);
    const traffic = watchApiRequests(page);
    const refreshed = page.waitForResponse((response) => readsPosition(new URL(response.url())));
    const reply = "A new reply while the editor is open.";
    await createComment(seed.key, { body: reply, reply_to: text });
    await expectQueriesSettled(page, traffic, async () => {
      expect(await (await refreshed).json()).toMatchObject({
        comment: { anchor_block_error: "DOC_SERVICE_UNAVAILABLE" },
      });
    });
    await expect(card.getByText(reply, { exact: true })).toBeVisible();
    await expect(replyField).toHaveValue(draft);
    await replyField.clear();
    await page.unroute(readsPosition, failPosition);

    await changeIssueStatus(seed.key, { status: "done" });
    await gotoIssue(page, rootPath);
    await expect(card).toBeFocused();
    await card.getByRole("button", { exact: true, name: "Reply" }).click();
    await expect(replyField).toBeFocused();
  });
});

const MARGIN_REFUSAL = "The first send is refused.";
const KEPT_REPLY = /your reply.*\bis kept\b/i;

function outlineCommentAddress(key: string, id: string): string {
  return `/issues/${key}/comments/${id}`;
}

function marginCard(scope: Page | Locator, id: string): Locator {
  return scope.locator(`[data-margin-item="${id}"]`);
}

function outlineTextCard(page: Page, root: string): Locator {
  return marginCard(issuePage(page).getByRole("complementary", { name: "Comments on text" }), root);
}

function commentForm(card: Locator): Locator {
  return card.getByRole("form", { name: "Comment composer" });
}

async function followCommentAddress(page: Page, card: Locator, key: string, id: string) {
  const address = outlineCommentAddress(key, id);
  await card
    .getByRole("link")
    .and(card.locator(`a[href="${address}"]`))
    .click();
  await expect(page).toHaveURL(endsWith(address));
}

async function pressOutlineReply(page: Page, root: string, target: string): Promise<Locator> {
  const card = outlineTextCard(page, root);
  const post = target === root ? card : card.locator(`[data-issue-comment-result="${target}"]`);
  await expect(post).toBeFocused();
  await page.keyboard.press("r");
  const field = commentForm(card).getByRole("textbox");
  await expect(field).toBeFocused();
  return field;
}

async function refuseNextMarginPost(page: Page, path: string): Promise<void> {
  let refused = false;
  await page.route(endsWith(path), (route) => {
    if (route.request().method() !== "POST" || refused) return route.fallback();
    refused = true;
    return route.fulfill({
      json: { code: "UNAVAILABLE", error: MARGIN_REFUSAL },
      status: 409,
    });
  });
}

async function sendMarginReply(page: Page, form: Locator, path: string): Promise<Response> {
  const [response] = await Promise.all([
    answerTo(page, "POST", path),
    form.getByRole("button", { exact: true, name: SEND }).click(),
  ]);
  return response;
}

async function expectStoredMarginReply(
  response: Response,
  root: string,
  target: string,
  words: string
): Promise<string> {
  expect(response.status()).toBe(201);
  expect(response.request().postDataJSON()).toMatchObject({ body: words, reply_to: target });
  const id = await createdId(response);
  expect((await getComment(id)).comment).toMatchObject({
    answers: target,
    body: words,
    reply_to: root,
  });
  return id;
}

async function expectRefusedMarginReply(form: Locator, words: string): Promise<void> {
  await expect(form.getByRole("textbox")).toHaveValue(words);
  await expect(form.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
}

async function seedOutlineReplyAddresses() {
  const {
    key,
    comments: { text: root },
  } = await seedThreads();
  const nested = await createComment(
    key,
    { body: "A person replies to the comment on the list.", reply_to: root },
    { login: "bob" }
  );
  await createComment(key, {
    body:
      `[Read the root comment](dispatch://${key}/comment/${root}) and ` +
      `[read the nested comment](dispatch://${key}/comment/${nested.id}).`,
    reply_to: root,
  });
  return { key, nested: nested.id, root };
}

test.describe("Outline reply address changes", () => {
  // SLOW(>=2s): opens a signed thread, follows its root link, goes Back, sends and reopens the root draft.
  test("Back from a typed root reply lets r send to the nested post and keeps the root draft", async ({
    browser,
  }) => {
    await phase(browser, seedOutlineReplyAddresses, async (page, { key, root, nested }) => {
      const path = `/api/v1/issues/${key}/comments`;
      const nestedAddress = outlineCommentAddress(key, nested);
      const card = outlineTextCard(page, root);
      const form = commentForm(card);
      const rootWords = "These words stay with the root.";
      const nestedWords = "These words answer the nested post.";
      await gotoIssue(page, nestedAddress);
      await followCommentAddress(page, card, key, root);
      const rootField = await pressOutlineReply(page, root, root);
      await page.keyboard.type(rootWords);
      await expect(rootField).toHaveValue(rootWords);

      await page.goBack();
      await expect(page).toHaveURL(endsWith(nestedAddress));
      const nestedField = await pressOutlineReply(page, root, nested);
      await expect(nestedField).toHaveValue("");
      await page.keyboard.type(nestedWords);
      await expect(nestedField).toHaveValue(nestedWords);
      const response = await sendMarginReply(page, form, path);
      await expectStoredMarginReply(response, root, nested, nestedWords);

      await followCommentAddress(page, card, key, root);
      await expect(await pressOutlineReply(page, root, root)).toHaveValue(rootWords);
    });
  });

  for (const from of ["nested", "root"] as const) {
    const to = from === "nested" ? "root" : "nested";
    // SLOW(>=2s): refuses a real browser send, follows two signed addresses and reads back the accepted send.
    test(`a refused ${from} reply leaves r free to send to the ${to} post`, async ({ browser }) => {
      await phase(browser, seedOutlineReplyAddresses, async (page, seed) => {
        const { key, root } = seed;
        const path = `/api/v1/issues/${key}/comments`;
        const card = outlineTextCard(page, root);
        const form = commentForm(card);
        const refusedWords = `Keep these refused words for the ${from} post.`;
        const sentWords = `Send these fresh words to the ${to} post.`;
        await refuseNextMarginPost(page, path);
        await gotoIssue(page, outlineCommentAddress(key, seed[from]));
        await pressOutlineReply(page, root, seed[from]);
        await page.keyboard.type(refusedWords);
        const refused = await sendMarginReply(page, form, path);
        expect(refused.status()).toBe(409);
        expect(refused.request().postDataJSON()).toMatchObject({
          body: refusedWords,
          reply_to: seed[from],
        });
        await expectRefusedMarginReply(form, refusedWords);

        await followCommentAddress(page, card, key, seed[to]);
        const fresh = await pressOutlineReply(page, root, seed[to]);
        await expect(fresh).toHaveValue("");
        await page.keyboard.type(sentWords);
        await expect(fresh).toHaveValue(sentWords);
        const response = await sendMarginReply(page, form, path);
        await expectStoredMarginReply(response, root, seed[to], sentWords);

        await card.getByRole("button", { name: /^Continue reply\b/ }).click();
        await expectRefusedMarginReply(form, refusedWords);
        const [retry] = await Promise.all([
          answerTo(page, "POST", path),
          form.getByRole("button", { exact: true, name: "Retry" }).click(),
        ]);
        await expectStoredMarginReply(retry, root, seed[from], refusedWords);
      });
    });
  }

  // SLOW(>=2s): opens a signed thread, cancels, follows the root link and sends the restored nested draft.
  test("a cancelled nested reply is discoverable at the root and still answers the nested post", async ({
    browser,
  }) => {
    await phase(browser, seedOutlineReplyAddresses, async (page, { key, root, nested }) => {
      const path = `/api/v1/issues/${key}/comments`;
      const card = outlineTextCard(page, root);
      const form = commentForm(card);
      const words = "Restore these cancelled words to the nested post.";
      await gotoIssue(page, outlineCommentAddress(key, nested));
      const field = await pressOutlineReply(page, root, nested);
      await page.keyboard.type(words);
      await expect(field).toHaveValue(words);
      await form.getByRole("button", { name: "Cancel reply" }).click();
      await expect(form).toHaveCount(0);
      await expect(card.getByRole("status").filter({ hasText: KEPT_REPLY })).toBeVisible();

      await followCommentAddress(page, card, key, root);
      const recover = card.getByRole("button", { name: /^Continue reply\b/ });
      await expect(recover).toBeVisible();
      await expect(form).toHaveCount(0);
      await recover.click();
      await expect(field).toBeFocused();
      await expect(field).toHaveValue(words);
      await expect(page).toHaveURL(endsWith(outlineCommentAddress(key, root)));
      await expectStoredMarginReply(await sendMarginReply(page, form, path), root, nested, words);
    });
  });

  // SLOW(>=2s): refuses a reply, exercises the focused Retry control and reads back the accepted send.
  test("r on Retry preserves the refused nested reply", async ({ browser }) => {
    await phase(browser, seedOutlineReplyAddresses, async (page, { key, root, nested }) => {
      const path = `/api/v1/issues/${key}/comments`;
      const form = commentForm(outlineTextCard(page, root));
      const words = "Keep this retry on the nested post.";
      await refuseNextMarginPost(page, path);
      await gotoIssue(page, outlineCommentAddress(key, nested));
      const field = await pressOutlineReply(page, root, nested);
      await field.fill(words);
      const refused = await sendMarginReply(page, form, path);
      expect(refused.status()).toBe(409);
      expect(refused.request().postDataJSON()).toMatchObject({ body: words, reply_to: nested });
      await expectRefusedMarginReply(form, words);

      const retry = form.getByRole("button", { exact: true, name: "Retry" });
      await retry.focus();
      await expect(retry).toBeFocused();
      await page.keyboard.press("r");
      await expectRefusedMarginReply(form, words);
      await expect(field).toBeFocused();

      const [accepted] = await Promise.all([answerTo(page, "POST", path), retry.click()]);
      await expectStoredMarginReply(accepted, root, nested, words);
    });
  });

  // SLOW(>=2s): types in two boxes of a signed thread and waits for a real edit to arrive.
  test("an edit that names an agent leaves the reader's focus and both drafts alone", async ({
    browser,
  }) => {
    await phase(browser, seedOutlineReplyAddresses, async (page, { key, root, nested }) => {
      await gotoIssue(page, outlineCommentAddress(key, nested));
      const field = await pressOutlineReply(page, root, nested);
      const replyWords = "My reply stays in the margin.";
      await page.keyboard.type(replyWords);
      await expect(field).toHaveValue(replyWords);
      const foot = composer(page).getByRole("textbox", { exact: true, name: "Comment" });
      const first = "These words belong at the foot";
      const rest = " and this continues them.";
      await foot.click();
      await page.keyboard.type(first);
      await expect(foot).toHaveValue(first);

      const edited = "The planner can answer this too";
      await editComment(
        nested,
        { body: `${edited}: [@Planner (threads)](dispatch://agent/threads-planner).` },
        { login: "bob" }
      );
      expect((await getComment(nested)).comment).toMatchObject({
        mentions: [expect.objectContaining({ target: "session:threads-planner" })],
      });
      await expect(
        outlineTextCard(page, root).locator(`[data-issue-comment-result="${nested}"]`)
      ).toContainText(edited);
      await nextFrames(page);
      await expect(foot).toBeFocused();
      await page.keyboard.type(rest);
      await expect(foot).toHaveValue(first + rest);
      await expect(field).toHaveValue(replyWords);
    });
  });

  // SLOW(>=2s): opens a nested reply and deletes its target through a different reader's session.
  test("deleting a nested Outline reply target returns focus to the thread card", async ({
    browser,
  }) => {
    await phase(browser, seedOutlineReplyAddresses, async (page, { key, root, nested }) => {
      await gotoIssue(page, outlineCommentAddress(key, root));
      const card = outlineTextCard(page, root);
      await expect(card).toBeFocused();
      const copy = card
        .locator(`[data-issue-comment-result="${nested}"]`)
        .getByRole("button", { name: /^Copy reference / });
      await copy.focus();
      await expect(copy).toBeFocused();
      await page.keyboard.press("r");
      const nestedEditor = card.locator(`[data-thread-reply-editor="${nested}"]`);
      const field = nestedEditor.getByRole("textbox");
      await expect(field).toBeFocused();
      const words = "These unsent words answer the nested post.";
      await field.fill(words);
      await expect(field).toHaveValue(words);

      await deleteComment(nested, { login: "bob" });
      await expect(nestedEditor).toHaveCount(0);
      await expect(card).toBeFocused();
    });
  });
});

for (const target of ["root", "reply"] as const) {
  // SLOW(>=2s): seeds the thread matrix, opens the named post, and reads back the reply sent with r.
  test(`r at an Outline text ${target} address replies to the named post`, async ({ browser }) => {
    await phase(browser, target === "reply" ? seedWithParties : seedThreads, async (page, seed) => {
      const {
        key,
        comments: { text, textReply },
      } = seed;
      const named = target === "root" ? text : textReply;
      await gotoIssue(page, `/issues/${key}/comments/${named}`);
      const card = nodeRow(page, "spec#b-r1").locator(
        `[data-text-margin] [data-margin-item="${text}"]`
      );
      const post =
        target === "root" ? card : card.locator(`[data-issue-comment-result="${named}"]`);
      await expect(post).toBeFocused();

      await page.keyboard.press("r");
      const composer = issuePage(page)
        .locator("form")
        .filter({ has: page.getByRole("textbox").and(page.locator(":focus")) });
      const field = composer.getByRole("textbox");
      await expect(field).toBeFocused();
      const words = `A keyboard reply to the ${target}.`;
      const prefix =
        target === "reply" ? "[@Planner (threads)](dispatch://agent/threads-planner) " : "";
      await expect(field).toHaveValue(prefix);
      await page.keyboard.type(words);
      const body = prefix + words;
      await expect(field).toHaveValue(body);
      const response = await sendMarginReply(page, composer, `/api/v1/issues/${key}/comments`);
      const id = await expectStoredMarginReply(response, text, named, body);
      if (target === "reply") {
        expect(response.request().postDataJSON()).toMatchObject({ delivery: "steer" });
        await expect
          .poll(async () => (await getComment(id)).comment)
          .toMatchObject({
            deliveries: expect.arrayContaining([
              expect.objectContaining({
                delivery: "steer",
                state: "sent",
                target: "session:threads-planner",
              }),
            ]),
            mentions: [
              expect.objectContaining({ delivery: "steer", target: "session:threads-planner" }),
            ],
          });
      }
    });
  });
}

for (const action of ["draft", "quote"] as const) {
  // SLOW(>=2s): opens a signed reply address and sends from the composer after reopening or quoting.
  test(`an Outline text reply preserves its ${action} on the named post`, async ({ browser }) => {
    await phase(browser, seedThreads, async (page, { key, comments: { text, textReply } }) => {
      await gotoIssue(page, `/issues/${key}/comments/${textReply}`);
      const card = nodeRow(page, "spec#b-r1").locator(
        `[data-text-margin] [data-margin-item="${text}"]`
      );
      const post = card.locator(`[data-issue-comment-result="${textReply}"]`);
      await expect(post).toBeFocused();
      const form = card.getByRole("form", { name: "Comment composer" });
      const field = form.getByRole("textbox");
      const passage = "Yes, the larger id comes first.";
      const words = "The reply I want to send.";
      if (action === "quote") {
        await post.getByText(passage, { exact: true }).evaluate((text) => {
          const range = document.createRange();
          range.selectNodeContents(text);
          const selection = window.getSelection();
          selection?.removeAllRanges();
          selection?.addRange(range);
        });
        await page.keyboard.press("q");
        await expect(field).toHaveValue(`> ${passage}\n\n`);
        await page.keyboard.type(words);
      } else {
        await page.keyboard.press("r");
        await expect(field).toBeFocused();
        await field.fill(words);
        await form.getByRole("button", { name: "Cancel reply" }).click();
        const reopen = card.getByRole("button", { exact: true, name: REPLY });
        await expect(reopen).toBeFocused();
        await reopen.click();
        await expect(field).toHaveValue(words);
      }
      const body = action === "quote" ? `> ${passage}\n\n${words}` : words;
      const response = await sendMarginReply(page, form, `/api/v1/issues/${key}/comments`);
      await expectStoredMarginReply(response, text, textReply, body);
    });
  });
}

async function specForText(key: string, root: string) {
  const {
    comment: { anchor },
  } = await getComment(root);
  const artifact = (await getIssue(key)).artifacts?.find(({ id }) => id === anchor?.artifact_id);
  if (artifact === undefined || !anchor?.block_id)
    throw new Error("the reply has no Spec paragraph");
  return {
    artifact,
    paragraph: anchor.block_id,
    path: `/issues/${key}/artifacts/${encodeURIComponent(artifact.slug)}`,
  };
}

function detailsButton(page: Page): Locator {
  return page.getByTestId("issue-details-control");
}

async function openSpecFromFiles(page: Page, path: string): Promise<void> {
  const state = await settledState("the count of the files in Details", [
    ["open", filesControl(page)],
    ["closed", detailsButton(page).and(page.locator('[aria-expanded="false"]'))],
  ]);
  if (state === "closed") await detailsButton(page).click();
  await (await openFilesList(page)).locator(`a[href="${path}"]`).click();
  await expect(page).toHaveURL(endsWith(path));
  await expect(documentEditor(page)).toHaveCount(0);
}

async function refuseNestedOutlineReply(
  page: Page,
  seed: ThreadsSeed,
  words: string
): Promise<void> {
  const {
    key,
    comments: { text, textReply },
  } = seed;
  const path = `/api/v1/issues/${key}/comments`;
  await refuseNextMarginPost(page, path);
  await gotoIssue(page, outlineCommentAddress(key, textReply));
  const field = await pressOutlineReply(page, text, textReply);
  await field.fill(words);
  const form = commentForm(outlineTextCard(page, text));
  const refusal = await sendMarginReply(page, form, path);
  expect(refusal.status()).toBe(409);
  expect(refusal.request().postDataJSON()).toMatchObject({ body: words, reply_to: textReply });
  await expect(form.getByText(`Couldn't send — ${MARGIN_REFUSAL}`, { exact: true })).toBeVisible();
}

const THIRD_REQUIREMENT = "Read the third requirement";

type TextSpec = Awaited<ReturnType<typeof specForText>>;

async function linkThirdRequirement(key: string, { artifact, paragraph }: TextSpec): Promise<void> {
  await editArtifact(
    artifact.id,
    {
      ops: [
        {
          after: `block:${paragraph}`,
          markdown: `[${THIRD_REQUIREMENT}](dispatch://${key}/artifact/${artifact.slug}#b-r3)`,
          op: "insert",
        },
      ],
    },
    OUTLINE_WRITER
  );
}

async function followThirdRequirement(page: Page, { artifact, path }: TextSpec): Promise<void> {
  const link = tree(page).getByRole("link", { exact: true, name: THIRD_REQUIREMENT });
  const destination = `${path}#b-r3`;
  await expect(link).toHaveAttribute("href", destination);
  await link.click();
  await expect(page).toHaveURL(endsWith(destination));
  const requirement = nodeRow(page, `${artifact.slug}#b-r3`);
  await expect(requirement).toHaveText(/A press opens the whole thread/);
  await expect(requirement).toBeInViewport();
  await nextFrames(page);
  await expect(requirement).toBeFocused();
}

function visibleSpecCards(page: Page): Promise<string[]> {
  return marginShell(page)
    .locator("[data-margin-item]:visible")
    .evaluateAll((cards) =>
      cards.map((card) => card.getAttribute("data-margin-item") ?? "").sort()
    );
}

test.describe("Spec refused reply recovery", () => {
  // SLOW(>=2s): opens the signed Spec tree and then its actual editor through the two normal paths.
  test("an ordinary Spec visit shows comment cards only with the editor open", async ({
    browser,
  }) => {
    await phase(browser, seedThreads, async (page, { key, comments: { text } }) => {
      const { artifact, path } = await specForText(key, text);
      await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
      await gotoIssue(page, presetPath(key, "conversation"));
      await openSpecFromFiles(page, path);
      await openDetails(page);
      const requirement = await focusRow(page, `${artifact.slug}#b-r1`);
      await expect(requirement.getByText(COMMENTED_PARAGRAPH, { exact: true })).toBeVisible();
      const drawer = marginShell(page);
      const comment = marginCard(drawer, text);
      await expect(drawer).toBeVisible();
      await expect(documentEditor(page)).toHaveCount(0);
      await expect(comment).toHaveCount(0);

      await requirement.press("Enter");
      await expect(documentEditor(page)).toBeVisible();
      await expect(comment.getByText("Is a tie broken by the id?", { exact: true })).toBeVisible();
    });
  });

  for (const width of [DESKTOP_WIDTH, PHONE_WIDTH]) {
    // SLOW(>=2s): follows the Files link and a saved link between requirements of the same Spec.
    test(`closing Details keeps it closed at another requirement of the same Spec at ${width} px`, async ({
      browser,
    }) => {
      await phase(browser, seedThreads, async (page, seed) => {
        const {
          key,
          comments: { text },
        } = seed;
        const spec = await specForText(key, text);
        const words = "Keep this reply while I read another requirement.";
        await linkThirdRequirement(key, spec);
        await page.setViewportSize(viewportAt(width));
        await refuseNestedOutlineReply(page, seed, words);
        await openSpecFromFiles(page, spec.path);
        const thread = page.getByRole("dialog", { exact: true, name: "Thread" });
        const details = page.getByRole("dialog", { exact: true, name: "Details" });
        const drawer = width === PHONE_WIDTH ? thread : marginShell(page);
        await expectRefusedMarginReply(commentForm(marginCard(drawer, text)), words);
        await expect(detailsButton(page)).toHaveAttribute("aria-expanded", "true");

        if (width === PHONE_WIDTH) {
          await expect(thread).toBeVisible();
          await page.keyboard.press("Escape");
          await expect(thread).toBeHidden();
          await expect(details).toBeVisible();
          await page.keyboard.press("Escape");
          await expect(details).toBeHidden();
          await expect(thread).toBeHidden();
        } else {
          await closeDetails(page);
        }
        await expect(detailsButton(page)).toHaveAttribute("aria-expanded", "false");

        await followThirdRequirement(page, spec);
        await expect(detailsButton(page)).toHaveAttribute("aria-expanded", "false");
        await expect(drawer).toBeHidden();
        await expect(details).toBeHidden();
      });
    });
  }

  // SLOW(>=2s): refuses a signed send, loads a card's address and follows a link in the same Spec.
  test("Details that a card's address opened stays closed at another requirement of its Spec", async ({
    browser,
  }) => {
    await phase(browser, seedThreads, async (page, seed) => {
      const {
        key,
        comments: { text },
      } = seed;
      const spec = await specForText(key, text);
      const words = "Keep this reply after I close its card.";
      await linkThirdRequirement(key, spec);
      await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
      await refuseNestedOutlineReply(page, seed, words);
      await gotoIssue(page, `${spec.path}?mark=${text}`);
      await expectRefusedMarginReply(commentForm(marginCard(marginShell(page), text)), words);
      await closeDetails(page);

      await followThirdRequirement(page, spec);
      await expect(detailsButton(page)).toHaveAttribute("aria-expanded", "false");
      await expect(marginShell(page)).toBeHidden();
    });
  });

  // SLOW(>=2s): refuses a signed send, then follows it from Spec to the Outline and back.
  test("words added to a refused reply in Spec are in the Outline's box after an immediate Back", async ({
    browser,
  }) => {
    await phase(browser, seedThreads, async (page, seed) => {
      const {
        key,
        comments: { text, textReply },
      } = seed;
      const { path } = await specForText(key, text);
      const words = "Keep this refused reply";
      const added = " and the words I add in Spec";
      const spec = commentForm(marginCard(marginShell(page), text));
      await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
      await refuseNestedOutlineReply(page, seed, words);
      await openSpecFromFiles(page, path);
      await expectRefusedMarginReply(spec, words);
      const field = spec.getByRole("textbox");
      await field.click();
      await page.keyboard.press("ControlOrMeta+End");
      await page.keyboard.insertText(added);
      await page.goBack();
      await expect(page).toHaveURL(endsWith(outlineCommentAddress(key, textReply)));
      await expectRefusedMarginReply(commentForm(outlineTextCard(page, text)), words + added);
      await openSpecFromFiles(page, path);
      await expectRefusedMarginReply(spec, words + added);
    });
  });

  // SLOW(>=2s): refuses a signed send, then holds the Spec's comments until the reader has moved on.
  test("late comments leave a closed Details closed, with the refused reply in it", async ({
    browser,
  }) => {
    await phase(browser, seedThreads, async (page, seed) => {
      const {
        key,
        comments: { text },
      } = seed;
      const spec = await specForText(key, text);
      const words = "Keep this reply until I open Details.";
      await linkThirdRequirement(key, spec);
      await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
      await refuseNestedOutlineReply(page, seed, words);
      const commentsPath = `/api/v1/issues/${key}/comments`;
      const traffic = watchApiRequests(page);
      const held = await holdRequests(page, "GET", new RegExp(`${literal(commentsPath)}(?:\\?|$)`));
      try {
        await gotoIssue(page, spec.path);
        await expect.poll(held.count).toBeGreaterThan(0);
        await openDetails(page);
        await closeDetails(page);
        await followThirdRequirement(page, spec);

        await held.release();
        const card = marginCard(marginShell(page), text);
        await expectQueriesSettled(page, traffic, async () => {
          await expect(card).toHaveCount(1);
        });
        await expect(detailsButton(page)).toHaveAttribute("aria-expanded", "false");
        await expect(marginShell(page)).toBeHidden();
        await openDetails(page);
        await expectRefusedMarginReply(commentForm(card), words);
      } finally {
        await held.release();
      }
    });
  });

  // SLOW(>=2s): resolves a thread, refuses a signed send to it and lands the retry while the reader types.
  test("a retried reply that reopens its thread leaves the reader's other answer alone", async ({
    browser,
  }) => {
    await phase(browser, seedThreads, async (page, seed) => {
      const {
        key,
        comments: { text, textReply },
        asks: { open },
      } = seed;
      const { path } = await specForText(key, text);
      const commentsPath = `/api/v1/issues/${key}/comments`;
      const words = "Send this reply to the resolved thread.";
      await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
      await resolveComment(text, { login: "bob" });
      await refuseNestedOutlineReply(page, seed, words);
      await expect(
        outlineTextCard(page, text).getByRole("button", { exact: true, name: "Reopen" })
      ).toBeVisible();
      await openSpecFromFiles(page, path);
      const drawer = marginShell(page);
      const resolved = drawer.getByRole("region", { exact: true, name: "Resolved" });
      const anchored = drawer.getByRole("region", { exact: true, name: "Anchored comments" });
      const form = commentForm(marginCard(resolved, text));
      await expectRefusedMarginReply(form, words);

      const held = await holdRequests(page, "POST", endsWith(commentsPath));
      try {
        await form.getByRole("button", { exact: true, name: "Retry" }).click();
        await expect.poll(held.count, { message: "Retry sent one held POST" }).toBe(1);
        const answer = marginCard(drawer, open).getByRole("textbox", {
          exact: true,
          name: "Your answer",
        });
        const first = "I started this answer";
        const rest = " while the reply reopened its thread.";
        await answer.click();
        await page.keyboard.type(first);
        await expect(answer).toHaveValue(first);

        const sent = answerTo(page, "POST", commentsPath);
        await held.release();
        await expectStoredMarginReply(await sent, text, textReply, words);
        const reopened = marginCard(anchored, text);
        await expect(reopened.getByText(words, { exact: true })).toBeVisible();
        await nextFrames(page);
        await expect(answer).toBeFocused();
        await page.keyboard.type(rest);
        await expect(answer).toHaveValue(first + rest);
        await expect(reopened.locator("[data-thread-reply-editor]")).toHaveAttribute(
          "data-thread-reply-editor",
          textReply
        );
      } finally {
        await held.release();
      }
    });
  });

  // SLOW(>=2s): opens the signed Spec editor with Details and waits for a sent reply to move its thread.
  test("a reply that reopens a resolved thread leaves the reader in its reply box", async ({
    browser,
  }) => {
    await phase(browser, seedThreads, async (page, { key, comments: { text } }) => {
      const { artifact, path } = await specForText(key, text);
      await resolveComment(text, { login: "bob" });
      await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
      await gotoIssue(page, presetPath(key, "conversation"));
      await openSpecFromFiles(page, path);
      await openDetails(page);
      const requirement = await focusRow(page, `${artifact.slug}#b-r1`);
      await requirement.press("Enter");
      await expect(documentEditor(page)).toBeVisible();
      const drawer = marginShell(page);
      await drawer.getByRole("button", { name: /^Resolved \(\d+\)$/ }).click();
      const card = marginCard(drawer, text);
      await card.getByRole("button", { expanded: false }).click();
      const field = commentForm(card).getByRole("textbox");
      await expect(field).toBeFocused();
      const words = "The tie needs one more look.";
      await page.keyboard.type(words);
      await page.keyboard.press("Control+Enter");

      const anchored = drawer.getByRole("region", { exact: true, name: "Anchored comments" });
      await expect(marginCard(anchored, text).getByText(words, { exact: true })).toBeVisible();
      await expect(field).toHaveValue("");
      await expect(field).toBeEditable();
      await nextFrames(page);
      await expect(field).toBeFocused();
      await page.keyboard.type("next words");
      await expect(field).toHaveValue("next words");
    });
  });

  // SLOW(>=2s): recovers a refused reply through the Files link and selects another card in the real list.
  test("selecting another Spec thread leaves the Details list open", async ({ browser }) => {
    await phase(browser, seedThreads, async (page, seed) => {
      const {
        key,
        comments: { agentText, text },
        asks: { open },
      } = seed;
      const { path } = await specForText(key, text);
      const words = "Keep the list when I open the other thread.";
      await refuseNestedOutlineReply(page, seed, words);
      await openSpecFromFiles(page, path);
      const drawer = marginShell(page);
      const card = marginCard(drawer, agentText);
      await expectRefusedMarginReply(commentForm(marginCard(drawer, text)), words);
      const select = card.getByRole("button", { name: /This count needs the events read/ });
      await expect(select).toHaveAttribute("aria-expanded", "false");
      const before = await visibleSpecCards(page);
      expect(before).toEqual(expect.arrayContaining([text, agentText, open]));

      await select.click();
      await expect(card.getByRole("button", { exact: true, name: "Resolve" })).toBeVisible();
      await expect(drawer).toBeVisible();
      await expect.poll(() => visibleSpecCards(page)).toEqual(before);
    });
  });

  // SLOW(>=2s): opens a signed Spec editor, waits for its real highlight, and clicks it from closed Details.
  test("clicking the highlight of a refused reply reopens Details in the Spec editor", async ({
    browser,
  }) => {
    await phase(browser, seedThreads, async (page, seed) => {
      const { text } = seed.comments;
      const { path, artifact } = await specForText(seed.key, text);
      const mark = (await getComment(text)).comment.anchor?.mark_id;
      if (!mark) throw new Error("the commented words have no editor highlight");
      const words = "Keep these words until I click the highlight.";
      await refuseNestedOutlineReply(page, seed, words);
      await openSpecFromFiles(page, path);
      const drawer = marginShell(page);
      const reply = commentForm(marginCard(drawer, text));
      await expectRefusedMarginReply(reply, words);

      const requirement = await focusRow(page, `${artifact.slug}#b-r1`);
      await requirement.press("Enter");
      await expect(documentEditor(page)).toBeVisible();
      await expectMark(page, mark, "merges them by last activity");
      await closeDetails(page);
      await expect(documentEditor(page)).toBeVisible();
      await expect(detailsButton(page)).toHaveAttribute("aria-expanded", "false");
      await expect(drawer).toBeHidden();
      await expect(reply).toBeHidden();

      await markSpan(page, mark).first().click();
      await expect(detailsButton(page)).toHaveAttribute("aria-expanded", "true");
      await expect(drawer).toBeVisible();
      await expectRefusedMarginReply(reply, words);
      await expect(marginCard(drawer, seed.comments.agentText)).toBeVisible();
    });
  });
});

// SLOW(>=2s): refuses a signed send, then holds the real position read through a reload and typing.
test("a late Outline position read restores a refused reply without taking focus from the footer", async ({
  browser,
}) => {
  await phase(browser, seedThreads, async (page, seed) => {
    const { text } = seed.comments;
    const refusedWords = "These refused words belong in the margin.";
    await refuseNestedOutlineReply(page, seed, refusedWords);
    const positionPath = `/api/v1/comments/${text}`;
    const traffic = watchApiRequests(page);
    const held = await holdRequests(page, "GET", endsWith(positionPath));
    try {
      await page.reload();
      await expect
        .poll(held.count, { message: "the root comment position GET was held" })
        .toBeGreaterThan(0);
      const form = commentForm(outlineTextCard(page, text));
      await expect(form).toHaveCount(0);
      const foot = composer(page).getByRole("textbox", { exact: true, name: "Comment" });
      const first = "These words belong at the foot";
      const rest = " and this continues the same draft.";
      await foot.click();
      await page.keyboard.type(first);
      await expect(foot).toHaveValue(first);
      await expect(foot).toBeFocused();

      const response = answerTo(page, "GET", positionPath);
      await held.release();
      await expectQueriesSettled(page, traffic, async () => {
        const read = await response;
        expect(read.status()).toBe(200);
        expect(await read.json()).toMatchObject({
          comment: {
            id: text,
            anchor_block: { path: expect.arrayContaining([expect.objectContaining({ id: "r1" })]) },
          },
        });
        await expectRefusedMarginReply(form, refusedWords);
      });
      await expect(foot).toBeFocused();
      await page.keyboard.type(rest);
      await expect(foot).toHaveValue(first + rest);
      await expect(foot).toBeFocused();
      await expectRefusedMarginReply(form, refusedWords);
    } finally {
      await held.release();
    }
  });
});

for (const width of [DESKTOP_WIDTH, PHONE_WIDTH]) {
  // SLOW(>=2s): a refused send is recovered in Spec and Outline, then retried with its named parent.
  test(`a held nested Outline reply follows its thread across views at ${width} px`, async ({
    browser,
  }) => {
    await phase(browser, seedThreads, async (page, seed) => {
      const {
        key,
        comments: { text, textReply, agentText },
        asks: { open },
      } = seed;
      const address = outlineCommentAddress(key, textReply);
      const { path: documentPath } = await specForText(key, text);
      const path = `/api/v1/issues/${key}/comments`;
      const phoneThread = page.getByRole("dialog", { exact: true, name: "Thread" });
      const outline = commentForm(outlineTextCard(page, text));
      const specCard = marginCard(width === PHONE_WIDTH ? phoneThread : marginShell(page), text);
      const spec = commentForm(specCard);
      const words = "Read this refused reply in each view.";
      await page.setViewportSize(viewportAt(width));
      await refuseNestedOutlineReply(page, seed, words);
      await openSpecFromFiles(page, documentPath);
      await expectRefusedMarginReply(spec, words);
      if (width === PHONE_WIDTH) {
        await phoneThread
          .locator(`[data-issue-comment-result="${textReply}"]`)
          .getByText("Yes, the larger id comes first.", { exact: true })
          .click();
      }
      await page.goBack();
      await expect(page).toHaveURL(endsWith(address));
      await expect(phoneThread, "the recovered thread stayed open after leaving Spec").toHaveCount(
        0
      );
      await closeDetails(page);
      await expectRefusedMarginReply(outline, words);
      await openSpecFromFiles(page, documentPath);
      await expectRefusedMarginReply(spec, words);

      const retry = spec.getByRole("button", { exact: true, name: "Retry" });
      if (width === PHONE_WIDTH) {
        const [sent] = await Promise.all([answerTo(page, "POST", path), retry.click()]);
        await expectStoredMarginReply(sent, text, textReply, words);
      } else {
        await test.step("Retry lands while the reader types another Spec answer", async () => {
          const traffic = watchApiRequests(page);
          const held = await holdRequests(page, "POST", endsWith(path));
          try {
            const answer = marginCard(marginShell(page), open).getByRole("textbox", {
              exact: true,
              name: "Your answer",
            });
            await expect(answer).toBeVisible();
            const before = await visibleSpecCards(page);
            expect(before).toEqual(expect.arrayContaining([text, open, agentText]));
            await retry.click();
            await expect.poll(held.count, { message: "Retry sent one held POST" }).toBe(1);
            const first = "I started this answer";
            const rest = " while the reply was being retried.";
            await answer.click();
            await page.keyboard.type(first);
            await expect(answer).toBeFocused();
            await expect(answer).toHaveValue(first);

            const sent = answerTo(page, "POST", path);
            await held.release();
            await expectQueriesSettled(page, traffic, async () => {
              await expectStoredMarginReply(await sent, text, textReply, words);
              await expect(
                specCard.getByRole("list", { name: "Replies" }).getByText(words, { exact: true })
              ).toBeVisible();
            });
            await expect.poll(() => visibleSpecCards(page)).toEqual(before);
            await expect(answer).toBeFocused();
            await page.keyboard.type(rest);
            await expect(answer).toHaveValue(first + rest);
            await expect(answer).toBeFocused();
          } finally {
            await held.release();
          }
        });
      }
    });
  });
}

const COMMENTED_PARAGRAPH = "The list reads three routes and merges them by last activity.";
const SIBLING_PARAGRAPH = "The sibling paragraph stays under the first requirement.";
const DESTINATION_PARAGRAPH = "Each row names who is in the thread and counts what is new.";
const OUTLINE_WRITER = { actor: PLANNER, as: "agent" } as const;

async function seedTextThreadWithSibling() {
  const {
    key,
    comments: { text },
  } = await seedThreads();
  const {
    comment: { anchor },
  } = await getComment(text);
  const { artifact_id: spec, block_id: paragraph } = anchor ?? {};
  if (!spec || !paragraph) throw new Error(`the seeded comment ${text} has no document paragraph`);
  await editArtifact(
    spec,
    { ops: [{ after: `block:${paragraph}`, markdown: SIBLING_PARAGRAPH, op: "insert" }] },
    OUTLINE_WRITER
  );
  return { key, paragraph, spec, text };
}

// SLOW(>=2s): seeds the thread matrix and waits for a live document deletion with the draft open.
test("a margin reply stays focused when its commented paragraph is deleted", async ({
  browser,
}) => {
  await phase(browser, seedTextThreadWithSibling, async (page, { key, paragraph, spec, text }) => {
    const traffic = watchApiRequests(page);
    await gotoIssue(page, `/issues/${key}/comments/${text}`);
    const row = nodeRow(page, "spec#b-r1");
    const words = row.locator("[data-node-words]");
    const deleted = words.getByText(COMMENTED_PARAGRAPH, { exact: true });
    const sibling = words.getByText(SIBLING_PARAGRAPH, { exact: true });
    await expect(deleted).toBeVisible();
    await expect(sibling).toBeVisible();
    const card = row.locator(`[data-text-margin] [data-margin-item="${text}"]`);
    await card.getByRole("button", { exact: true, name: REPLY }).click();
    const field = card.getByRole("form", { name: "Comment composer" }).getByRole("textbox");
    await expect(field).toBeFocused();
    const first = "Keep this draft";
    const rest = " after the paragraph is gone.";
    await page.keyboard.type(first);
    await expect(field).toHaveValue(first);
    await field.evaluate((input) => input.setAttribute("data-test-kept-draft", ""));

    await editArtifact(spec, { ops: [{ block: paragraph, op: "delete" }] }, OUTLINE_WRITER);
    await expectQueriesSettled(page, traffic, async () => {
      await expect(deleted).toHaveCount(0);
      await expect(sibling).toBeVisible();
    });
    await expect(field).toBeVisible();
    await expect(field).toBeFocused();
    await expect(field).toHaveAttribute("data-test-kept-draft", "");
    await page.keyboard.type(rest);
    await expect(field).toHaveValue(first + rest);
    await expect(field).toBeFocused();

    const loaded = page.waitForResponse((response) => readsBlocks(new URL(response.url()), spec));
    await editArtifact(spec, { ops: [{ block: "r1", op: "delete" }] }, OUTLINE_WRITER);
    await expectQueriesSettled(page, traffic, async () => {
      const response = await loaded;
      expect(response.status()).toBe(200);
      const { blocks }: { blocks: { id: string }[] } = await response.json();
      expect(blocks.map(({ id }) => id)).toContain("r2");
      expect(blocks.map(({ id }) => id)).not.toContain("r1");
    });
    await expect(field).toBeFocused();
    await expect(field).toHaveAttribute("data-test-kept-draft", "");
    await page.keyboard.type(" Still typing.");
    await expect(field).toHaveValue(`${first}${rest} Still typing.`);

    const { comment: saved } = await getComment(text);
    expect(saved.anchor_block).toBeUndefined();
    expect(saved.anchor_block_error).toBeUndefined();
    await field.clear();
    await card.getByRole("button", { name: "Cancel reply" }).click();
    await expect(
      issuePage(page).locator(`[data-text-margin] [data-margin-item="${text}"]`)
    ).toHaveCount(0);
    const addressed = tree(page).locator(`[data-node-row][data-issue-comment-result="${text}"]`);
    await expect(addressed.getByText("Is a tie broken by the id?", { exact: true })).toBeVisible();
    await expect(issuePage(page).locator("[data-issue-body] [data-failed-read]")).toHaveCount(0);
  });
});

// SLOW(>=2s): seeds the thread matrix and waits for a live document move and the margin to follow.
test("an addressed text thread follows its paragraph to another Outline node", async ({
  browser,
}) => {
  await phase(browser, seedTextThreadWithSibling, async (page, { key, paragraph, spec, text }) => {
    await gotoIssue(page, `/issues/${key}/comments/${text}`);
    const from = nodeRow(page, "spec#b-r1");
    const to = nodeRow(page, "spec#b-r2");
    const original = from.locator("[data-node-words]").getByText(COMMENTED_PARAGRAPH, {
      exact: true,
    });
    const moved = to.locator("[data-node-words]").getByText(COMMENTED_PARAGRAPH, { exact: true });
    const margin = `[data-text-margin] [data-margin-item="${text}"]`;
    await expect(original).toBeVisible();
    await expect(from.locator(margin)).toBeFocused();
    await focusRow(page, "spec#b-r2");
    await expect(
      to.locator("[data-node-words]").getByText(DESTINATION_PARAGRAPH, { exact: true })
    ).toBeVisible();
    await expect(to.locator(margin)).toHaveCount(0);

    await editArtifact(
      spec,
      { ops: [{ after: DESTINATION_PARAGRAPH, block: paragraph, op: "move" }] },
      OUTLINE_WRITER
    );
    await expect(moved).toBeVisible();
    await expect(original).toHaveCount(0);
    await expect(to.locator(margin)).toBeVisible();
    await expect(from.locator(margin)).toHaveCount(0);
  });
});

// SLOW(>=2s): seeds the thread matrix and holds the position read through the reader's zoom.
test("a late text comment position answer keeps the reader's zoom", async ({ browser }) => {
  await phase(browser, seedThreads, async (page, seed) => {
    const { text } = seed.comments;
    await gotoIssue(page, presetPath(seed.key, "conversation"));
    const path = `/api/v1/comments/${text}`;
    const traffic = watchApiRequests(page);
    const held = await holdRequests(page, "GET", endsWith(path));

    try {
      await gotoIssue(page, `/issues/${seed.key}/comments/${text}`);
      await expect.poll(held.count).toBeGreaterThan(0);
      const outside = nodeRow(page, "spec#b-r1");
      await expect(outside).toBeVisible();
      const branch = await focusRow(page, "spec#b-r3");
      await page.keyboard.press(".");
      await expect(outside).toHaveCount(0);
      await expect(branch).toBeInViewport();
      await nextFrames(page);
      const offsets = await scrollOffsets(page);
      const zoomedOffsets = await offsets();

      const answered = answerTo(page, "GET", path);
      await held.release();
      await expectQueriesSettled(page, traffic, async () => {
        const response = await answered;
        expect(response.status()).toBe(200);
        expect(await response.json()).toMatchObject({
          comment: {
            anchor_block: { path: expect.arrayContaining([expect.objectContaining({ id: "r1" })]) },
          },
        });
      });
      await expect(outside).toHaveCount(0);
      await expect(branch).toBeFocused();
      await expect(branch).toBeInViewport();
      expect(await offsets()).toEqual(zoomedOffsets);
    } finally {
      await held.release();
    }
  });
});

// SLOW(>=2s): holds the real position response until a choice from Contents zooms the Outline.
test("a late text comment position answer keeps the Focus branch choice from Contents", async ({
  browser,
}) => {
  await phase(browser, seedThreads, async (page, seed) => {
    await gotoIssue(page, presetPath(seed.key, "conversation"));
    const path = `/api/v1/comments/${seed.comments.text}`;
    const traffic = watchApiRequests(page);
    const held = await holdRequests(page, "GET", endsWith(path));
    try {
      await gotoIssue(page, outlineCommentAddress(seed.key, seed.comments.text));
      await expect.poll(held.count).toBeGreaterThan(0);
      const outside = nodeRow(page, "spec#b-r1");
      await expect(outside).toBeVisible();
      const contents = contentsPane(page);
      const focusBranch = contents.getByRole("switch", { exact: true, name: "Focus branch" });
      await expect(focusBranch).toHaveAttribute("aria-checked", "false");
      await focusBranch.click();
      await expect(focusBranch).toHaveAttribute("aria-checked", "true");
      const question = seed.asks.open;
      const entry = contents
        .getByRole("treeitem")
        .and(contents.locator(`[data-contents-entry="${question}"]`));
      await entry.click();
      const branch = nodeRow(page, question);
      await expect(branch).toBeFocused();
      await expect(outside).toHaveCount(0);
      await nextFrames(page);
      const offsets = await scrollOffsets(page);
      const zoomedOffsets = await offsets();

      const response = answerTo(page, "GET", path);
      await held.release();
      await expectQueriesSettled(page, traffic, async () => {
        const read = await response;
        expect(read.status()).toBe(200);
        expect(await read.json()).toMatchObject({
          comment: {
            id: seed.comments.text,
            anchor_block: { path: expect.arrayContaining([expect.objectContaining({ id: "r1" })]) },
          },
        });
      });
      await expect(outside).toHaveCount(0);
      await expect(branch).toBeFocused();
      await expect(branch).toBeInViewport();
      await expect(entry).toHaveAttribute("aria-selected", "true");
      expect(await offsets()).toEqual(zoomedOffsets);
    } finally {
      await held.release();
    }
  });
});

// SLOW(>=2s): the whole seed, then every page of each choice drawn, and the outline read.
test("an agent's note and a thread between agents are drawn in Threads and nowhere else on the page", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const { messages, comments } = seed;
    await loadThreads(page, key);
    const drawn: Record<Choice, string[]> = { agents: [], all: [], mine: [], waiting: [] };
    for (const choice of CHOICE_ORDER) {
      await pickChoice(page, choice);
      drawn[choice] = (await drawEveryPage(page, CHOICES[choice])).pages.flat();
    }
    expect(drawn.all, "All draws no row of the agent's note").toContain(messages.note);
    expect(drawn.agents, "Agents draws no row of the thread between agents").toContain(
      messages.agents
    );
    for (const choice of CHOICE_ORDER) {
      if (choice !== "all") {
        expect(drawn[choice], `${CHOICES[choice]} draws the agent's note`).not.toContain(
          messages.note
        );
      }
      if (choice !== "agents") {
        expect(drawn[choice], `${CHOICES[choice]} draws the thread between agents`).not.toContain(
          messages.agents
        );
      }
      for (const [id, what] of [
        [messages.daemon, "the Legion daemon's thread"],
        [comments.agentsTalk, "the agents' comments to each other"],
        [comments.status, "the agent's status note"],
      ] as const) {
        expect(drawn[choice], `${CHOICES[choice]} draws ${what}`).not.toContain(id);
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
    await showWholeHistory(page);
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
  await page.evaluate(
    ({ key, list, row }) => {
      const seen: string[][] = [];
      const read = () =>
        [...document.querySelectorAll(`${list} ${row}`)].map(
          (element) => element.getAttribute("data-thread-row") ?? ""
        );
      const observer = new MutationObserver(() => seen.push(read()));
      observer.observe(document.body, { characterData: true, childList: true, subtree: true });
      const held = window as unknown as Record<string, RowsSeen>;
      held[key] = { observer, seen };
    },
    { key: ROWS_SEEN, list: SELECTORS.list, row: SELECTORS.row }
  );
}

async function seenListRows(page: Page): Promise<string[][]> {
  return page.evaluate((key) => {
    const held = window as unknown as Record<string, RowsSeen | undefined>;
    held[key]?.observer.disconnect();
    return held[key]?.seen ?? [];
  }, ROWS_SEEN);
}

// SLOW(>=2s): the whole seed, then All's second page drawn, a record of it opened, an agent's
test("a write that lands while Threads is open is drawn with no reload, and the rows paged to stay", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const expected = await allPages(key);
    const secondPage = expected[1]?.rows ?? [];
    const target = secondPage.find(
      (record) =>
        record.kind === "comment" && record.entries.every((entry) => entry.author.kind !== "user")
    );
    expect(target, "the seed puts no comment of agents alone on All's second page").toBeDefined();
    if (target === undefined) return;
    await loadThreads(page, key);
    await expectRowsDrawn(page, "All");
    await showNextControl(page).click();
    await expect
      .poll(() => threadRows(page).count())
      .toBeGreaterThanOrEqual((expected[0]?.rows.length ?? 0) + secondPage.length);
    const paged = (await drawnRows(page)).map((row) => row.id);
    expect(paged, "All's second page is not the server's").toEqual(
      pageIds(expected.slice(0, 2)).flat()
    );
    await openRow(page, key, target.id);
    const secondPageDrawn = paged.slice(expected[0]?.rows.length ?? 0);
    let replyId = "";
    let seen: string[][] = [];
    await watchListRows(page);
    try {
      const reply = await createComment(
        key,
        { body: "A reply while the list is open.", reply_to: target.id },
        { actor: REVIEWER, as: "agent" }
      );
      replyId = reply.id;
      await expect
        .poll(async () => (await drawnRows(page))[0]?.id, {
          message: "the record of an agent's new reply does not move to the list's top",
        })
        .toBe(target.id);
    } finally {
      seen = await seenListRows(page);
    }
    expect(seen.length, "the list drew nothing as the agent's reply landed").toBeGreaterThan(0);
    for (const drawn of seen) {
      expect(
        secondPageDrawn.filter((id) => !drawn.includes(id)),
        "a row of the second page left the list while the agent's reply landed"
      ).toEqual([]);
    }
    const known = (await recordsById(key)).get(target.id);
    const mark =
      known === undefined
        ? null
        : expectedRow(known.record, known.thread, await markReads(key), key, seed.project).mark;
    expect(mark, "the server's records count no new write in the record").not.toBeNull();
    await expect(
      threadRow(page, target.id).locator(SELECTORS.mark),
      "the moved row draws no mark of its new write"
    ).toHaveText(mark ?? "");
    const after = (await drawnRows(page)).map((row) => row.id);
    expect(
      paged.filter((id) => !after.includes(id)),
      "the rows of the second page are gone after the write"
    ).toEqual([]);
    await expect(recordEntry(page, replyId), "the open record draws no new reply").toBeVisible();

    const own = await sendFromBox(
      page,
      recordBox(page, "foot"),
      "My own reply.",
      `/api/v1/issues/${key}/comments`
    );
    await expect(
      recordEntry(page, own.id),
      "the open record draws no reply of the reader's"
    ).toBeVisible();
    await expect.poll(async () => (await drawnRows(page))[0]?.id).toBe(target.id);
    await expect(
      threadRow(page, target.id).locator(SELECTORS.mark),
      "the reader's own write is counted"
    ).toHaveCount(0);
    const afterOwn = (await drawnRows(page)).map((row) => row.id);
    expect(
      paged.filter((id) => !afterOwn.includes(id)),
      "the rows paged to are gone after the reader's write"
    ).toEqual([]);
    expect(
      afterOwn.length,
      "the list draws fewer rows after the reader's write"
    ).toBeGreaterThanOrEqual(paged.length);
  });
});

const THREADS_READS = {
  asks: (url: URL, key: string) =>
    url.pathname === `/api/v1/issues/${key}/asks` &&
    url.searchParams.get("order") === "activity" &&
    url.searchParams.get("thread") === "1" &&
    url.searchParams.get("limit") === "20" &&
    !url.searchParams.has("before") &&
    !url.searchParams.has("author"),
  "check-in": (url: URL, key: string) =>
    url.pathname === `/api/v2/issues/${key}` &&
    url.searchParams.getAll("include").includes("check_in") &&
    url.searchParams.get("exclude") === "artifacts",
  comments: (url: URL, key: string) =>
    url.pathname === `/api/v1/issues/${key}/comments` &&
    url.searchParams.get("order") === "activity" &&
    url.searchParams.get("person") === "in" &&
    url.searchParams.get("limit") === "20" &&
    !url.searchParams.has("before") &&
    !url.searchParams.has("author"),
  events: (url: URL, key: string) =>
    url.pathname === `/api/v1/issues/${key}/events` &&
    url.searchParams.get("order") === "desc" &&
    url.searchParams.get("limit") === "200",
  messages: (url: URL, key: string) =>
    url.pathname === `/api/v1/issues/${key}/messages` &&
    url.searchParams.get("order") === "activity" &&
    url.searchParams.get("person") === "in" &&
    url.searchParams.get("limit") === "20" &&
    !url.searchParams.has("before") &&
    !url.searchParams.has("author"),
  replies: (url: URL, key: string) =>
    url.pathname === "/api/v1/me/replies" &&
    url.searchParams.get("issue") === key &&
    url.searchParams.get("state") === "unread" &&
    !url.searchParams.has("limit"),
  state: (url: URL) => url.pathname === "/api/v1/me/state",
} as const;

function readKey(sent: ApiRequest): string {
  const url = new URL(sent.path, "http://dispatch");
  const query = [...url.searchParams]
    .sort(([one], [two]) => one.localeCompare(two))
    .map(([name, value]) => `${name}=${value}`)
    .join("&");
  return `${sent.method} ${url.pathname}${query === "" ? "" : `?${query}`}`;
}

function isStatesRead(sent: ApiRequest): boolean {
  return new URL(sent.path, "http://dispatch").pathname === "/api/v1/agents/states";
}

function expectDrawnStatesReads(
  gets: readonly ApiRequest[],
  drawn: readonly string[],
  what: string,
  at: (url: URL) => string
) {
  expect(
    gets
      .map((sent) => new URL(sent.path, "http://dispatch"))
      .filter((url) => url.pathname === "/api/v1/agents")
      .map((url) => url.search),
    `${what} reads the full agents list`
  ).toEqual([]);
  for (const sent of gets.filter(isStatesRead)) {
    const url = new URL(sent.path, "http://dispatch");
    expect(
      url.searchParams.getAll("id").filter((id) => !drawn.includes(id)),
      `${at(url)} names a session the page does not draw`
    ).toEqual([]);
  }
}

function expectStatesReads(gets: readonly ApiRequest[], drawn: readonly string[], what: string) {
  const urls = gets.filter(isStatesRead).map((sent) => new URL(sent.path, "http://dispatch"));
  const same = (set: readonly string[], ids: readonly string[]) =>
    set.length === ids.length && set.every((id) => ids.includes(id));
  const sets: string[][] = [];
  for (const url of urls) {
    const ids = url.searchParams.getAll("id");
    if (!sets.some((set) => same(set, ids))) sets.push(ids);
  }
  const named = (index: number, ids: readonly string[]) =>
    `${what}: states read ${index + 1} (${ids.join(", ")})`;
  expectDrawnStatesReads(gets, drawn, what, (url) => {
    const ids = url.searchParams.getAll("id");
    return named(
      sets.findIndex((set) => same(set, ids)),
      ids
    );
  });
  for (const url of urls) {
    expect(url.searchParams.getAll("role"), `${what}: a states read names a role`).toEqual([]);
  }
  expect(sets.length, `${what} reads no states of the sessions it draws`).toBeGreaterThan(0);
  sets.forEach((ids, index) => {
    expect(
      (sets[index - 1] ?? []).filter((id) => !ids.includes(id)),
      `${named(index, ids)} leaves out an id of the read before it`
    ).toEqual([]);
  });
  expect(
    drawn.filter((id) => !(sets.at(-1) ?? []).includes(id)),
    `${what}: the last states read leaves out a session the page draws`
  ).toEqual([]);
}

function expectOpeningStatesReads(
  gets: readonly ApiRequest[],
  drawn: readonly string[],
  roles: readonly string[],
  what: string
) {
  const at = (url: URL) => `${what}: a states read (${url.search})`;
  expectDrawnStatesReads(gets, drawn, what, at);
  for (const sent of gets.filter(isStatesRead)) {
    const url = new URL(sent.path, "http://dispatch");
    const ids = url.searchParams.getAll("id");
    expect(
      drawn.filter((id) => !ids.includes(id)),
      `${at(url)} leaves out a session the list still draws`
    ).toEqual([]);
    expect(
      url.searchParams.getAll("role").filter((role) => !roles.includes(role)),
      `${at(url)} names a role the page does not draw`
    ).toEqual([]);
  }
}

// SLOW(>=2s): the whole seed, then a cold load of /plan and one of /threads, each read until it
test("Threads reads the issue's check-in once and sends no read per row", async ({ browser }) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;

    const plan = await page.context().newPage();
    const planReads = await watchLoad(plan);
    await expectNothingLater(plan, planReads, () => gotoIssue(plan, presetPath(key, "plan")));
    const planKeys = new Set(
      planReads.requests.filter((sent) => sent.method === "GET").map(readKey)
    );
    await plan.close();

    const cold = await page.context().newPage();
    const reads = await watchLoad(cold);
    const markEvents: string[] = [];
    cold.on("websocket", (socket) => {
      if (!isLiveSocket(socket)) return;
      socket.on("framereceived", ({ payload }) => {
        const frame = JSON.parse(String(payload)) as LiveServerFrame;
        if (frame.type === "event" && frame.event.type === "user_thread_state.updated") {
          markEvents.push(frame.event.payload.thread_id ?? "");
        }
      });
    });
    await loadThreads(cold, key);
    await expectNothingLater(cold, reads, () => expectRowsDrawn(cold, "a cold load of /threads"));
    const all = reads.requests.filter((sent) => sent.method === "GET");
    expectStatesReads(all, [PLANNER.id, TESTER.id, REVIEWER.id], "a cold load of /threads");
    const gets = all.filter((sent) => !isStatesRead(sent));
    for (const [name, matches] of Object.entries(THREADS_READS)) {
      expect(
        gets.filter((sent) => matches(new URL(sent.path, "http://dispatch"), key)).length,
        `a cold load of /threads sends other than one ${name} read`
      ).toBe(1);
    }
    const named = (sent: ApiRequest) => {
      const url = new URL(sent.path, "http://dispatch");
      const read = Object.entries(THREADS_READS).find(([, matches]) => matches(url, key));
      return read?.[0] ?? `${url.pathname}${url.search}`;
    };
    const extra = gets.filter((sent) => !planKeys.has(readKey(sent))).map(named);
    expect([...new Set(extra)].sort(), "reads that Threads adds beside those of Plan").toEqual([
      "asks",
      "check-in",
      "comments",
      "events",
      "messages",
    ]);
    expect(
      gets
        .map((sent) => new URL(sent.path, "http://dispatch"))
        .filter(
          (url) =>
            url.pathname === "/api/v1/me/replies" &&
            url.searchParams.get("state") === "unread" &&
            url.searchParams.has("limit")
        ),
      "the unread read carries a limit"
    ).toEqual([]);
    expect(
      threadReads(
        reads.requests,
        key,
        new Set((await allPages(key))[0]?.rows.map((record) => record.threadId))
      ),
      "a cold load of /threads reads a row's thread"
    ).toEqual([]);
    expect(
      reads.total(),
      `a cold load of /threads sent more than ${COLD_LOAD_AT_MOST} requests under /api/: ${JSON.stringify(reads.byRoute())}`
    ).toBeLessThanOrEqual(COLD_LOAD_AT_MOST);

    const opened = [seed.messages.first, seed.comments.remark] as const;
    for (const [at, thread] of opened.entries()) {
      const before = at === 0 ? undefined : opened[at - 1];
      await expectQueriesSettled(cold, reads, async () => {
        if (before !== undefined) {
          await expect
            .poll(() => markEvents.includes(before), {
              message: `the live socket brought no event of row ${at}'s read mark`,
            })
            .toBe(true);
        }
        await expect(threadRow(cold, thread).getByRole("link")).toBeVisible();
      });
      reads.reset();
      const marked = answerTo(cold, "PUT", `/api/v1/me/threads/${thread}/read`);
      await threadRow(cold, thread).getByRole("link").click();
      await marked;
      const window = [...reads.requests];
      expect(
        window.filter((sent) => sent.method === "PUT").map((sent) => sent.path),
        `opening row ${at + 1} sends other than its one read mark`
      ).toEqual([`/api/v1/me/threads/${thread}/read`]);
      const gets = window.filter((sent) => sent.method === "GET");
      expectOpeningStatesReads(
        gets,
        [PLANNER.id, TESTER.id, REVIEWER.id],
        at === 0 ? ["planner"] : [],
        `opening row ${at + 1}`
      );
      expect(
        gets.filter((sent) => !isStatesRead(sent)).map(readKey),
        `opening row ${at + 1} sends other reads than the read mark's`
      ).toEqual(at === 0 ? [`GET /api/v1/me/replies?issue=${key}&limit=200`] : []);
      await cold.goBack();
      await expect(openedRecord(cold)).toHaveCount(0);
    }
    await cold.close();
  });
});

// SLOW(>=2s): the whole seed and one more issue opened on today's page, then two loads of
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
    for (const path of [threadsPath(seed.key), threadsPath(seed.key, seed.messages.first)]) {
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
test("a cold load of /threads/<id> stays within 40 requests, for a record past All's first pages and for an id that names no record", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const held = await allFirstPages(key);
    expect(
      held.has(seed.comments.oldestFiller) || held.has(seed.comments.post),
      "the seed puts the oldest comment threads on the comment route's first page"
    ).toBe(false);
    const nobody = "00000000-0000-4000-8000-000000000000";
    for (const load of [
      { id: seed.comments.oldestFiller, thread: null, what: "a record past All's first pages" },
      {
        id: seed.comments.postQuote,
        thread: seed.comments.post,
        what: "a reply that begins a record",
      },
      { id: nobody, thread: null, what: "an id that names no record" },
    ]) {
      const cold = await page.context().newPage();
      const reads = await watchLoad(cold);
      await loadThreads(cold, key, load.id);
      await expectNothingLater(cold, reads, async () => {
        if (load.id === nobody) {
          await expect(
            threadsMain(cold).getByText(NOT_FOUND_LINE, { exact: true }),
            `a cold load of ${load.what} draws no line for an address it cannot find`
          ).toBeVisible();
        } else {
          await expect(
            openedRecord(cold),
            `a cold load of ${load.what} opens no record`
          ).toHaveAttribute("data-thread-record", load.id);
        }
      });
      const paths = reads.requests
        .filter((sent) => sent.method === "GET")
        .map((sent) => new URL(sent.path, "http://dispatch").pathname);
      for (const lookup of [
        `/api/v1/asks/${load.id}`,
        `/api/v1/comments/${load.id}`,
        `/api/v1/messages/${load.id}`,
      ]) {
        expect(
          paths.filter((path) => path === lookup).length,
          `a cold load of ${load.what} sends ${lookup} other than once`
        ).toBe(1);
      }
      if (load.thread !== null) {
        expect(
          paths.filter((path) => path === `/api/v1/comments/${load.thread}`).length,
          `a cold load of ${load.what} reads its thread other than once`
        ).toBe(1);
      }
      expect(
        reads.total(),
        `a cold load of ${load.what} sent more than ${COLD_LOAD_AT_MOST} requests under /api/: ${JSON.stringify(reads.byRoute())}`
      ).toBeLessThanOrEqual(COLD_LOAD_AT_MOST);
      await cold.close();
    }
  });
});

// SLOW(>=2s): the whole seed with the parties, then at each width every choice drawn, a record
test("every word that Threads draws outside the text of an entry is in the page's declared list @phone", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedWithParties, async (page, seed) => {
    const key = seed.key;
    const parties = await chooserParties(key);
    const names = new Set(
      [...seed.names, LIVE_PLANNER.title, ...parties.map((party) => party.title)].flatMap(wordsIn)
    );
    const undeclared = (texts: readonly string[]) =>
      texts
        .flatMap(wordsIn)
        .filter(
          (word) => !DECLARED_WORDS.includes(word) && !/^\d+$/.test(word) && !names.has(word)
        );
    for (const width of rowWidths()) {
      const at = `at ${width} px`;
      await page.setViewportSize(viewportAt(width));
      await loadThreads(page, key);
      for (const choice of CHOICE_ORDER) {
        await pickChoice(page, choice);
        await expectRowsDrawn(page, `${CHOICES[choice]} ${at}`);
        expect(
          undeclared(await viewWords(page)),
          `Threads under ${CHOICES[choice]} ${at} draws words the page's list does not declare`
        ).toEqual([]);
      }
      await pickChoice(page, "all");
      await openRow(page, key, seed.comments.remark);
      expect(
        undeclared(await viewWords(page)),
        `an opened record ${at} draws words the page's list does not declare`
      ).toEqual([]);
      if (width < SIDE_BY_SIDE_FROM) await backToList(page).click();
      await threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }).click();
      await expect(newThreadPanel(page)).toBeVisible();
      expect(
        undeclared(await viewWords(page)),
        `New thread ${at} draws words the page's list does not declare`
      ).toEqual([]);
    }
  });
});

// SLOW(>=2s): the whole seed, then two replies sent in Threads and read in Conversation, and one
test("a thread is one record: a reply sent in Threads is drawn in Conversation, and one sent in Conversation is drawn in Threads", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    await loadThreads(page, key);
    await expectRowsDrawn(page, "All");

    await openRow(page, key, seed.comments.remark);
    const toRemark = await sendFromBox(
      page,
      recordBox(page, "foot"),
      "A reply from Threads to the remark.",
      `/api/v1/issues/${key}/comments`
    );
    expect(
      (await getComment(seed.comments.remark)).replies?.find((one) => one.id === toRemark.id)
        ?.answers,
      "the reply to the remark is stored answering another entry"
    ).toBe(seed.comments.remark);
    await page.goBack();
    await openRow(page, key, seed.asks.open);
    await recordEntry(page, seed.asks.openReply)
      .getByRole("button", { exact: true, name: REPLY })
      .click();
    const inAsk = await sendFromBox(
      page,
      recordBox(page, seed.asks.openReply),
      "A reply from Threads in the open ask.",
      `/api/v1/issues/${key}/comments`
    );
    const askReply = (await getComment(inAsk.id)).comment;
    expect(askReply.ask_id, "the reply in the open ask is stored on another ask").toBe(
      seed.asks.open
    );
    expect(askReply.answers, "the reply in the open ask answers another entry").toBe(
      seed.asks.openReply
    );

    await gotoIssue(page, presetPath(key, "conversation"));
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await unfoldEveryBranch(page);
    for (const [reply, parent] of [
      [toRemark.id, seed.comments.remark],
      [inAsk.id, seed.asks.openReply],
    ] as const) {
      await expect(
        nodeRow(page, reply).first(),
        `Conversation draws no row of ${reply}`
      ).toBeVisible();
      await expect
        .poll(() => parentOfRow(page, reply), {
          message: `Conversation draws ${reply} under another entry than ${parent}`,
        })
        .toBe(parent);
    }

    const words = "A reply from Conversation to the remark.";
    await replyFromRow(page, seed.comments.remark, words);
    await expect
      .poll(async () => (await listComments(key)).find((one) => one.body === words)?.id, {
        message: "the reply sent in Conversation is not stored",
      })
      .toBeDefined();
    const fromConversation = (await listComments(key)).find((one) => one.body === words)?.id ?? "";
    await loadThreads(page, key, seed.comments.remark);
    await expect(
      recordEntry(page, fromConversation),
      "the reply sent in Conversation is not drawn in the record in Threads"
    ).toBeVisible();
  });
});

test.skip("a thread is one record: a reply sent in Threads is drawn in Conversation, and one sent in Conversation is drawn in Threads: the margin @owed", {
  annotation: {
    description:
      "Owed on dispatch://INFRA-5706: the margin beside a node draws a record on text, through the one function of R8, only once that part is on the base, so this reading is skipped until then.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedThreads, async (page, seed) => {
    await loadThreads(page, seed.key);
    await expectRowsDrawn(page, "All");
    await openRow(page, seed.key, seed.comments.text);
    const reply = await sendFromBox(
      page,
      recordBox(page, "foot"),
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
test("a message address whose record opens after Tab keeps the focus on the reader's control", async ({
  browser,
}) => {
  const seed = await seedThreads();
  const note = seed.messages.note;
  const reader = await asUser(browser, READER);
  try {
    await withIssuePage(reader, READER);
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
    await expect(threadsView(page)).toHaveCount(0);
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
    await expect.poll(() => new URL(page.url()).pathname).toBe(threadsPath(seed.key, note));
    await expect(openedRecord(page)).toHaveAttribute("data-thread-record", note);
    await expect(recordEntry(page, note)).toHaveCount(1);
    await nextFrames(page);
    await expect(placed).toBeFocused();
    await nextFrames(page);
    await expect(placed).toBeFocused();
  } finally {
    await reader.close();
  }
});

// SLOW(>=2s): seeds an issue, loads Threads, then turns off the new issue page in a second tab.
test("an issue page choice another tab stores, under the focus at a Threads address, leaves the focus on the body and scrolls nothing @webkit", async ({
  browser,
}) => {
  const project = `P${randomUUID().replaceAll("-", "").slice(0, 8).toUpperCase()}`;
  await createProject({ key: project, name: "Issue page choice" });
  const { key } = await createIssue({ project, title: "A page identity another tab moves" });
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await gotoIssue(page, threadsPath(key));
    await expectThreadsDrawn(page, threadsPath(key));
    const newThread = threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD });
    await newThread.focus();
    await expect(newThread, "New thread took no focus").toBeFocused();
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
      page.getByRole("heading", { exact: true, level: 1, name: "Page not found" }),
      "the first tab draws no not-found page at the Threads address"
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
  await createProject({ key: "CLOSE", name: "Closed threads" });
  const { key } = await createIssue({ project: "CLOSE", title: "Threads the reader closes" });
  const ids: string[] = [];
  for (let index = 1; index <= 15; index += 1) {
    ids.push((await createComment(key, { body: `Thread ${index}.` })).id);
  }
  return { key, twelfth: ids.at(-12) ?? "" };
}

// SLOW(>=2s): fifteen threads seeded, then Threads read at two widths.
test("a thread the reader closes by key gives the focus to its entry in the list", async ({
  browser,
}) => {
  await phase(browser, seedClosings, async (page, { key, twelfth }) => {
    const entry = threadRow(page, twelfth).getByRole("link");
    const open = async () => {
      await gotoIssue(page, threadsPath(key));
      await entry.click();
      await expect(openedRecord(page)).toHaveAttribute("data-thread-record", twelfth);
    };
    const expectOnEntry = async (what: string) => {
      await expect(openedRecord(page), `${what}: the thread closes`).toHaveCount(0);
      await afterPress(page);
      await expect(entry, `${what}: the entry of the thread has the focus`).toBeFocused();
      await expect(entry, `${what}: the entry is whole in the window`).toBeInViewport({ ratio: 1 });
    };
    for (const width of [PHONE_WIDTH, DESKTOP_WIDTH]) {
      await page.setViewportSize(viewportAt(width));
      if (width === PHONE_WIDTH) {
        await open();
        await holdEnter(page, backToList(page));
        await expectOnEntry("Back to the list");
        const newThread = threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD });
        await newThread.press("Enter");
        await holdEnter(page, backToList(page));
        await afterPress(page);
        await expect(newThread, "Back from a new thread: New thread has the focus").toBeFocused();
      }
      await open();
      await openedRecord(page)
        .getByRole("button", { exact: true, name: REPLY })
        .first()
        .press("Escape");
      await expectOnEntry(`Escape at ${width} px`);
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

// SLOW(>=2s): real message and pin writes, then signed-in loads of the record, list and Details
test("Threads localizes the stored session reply and keeps the human message as written", async ({
  browser,
}) => {
  const utc = "2026-03-08T06:30:00Z";
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Deployment window" });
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
    await withIssuePage(context, READER);
    const page = await context.newPage();
    await page.setViewportSize({ width: DESKTOP_WIDTH, height: 900 });
    await loadThreads(page, issue.key, human.id);
    await expect(openedRecord(page)).toHaveAttribute("data-thread-record", human.id);

    const stamp = `time[datetime="${utc}"]`;
    const replyBody = recordEntry(page, session.id).locator(".dispatch-markdown");
    await expect(replyBody.locator(stamp)).toHaveText("3/8/2026, 1:30:00 AM EST");
    const rootBody = recordEntry(page, human.id).locator(".dispatch-markdown");
    await expect(rootBody).toHaveText(`The window opens at ${utc}.`);
    await expect(rootBody.locator(stamp)).toHaveCount(0);

    await loadThreads(page, issue.key);
    const sessionLine = threadRow(page, sessionRoot.id).locator("[data-thread-first-line]");
    const humanLine = threadRow(page, human.id).locator("[data-thread-first-line]");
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

// SLOW(>=2s): it seeds the threads of two issues and goes Back while the Inbox is loading.
test("an opened record drawn again after the shell's fallback focuses the address's message", async ({
  browser,
}) => {
  await phase(browser, seedWithSecond, async (page, seed) => {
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
        .poll(() => focusInside(recordEntry(page, message)), {
          message: "the message's address does not focus its entry",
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
      // The page replaces a message's address with its record's own (`issue-page/address-target.ts`).
      await expect(openedRecord(page), "Back opened no record again").toHaveAttribute(
        "data-thread-record",
        seed.messages.agents
      );
      await expect(
        recordEntry(page, message),
        "the shell drew another entry rather than the message's own"
      ).toHaveCount(1);
      await expect
        .poll(() => focusInside(recordEntry(page, message)), {
          message: "the record drawn again leaves the focus off the address's message",
        })
        .toBe(true);
    } finally {
      inboxCode.resolve();
    }
    const inboxResponse = await inboxResponses[0];
    expect(inboxResponse?.ok(), "the held Inbox code loads after Back").toBe(true);
    expect(await inboxResponse?.finished()).toBeNull();
    await nextFrames(page);
    await expect(
      recordEntry(page, message),
      "the addressed message keeps focus after the Inbox code loads"
    ).toBeFocused();
  });
});
