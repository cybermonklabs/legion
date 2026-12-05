/** @stack real
 *  The count of what waits on the reader in the new issue page's header, pressed through
 *  Dashboard's list, with the reader's setting on: what the server decides for this row is what it
 *  reads - which open ask waits on the reader and whose turn it is, which decision waits for the
 *  reader's review, which approval request waits on the reader and which of the reader's
 *  approvals a later version made stale, and which threads hold a reply the reader has not read -
 *  and the header's count and Dashboard's list are both drawn from those reads. */

/*
 * Piece N3 of part N (dispatch://INFRA-3940, dispatch://INFRA-6230): the row of the count's
 * presses, moved here out of part N's `issue-page-n.e2e.ts` so it lands on `main` alone. The row
 * starts from `/issues/<key>/conversation`, and also from the spec opened in place of the outline
 * at its own address, `/issues/<key>/artifacts/<slug>` (piece 7's R5).
 */

import {
  FOOT_HEIGHT_PROPERTY,
  IDENTITY_HEIGHT_PROPERTY,
} from "../web/src/features/issue-page/identity-block";
import { PRESET_NAMES, type Preset } from "../web/src/features/issue-page/page-words";
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  editArtifact,
  getIssue,
  getIssueDecisions,
  listMyReplies,
  requestApproval,
  reviewArtifact,
} from "./api";
import { mainHolds } from "./dashboard-seed";
import { countOf, drawnItems, itemsOf, nextFive, waitingOf } from "./dashboard-support";
import { asPlanner, PROJECT, pause } from "./issue-layout-seed-support";
import { gotoIssue, issuePage, phase, presetChooser, presetToolbar } from "./issue-page";
import { DESKTOP, PHONE } from "./issue-page-g";
import { openedArtifact, specAddress } from "./issue-page-n-documents";
import { waitingCount } from "./issue-page-p";
import { settledState } from "./settled";
import { expect, type Page, test } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";

/** The reader the seed's items wait on, and the person who approved the Verification document. */
const COUNT_READER = "alice";

/** What a walk of the count's presses reads: an issue, and how many items of Dashboard's list
 *  wait on the reader there. */
interface WaitingWalkSeed {
  /** How many items wait on the reader, which the header's count and Dashboard's list agree on. */
  readonly items: number;
  readonly key: string;
}

/** Whether one entry of a decisions read of a `main` where decisions are nodes waits for the
 *  reader's review. */
function nodeEntryWaits(entry: unknown): boolean {
  return (
    typeof entry === "object" &&
    entry !== null &&
    "waiting_review" in entry &&
    entry.waiting_review === true
  );
}

/** Waits until the issue's decisions read holds one that waits for the reader's review, as the
 *  document service indexes a decision's links a moment after the write answers. */
async function awaitWaitingDecision(key: string, decisionsAreNodes: boolean): Promise<void> {
  const deadline = Date.now() + 20_000;
  for (;;) {
    const read = await getIssueDecisions(key);
    const waits = decisionsAreNodes
      ? "entries" in read && Array.isArray(read.entries) && read.entries.some(nodeEntryWaits)
      : (read.decisions ?? []).some(
          (decision) => decision.waiting_review && (decision.links ?? []).length > 0
        );
    if (waits) return;
    if (Date.now() > deadline) {
      throw new Error(`${key}'s decisions never read one waiting: ${JSON.stringify(read)}`);
    }
    await pause(100);
  }
}

/** Waits until the issue read gives the document `artifactId` the approval `state`, by `by` where
 *  one is named. */
async function awaitApprovalState(
  key: string,
  artifactId: string,
  state: string,
  by?: string
): Promise<void> {
  const deadline = Date.now() + 20_000;
  for (;;) {
    const approval = ((await getIssue(key)).artifacts ?? []).find(
      (artifact) => artifact.id === artifactId
    )?.approval;
    if (approval?.state === state && (by === undefined || approval.by?.id === by)) return;
    if (Date.now() > deadline) {
      throw new Error(`${key}'s document ${artifactId} reads ${JSON.stringify(approval)}`);
    }
    await pause(100);
  }
}

/** Waits until the reader's unread replies list each of `threads`. */
async function awaitUnreadThreads(key: string, threads: readonly string[]): Promise<void> {
  const deadline = Date.now() + 20_000;
  for (;;) {
    const rows = (await listMyReplies({ issue: key, state: "unread" })).rows ?? [];
    if (threads.every((thread) => rows.some((row) => row.thread_id === thread))) return;
    if (Date.now() > deadline) {
      throw new Error(
        `${key}'s unread threads read ${JSON.stringify(rows.map((row) => row.thread_id))}`
      );
    }
    await pause(100);
  }
}

/**
 * The row of the count's presses seeds six items that wait on the reader, no more: an open
 * question, a decision to review, an approval request on the spec, the reader's approval of the
 * Verification document that a later version made stale, and two threads with a reply the reader
 * has not read, one of comments and one of messages. Dashboard's own seed (`seedDashboard`) draws
 * nine, and the count of that seed is not filtered or mocked to six: this one writes the six.
 */
async function seedWaitingWalk(): Promise<WaitingWalkSeed> {
  const holds = await mainHolds();
  await createProject({ key: PROJECT, name: "The count's presses" });
  const issue = await createIssue({
    project: PROJECT,
    spec: ":::requirement{#r1}\nThe header counts a decision that waits.\n:::\n",
    title: "The count walks Dashboard's list",
  });
  const key = issue.key;
  const specArtifactId = issue.primary_artifact_id ?? "";

  await createAsk(key, { question: "Which order does the list take?" }, asPlanner);

  const shaped = `dispatch://${key}/spec#b-r1`;
  if (holds.decisionsAreNodes) {
    await editArtifact(
      specArtifactId,
      {
        ops: [
          {
            after: "end",
            markdown: `## Decisions\n\n:::decision{#d-walk shaped="${shaped}"}\n### Count what waits by its items\n\nChosen so the count and the list agree.\n:::`,
            op: "insert",
          },
        ],
      },
      asPlanner
    );
  } else {
    await createIssueArtifact(
      key,
      {
        content: `## Count what waits by its items\n\nChosen so the count and the list agree. Shapes ${shaped}.\n`,
        name: "decisions.md",
      },
      asPlanner
    );
  }
  await awaitWaitingDecision(key, holds.decisionsAreNodes);

  await requestApproval(specArtifactId, {}, asPlanner);
  await awaitApprovalState(key, specArtifactId, "awaiting");

  const verification = await createIssueArtifact(
    key,
    { content: "# Verification\n\nOne check.\n", name: "verification.md" },
    asPlanner
  );
  await reviewArtifact(verification.artifact.id, { state: "approved" }, { login: COUNT_READER });
  await editArtifact(
    verification.artifact.id,
    { ops: [{ find: "One check.", op: "replace", with: "Two checks." }] },
    asPlanner
  );
  await awaitApprovalState(key, verification.artifact.id, "stale", COUNT_READER);

  const comment = await createComment(key, { body: "Does the count drop as soon as I act?" });
  await createComment(
    key,
    { body: "It drops when the write lands, with no reload.", reply_to: comment.id },
    asPlanner
  );
  const message = await createMessage(
    key,
    { body: "The tiles read the results and the coverage." },
    asPlanner
  );
  await createMessage(key, { body: "And the children?", in_reply_to: message.id });
  await createMessage(
    key,
    { body: "The children from the issue read.", in_reply_to: message.id },
    asPlanner
  );
  await awaitUnreadThreads(key, [comment.id, message.id]);
  return { items: 6, key };
}

/** How many items Dashboard's list draws at a time, and how many more a press past the last item
 *  drawn draws (`WAITING_STEP` of `dashboard/WaitingList.tsx`). */
const WAITING_STEP = 5;

/** How many items the long list's seed writes: more than five steps of five, so a walk of it draws
 *  the next five five times, with the presses that land on the 6th, 11th, 16th, 21st and 26th. */
const LONG_WALK_ITEMS = 26;

/**
 * The long list the row walks press by press: an issue of `LONG_WALK_ITEMS` items that wait on the
 * reader, in the project `seedWaitingWalk` wrote, the first of each five a thread with a reply the
 * reader has not read and the rest questions. A thread item reads its own thread and draws nothing
 * of it until that read answers, so it is the item that grows after a press has placed it, and a
 * press past each fifth item draws the next five and lands on one. The list is newest first
 * (`useWaitingItems.ts`), a thread by its reply's time and a question by its own, so the items are
 * written last first.
 */
async function seedLongWaitingWalk(): Promise<WaitingWalkSeed> {
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: "The count walks a long list.",
    title: "The count walks a long list",
  });
  const key = issue.key;
  const threads: string[] = [];
  for (let item = LONG_WALK_ITEMS; item >= 1; item -= 1) {
    if ((item - 1) % WAITING_STEP === 0) {
      const root = await createComment(key, { body: `Does item ${item} stay whole on screen?` });
      await createComment(
        key,
        { body: `Item ${item} stays whole as its thread draws.`, reply_to: root.id },
        asPlanner
      );
      threads.push(root.id);
    } else {
      await createAsk(key, { question: `Which answer does item ${item} take?` }, asPlanner);
    }
  }
  await awaitUnreadThreads(key, threads);
  return { items: LONG_WALK_ITEMS, key };
}

/** Fails unless the view row's control `preset` is active, whichever shape the row draws at this
 *  width: the toolbar's pressed toggle from 1280 px up, or the one control below it. Unlike
 *  `issue-page-i.ts`'s `expectActivePreset`, this accepts a control that draws no count, as
 *  Dashboard's does: Dashboard draws no signal, so below 1280 px the one control is named by the
 *  view's word alone (`IssuePresets.tsx`). */
async function expectActiveControl(page: Page, preset: Preset): Promise<void> {
  const name = PRESET_NAMES[preset];
  // The toolbar is the row of toggles; the one control's own name can be a view's alone, as
  // Dashboard's is, so a button by that name does not tell the shapes apart.
  const shape = await settledState("the view row's shape", [
    ["toolbar", presetToolbar(page)],
    ["one control", presetChooser(page)],
  ]);
  if (shape === "toolbar") {
    await expect(
      presetToolbar(page).getByRole("button", { exact: true, name }),
      `${name} is not active in the view row`
    ).toHaveAttribute("aria-pressed", "true");
    return;
  }
  await expect(
    presetChooser(page),
    `${name} is not active in the one control`
  ).toHaveAccessibleName(new RegExp(`^${name}(?: \\d+\\b|$)`, "u"));
}

/** The element each kind of item is drawn whole by once its reads have answered, as
 *  `issue-page-dashboard.e2e.ts` finds them: a thread's first write, which the thread's own read
 *  brings, the ask body, the decision card, and the one approval control. */
const ITEM_PARTS: Readonly<Record<string, string>> = {
  approval: "[data-ask-body]",
  decision: "[data-decision-card]",
  question: "[data-ask-body]",
  stale: "[data-approval-artifact]",
  thread: "[data-thread-entry]",
};

/**
 * What keeps the item that holds the focus from standing whole on screen, or "" where it stands
 * whole: drawn whole (`ITEM_PARTS`), its top at or below the band that stays at the top and its
 * bottom at or above the window's foot less the box there, each height the one the page publishes
 * on the document element (`IDENTITY_HEIGHT_PROPERTY`, `FOOT_HEIGHT_PROPERTY`), 0 where it is not
 * set, as `bringOnScreen` reads them, with 1 px allowed. An item not yet drawn whole is not read
 * as placed: a thread item draws nothing of its thread until its own read answers, and then grows.
 */
function focusedItemMisplaced(page: Page): Promise<string> {
  return page.evaluate(
    ({ band, foot, parts, prefix }) => {
      const item = document.activeElement;
      const id = item?.getAttribute("data-testid") ?? "";
      if (item === null || !id.startsWith(prefix)) {
        return `the focus is on ${id === "" ? "no item" : id}`;
      }
      const kind = id.slice(prefix.length).split("-")[0] ?? "";
      const part = parts[kind];
      if (part === undefined) return `${id} is of no kind the list draws`;
      if (item.querySelector(part) === null) return `${id} is not drawn whole yet`;
      const published = getComputedStyle(document.documentElement);
      const height = (property: string) => {
        const value = Number.parseFloat(published.getPropertyValue(property));
        return Number.isFinite(value) ? value : 0;
      };
      const clear = height(band);
      const floor = window.innerHeight - height(foot);
      const box = item.getBoundingClientRect();
      if (box.top >= clear - 1 && box.bottom <= floor + 1) return "";
      return `${id}: its top at ${box.top.toFixed(1)} px and its bottom at ${box.bottom.toFixed(1)} px, with the band at ${clear.toFixed(1)} px and the floor at ${floor.toFixed(1)} px`;
    },
    {
      band: IDENTITY_HEIGHT_PROPERTY,
      foot: FOOT_HEIGHT_PROPERTY,
      parts: ITEM_PARTS,
      prefix: "dashboard-item-",
    }
  );
}

/** Fails unless the item a press moved the focus to stands whole on screen
 *  (`focusedItemMisplaced`), read until it does at the poll's own timeout: the page places the
 *  item again as it grows, which a thread item does once its own read answers. `press` names the
 *  press and `width` the width the failure is at. */
async function expectFocusedItemWhole(page: Page, press: string, width: number): Promise<void> {
  await expect
    .poll(() => focusedItemMisplaced(page), {
      message: `the focused item is not whole on screen at ${press} at ${width} px`,
    })
    .toBe("");
}

// R5 of dispatch://INFRA-3940 (dispatch://INFRA-3678, under R13): the count of what waits on the
// reader is a control, and its number is the length of Dashboard's list. On the issue this row
// seeds - one question, one decision to review, an approval request on the spec, a stale approval
// of the Verification document and two unread threads: six items - a press, or Enter on the count,
// from Conversation pushes Dashboard's address and puts the focus on the list's first item. Each
// press after goes on to the next item, shows the next five past the fifth and comes round to the
// first, the list showing its first five again, so every item the count counts is reached by
// presses alone. The row also starts from the spec opened in place of the outline: there the first
// press closes the document, pushes Dashboard's address and puts the focus on the list's first
// item (piece 7's R5). An approval request alone, at the bare address that draws Dashboard, takes
// the press as a move of the focus, with no new address. Each item a press moves the focus to
// stands whole on screen, between the band at the top and the box at the foot, once it has drawn
// whole. A thread item reads its own thread and grows when that read answers, so the row also
// walks a list of 26 items whose first of each five is a thread, press by press: the presses that
// land on the 6th, 11th, 16th, 21st and 26th draw the item they land on.
// SLOW(>=2s): the seed of six items over five kinds, each polled until the server reads it; four
// loads on chromium and two on iphone, half of them of the opened spec, with eight presses of the
// count at each width; the lone approval request's issue, written and loaded; and the long list's
// issue of 26 items, its six threads polled until the server reads them, loaded at each width and
// walked there by 27 presses. Each press waits for the item it lands on to draw whole and to stand
// whole on screen.
test("the count of what waits on the reader opens the first thing that waits @phone", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  await phase(browser, seedWaitingWalk, async (page, seeded) => {
    const desktopProject = test.info().project.name !== "iphone";
    const waiting = waitingOf(issuePage(page));
    const items = itemsOf(waiting);
    const showMore = nextFive(waiting);
    const focused = () =>
      page.evaluate(() => document.activeElement?.getAttribute("data-testid") ?? "");
    const pressCount = async (key: "click" | "Enter") => {
      if (key === "click") await waitingCount(page).click();
      else {
        await waitingCount(page).focus();
        await page.keyboard.press("Enter");
      }
    };
    const settling = watchApiRequests(page);
    // The widths the row walks at, each with the key it presses the count by.
    const walks = (
      desktopProject
        ? [
            [1440, "click"],
            [390, "Enter"],
          ]
        : [[390, "click"]]
    ) as readonly (readonly [number, "click" | "Enter"])[];
    for (const [width, key] of walks) {
      await page.setViewportSize({ height: width < 1024 ? PHONE.height : DESKTOP.height, width });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectLoadSettled(settling);
      await expect(waitingCount(page)).toHaveText(`Waiting on you (${seeded.items})`);
      await pressCount(key);
      await expect
        .poll(focused, { message: `the focus is not on the first item that waits at ${width} px` })
        .toMatch(/^dashboard-item-/);
      await expect(page, "the count did not push Dashboard's address").toHaveURL(
        new RegExp(`/issues/${seeded.key}/dashboard$`)
      );
      await expectActiveControl(page, "dashboard");
      await expect(
        countOf(waiting),
        "the header's count is not the length of Dashboard's list"
      ).toHaveText(String(seeded.items));
      const first = (await drawnItems(waiting))[0];
      expect(await focused(), `the focus is off Dashboard's first item at ${width} px`).toBe(first);
      expect(await items.count(), "Dashboard did not draw its first five").toBe(5);
      await expectFocusedItemWhole(page, "press 1", width);

      // Each press after the first goes on to the next item in the list's order, and the one past
      // the fifth draws the next five: every item the count holds is reached by pressing it.
      const walked = [first];
      for (let press = 1; press < seeded.items; press += 1) {
        await pressCount(key);
        let next = "";
        await expect
          .poll(
            async () => {
              next = await focused();
              return next.startsWith("dashboard-item-") && !walked.includes(next);
            },
            { message: `press ${press + 1} of the count did not move the focus on at ${width} px` }
          )
          .toBe(true);
        walked.push(next);
        await expectFocusedItemWhole(page, `press ${press + 1}`, width);
      }
      expect(
        await drawnItems(waiting),
        `the presses did not walk the list's order at ${width} px`
      ).toEqual(walked);
      expect(await showMore.count(), "the next five were drawn and their control stayed").toBe(0);
      const kinds = new Set(walked.map((id) => id.replace(/^dashboard-item-/, "").split("-")[0]));
      expect(kinds, "the presses reached no item of one of the five kinds").toEqual(
        new Set(["approval", "decision", "question", "stale", "thread"])
      );

      // The press after the last comes round to the first, and the list shows its first five.
      await pressCount(key);
      await expect
        .poll(focused, { message: `the focus did not come round at ${width} px` })
        .toBe(first);
      await expectFocusedItemWhole(page, `press ${seeded.items + 1}`, width);
      await expect(items, "the list did not show its first five again").toHaveCount(5);
      await expect(showMore, "the control for the next five did not come back").toHaveCount(1);
    }

    // From the spec opened in place of the outline, the first press closes the document, pushes
    // Dashboard's address and puts the focus on the list's first item (piece 7's R5).
    for (const [width, key] of walks) {
      await page.setViewportSize({ height: width < 1024 ? PHONE.height : DESKTOP.height, width });
      await gotoIssue(page, await specAddress(seeded.key));
      await expectLoadSettled(settling);
      await expect(openedArtifact(page), "the document did not open").toBeVisible();
      await expect(waitingCount(page)).toHaveText(`Waiting on you (${seeded.items})`);
      await pressCount(key);
      await expect(openedArtifact(page), "the count left the document open").toHaveCount(0);
      await expect
        .poll(focused, {
          message: `the focus is not on the first item that waits after a press from the opened document at ${width} px`,
        })
        .toMatch(/^dashboard-item-/);
      await expect(page, "the count did not push Dashboard's address").toHaveURL(
        new RegExp(`/issues/${seeded.key}/dashboard$`)
      );
      expect(
        await focused(),
        `the focus is off Dashboard's first item after a press from the opened document at ${width} px`
      ).toBe((await drawnItems(waiting))[0]);
      await expectFocusedItemWhole(page, "press 1 from the opened document", width);
    }

    // An approval request is all that waits: at the bare address, which draws Dashboard, the press
    // moves the focus to that request's item and writes no history entry.
    const lone = await createIssue({ force: true, project: PROJECT, spec: "Plan.", title: "Lone" });
    await requestApproval(lone.primary_artifact_id ?? "", { summary: "Read it." });
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    await gotoIssue(page, `/issues/${lone.key}`);
    await expect(waitingCount(page)).toHaveText("Waiting on you (1)");
    const entries = await page.evaluate(() => history.length);
    await waitingCount(page).click();
    await expect
      .poll(focused, { message: "the press at the bare address did not reach the request's item" })
      .toMatch(/^dashboard-item-approval-/);
    await expectFocusedItemWhole(page, "the press at the bare address", DESKTOP.width);
    expect(
      await page.evaluate(() => history.length),
      "a press at the bare address wrote a history entry"
    ).toBe(entries);
    await expect(page).toHaveURL(new RegExp(`/issues/${lone.key}$`));

    // The long list: each press past a fifth item draws the next five and lands on a thread item,
    // which grows once its own read answers. Each item a press lands on stands whole on screen,
    // the 6th, 11th, 16th, 21st and 26th among them, and the press after the last comes round to
    // the first.
    const long = await seedLongWaitingWalk();
    for (const [width, key] of walks) {
      await page.setViewportSize({ height: width < 1024 ? PHONE.height : DESKTOP.height, width });
      await gotoIssue(page, `/issues/${long.key}/conversation`);
      await expectLoadSettled(settling);
      await expect(waitingCount(page)).toHaveText(`Waiting on you (${long.items})`);
      const walked: string[] = [];
      for (let press = 1; press <= long.items; press += 1) {
        await pressCount(key);
        let next = "";
        await expect
          .poll(
            async () => {
              next = await focused();
              return next.startsWith("dashboard-item-") && !walked.includes(next);
            },
            {
              message: `press ${press} of the count did not move the focus on through the long list at ${width} px`,
            }
          )
          .toBe(true);
        walked.push(next);
        await expectFocusedItemWhole(page, `press ${press} of the long list`, width);
      }
      expect(
        await drawnItems(waiting),
        `the presses did not walk the long list's order at ${width} px`
      ).toEqual(walked);
      for (let at = 0; at < long.items; at += WAITING_STEP) {
        expect(
          walked[at],
          `item ${at + 1} of the long list, the first of its five, is no thread at ${width} px`
        ).toMatch(/^dashboard-item-thread-/);
      }
      await pressCount(key);
      await expect
        .poll(focused, { message: `the focus did not come round in the long list at ${width} px` })
        .toBe(walked[0]);
      await expectFocusedItemWhole(page, `press ${long.items + 1} of the long list`, width);
    }
  });
});

/** How many Shift+Tab presses the walk back from an item of Dashboard's list to the header's
 *  count may take: every control of the six items and of the header between them, with room. */
const BACK_TO_THE_COUNT = 120;

// R5: the count is a control for Enter too, so each item the count counts is reached by presses
// alone from the keyboard as well. A keyboard reader gets back to the count from the item a press
// left the focus on with Shift+Tab, which passes through the controls of the items above it; the
// next Enter still goes on to the item after the one the last press landed on, and the press after
// the last item comes round to the first.
// SLOW(>=2s): the seed of six items over five kinds, each polled until the server reads it; one
// load, and seven presses of the count by Enter, each after the Shift+Tab walk back to it.
test("the count of what waits walks every item by keyboard and comes round", async ({
  browser,
}) => {
  test.setTimeout(170_000);
  await phase(browser, seedWaitingWalk, async (page, seeded) => {
    const waiting = waitingOf(issuePage(page));
    const focused = () =>
      page.evaluate(() => document.activeElement?.getAttribute("data-testid") ?? "");
    const settling = watchApiRequests(page);
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectLoadSettled(settling);
    await expect(waitingCount(page)).toHaveText(`Waiting on you (${seeded.items})`);
    // The count's test id is fixed once its text reads the six items, which the line above
    // waits for.
    const count = await waitingCount(page).getAttribute("data-testid");

    // Press 1: Enter on the count, which opens Dashboard with the focus on its first item.
    await waitingCount(page).focus();
    await page.keyboard.press("Enter");
    await expect
      .poll(focused, { message: "press 1 of the count by Enter did not reach an item at 1440 px" })
      .toMatch(/^dashboard-item-/);
    const first = (await drawnItems(waiting))[0];
    expect(await focused(), "press 1 of the count by Enter is not on item 1 at 1440 px").toBe(
      first
    );

    // Each next press, from the count reached by Shift+Tab alone, goes on to the next item, and
    // the press after the last comes round to the first.
    for (let press = 2; press <= seeded.items + 1; press += 1) {
      const from = await focused();
      let back = 0;
      // Each Shift+Tab is a key the reader presses and the focus moves at once, so each look
      // reads a settled focus.
      while ((await focused()) !== count) {
        expect(
          back,
          `Shift+Tab did not reach the count from ${from} before press ${press} at 1440 px`
        ).toBeLessThan(BACK_TO_THE_COUNT);
        await page.keyboard.press("Shift+Tab");
        back += 1;
      }
      await page.keyboard.press("Enter");
      await expect
        .poll(focused, {
          message: `press ${press} of the count by Enter did not reach an item at 1440 px`,
        })
        .toMatch(/^dashboard-item-/);
      const drawn = await drawnItems(waiting);
      const wanted = press <= seeded.items ? press : 1;
      const landed = await focused();
      expect(
        landed,
        `press ${press} of the count by Enter, after ${back} Shift+Tab presses back to it, landed on item ${drawn.indexOf(landed) + 1} (${landed}) and not on item ${wanted} (${drawn[wanted - 1]}) at 1440 px`
      ).toBe(drawn[wanted - 1]);
    }
  });
});
