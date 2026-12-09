/** @stack real
 *  What each thread of an issue lists under is the server's decision: which threads a person wrote
 *  in or no person wrote in (`person=`), each thread's last activity and its page position
 *  (`order=activity`, `before`, `remaining`), which threads the reader wrote in and has not read
 *  (`me/replies` and its read marks), the reader's last read of the issue and the event log past
 *  it, and the records each write the rows send is stored as, which a recording would freeze. */

import { DISPATCH_WRITING_BOXES } from "@legion/contracts";
import type { Locator, Page, Response } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import { plainDelivery } from "../web/src/features/conversation/delivery";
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
  createComment,
  createIssue,
  createMessage,
  getAsk,
  getComment,
  getMessage,
  listComments,
} from "./api";
import { literal } from "./dashboard-support";
import { nextFrames } from "./frames";
import { replyRowId } from "./inbox-threads";
import {
  contentsPane,
  gotoIssue,
  issuePage,
  marginShell,
  openMenu,
  phase,
  presetChooser,
  presetMenu,
  presetMenuItem,
  presetRow,
  presetToggles,
  showWholeHistory,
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
import { childrenSection, expectActivePreset, focusedNodeId, focusInside } from "./issue-page-i";
import { composer, composerTarget, outlineEnd, panelEntry, replyFromRow } from "./issue-page-l";
import { historyItem, historyPanel } from "./issue-page-m";
import {
  agentsPages,
  allFirstPages,
  allPages,
  allThreads,
  atAddress,
  backToList,
  CHOICE_ORDER,
  CHOICES,
  CHOOSER,
  type Choice,
  type ChoicePage,
  choiceName,
  choiceSwitch,
  chooserParties,
  countLines,
  cutAtWord,
  daemonName,
  drawEveryPage,
  drawnEntries,
  drawnRows,
  EDIT,
  earlierReplies,
  expectChoiceOn,
  expectedRow,
  expectRowsDrawn,
  expectThreadsDrawn,
  foldControl,
  GONE_NODE,
  KIND_WORDS,
  LIVE_PLANNER,
  LONG_FIRST_LINE,
  loadThreads,
  markReads,
  minePages,
  NEW_REPLIES,
  NEW_THREAD,
  NEW_THREAD_BOX,
  NEXT_PAGE,
  NOT_FOUND_LINE,
  newThreadPanel,
  OPEN_IN_CONVERSATION,
  openedRecord,
  openRow,
  orderControl,
  PLANNER,
  POST_BOX,
  PREVIOUS_PAGE,
  pickChoice,
  pressThreads,
  READER,
  REPLY,
  REPLY_BOX,
  REVIEWER,
  readAs,
  recordBox,
  recordEntry,
  recordFold,
  SELECTORS,
  SEND,
  type ServerThread,
  SHOW_FEWER,
  SPLIT_FROM,
  STATE_WORDS,
  seedParties,
  seedThreads,
  showList,
  THREADS,
  type ThreadRecord,
  type ThreadsSeed,
  threadRow,
  threadsCount,
  threadsDivider,
  threadsList,
  threadsMain,
  threadsMenuItem,
  threadsPath,
  threadsToggle,
  threadsView,
  turnPage,
  unreadOf,
  waitingPages,
} from "./issue-page-threads";
import { refPicker } from "./ref-picker";
import { settledValue } from "./settled";
import { expect, test } from "./test";
import {
  chooseAgent,
  chooserList,
  chooserOption,
  chooserSearch,
  chooserTrigger,
  postMode,
  readMessage,
  seedKind,
  shutChooser,
} from "./threads-design";
import { type ApiRequest, expectLoadSettled, watchApiRequests } from "./traffic";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

/**
 * The Threads view of the new issue page (dispatch://INFRA-5704), read on the real stack. Each
 * row is one row of the Verification document's "The browser file", under its title, and each
 * reading the Verification document's "Owed" paragraph lists is a `test.skip` of its own, tagged
 * `@owed`, with an annotation naming the work it waits for. Threads' reviewed design
 * (dispatch://INFRA-6935) changed the rows whose reading it changed, each with the content line
 * that changed it, and left the purpose of each row and every other row as it was.
 *
 * Each row but row 14 turns the new page on with `phase` (`e2e/issue-page.ts`, which calls
 * `withIssuePage`), seeds its own issue under a fresh project key (`seedThreads`), and reads what
 * it expects from the server's records through the API (`e2e/issue-page-threads.ts`), never
 * from a count written here. Each row's first reading of Threads is an assertion of its own, so
 * at the stack base, which draws no Threads, each row fails there and not on its deadline.
 *
 * The rows read the view through the contract `e2e/issue-page-threads.ts` states, and New
 * thread's chooser and the one-kind seeds through those of the design's rows
 * (`e2e/threads-design.ts`). Rows tagged `@phone` also run in the `iphone` project at its own
 * viewport; the others read 1440 px and, where R2 names it, 390 px.
 */

/** The widths the rows read, the width from which the view row is a toolbar of toggles
 *  (`IssuePresets.tsx`), and the window from which an opened record stands beside the list: the
 *  narrowest whose column is `SPLIT_FROM` (content LS-4), since from 1280 px the page's rail,
 *  gutters and Issue properties take 472 px of the window (content section 15: a 968 px column at
 *  1440 px, 2,088 px at 2560 px). Below it, at 1440 and 390 px among them, Threads shows one
 *  column at a time. `SPLIT_WIDTH` is R1's window whose column holds the split. */
const DESKTOP_WIDTH = 1440;
const PHONE_WIDTH = 390;
const TOOLBAR_FROM = 1280;
const SIDE_BY_SIDE_FROM = SPLIT_FROM + 472;
const SPLIT_WIDTH = 2560;

/** The widths R2 holds the view to one direction of scrolling at. */
const SCROLL_WIDTHS = [320, 390, 1024, 1440, 1920] as const;

/** The most requests under `/api/` a cold load sends (R15, root R21). */
const COLD_LOAD_AT_MOST = 40;

/** The widths a row reads in the project it runs in: the phone's alone in the `iphone`
 *  project, and both in the desktop one. */
function rowWidths(): number[] {
  return test.info().project.name === "iphone" ? [PHONE_WIDTH] : [DESKTOP_WIDTH, PHONE_WIDTH];
}

/** The seed with the second issue, for the rows that read it. */
function seedWithSecond(): Promise<ThreadsSeed> {
  return seedThreads({ second: true });
}

/** The seed with New thread's parties: the planner live and the reviewer's stopped role. */
async function seedWithParties(): Promise<ThreadsSeed> {
  const seed = await seedThreads();
  await seedParties(seed);
  return seed;
}

/** The URL of `path`, as a pattern a page's address ends with. */
function endsWith(path: string): RegExp {
  return new RegExp(`${literal(path)}$`);
}

/** The names of the view row's controls, in the order drawn: the toggles' names from 1280 px up,
 *  and the words of the one control's menu choices below, without the signal after them. */
async function viewRowNames(page: Page): Promise<string[]> {
  await presetRow(page).waitFor();
  // The view row is mounted and chooses toggles or one chooser synchronously from viewport width.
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
      for (const signal of choice.querySelectorAll("[data-preset-signal]")) signal.remove();
      return (choice.textContent ?? "").trim();
    })
  );
  await page.keyboard.press("Escape");
  return names;
}

/** Fails unless the Threads control carries `count` in R1's words: as its description from
 *  1280 px up, and in its menu item's name below. */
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

/** Fails where Threads draws what R1 leaves out of it: the outline, the Contents pane, the
 *  children's section, the three sentences, a version control, and the foot's box and read mark
 *  (R16). */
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

/** Fails unless content LS-4's layout holds at `width` with the record `id` opened and closed:
 *  with nothing open, the list alone across the whole view and no record column (ST-6); in a view
 *  of `SPLIT_FROM` or wider, the opened record beside the list with the divider between them
 *  (LS-9); in a narrower view, one column at a time (section 14): the record alone in the list's
 *  place, with the control back to the list. */
async function expectLayout(page: Page, key: string, width: number, id: string): Promise<void> {
  const at = `at ${width} px`;
  await expect(threadsList(page), `Threads draws no list ${at}`).toBeVisible();
  await expect(
    threadsMain(page),
    `Threads draws a record column with nothing open ${at}`
  ).toHaveCount(0);
  const widths = await settledValue(`the widths of the view and its list ${at}`, async () => {
    const [view, list] = await Promise.all([
      threadsView(page).boundingBox(),
      threadsList(page).boundingBox(),
    ]);
    return { list: list?.width ?? 0, view: view?.width ?? 0 };
  });
  expect(
    Math.abs(widths.view - widths.list),
    `the list does not take the view's whole width with nothing open ${at}`
  ).toBeLessThanOrEqual(1);
  await openRow(page, key, id);
  await expect(openedRecord(page)).toBeVisible();
  if (widths.view >= SPLIT_FROM) {
    await expect(
      threadsList(page),
      `the list leaves when a record opens in a ${widths.view} px view ${at}`
    ).toBeVisible();
    await expect(
      threadsDivider(page),
      `no divider stands between the list and the record ${at}`
    ).toBeVisible();
    const sides = await settledValue(`the list and the record column ${at}`, async () => {
      const [list, main] = await Promise.all([
        threadsList(page).boundingBox(),
        threadsMain(page).boundingBox(),
      ]);
      return { list, main };
    });
    expect(
      sides.list !== null &&
        sides.main !== null &&
        sides.list.x + sides.list.width <= sides.main.x + 1,
      `the list does not stand at the left of the record ${at}`
    ).toBe(true);
    await page.goBack();
    await expect(openedRecord(page)).toHaveCount(0);
    await expect(
      threadsMain(page),
      `the record column stays once the record closes ${at}`
    ).toHaveCount(0);
    return;
  }
  await expect(
    threadsList(page),
    `the list stands beside the record in a ${widths.view} px view ${at}`
  ).toHaveCount(0);
  await expect(
    backToList(page),
    `an opened record draws no control back to the list ${at}`
  ).toBeVisible();
  await backToList(page).click();
  await expect(threadsList(page)).toBeVisible();
  await expect(openedRecord(page)).toHaveCount(0);
}

/** The id of the record a `201` answer holds. */
async function createdId(response: Response): Promise<string> {
  const body: unknown = await response.json();
  if (typeof body !== "object" || body === null || !("id" in body) || typeof body.id !== "string") {
    throw new Error(`the write answered no id: ${JSON.stringify(body)}`);
  }
  return body.id;
}

/** Fails where an element of the view scrolls sideways or the page is wider than its viewport
 *  (R2, root R18). */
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

/** Presses `t` and then `t`, with the focus on the page itself. */
async function chordTT(page: Page): Promise<void> {
  await focusThePage(page);
  await page.keyboard.press("t");
  await page.keyboard.press("t");
}

/** Every record of every thread of All, by the record's id. */
async function recordsById(
  key: string
): Promise<ReadonlyMap<string, { readonly record: ThreadRecord; readonly thread: ServerThread }>> {
  const records = new Map<string, { record: ThreadRecord; thread: ServerThread }>();
  for (const thread of (await allThreads(key)).values()) {
    for (const record of thread.records) records.set(record.id, { record, thread });
  }
  return records;
}

/** The ids of each page's rows. */
function pageIds(pages: readonly ChoicePage[]): string[][] {
  return pages.map((page) => page.rows.map((record) => record.id));
}

/** Waits for the answer to `method` on `path` (a path with no query), and answers it. */
function answerTo(page: Page, method: string, path: string) {
  return page.waitForResponse(
    (response) =>
      response.request().method() === method && new URL(response.url()).pathname === path
  );
}

/** Writes `words` into the box `box` and sends it, and answers the id of the record the server
 *  stored and the body the page sent, read from the `POST` to `path`. A record's box sends with
 *  its Reply (content BOX-7), and New thread's box with its Send (NEW-17). */
async function sendFromBox(
  page: Page,
  box: Locator,
  words: string,
  path: string,
  field: string = REPLY_BOX,
  send: string = field === REPLY_BOX ? REPLY : SEND
): Promise<{ readonly id: string; readonly sent: Record<string, unknown> }> {
  await box.getByRole("textbox", { exact: true, name: field }).fill(words);
  const answered = answerTo(page, "POST", path);
  await box.getByRole("button", { exact: true, name: send }).click();
  const response = await answered;
  expect(response.status(), `the send from the box answered ${response.status()}`).toBe(201);
  const sent: Record<string, unknown> = response.request().postDataJSON();
  return { id: await createdId(response), sent };
}

/** The GETs of selected identities through their existing bounded record routes. */
function threadReads(requests: readonly ApiRequest[], ids: ReadonlySet<string>): string[] {
  return requests
    .filter((sent) => sent.method === "GET")
    .map((sent) => new URL(sent.path, "http://dispatch").pathname)
    .filter((path) => {
      const id = /^\/api\/v1\/(?:asks|comments|messages)\/([^/]+)$/.exec(path)?.[1];
      return id !== undefined && ids.has(id);
    });
}

/** The entries of `record` in the order an opened record draws them: each reply after the entry
 *  it answers and that entry's earlier replies, with its depth (R9). */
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

/** Fails unless the opened record draws `record`'s entries in R9's order and depth, each reply to
 *  the right of the entry it answers, each with its time. */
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

/** Every text of the view that is no value: each visible text node outside `[data-author-text]`
 *  and `time`, and each placeholder. */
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

/** The opened record's entries and boxes in document order, as `entry:<id>` and `box:<which>`. */
function recordParts(page: Page): Promise<string[]> {
  return openedRecord(page).evaluate(
    (record, { box, entry }) =>
      [...record.querySelectorAll(`${entry}, ${box}`)].map((part) =>
        part.hasAttribute("data-thread-entry")
          ? `entry:${part.getAttribute("data-thread-entry") ?? ""}`
          : `box:${part.getAttribute("data-thread-box") ?? ""}`
      ),
    { box: SELECTORS.box, entry: SELECTORS.entry }
  );
}

// =============================================================================================
// Row 1
// =============================================================================================

// SLOW(>=2s): the whole seed, then at each width four loads with the view row's presses and
// chords, a record opened and closed and Dashboard read at rest; at 1440 px a reply target held in
// Conversation, each counted thread opened until its read mark is written, and five widths read
// for scrolling.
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

      // R1: the control after Decisions, named Threads, in root R2's order.
      const names = await viewRowNames(page);
      expect(
        names.slice(
          names.indexOf(PRESET_NAMES.decisions),
          names.indexOf(PRESET_NAMES.decisions) + 2
        ),
        `the view row ${at} holds no control named Threads right after Decisions`
      ).toEqual([PRESET_NAMES.decisions, THREADS]);

      // Its count is the rows of Waiting on me, in R1's words, and not the read's total, which
      // holds the daemon's thread.
      await expectThreadsCount(page, width, counted);

      // CH-2: the implicit initial choice follows the settled unread answer, without per-row
      // whole-thread reads.
      await pressThreads(page);
      await expect(page, `the Threads control ${at} did not open /threads`).toHaveURL(
        endsWith(threadsPath(key))
      );
      await expectThreadsDrawn(page, `the Threads control ${at}`);
      await expectActivePreset(page, THREADS);
      await expectChoiceOn(
        page,
        counted > 0 ? "waiting" : "all",
        `Threads opened by its control ${at}`
      );
      await expectRowsDrawn(page, `Threads ${at}`);
      await expectOnlyThreads(page, `Threads at rest ${at}`);

      // LS-4: below a 1,304 px column, as at 1440 and 390 px, one column at a time.
      await pickChoice(page, "all");
      await expectLayout(page, key, width, firstRecord);

      // A press while Threads is on returns to Conversation. The one control's menu keeps the
      // view that is on when its item is chosen, so below 1280 px the Conversation item is the
      // press that leaves Threads.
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

      // t t does what a press does: it opens Threads, and again returns to Conversation.
      if (width >= TOOLBAR_FROM) await expectOpeningLanded(page);
      await chordTT(page);
      await expect(page, `t t did not open Threads ${at}`).toHaveURL(endsWith(threadsPath(key)));
      await expectThreadsDrawn(page, `t t ${at}`);
      await chordTT(page);
      await expect(page, `t t in Threads did not return to Conversation ${at}`).toHaveURL(
        endsWith(presetPath(key, "conversation"))
      );

      // R16: Dashboard at rest draws neither the box at the foot nor the issue's read mark. B
      // holds Dashboard and INFRA-5702's fix of its foot, so a row that read this alone would
      // pass at B; read here, once R1's control is proved, the row fails at B on its own
      // assertion, as c-before-after asks of every row but row 14.
      await gotoIssue(page, presetPath(key, "dashboard"));
      await expectActivePreset(page, PRESET_NAMES.dashboard);
      await expect(composer(page), `Dashboard at rest draws the box ${at}`).toBeHidden();
      await expect(outlineEnd(page), `Dashboard at rest draws the read mark ${at}`).toHaveCount(0);
    }
    if (test.info().project.name === "iphone") return;

    // LS-4, LS-9: from a 1,304 px column the list and the record stand side by side.
    await page.setViewportSize(viewportAt(SPLIT_WIDTH));
    await loadThreads(page, key);
    await expectRowsDrawn(page, `Threads at ${SPLIT_WIDTH} px`);
    await expectLayout(page, key, SPLIT_WIDTH, firstRecord);
    await page.setViewportSize(viewportAt(DESKTOP_WIDTH));

    // R16: a reply target held in Conversation draws no box in Threads.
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

    // R2: one direction of scrolling from 320 px to 1920 px, with the list and with the record
    // whose root's first line is the longest.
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

    // The count draws nothing at 0: each counted thread opened, its newest record first, until
    // the read mark is written.
    const records = await recordsById(key);
    const threads = new Map([...records.values()].map(({ thread }) => [thread.id, thread]));
    for (const row of waiting.rows) {
      const newest = threads.get(row.thread_id)?.records[0];
      expect(newest, `${row.thread_id} of Waiting on me is in no page of All`).toBeDefined();
      const marked = answerTo(page, "PUT", `/api/v1/me/threads/${row.thread_id}/read`);
      await loadThreads(page, key, newest?.id);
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

// =============================================================================================
// Row 2
// =============================================================================================

// SLOW(>=2s): the whole seed, then every page of All drawn and read against every page of the
// three routes.
test("All merges the three pages by last activity, 20 at a time, and says how many are left", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const expected = await allPages(key);
    await loadThreads(page, key);
    // All, turned on by its part of the bar's switch (content CH-9).
    await pickChoice(page, "all");
    // Pages of 20 with the shared Pager (content PG-1 to PG-8): each page in place of the one
    // before it, its count line saying how many rows All holds, in place of the control that said
    // how many were left.
    const drawn = await drawEveryPage(page, "All");
    expect(
      drawn.pages,
      "All's pages are not the server's records in R3's order, 20 rows a page"
    ).toEqual(pageIds(expected));
    expect(drawn.counts, "the Pager does not count All's rows as R3 reads them").toEqual(
      countLines(expected)
    );
    expect(expected.length, "the seed gives All fewer than three pages").toBeGreaterThanOrEqual(3);
    for (const [at, ids] of drawn.pages.entries()) {
      if (at < drawn.pages.length - 1) {
        expect(ids.length, `All's page ${at + 1} draws other than 20 rows`).toBe(20);
      }
    }
    const every = drawn.pages.flat();
    expect(new Set(every).size, "All draws a record on two pages").toBe(every.length);

    // "‹ Previous" shows the page before the last again, whole, in the last one's place (PG-5).
    await turnPage(page, PREVIOUS_PAGE, "All");
    expect(
      (await drawnRows(page)).map((row) => row.id),
      "‹ Previous does not show All's page before the last again"
    ).toEqual(drawn.pages.at(-2));

    // What All holds and leaves out (R3).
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

// =============================================================================================
// Row 3
// =============================================================================================

// SLOW(>=2s): the whole seed with the resolved question, then every page of Waiting on me, Mine
// and Agents drawn, each read against its own route's pages and the requests the page sent.
test("Mine, Waiting on me and Agents each list their own threads from their own reads", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  const seedWithResolvedQuestion = () => seedThreads({ resolved: true });
  await phase(browser, seedWithResolvedQuestion, async (page, seed) => {
    const key = seed.key;
    const reads = watchApiRequests(page);
    await page.goto(threadsPath(key));
    await expectRowsDrawn(page, "Waiting on me");
    // CH-2's semantic default, and CH-1/CH-9's four switch parts.
    await expectChoiceOn(page, "waiting", "Threads opened at /threads");
    const parts = choiceSwitch(page).getByRole("button");
    await expect(parts, "the switch holds other than the four choices").toHaveCount(
      CHOICE_ORDER.length
    );
    for (const [at, choice] of CHOICE_ORDER.entries()) {
      await expect(
        parts.nth(at),
        `the switch's part ${at + 1} is not ${CHOICES[choice]}, out of CH-1's order`
      ).toHaveAccessibleName(choiceName(choice));
    }
    await expectLoadSettled(reads);
    const held = await allFirstPages(key);

    // Waiting on me: the rows of `me/replies` less the daemon's, in the route's order, each
    // drawn from a page the view holds, else from its thread's own read.
    const waiting = await waitingPages(key, seed.project);
    // The resolved question: the route lists it by its newest reply, below the reader's remark,
    // while its resolution, newer than every other entry of either thread, makes its last
    // activity the newer, so the route's order and last activity's order differ.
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
    expect(waitingDrawn.counts, "the Pager does not count the route's rows").toEqual(
      countLines(waiting.pages)
    );
    expect(waitingIds, "Waiting on me draws no row of the first message thread").toContain(
      seed.messages.first
    );
    expect(waitingIds, "Waiting on me draws the third message thread").not.toContain(
      seed.messages.third
    );
    expect(waitingIds, "Waiting on me draws the Legion daemon's thread").not.toContain(
      seed.messages.daemon
    );
    await expectLoadSettled(reads);
    const unheld = new Set(
      waiting.rows.map((row) => row.thread_id).filter((thread) => !held.has(thread))
    );
    expect(
      threadReads(reads.requests, new Set(waiting.rows.map((row) => row.thread_id))).sort(),
      "Waiting on me reads a thread a page of All holds, or reads a thread twice"
    ).toEqual(threadReads(reads.requests, unheld).sort());
    expect(
      threadReads(reads.requests, unheld).length,
      "Waiting on me does not read each thread no page holds once"
    ).toBe(Math.min(unheld.size, 20));

    // Mine: the three pages with `author=` the reader, less the records the reader did not
    // write in, 20 rows a page while 20 are left.
    const mine = await minePages(key);
    reads.reset();
    await pickChoice(page, "mine");
    const mineDrawn = await drawEveryPage(page, "Mine");
    expect(mineDrawn.pages, "Mine is not the records the reader wrote in, in R3's order").toEqual(
      pageIds(mine)
    );
    expect(mineDrawn.counts, "the Pager does not count Mine's rows as R4 reads them").toEqual(
      countLines(mine)
    );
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

    // Agents: `messages?person=none` alone, and the thread between agents alone.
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

// =============================================================================================
// Row 4
// =============================================================================================

// SLOW(>=2s): the whole seed with the second issue's 205 events, then at each width every page of
// All drawn and every row read against the server's records, a record opened, the second issue's
// list read, and two issues of one ask each written and read.
test("each row draws its kind, its first line, who is in it, its last activity and its count of new writes @phone", async ({
  browser,
}) => {
  test.setTimeout(420_000);
  await phase(browser, seedWithSecond, async (page, seed) => {
    const key = seed.key;
    const listQuery = [
      ...new URL(threadsPath(key, undefined, "all"), "http://dispatch").searchParams,
    ];
    for (const width of rowWidths()) {
      const at = `at ${width} px`;
      await page.setViewportSize(viewportAt(width));
      await loadThreads(page, key);
      const drawn = await drawEveryPage(page, `All ${at}`);
      const [records, reads] = await Promise.all([recordsById(key), markReads(key)]);
      for (const row of drawn.rows) {
        const known = records.get(row.id);
        expect(known, `${row.id} ${at} is no record of the server's pages`).toBeDefined();
        if (known === undefined) continue;
        const expected = expectedRow(known.record, known.thread, reads, key, seed.project);
        const where = `the row of ${row.id} ${at}`;
        expect(row.hrefs, `${where} is not one link to its record`).toHaveLength(1);
        // Plan v61's address table: a row's link keeps the list's query (its choice, search,
        // filters and sort), and this list is All with none of the others, so the link holds
        // exactly `?choice=all`.
        const link = new URL(row.hrefs[0] ?? "", "http://dispatch");
        expect(link.pathname, `${where} links elsewhere`).toMatch(endsWith(expected.href));
        expect([...link.searchParams], `${where} keeps other than the list's query`).toEqual(
          listQuery
        );
        expect(link.href, `${where} links to a fragment`).not.toContain("#");
        // ROW-1, ROW-2: the kind in the card's words, whole in its title, then the state.
        expect(row.kindWhole, `${where} names another kind`).toBe(expected.kind);
        expect(
          cutAtWord(row.kind, row.kindWhole),
          `${where} draws its kind "${row.kind}" other than whole or cut at a word`
        ).toBe(true);
        expect(row.state, `${where} draws another state`).toBe(expected.state);
        expect(
          cutAtWord(row.firstLine, expected.firstLine),
          `${where} draws "${row.firstLine}", not its first line "${expected.firstLine}" cut at a word`
        ).toBe(true);
        // ROW-8: the first author's name, the next two authors' avatars, then "+N".
        expect(row.people, `${where} names other authors than its first three`).toEqual(
          expected.people.slice(0, 3)
        );
        expect(row.more, `${where} counts other authors past its first three`).toBe(
          expected.people.length > 3 ? `+${expected.people.length - 3}` : null
        );
        expect(
          row.activity !== null && Date.parse(row.activity) === Date.parse(expected.activity),
          `${where} draws ${row.activity}, not its last activity ${expected.activity}`
        ).toBe(true);
        expect(row.mark, `${where} counts other than its new writes`).toBe(expected.mark);
      }

      // The marks the Verification document names, the note's kind and the settled question's
      // state.
      const rowOf = (id: string) => drawn.rows.find((row) => row.id === id);
      if (width === rowWidths()[0]) {
        expect(rowOf(seed.messages.first)?.mark, "the first message thread's mark").toBe("2");
      }
      expect(rowOf(seed.messages.third)?.mark, "the third message thread's mark").toBe("1");
      expect(rowOf(seed.asks.open)?.mark, "the open ask's mark").toBe("1");
      expect(rowOf(seed.messages.note)?.mark, "the agent's note carries a mark").toBeNull();
      expect(rowOf(seed.messages.note)?.kindWhole, `the agent's note ${at} is no Note`).toBe(
        KIND_WORDS.note
      );
      expect(rowOf(seed.asks.settled)?.state, `the settled question ${at} is not Answered`).toBe(
        STATE_WORDS.answered
      );
      expect(
        rowOf(seed.comments.remark)?.people,
        `the remark's row ${at} does not name the Legion daemon by its words and key`
      ).toContain(daemonName(seed.project));

      // The first page again, which holds the remark, the open ask and the longest first line.
      await loadThreads(page, key);
      await expectRowsDrawn(page, `All ${at}`);
      await expect(threadsList(page), `a row ${at} names a session by its id`).not.toContainText(
        "legion-daemon:"
      );
      await expect(threadsList(page), `a row ${at} draws "Waits on you"`).not.toContainText(
        "Waits on you"
      );

      // The longest first line is cut at a word in script, by no style, and holds the whole
      // line in its title (ROW-6).
      const long = threadRow(page, seed.messages.second).locator(SELECTORS.firstLine);
      const longText = ((await long.textContent()) ?? "").replace(/\s+/g, " ").trim();
      expect(longText.endsWith("…"), `the long first line ${at} is drawn whole in the DOM`).toBe(
        true
      );
      await expect(
        long,
        `the long first line ${at} holds no whole line in its title`
      ).toHaveAttribute("title", LONG_FIRST_LINE);
      const styled = await long.evaluate((line) =>
        [line, ...line.querySelectorAll("*")].some((element) => {
          const style = getComputedStyle(element);
          return style.textOverflow === "ellipsis" || style.webkitLineClamp !== "none";
        })
      );
      expect(styled, `the long first line ${at} is cut by a style`).toBe(false);

      // The first message thread's mark goes once the reader opens it.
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

    // The second issue: more than 200 events past the reader's last read, so the count of the
    // note, whose write is one of them, carries "+".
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

    // An approval request and a decision read as the card names them, each with its state
    // (content ROW-1, ROW-2), each on an issue of its own.
    for (const [kind, word, state] of [
      ["approval request", KIND_WORDS.approval, STATE_WORDS.changes],
      ["decision", KIND_WORDS.decision, STATE_WORDS.answered],
    ] as const) {
      const one = await seedKind(kind);
      await loadThreads(page, one.key);
      await expectRowsDrawn(page, `All of the issue of one ${kind}`);
      await expect(
        threadRow(page, one.record).locator(SELECTORS.kind),
        `the row of the ${kind} names another kind`
      ).toHaveText(word);
      await expect(
        threadRow(page, one.record).locator(SELECTORS.state),
        `the row of the ${kind} draws another state`
      ).toHaveText(state);
    }
  });
});

// =============================================================================================
// Row 5
// =============================================================================================

// SLOW(>=2s): the whole seed, then every page of All drawn, four records opened, one reply sent
// from a record a reply with a quote begins and read back after a reload, two records' links to
// their nodes followed, and an issue whose text was deleted written and read.
test("a reply with a quote begins its own record, and a thread on a deleted node keeps its row with a mark", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const { comments, messages } = seed;
    // Each record of `linked` is one that a reply with a quote begins: `id` is the record's,
    // `post` its node's, and `segment` the route segment of that node's address.
    const linked = [
      { id: comments.postQuote, post: comments.post, segment: "comments" },
      { id: messages.quotingReply, post: messages.quoting, segment: "messages" },
    ] as const;
    const [records, reads] = await Promise.all([recordsById(key), markReads(key)]);
    await loadThreads(page, key);
    // Every row of every page of All, each page in place of the one before it.
    const drawn = await drawEveryPage(page, "All");
    const rowsOf = (id: string) => drawn.rows.filter((row) => row.id === id);

    // The post and the record its quoting reply begins are two rows, the reply in one of them.
    for (const { id: quote, post } of linked) {
      expect(rowsOf(quote), `the reply with a quote ${quote} begins no row`).toHaveLength(1);
      expect(rowsOf(post), `the post ${post} keeps no row of its own`).toHaveLength(1);
      for (const id of [post, quote]) {
        const known = records.get(id);
        expect(known, `${id} is no record of the server's pages`).toBeDefined();
        if (known === undefined) continue;
        const expected = expectedRow(known.record, known.thread, reads, key, seed.project);
        expect(rowsOf(id)[0]?.mark, `the row of ${id} counts writes of another record`).toBe(
          expected.mark
        );
      }
    }
    expect(
      rowsOf(comments.textQuote),
      "the reply with a quote inside a record on text begins a row of its own"
    ).toEqual([]);

    // Each record drawn opened: the quoting record with its quoted words above its root, the
    // post's without the quoting reply's entries, and the record on text with the reply that
    // joined it. A record that a quoting reply begins links to its node, where a view draws that
    // node (R8): the post or the message that reply answers, which Conversation's outline draws.
    // The post's own record is on no text, and the link of the comment on the spec's text is owed
    // until dispatch://INFRA-1253's node anchor is on the base, so neither draws a link. Each
    // record of `linked` draws one. Each record opens at its own address, whichever page of All
    // holds its row.
    const nodeLinks = new Map(
      linked.map(({ id, post, segment }) => [id, `/issues/${key}/${segment}/${post}`] as const)
    );
    for (const id of [comments.postQuote, comments.post, messages.quotingReply, comments.text]) {
      const known = records.get(id);
      if (known === undefined) continue;
      await loadThreads(page, key, id);
      await expect(openedRecord(page), `${id}'s address opens another record`).toHaveAttribute(
        "data-thread-record",
        id
      );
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
    }

    // A reply sent from the quoting record's one box (content BOX-1), next to its newest reply,
    // is drawn in it after a reload.
    await loadThreads(page, key, comments.postQuote);
    await expect(
      openedRecord(page).getByRole("textbox"),
      "the quoting record draws other than one box"
    ).toHaveCount(1);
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

    // Each link opens the view that draws its node, Conversation, with the focus on the post or
    // the message its record's quoting reply answers. Each record is loaded at its own address
    // before its link is followed.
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

    // A thread on text that is gone keeps its row, with its mark on the row and in its head
    // (content GONE-1), on an issue whose spec lost the block the thread stands on.
    const gone = await seedKind("comment on a deleted node");
    await loadThreads(page, gone.key);
    await expectRowsDrawn(page, "All of the issue whose text was deleted");
    await expect(
      threadRow(page, gone.record).locator(SELECTORS.state),
      "a row on deleted text draws no mark of it"
    ).toHaveText(GONE_NODE);
    await openRow(page, gone.key, gone.record);
    await expect(
      openedRecord(page).locator(SELECTORS.gone),
      "the record on deleted text draws no mark of it in its head"
    ).toHaveText(GONE_NODE);
    await expect(
      openedRecord(page).locator(SELECTORS.nodeLink),
      "the record on deleted text links to a node"
    ).toHaveCount(0);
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
    // The server's comment page with the node anchor: the threads whose node is gone.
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

// =============================================================================================
// Row 6
// =============================================================================================

// SLOW(>=2s): the whole seed, then at each width two records opened, the first message thread's
// fold and order read, two replies sent from it and read back after a reload, and its read mark
// waited on.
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

      // The first message thread: each reply under the entry it answers, to every depth.
      const [records, markRead] = await Promise.all([recordsById(key), markReads(key)]);
      const known = records.get(first);
      expect(known, "the first message thread is in no page of All").toBeDefined();
      if (known === undefined) return;
      const { record, thread } = known;
      const marked =
        width === rowWidths()[0] ? answerTo(page, "PUT", `/api/v1/me/threads/${first}/read`) : null;
      await openRow(page, key, first);
      opened.add(first);
      if (width < SIDE_BY_SIDE_FROM) {
        await expect(threadsList(page), `the record ${at} stands beside the list`).toBeHidden();
      }

      // The fold (content U3, REC-8): the two newest replies show, and every reply from the
      // oldest unread one among the newest five on; the earlier ones fold behind one control.
      const fold = recordFold(record, unreadOf(record, thread, markRead));
      expect(
        fold.folded,
        `the seed folds no reply of the first message thread ${at}`
      ).toBeGreaterThan(0);
      await expect(
        foldControl(page),
        `the record ${at} folds its earlier replies behind another control`
      ).toHaveAccessibleName(earlierReplies(fold.folded, fold.foldedUnread));
      const atRest = await recordParts(page);
      expect(
        atRest.filter((part) => part.startsWith("entry:")).sort(),
        `the record ${at} shows other entries than its fold leaves`
      ).toEqual([record.root.id, ...fold.shown].map((id) => `entry:${id}`).sort());

      // One box, next to the newest reply in both orders (content U4, REC-11): under it Oldest
      // first, the default, and over the replies Newest first, which the order control on the
      // thread's head turns to (REC-7); a press turns it back.
      const newest = `entry:${fold.shown.at(-1) ?? ""}`;
      await expect(
        openedRecord(page).getByRole("textbox"),
        `the record ${at} draws other than one box at rest`
      ).toHaveCount(1);
      await expect(
        recordBox(page, "foot"),
        `the record ${at} draws no box next to its newest reply`
      ).toHaveCount(1);
      expect(atRest.slice(-2), `Oldest first ${at}, the box is not under the newest reply`).toEqual(
        [newest, "box:foot"]
      );
      await orderControl(page, "oldest").click();
      await expect(
        orderControl(page, "newest"),
        `the order control ${at} does not turn the thread to Newest first`
      ).toBeVisible();
      expect(
        (await recordParts(page)).slice(0, 3),
        `Newest first ${at}, the box does not stand between the root and the newest reply`
      ).toEqual([`entry:${record.root.id}`, "box:foot", newest]);
      await orderControl(page, "newest").click();
      await expect(orderControl(page, "oldest")).toBeVisible();

      // Unfolded, every entry stands under the entry it answers (R9), and the control offers to
      // fold them again.
      await foldControl(page).click();
      await expect(
        openedRecord(page).getByRole("button", { exact: true, name: SHOW_FEWER }),
        `the unfolded record ${at} offers no fold again`
      ).toBeVisible();
      await expectEntriesDrawn(page, record, `the first message thread ${at}`);
      expect(
        (await drawnEntries(page)).filter((entry) => entry.edit),
        `a message ${at} carries Edit`
      ).toEqual([]);

      // The read mark, read before the reader writes in the thread, since a write of the
      // reader's own moves the server's mark too: the PUT once the newest entry has stood on
      // screen, and no mark on the row after a reload. The record opens folded again.
      if (marked !== null) {
        await marked;
        await loadThreads(page, key);
        await expectRowsDrawn(page, `All ${at}`);
        await expect(
          threadRow(page, first).locator(SELECTORS.mark),
          "the first message thread keeps its mark after its read mark was written"
        ).toHaveCount(0);
        await openRow(page, key, first);
        await foldControl(page).click();
      }

      // A reply control opens a box under its entry, one at a time and in the place of the box
      // next to the newest reply, and its reply is drawn under that entry.
      await recordEntry(page, first).getByRole("button", { exact: true, name: REPLY }).click();
      await expect(recordBox(page, first)).toHaveCount(1);
      await expect(
        openedRecord(page).getByRole("textbox"),
        `the record ${at} draws other than one box with a reply control's open`
      ).toHaveCount(1);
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
      await foldControl(page).click();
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

      // The reader's own comment carries Edit, and no other entry does.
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

      // The read mark: a PUT only for a thread opened, and one for the first message thread.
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
      "Owed on dispatch://INFRA-5706 (R16): its selection control is mounted in the opened record, under its gate THREADS, only once that part is on the base, so this reading is skipped until then.",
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

// =============================================================================================
// Row 7
// =============================================================================================

// SLOW(>=2s): the whole seed, then the open ask opened, answered in its card, and read until
// the server holds it settled.
test("an open ask opened in Threads is the ask card, with its thread and its one box", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    const ask = seed.asks.open;
    const record = (await recordsById(key)).get(ask)?.record;
    expect(record, "the open ask is in no page of All").toBeDefined();
    if (record === undefined) return;
    const reads = watchApiRequests(page);
    await loadThreads(page, key);
    await expectRowsDrawn(page, "All");
    await openRow(page, key, ask);
    // The record of a question is the one ask card and nothing else (dispatch://INFRA-6758,
    // the design's 9.1 and 17.7): its head, its ask body, and its own thread where the record
    // drew entries of its own before.
    const card = openedRecord(page).locator(`[data-ask-card="${ask}"]`);
    await expect(card, "the open ask is drawn by other than one ask card").toHaveCount(1);
    await expect(
      card.locator("[data-ask-card-head]"),
      "the card draws other than one head"
    ).toHaveCount(1);
    const body = card.locator("[data-ask-body]");
    await expect(body, "the open ask is drawn by no ask body").toHaveCount(1);
    await expect(
      openedRecord(page).locator(SELECTORS.entry),
      "the record draws an entry of its own beside the card's thread"
    ).toHaveCount(0);
    // Each reply of the thread stands once, in the card's thread.
    for (const entry of record.entries.slice(1)) {
      await expect(
        card.locator("[data-reply]").filter({ hasText: entry.body }),
        `the card's thread draws the reply ${entry.id} other than once`
      ).toHaveCount(1);
    }
    // ASK-19: the card draws its replies in time order, none under another; ASK-18: none of
    // them carries a Reply of its own, since the card's one box answers the ask.
    const replyTexts = await card.locator("[data-reply]").allTextContents();
    const places = record.entries
      .slice(1)
      .map((entry) => replyTexts.findIndex((text) => text.includes(entry.body)));
    expect(places, "the card's thread draws its replies out of time order").toEqual(
      [...places].sort((one, two) => one - two)
    );
    await expect(
      card.locator("[data-reply]").getByRole("button", { exact: true, name: REPLY }),
      "a reply of the card's thread carries a Reply of its own"
    ).toHaveCount(0);
    // LS-9: below a 1,304 px column the record stands across the whole column, with no list
    // beside it.
    const columns = await settledValue("the widths of the view and its record column", async () => {
      const [view, column] = await Promise.all([
        threadsView(page).boundingBox(),
        threadsMain(page).boundingBox(),
      ]);
      return { column: column?.width ?? 0, view: view?.width ?? 0 };
    });
    expect(columns.view, "the view at 1440 px is no column under 1,304 px").toBeLessThan(
      SPLIT_FROM
    );
    expect(
      Math.abs(columns.view - columns.column),
      "the record does not stand across the whole column"
    ).toBeLessThanOrEqual(1);
    await expect(
      threadsList(page),
      "the list stands beside the record below a 1,304 px column"
    ).toHaveCount(0);
    await expect(
      openedRecord(page).locator(`${SELECTORS.box}, [data-ask-answer]`),
      "the open ask draws other than one box"
    ).toHaveCount(1);
    await expect(card.locator("[data-ask-answer]"), "the card draws no answer box").toHaveCount(1);
    await expectLoadSettled(reads);
    expect(
      reads.requests.filter(
        (sent) =>
          sent.method === "GET" &&
          new URL(sent.path, "http://dispatch").pathname === `/api/v1/asks/${ask}`
      ),
      "S10 reads exactly the ask's newest page, with no unpaged or extra ask read"
    ).toEqual([
      {
        method: "GET",
        path: `/api/v1/asks/${ask}?replies_limit=200`,
        route: "/api/v1/asks/:id",
      },
    ]);

    // Answered in the card, the ask settles, and the card draws its reply box in the answer
    // controls' place: the record still draws no box of its own.
    await card.locator("[data-ask-answer]").fill("Yes, leave them out.");
    await card.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect
      .poll(async () => (await getAsk(ask)).ask.state, {
        message: "the answer did not settle the ask",
      })
      .not.toBe("open");
    await expect(
      card.getByRole("textbox", { exact: true, name: "Reply" }),
      "the settled ask's card draws no reply box"
    ).toHaveCount(1);
    await expect(
      openedRecord(page).locator(SELECTORS.box),
      "the settled ask's record draws a box of its own"
    ).toHaveCount(0);
  });
});

// =============================================================================================
// Row 8
// =============================================================================================

// SLOW(>=2s): the whole seed with two parties, then New thread opened twice from the bar, an agent
// chosen by its name, each send read back from the server, an agent's reply written through the
// API, and the Inbox opened.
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
    await expectRowsDrawn(page, "All");
    await expectLoadSettled(reads);

    for (const [party, delivery] of [
      [live, plainDelivery([live.capabilities])],
      [stopped, "aside"],
    ] as const) {
      const words = `A new thread to ${party.title}.`;
      // On pass one the list is open; on pass two the previous loop settled on the opened record.
      if (width < SIDE_BY_SIDE_FROM && (await backToList(page).count()) > 0) {
        await backToList(page).click();
      }
      reads.reset();
      // New thread is the bar's one main action (content SF-1, NEW-1).
      const newThread = threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD });
      await expect(newThread, "Threads draws no New thread in its bar").toBeVisible();
      await expect(newThread, "New thread is not the bar's main action").toHaveAttribute(
        "data-control",
        CONTROL.barAction
      );
      await newThread.click();
      const panel = newThreadPanel(page);
      await expect(panel, "New thread opens nothing").toBeVisible();

      // The chooser is AgentRecipientList's single choice (spec R4): its list stands open as New
      // thread opens, with the caret in its filter (content NEW-5), and offers every party the
      // `@` picker offers, each by the name of its session.
      await expect(
        chooserSearch(page),
        "New thread puts no caret in its chooser's filter"
      ).toBeFocused();
      for (const one of parties) {
        await expect(
          chooserOption(page, one.holder),
          `New thread's chooser does not offer ${one.holder} once`
        ).toHaveCount(1);
      }
      await chooserSearch(page).fill(live.holder);
      await expect
        .poll(
          async () => {
            const names = await chooserList(page)
              .getByRole("option")
              .evaluateAll((options) =>
                options.map((option) => option.getAttribute("aria-label") ?? option.textContent)
              );
            return (
              names.length > 0 &&
              names.every((name) => (name ?? "").toLowerCase().includes(live.holder.toLowerCase()))
            );
          },
          { message: "the chooser's filter keeps an agent whose name does not hold its words" }
        )
        .toBe(true);
      await chooserSearch(page).fill("");
      const send = panel.getByRole("button", { exact: true, name: SEND });
      await expect(send, "Send is offered with no agent chosen").toBeDisabled();

      // A press on an option, by its agent's name, chooses it: the list shuts, the trigger names
      // the agent, and the list opened again marks it chosen (content NEW-6, NEW-9).
      await chooserOption(page, party.holder).click();
      await expect(chooserList(page), "a press on an agent leaves the list open").toHaveCount(0);
      await expect(
        chooserTrigger(page),
        "the chooser does not name the agent chosen"
      ).toHaveAccessibleName(new RegExp(literal(party.holder)));
      await chooserTrigger(page).click();
      await expect(
        chooserOption(page, party.holder),
        "the chooser's list does not mark the agent chosen"
      ).toHaveAttribute("aria-selected", "true");
      await shutChooser(page);
      await expect(send, "Send is offered with no words").toBeDisabled();
      await panel.getByRole("textbox", { exact: true, name: NEW_THREAD_BOX }).fill(words);
      await expect(send, "Send is not offered once an agent and words are there").toBeEnabled();
      expect(
        reads.requests
          .filter((sent) => sent.method === "GET")
          .map((sent) => new URL(sent.path, "http://dispatch").pathname)
          .filter(
            (path) => path !== "/api/v1/agents" && path !== `/api/v1/issues/${key}/collaborators`
          ),
        "New thread's chooser reads what the @ picker does not"
      ).toEqual([]);

      // Send writes a root message with the target and the delivery, and opens its thread.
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
        atAddress(threadsPath(key, id))
      );
      await expect(openedRecord(page)).toHaveAttribute("data-thread-record", id);
      // The stored message, read back by its id, names the agent chosen and the delivery.
      const stored = await readMessage(id);
      expect(stored.message.target, "the stored message names another target").toBe(party.target);
      expect(
        stored.message.deliveries?.find((attempt) => attempt.attempt === 1)?.delivery,
        "the stored message carries another delivery"
      ).toBe(delivery);

      // The agent's reply comes back in the thread, with no reload.
      const reply = await createMessage(
        key,
        { body: "On my way.", in_reply_to: id },
        { actor: PLANNER, as: "agent" }
      );
      await expect(
        recordEntry(page, reply.id),
        "the agent's reply is not drawn in the thread"
      ).toBeVisible();

      // The thread is the first row of All and of Mine.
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
        // The Inbox lists the thread by its own rule.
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
      "Owed on dispatch://INFRA-4062: the outline draws a message thread a person wrote in until that part's read is on the base (R10), so this reading is skipped until then.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedWithParties, async (page, seed) => {
    const parties = await chooserParties(seed.key);
    const planner = parties.find((party) => party.target === "role:planner");
    if (planner === undefined) {
      throw new Error("the seed's live planner holds no role the chooser offers");
    }
    await loadThreads(page, seed.key);
    await expectRowsDrawn(page, "All");
    await threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }).click();
    const panel = newThreadPanel(page);
    await chooseAgent(page, planner.holder);
    await expect(
      chooserTrigger(page),
      "the chooser does not name the planner chosen"
    ).toHaveAccessibleName(`${CHOOSER} ${planner.holder}`);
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

// =============================================================================================
// Row 9
// =============================================================================================

// SLOW(>=2s): the whole seed with the live planner, then each box of Threads the writing list
// names typed into, and one comment and one post with a mention sent and read back.
test("@ in a box that writes a comment names an agent, and a box that writes a message offers no @", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedWithParties, async (page, seed) => {
    const key = seed.key;
    await loadThreads(page, key);
    await expectRowsDrawn(page, "All");

    // The comment box of the reader's remark: `@` lists the parties, and the agent chosen is
    // stored in the comment's mentions.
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
    // A record's box sends with its Reply (content BOX-7).
    await commentBox.getByRole("button", { exact: true, name: REPLY }).click();
    const id = await createdId(await answered);
    const stored = (await getComment(seed.comments.remark)).replies?.find((one) => one.id === id);
    expect(
      (stored?.mentions ?? []).map((mention) => mention.target),
      "the comment sent from Threads stores no mention of the agent chosen"
    ).toContain("role:planner");

    // The message box of the first message thread offers no `@`.
    await page.goBack();
    await openRow(page, key, seed.messages.first);
    await recordBox(page, "foot").getByRole("textbox", { exact: true, name: REPLY_BOX }).fill("@");
    await nextFrames(page);
    await expect(refPicker(page), "@ in a message box of Threads opens the picker").toHaveCount(0);

    // New thread's box offers no `@`.
    await loadThreads(page, key);
    await threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }).click();
    await newThreadPanel(page)
      .getByRole("textbox", { exact: true, name: NEW_THREAD_BOX })
      .fill("@");
    await expect(refPicker(page), "@ in New thread's box opens the picker").toHaveCount(0);

    // New thread's post mode is a comment box with `@` (content BOX-6, NEW-3): `@` in its box
    // lists the parties, and the agent chosen is stored in the post's mentions.
    await postMode(page);
    const post = newThreadPanel(page).getByRole("textbox", { exact: true, name: POST_BOX });
    await post.fill("@");
    await expect(refPicker(page), "@ in New thread's post box opens no picker").toBeVisible();
    await refPicker(page)
      .getByRole("option", { name: /^planner\b/ })
      .first()
      .click();
    await post.press("End");
    await post.pressSequentially(" can you start the copies?");
    const posted = answerTo(page, "POST", `/api/v1/issues/${key}/comments`);
    await newThreadPanel(page).getByRole("button", { exact: true, name: SEND }).click();
    const postId = await createdId(await posted);
    expect(
      ((await getComment(postId)).comment.mentions ?? []).map((mention) => mention.target),
      "the post sent from New thread stores no mention of the agent chosen"
    ).toContain("role:planner");

    // Each box the writing list names under Threads: a covered one writes a comment and carries
    // the picker behind every trigger, and one that writes a message carries none (R11).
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
        // The edit box opens only from Edit on the reader's own comment, as a reader opens it.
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

// =============================================================================================
// Row 10
// =============================================================================================

/** One address of R12 and what it opens: its record, under which choice. */
interface Address {
  readonly path: string;
  readonly record: string;
  readonly under: Choice;
  /** The message the address names, which holds the focus. */
  readonly focus?: string;
}

// SLOW(>=2s): the whole seed with the second issue, then eleven loads of R12's addresses, five
// loads of addresses that name the choice and a reload, six rows followed by their links, and the
// record closed by Back and by Escape.
test("/threads, /threads/<id> and the address of a message only Threads draws open Threads, and Back and Escape return to the list", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  await phase(browser, seedWithSecond, async (page, seed) => {
    const key = seed.key;
    const reads = watchApiRequests(page);
    const [allFirst, agentsFirst] = await Promise.all([allPages(key), agentsPages(key)]);
    const heldRows = {
      agents: new Set(pageIds(agentsFirst.slice(0, 1)).flat()),
      all: new Set(pageIds(allFirst.slice(0, 1)).flat()),
    };

    // `/threads`: Waiting on me is on because this fixture has personal unread threads (CH-2),
    // read as the switch's marked part (CH-9), with no record open.
    await gotoIssue(page, threadsPath(key));
    await expectThreadsDrawn(page, "/threads");
    await expectChoiceOn(page, "waiting", "/threads");
    await expect(openedRecord(page), "/threads opens a record").toHaveCount(0);

    // The address names the choice (CH-5): `/threads?choice=<choice>` opens with it on, a press
    // on a part writes it into the address, and a reload keeps it.
    for (const choice of CHOICE_ORDER) {
      const path = threadsPath(key, undefined, choice);
      await gotoIssue(page, path);
      await expectThreadsDrawn(page, path);
      await expectChoiceOn(page, choice, path);
    }
    await gotoIssue(page, threadsPath(key));
    await pickChoice(page, "mine");
    await expect(page, "a press on Mine does not write it into the address").toHaveURL(
      endsWith(threadsPath(key, undefined, "mine"))
    );
    await page.reload();
    await expectThreadsDrawn(page, "a reload of the address that names Mine");
    await expectChoiceOn(page, "mine", "a reload of the address that names Mine");

    // `/threads/<id>` of each kind of id, and `/messages/<id>` of the two kinds no view draws.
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
      // A record's address that names a choice opens the record under that choice (CH-2).
      {
        path: threadsPath(key, seed.comments.remark, "mine"),
        record: seed.comments.remark,
        under: "mine",
      },
    ];
    for (const address of addresses) {
      await gotoIssue(page, address.path);
      await expectThreadsDrawn(page, address.path);
      await expect(openedRecord(page), `${address.path} opens another record`).toHaveAttribute(
        "data-thread-record",
        address.record
      );
      if (address.focus !== undefined) {
        await expect
          .poll(() => focusInside(recordEntry(page, address.focus ?? "")), {
            message: `${address.path} does not focus its message`,
          })
          .toBe(true);
      }
      // Where Threads shows one column, the list the record was opened under stands behind
      // "Back to the list", with the record's row marked (ROW-13).
      await showList(page);
      await expectChoiceOn(page, address.under, `the list of ${address.path}`);
      if (
        address.under !== "mine" &&
        address.under !== "waiting" &&
        heldRows[address.under].has(address.record)
      ) {
        await expect(
          threadRow(page, address.record),
          `${address.path} draws no row of its record`
        ).toHaveCount(1);
        await expect(
          threadRow(page, address.record),
          `${address.path} does not mark its record's row`
        ).toHaveAttribute("aria-current", "true");
      }
    }

    // The same records by their rows' links.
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

    // `/messages/<id>` of a thread the outline draws opens there, as `main` opens it; the message
    // of the thread the Legion daemon began opens Details at the history, marked and on screen
    // (root R20, dispatch://INFRA-3948 R4).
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
    // The history is the sidebar's History group now (the design's 11.2), so the address opens
    // no drawer over the page: it draws the whole history there, with its turn marked.
    await expect(marginShell(page), `${daemonPath} opened a drawer over the page`).toBeHidden();
    await expect(historyPanel(page), `${daemonPath} drew no history`).toBeVisible();
    const turn = historyItem(page, seed.messages.daemon);
    await expect(turn, `${daemonPath} does not mark its turn in the history`).toHaveAttribute(
      "aria-current",
      "true"
    );
    await expect(turn, `${daemonPath} leaves its turn off screen`).toBeInViewport();

    // An id of another issue's thread, and an id that is no UUID, name no record of this issue;
    // the second is refused before any read.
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
    await expectLoadSettled(reads);
    expect(
      reads.requests.filter((sent) => sent.path.includes("/not-a-thread")),
      "an id that is no UUID is looked up"
    ).toEqual([]);

    // Back returns to the list, and so does Escape with no caret in a box; with a caret, Escape
    // leaves the record and the words.
    const target = [...heldRows.all][0] ?? "";
    await loadThreads(page, key);
    await expectRowsDrawn(page, "All");
    await openRow(page, key, target);
    await page.goBack();
    await expect(page, "Back does not return to the list").toHaveURL(
      endsWith(threadsPath(key, undefined, "all"))
    );
    await expect(openedRecord(page)).toHaveCount(0);
    await expectChoiceOn(page, "all", "Back to the list");
    await openRow(page, key, target);
    await focusThePage(page);
    await page.keyboard.press("Escape");
    await expect(page, "Escape does not return to the list").toHaveURL(
      endsWith(threadsPath(key, undefined, "all"))
    );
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
    description:
      "Owed on dispatch://INFRA-4062: a message's context row in Conversation, a message under which a node it produced stands, comes with that part's read, so this reading is skipped until it is on the base.",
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

test.skip("/threads, /threads/<id> and the address of a message only Threads draws open Threads, and Back and Escape return to the list: a comment on text opens by INFRA-5706's rule @owed", {
  annotation: {
    description:
      "Owed on dispatch://INFRA-5706 (R12): a comment on text opens in the view that draws its node, with its margin thread open, only once that part is on the base, so this reading is skipped until then.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedThreads, async (page, seed) => {
    const path = buildIssuePath({ id: seed.comments.text, key: seed.key, kind: "comment" });
    await gotoIssue(page, path);
    await expect(
      threadsView(page),
      `${path} opens Threads where a view draws its node`
    ).toHaveCount(0);
    await expect(
      issuePage(page).locator("[data-text-margin]").getByText("Is a tie broken by the id?"),
      `${path} opens no margin thread of the comment`
    ).toBeVisible();
  });
});

// =============================================================================================
// Row 11
// =============================================================================================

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
    // The sidebar's History group holds "the three newest events, then 'Show the history',
    // which opens the whole list in place" (the design's Part 2, 11.2), and a thread is of the
    // whole list: the press draws it.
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

// =============================================================================================
// Row 12
// =============================================================================================

/** Where the page keeps what `watchListRows` records, until `seenListRows` reads it. */
const ROWS_SEEN = "threadsRowsSeen";

/** What the page keeps under `ROWS_SEEN`: the observer, and the list's row ids at each change. */
interface RowsSeen {
  readonly observer: MutationObserver;
  readonly seen: string[][];
}

/** Starts recording the ids of the rows the list draws at every change of the page, so a row
 *  that goes and is drawn again between two of a row's readings is still seen gone (R14). */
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
      // The window holds the recording under a name of the row's own, which no type declares.
      const held = window as unknown as Record<string, RowsSeen>;
      held[key] = { observer, seen };
    },
    { key: ROWS_SEEN, list: SELECTORS.list, row: SELECTORS.row }
  );
}

/** Stops the recording `watchListRows` started, and answers each list of row ids it recorded. */
async function seenListRows(page: Page): Promise<string[][]> {
  return page.evaluate((key) => {
    // The same name `watchListRows` wrote the recording under.
    const held = window as unknown as Record<string, RowsSeen | undefined>;
    held[key]?.observer.disconnect();
    return held[key]?.seen ?? [];
  }, ROWS_SEEN);
}

// SLOW(>=2s): the whole seed, then All's second page drawn beside a record of it in a 1,304 px
// column, an agent's reply written through the API and the reader's own reply sent, each waited on
// in the list and in the record.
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
    // The split (content LS-4), so the list stands beside the open record while the write lands.
    await page.setViewportSize(viewportAt(SPLIT_WIDTH));
    await loadThreads(page, key);
    await expectRowsDrawn(page, "All");
    await turnPage(page, NEXT_PAGE, "All");
    const paged = (await drawnRows(page)).map((row) => row.id);
    expect(paged, "All's second page is not the server's").toEqual(
      pageIds(expected.slice(1, 2))[0]
    );
    await openRow(page, key, target.id);
    await expect(threadsList(page), "the list does not stand beside the record").toBeVisible();
    // The page shown stays as it was drawn at every moment from the write on (content PG-5, the
    // state table): a page, not a list that grows, each row in its place.
    let replyId = "";
    let seen: string[][] = [];
    await watchListRows(page);
    try {
      // Another's write: an agent's reply, through the API, drawn in the open record with no
      // reload (R14).
      const reply = await createComment(
        key,
        { body: "A reply while the list is open.", reply_to: target.id },
        { actor: REVIEWER, as: "agent" }
      );
      replyId = reply.id;
      await expect(recordEntry(page, replyId), "the open record draws no new reply").toBeVisible();
    } finally {
      // seenListRows disconnects the mutation observer and returns snapshots already recorded.
      seen = await seenListRows(page);
    }
    for (const drawn of seen) {
      expect(drawn, "the second page changed while the agent's reply landed").toEqual(paged);
    }
    const known = (await recordsById(key)).get(target.id);
    const mark =
      known === undefined
        ? null
        : expectedRow(known.record, known.thread, await markReads(key), key, seed.project).mark;
    expect(mark, "the server's records count no new write in the record").not.toBeNull();
    await expect(
      threadRow(page, target.id).locator(SELECTORS.mark),
      "the row in its place draws no mark of its new write"
    ).toHaveText(mark ?? "");

    // The first page, live, holds the record first, and the rows of that page after it.
    await turnPage(page, PREVIOUS_PAGE, "All");
    await expect
      .poll(async () => (await drawnRows(page)).map((row) => row.id), {
        message: "the record of an agent's new reply does not move to the first page's top",
      })
      .toEqual([target.id, ...(pageIds(expected.slice(0, 1))[0] ?? []).slice(0, 19)]);

    // The reader's own write, from the open record: its row stays first with no mark.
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
    expect(
      (await drawnRows(page)).length,
      "the first page draws other than one page of rows after the reader's write"
    ).toBe(expected[0]?.rows.length ?? 0);
  });
});

// =============================================================================================
// Row 13
// =============================================================================================

/** One read of the cold load, by what the six reads of R15 are. */
const SIX_READS = {
  asks: (url: URL, key: string) =>
    url.pathname === `/api/v1/issues/${key}/asks` &&
    url.searchParams.get("order") === "activity" &&
    url.searchParams.get("thread") === "1" &&
    url.searchParams.get("limit") === "20" &&
    !url.searchParams.has("before") &&
    !url.searchParams.has("author"),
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

/** A request as one string of its method, path and sorted query, so two loads compare. */
function readKey(sent: ApiRequest): string {
  const url = new URL(sent.path, "http://dispatch");
  const query = [...url.searchParams]
    .sort(([one], [two]) => one.localeCompare(two))
    .map(([name, value]) => `${name}=${value}`)
    .join("&");
  return `${sent.method} ${url.pathname}${query === "" ? "" : `?${query}`}`;
}

// SLOW(>=2s): the whole seed, then a cold load of /plan and one of /threads, each read until it
// settles, and two rows opened, each read until its read mark is answered.
test("opening Threads sends six reads and none for each row", async ({ browser }) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;

    // This budget covers Waiting rows held by All's initial route pages. The shared seed's old
    // post stands past them; a fresh reply brings it into those pages without marking it read.
    await createComment(
      key,
      { body: "The oldest post has a new reply.", reply_to: seed.comments.post },
      { actor: PLANNER, as: "agent" }
    );
    const [held, waiting] = await Promise.all([
      allFirstPages(key),
      waitingPages(key, seed.project),
    ]);
    const waitingThreads = waiting.rows.map((row) => row.thread_id);
    expect(waitingThreads, "the six-read fixture lost a required Waiting thread").toEqual(
      expect.arrayContaining([seed.messages.first, seed.comments.remark, seed.comments.post])
    );
    expect(
      waitingThreads.filter((thread) => !held.has(thread)),
      "the six-read fixture leaves a personal Waiting thread outside All's initial route pages"
    ).toEqual([]);

    // The same issue's Plan view, cold, in a tab of its own: what the page sends beside Threads.
    const plan = await page.context().newPage();
    const planReads = watchApiRequests(plan);
    await gotoIssue(plan, presetPath(key, "plan"));
    await expectLoadSettled(planReads);
    const planKeys = new Set(
      planReads.requests.filter((sent) => sent.method === "GET").map(readKey)
    );
    await plan.close();

    // `/threads`, cold, in a tab of its own.
    const cold = await page.context().newPage();
    const reads = watchApiRequests(cold);
    await cold.goto(threadsPath(key));
    await expectRowsDrawn(cold, "a cold load of /threads");
    await expectLoadSettled(reads);
    await expectChoiceOn(cold, "waiting", "the settled cold default on this nonempty fixture");
    const gets = reads.requests.filter((sent) => sent.method === "GET");
    for (const [name, matches] of Object.entries(SIX_READS)) {
      expect(
        gets.filter((sent) => matches(new URL(sent.path, "http://dispatch"), key)).length,
        `a cold load of /threads sends other than one ${name} read`
      ).toBe(1);
    }
    // Each read the Plan view does not send, named by the read of R15 it is, else by its path.
    const named = (sent: ApiRequest) => {
      const url = new URL(sent.path, "http://dispatch");
      const read = Object.entries(SIX_READS).find(([, matches]) => matches(url, key));
      return read?.[0] ?? `${url.pathname}${url.search}`;
    };
    const extra = gets.filter((sent) => !planKeys.has(readKey(sent))).map(named);
    expect(
      [...new Set(extra)].sort(),
      "a cold load of /threads sends other reads than All's three pages and the events read"
    ).toEqual(["asks", "comments", "events", "messages"]);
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
        new Set((await allPages(key))[0]?.rows.map((record) => record.threadId))
      ),
      "a cold load of /threads reads a row's thread"
    ).toEqual([]);
    expect(
      reads.total(),
      `a cold load of /threads sent more than ${COLD_LOAD_AT_MOST} requests under /api/: ${JSON.stringify(reads.byRoute())}`
    ).toBeLessThanOrEqual(COLD_LOAD_AT_MOST);

    // The first row opened sends the read mark's read and its PUT, and the second its PUT alone.
    // Each window opens once the page has gone quiet, so the reads a mark that landed sets off -
    // its own refresh of the unread threads and its event's - fall before the next press. Both
    // rows are threads the reader wrote in, whose head draws Dismiss or "Move to Inbox" (content
    // REC-2): the first open may send the issue's two Inbox-state reads where no read the page
    // holds answers, each at most once for the issue, and needs none where one does; no later
    // open sends them (dispatch://INFRA-6935/comment/86d41ab4-8e3e-4c89-87ac-ce6fa4e84170).
    const inboxState = [
      `GET /api/v1/me/replies?issue=${key}&state=inbox`,
      `GET /api/v1/me/replies?issue=${key}&state=dismissed`,
    ];
    // Open only the row: a pointer over the replacement composer can reach its agent chooser.
    for (const [at, thread] of [seed.messages.first, seed.comments.remark].entries()) {
      await cold.mouse.move(0, 0);
      await expectLoadSettled(reads);
      reads.reset();
      const marked = answerTo(cold, "PUT", `/api/v1/me/threads/${thread}/read`);
      await threadRow(cold, thread).getByRole("link").focus();
      await cold.keyboard.press("Enter");
      await marked;
      const window = [...reads.requests];
      expect(
        window.filter((sent) => sent.method === "PUT").map((sent) => sent.path),
        `opening row ${at + 1} sends other than its one read mark`
      ).toEqual([`/api/v1/me/threads/${thread}/read`]);
      const gets = window.filter((sent) => sent.method === "GET").map(readKey);
      const states = gets.filter((read) => inboxState.includes(read));
      expect(
        states,
        `opening row ${at + 1} sends the issue's Inbox-state reads other than at most once at the first open`
      ).toEqual(at === 0 ? [...new Set(states)] : []);
      expect(
        gets.filter((read) => !inboxState.includes(read)),
        `opening row ${at + 1} sends other reads than the read mark's`
      ).toEqual(at === 0 ? [`GET /api/v1/me/replies?issue=${key}&limit=200`] : []);
      await cold.goBack();
      await expect(openedRecord(cold)).toHaveCount(0);
    }
    await cold.close();
  });
});

// =============================================================================================
// Row 14
// =============================================================================================

// SLOW(>=2s): the whole seed and one more issue opened on today's page, then two loads of
// /threads addresses, each on a page of its own read until it settles and the search bar opened
// over it, and one of today's Dashboard, every item drawn.
test("with the setting off, today's page draws for /threads what main draws", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const seed = await seedThreads();
  // The one item the reader opens before the /threads loads: another issue, on today's page. The
  // context is new, so Recents holds that issue alone, and the seeded issue is opened at no
  // address of today's page before the Dashboard below: a recent item naming it is one a
  // /threads load added. Recents is the context's `localStorage`, so it carries from page to
  // page. Each load is a page of its own, watched from before its navigation, so a read that
  // another document left out when it was replaced is no read of this load's.
  const earlier = await createIssue({ project: seed.project, title: "An issue opened before" });
  const context = await asUser(browser, READER);
  try {
    const first = await context.newPage();
    await first.setViewportSize(viewportAt(DESKTOP_WIDTH));
    const firstTraffic = watchApiRequests(first);
    await first.goto(`/issues/${earlier.key}`);
    await expect(
      first.getByTestId("margin-sheet"),
      "the earlier issue's page draws no review column"
    ).toBeVisible();
    await expectLoadSettled(firstTraffic);
    await first.close();
    for (const path of [threadsPath(seed.key), threadsPath(seed.key, seed.messages.first)]) {
      const page = await context.newPage();
      await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
      const traffic = watchApiRequests(page);
      const margin = page.getByTestId("margin-sheet");
      const bar = page.getByRole("dialog", { name: "Search" });
      // A recent item's row reads its issue's key, and then the title once the issue is read.
      const recent = bar.getByRole("group", { name: "Recent" });
      await page.goto(path);
      await expect(
        page.getByRole("heading", { level: 1 }),
        `today's page draws for ${path} other than main's page not found`
      ).toHaveText("Page not found");
      await expect(page.locator("[data-issue-page]"), `${path} draws the new page`).toHaveCount(0);
      // The shell around it is main's too. Once the load has settled - the margin's code fetched
      // and every read the page sends answered - no margin column stands at 1440 px, and the
      // search bar opened over the page lists the earlier issue among the reader's recent items
      // but not this one, and acts on no issue.
      await expectLoadSettled(traffic);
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

    // Today's Dashboard links each thread item to the thread's own address.
    const page = await context.newPage();
    await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
    await page.goto(`/issues/${seed.key}/dashboard`);
    const panel = page.locator("#issue-dashboard-panel");
    await expect(panel, "today's page draws no Dashboard panel").toBeVisible();
    const waiting = panel.getByRole("region", { exact: true, name: "Waiting on you" });
    await expect(waiting).toBeVisible();
    const next = waiting.getByRole("button", { name: /^Show the next five/ });
    // Today's Dashboard renders Waiting on you only after its single replies read has settled.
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

// =============================================================================================
// Row 15
// =============================================================================================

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
      const reads = watchApiRequests(cold);
      await loadThreads(cold, key, load.id);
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
      await expectLoadSettled(reads);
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

// =============================================================================================
// Row 16
// =============================================================================================

// SLOW(>=2s): the whole seed with the parties, then at each width every choice drawn, a record
// opened and New thread opened, each read for the view's words.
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

// =============================================================================================
// Row 17
// =============================================================================================

// SLOW(>=2s): the whole seed, then two replies sent in Threads and read in Conversation, and one
// sent in Conversation and read in Threads, each read back from the server.
test("a thread is one record: a reply sent in Threads is drawn in Conversation, and one sent in Conversation is drawn in Threads", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedThreads, async (page, seed) => {
    const key = seed.key;
    await loadThreads(page, key);
    await expectRowsDrawn(page, "All");

    // In Threads: a reply to the reader's remark from its foot, and one in the open ask's
    // thread from the card's Ask back.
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
    // A question's record is the ask card, whose Ask back writes the reply on the ask itself
    // (`inbox/useAskAnswerForm.ts`), where the record's own reply control wrote it under the
    // entry it answered (dispatch://INFRA-6758, the design's 9.1).
    const card = openedRecord(page).locator(`[data-ask-card="${seed.asks.open}"]`);
    await card.locator("[data-ask-answer]").fill("A reply from Threads in the open ask.");
    const sentInAsk = answerTo(page, "POST", `/api/v1/issues/${key}/comments`);
    await card.getByRole("button", { exact: true, name: "Ask back" }).click();
    const sentReply = await sentInAsk;
    expect(sentReply.status(), `Ask back answered ${sentReply.status()}`).toBe(201);
    const inAsk = await createdId(sentReply);
    const askReply = (await getComment(inAsk)).comment;
    expect(askReply.ask_id, "the reply in the open ask is stored on another ask").toBe(
      seed.asks.open
    );

    // In Conversation, each under its entry. The outline folds a thread's replies into its
    // parent's row, so every branch is opened before a reply's row is read.
    await gotoIssue(page, presetPath(key, "conversation"));
    await expectIssuePageDrawn(page);
    await unfoldEveryBranch(page);
    for (const [reply, parent] of [
      [toRemark.id, seed.comments.remark],
      [inAsk, seed.asks.open],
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

    // A reply sent in Conversation, drawn in the record in Threads.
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
