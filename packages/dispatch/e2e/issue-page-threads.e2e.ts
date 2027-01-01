/** @stack real
 *  What each thread of an issue lists under is the server's decision: which threads a person wrote
 *  in or no person wrote in (`person=`), each thread's last activity and its page position
 *  (`order=activity`, `before`, `remaining`), which threads the reader wrote in and has not read
 *  (`me/replies` and its read marks), the reader's last read of the issue and the event log past
 *  it, and the records each write the rows send is stored as, which a recording would freeze. */

import type { Locator, Page, Response, Route } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { CONTROL_LABELS, PRESET_NAMES } from "../web/src/features/issue-page/page-words";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { DWELL_MS } from "../web/src/features/shell/useDwell";
import {
  changeIssueStatus,
  createComment,
  deleteComment,
  editArtifact,
  editComment,
  getComment,
  getIssue,
} from "./api";
import { literal } from "./dashboard-support";
import { documentEditor } from "./editor";
import { nextFrames, scrollOffsets } from "./frames";
import { holdRequests, untilRoutesSeeRequests } from "./held-press";
import {
  closeDetails,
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
  viewportAt,
} from "./issue-page";
import {
  expectIssuePageDrawn,
  expectOpeningLanded,
  focusRow,
  focusThePage,
  nodeRow,
  rowAct,
  tree,
} from "./issue-page-g";
import { childrenSection, expectActivePreset, focusedNodeId, focusInside } from "./issue-page-i";
import { composer, composerTarget, outlineEnd } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import {
  allPages,
  allThreads,
  backToList,
  choiceButton,
  drawEveryPage,
  drawnEntries,
  expectedRow,
  expectRowsDrawn,
  expectThreadsDrawn,
  GONE_NODE,
  loadThreads,
  MAIN_LINE,
  markReads,
  NEW_REPLIES,
  OPEN_IN_CONVERSATION,
  openedRecord,
  openRow,
  PLANNER,
  pressThreads,
  READER,
  REPLY,
  REPLY_BOX,
  readAs,
  recordBox,
  recordEntry,
  SELECTORS,
  SEND,
  type ServerThread,
  seedParties,
  seedThreads,
  THREADS,
  type ThreadRecord,
  type ThreadsSeed,
  threadRow,
  threadsCount,
  threadsList,
  threadsMain,
  threadsMenuItem,
  threadsPath,
  threadsToggle,
  threadsView,
  waitingPages,
} from "./issue-page-threads";
import { settledState } from "./settled";
import { expect, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

const DESKTOP_WIDTH = 1440;
const PHONE_WIDTH = 390;
const TOOLBAR_FROM = 1280;
const SIDE_BY_SIDE_FROM = 1024;

const SCROLL_WIDTHS = [320, 390, 1024, 1440, 1920] as const;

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
  const file = page.getByTestId("issue-files").locator(`a[href="${path}"]`);
  const state = await settledState("the Spec link in Details", [
    ["open", file],
    ["closed", detailsButton(page).and(page.locator('[aria-expanded="false"]'))],
  ]);
  if (state === "closed") await detailsButton(page).click();
  await file.click();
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

function visibleSpecCards(page: Page): Promise<string[]> {
  return marginShell(page)
    .locator("[data-margin-item]:visible")
    .evaluateAll((cards) =>
      cards.map((card) => card.getAttribute("data-margin-item") ?? "").sort()
    );
}

test.describe("Spec refused reply recovery", () => {});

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
