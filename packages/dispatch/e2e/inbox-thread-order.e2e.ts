/** @stack real the test seeds comment, message and ask replies and read marks on the server, then
 *  drives the Inbox over its live thread list and reply reads, which no committed recording
 *  holds */
import { compareTimestamps } from "../web/src/lib/timestamps";
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  listComments,
  listIssueMessages,
  markThreadRead,
} from "./api";
import { displayTrigger, openViewSection } from "./filters";
import { settledScrollTop } from "./frames";
import { showPhoneOptions } from "./inbox-filter";
import {
  backToList,
  inboxList,
  inboxPane,
  paneScroller,
  readingViewOf,
  selectRow,
} from "./inbox-pane";
import { asSession, holdReadMarks, replyRowId, THREAD_SESSION } from "./inbox-threads";
import { PHONE_LAYOUT_WIDTH } from "./reading-pane";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { verticalOrder } from "./threads-order";
import { asUser } from "./users";

/**
 * The Thread order switch reorders the open thread at once (R5, check c-thread-order-live). A
 * pick in the Inbox's display menu (**View**) reaches every reader of the order on the page: the thread on
 * the screen reverses its replies and moves its reply box to the other end, with no page load
 * and no scroll, and a fold the reader opened stays open. This holds for a comment thread, an
 * issue message thread and an open ask's thread in the reading pane at 1440 px, and for each of
 * them in the reading view that takes the list's place at 768 px and in the phone layout 2 px
 * below it. The reading view hides the Inbox's header, View with it, so there a second tab of the
 * same browser picks the order while the first shows the thread. An open ask's box is its answer
 * box, which sits where a reply box would.
 * The pick closes its field but leaves View open. On the phone's list, View is inside Inbox options.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

type Order = "newest" | "oldest";

/** Set on the window before the first switch: a load of the page would drop it. */
const MARKER = "threadOrderMarker";

/** The line each reply of `kind` is found by, oldest first. */
function replyLines(kind: string, count: number): string[] {
  return Array.from(
    { length: count },
    (_, index) => `${kind} reply ${index + 1} on the replay budget.`
  );
}

/** A reply long enough that the open comment thread runs past the pane's foot: its line, then
 *  two paragraphs more. */
function reply(line: string): string {
  return [
    line,
    "The mirror replays the ledger from the last checkpoint, so the budget counts the hours since that checkpoint was written.",
    "A cold start reads the whole window again before it takes a write.",
  ].join("\n\n");
}

const COMMENT_ROOT = "How far back does the replay budget reach?";
const MESSAGE_ROOT = "Can the lease handover wait for the next window?";
const ASK_QUESTION = "Ship the mirror cutover?";

/** One thread as the page draws it: where it is drawn, its root's text where the thread draws
 *  its root, the line of each reply, oldest first, the box the order places at one end, and how
 *  many replies its fold holds. */
interface Drawn {
  readonly box: Locator;
  readonly folded: number;
  readonly name: string;
  readonly replies: readonly string[];
  readonly root?: string;
  readonly scope: Locator;
}

interface Seeded {
  readonly askId: string;
  readonly commentId: string;
  readonly messageId: string;
}

/**
 * Three rows of alice's: the Reply rows of a comment thread on an issue with six replies and of
 * an issue message thread with three, and the Ask row of an open question the session asks her,
 * whose thread holds three of the session's replies. The two Reply rows were read through some
 * of their replies, so each folds its read ones: the comment thread its first four, the message
 * thread its first. The Inbox hands an Ask row's card no read mark, so it folds by count alone:
 * every reply but the newest two, its first.
 */
async function seedThreads(): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });

  const commentIssue = await createIssue({ project: "CORE", title: "Replay budget" });
  const comment = await createComment(commentIssue.key, { body: COMMENT_ROOT });
  for (const line of replyLines("Comment", 6)) {
    await createComment(commentIssue.key, { body: reply(line), reply_to: comment.id }, asSession());
  }

  const messageIssue = await createIssue({ project: "CORE", title: "Lease handover" });
  const message = await createMessage(messageIssue.key, { body: MESSAGE_ROOT });
  for (const line of replyLines("Message", 3)) {
    await createMessage(
      messageIssue.key,
      { body: reply(line), in_reply_to: message.id },
      asSession()
    );
  }

  const askIssue = await createIssue({ project: "CORE", title: "Mirror cutover" });
  const ask = await createAsk(
    askIssue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: ASK_QUESTION },
    asSession()
  );
  // Left open: an ask waiting on alice is her Ask row, and its card draws the answer form.
  for (const line of replyLines("Ask", 3)) {
    await createComment(askIssue.key, { ask_id: ask.id, body: reply(line) }, asSession());
  }

  // The replies of each thread, counted before the test acts, read in the order they were
  // written.
  const byTime = <Write extends { created_at: string }>(writes: readonly Write[]) =>
    [...writes].sort((left, right) => compareTimestamps(left.created_at, right.created_at));
  const commentReplies = byTime(
    (await listComments(commentIssue.key)).filter((write) => write.reply_to === comment.id)
  );
  const messageReplies = byTime(
    (await listIssueMessages(messageIssue.key)).find((read) => read.message.id === message.id)
      ?.replies ?? []
  );
  const askReplies = byTime(
    (await listComments(askIssue.key)).filter((write) => write.ask_id === ask.id)
  );
  expect(commentReplies).toHaveLength(6);
  expect(messageReplies).toHaveLength(3);
  expect(askReplies).toHaveLength(3);

  await markThreadRead(comment.id, commentReplies[3]?.created_at ?? "");
  await markThreadRead(message.id, messageReplies[0]?.created_at ?? "");
  return { askId: ask.id, commentId: comment.id, messageId: message.id };
}

/** The parts of a thread whose places the order decides: its root, each reply and its box. */
function parts(thread: Drawn): Record<string, Locator> {
  const named: Record<string, Locator> = {};
  if (thread.root !== undefined) named.root = thread.scope.getByText(thread.root).first();
  thread.replies.forEach((line, index) => {
    named[`reply-${index + 1}`] = thread.scope.getByText(line).first();
  });
  named.box = thread.box;
  return named;
}

/** Where `order` puts those parts, down the screen, with the fold open: the root on top, then
 *  the replies oldest first and the box at the foot, or the box under the root and the replies
 *  newest first. */
function placesIn(thread: Drawn, order: Order): string[] {
  const root = thread.root === undefined ? [] : ["root"];
  const replies = thread.replies.map((_, index) => `reply-${index + 1}`);
  return order === "oldest" ? [...root, ...replies, "box"] : [...root, "box", ...replies.reverse()];
}

async function expectOrder(thread: Drawn, order: Order): Promise<void> {
  await expect
    .poll(() => verticalOrder(parts(thread)), { message: `${thread.name}, ${order}` })
    .toEqual(placesIn(thread, order));
}

/** The fold over the earlier replies, opened. */
async function expectFoldOpen(thread: Drawn): Promise<void> {
  await expect(
    thread.scope.getByRole("button", { name: "Show fewer replies" }),
    `${thread.name}'s fold`
  ).toHaveAttribute("aria-expanded", "true");
}

/** Opens the thread's fold, so every reply is on the page, and reads it in the first order. */
async function openFold(thread: Drawn): Promise<void> {
  const count = thread.folded;
  await thread.scope
    .getByRole("button", { name: `Show ${count} earlier ${count === 1 ? "reply" : "replies"}` })
    .click();
  await expectFoldOpen(thread);
  await expectOrder(thread, "oldest");
}

/** Where the page stands: the window's scroll, and each of `boxes`' own scroll. */
async function scrollPositions(
  page: Page,
  boxes: Readonly<Record<string, Locator>>
): Promise<Record<string, number>> {
  const positions: Record<string, number> = { page: await settledScrollTop(page) };
  for (const [name, box] of Object.entries(boxes)) positions[name] = await settledScrollTop(box);
  return positions;
}

/** Clicks `target` from inside the page, which scrolls nothing, where Playwright's own click
 *  scrolls the control into view first. */
function scriptClick(target: Locator): Promise<void> {
  return target.evaluate((node) => (node as HTMLElement).click());
}

/**
 * Picks Newest first, then Oldest first again, in `writer`'s View menu. `page` keeps `thread`
 * open, even when the menu is in a different tab. After each pick the thread reads in the
 * order picked, its fold is still open, neither the window nor the pane scrolled, the page
 * did not load again, and the menu is still open with the order picked.
 *
 * The scroll is recorded before the menu opens, so the reads after a pick cover the whole
 * switch, the menu's opening too. The test opens and shuts the menu with a script click on the
 * bar's View button, the shared display menu's trigger. Playwright's own click scrolls a control
 * into view before it presses it, which would be the test's scroll and not the page's.
 */
async function switchBothWays(
  page: Page,
  writer: Page,
  thread: Drawn,
  item?: Locator
): Promise<void> {
  const boxes = { pane: paneScroller(page) };
  const before = await scrollPositions(page, boxes);
  const expectAfterSwitch = async (order: Order) => {
    await expectOrder(thread, order);
    await expectFoldOpen(thread);
    expect(await scrollPositions(page, boxes), `the scroll after ${order}`).toEqual(before);
    // A load of the page would have dropped the mark the test set on the window.
    expect(
      await page.evaluate((name) => Reflect.get(window, name), MARKER),
      `the page after ${order}`
    ).toBe(true);
  };
  const orders = [
    ["newest", "Newest first"],
    ["oldest", "Oldest first"],
  ] as const;
  const trigger = await displayTrigger(writer);
  const menu = writer.getByRole("dialog", { name: "View" });
  await expect(trigger, "the View menu before it opens").toHaveAttribute("aria-expanded", "false");
  await scriptClick(trigger);
  await expect(menu).toHaveCount(1);
  const section = menu.getByRole("button", { exact: true, name: "Thread order" });
  const openOrder = async () => {
    // Like the View trigger and the radios, open the field without scrolling it into view.
    await expect(section).toHaveAttribute("aria-expanded", "false");
    await scriptClick(section);
    return openViewSection(menu, "Thread order");
  };
  let choices = await openOrder();
  for (const [order, label] of orders) {
    await scriptClick(choices.getByRole("radio", { exact: true, name: label }));
    await expect(menu, `the View menu after ${order}`).toBeVisible();
    await expect(section).toHaveAttribute("aria-expanded", "false");
    await expect(choices).toHaveCount(0);
    choices = await openOrder();
    await expect(choices.getByRole("radio", { exact: true, name: label })).toBeChecked();
    await expectAfterSwitch(order);
  }
  // Shut again, so the panel covers nothing the test drives next.
  await scriptClick(trigger);
  await expect(menu).toHaveCount(0);

  // Where the opened item draws its own Thread order control, press it too and check the reorder.
  const itemOrder = item?.getByRole("button", { name: /Thread order/ });
  // The open item's replies have rendered, so a control it draws is on the page.
  if (
    itemOrder !== undefined &&
    (await settledValue("the open item's own Thread order control", () => itemOrder.count())) > 0
  ) {
    for (const [order] of orders) {
      await scriptClick(itemOrder);
      await expectAfterSwitch(order);
    }
  }
}

// SLOW(>=2s): twelve long replies seeded over three threads, then both orders read part by part
// for the three threads in the pane and again at two narrower widths.
test("the thread order switch reorders the open thread with no reload", async ({ browser }) => {
  test.slow();
  const seeded = await seedThreads();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    // The read marks are held, so each thread keeps the fold its row put it in while it is open.
    await holdReadMarks(page);
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/");
    await page.evaluate((name) => {
      Reflect.set(window, name, true);
    }, MARKER);

    // In the reading pane, one thread after another. A Reply row's thread is the pane's thread
    // body, with a reply box of its own; the Ask row's is the question's card, whose answer box
    // sits where a reply box would. The same parts are the reading view's below the column's
    // width, which draws the row's pane as its body.
    const pane = inboxPane(page);
    const paneBody = pane.locator("[data-inbox-thread-body]");
    const paneCard = pane.getByTestId(`ask-${seeded.askId}`);
    const paneThreads: readonly [string, Drawn][] = [
      [
        replyRowId(seeded.commentId),
        {
          box: paneBody.getByRole("textbox", { name: "Reply" }),
          folded: 4,
          name: "the comment thread",
          replies: replyLines("Comment", 6),
          root: COMMENT_ROOT,
          scope: paneBody,
        },
      ],
      [
        replyRowId(seeded.messageId),
        {
          box: paneBody.getByRole("textbox", { name: "Reply" }),
          folded: 1,
          name: "the message thread",
          replies: replyLines("Message", 3),
          root: MESSAGE_ROOT,
          scope: paneBody,
        },
      ],
      [
        seeded.askId,
        {
          box: paneCard.getByRole("textbox", { name: "Ask a question back" }),
          folded: 1,
          name: "the open ask's thread",
          replies: replyLines("Ask", 3),
          root: ASK_QUESTION,
          scope: paneCard,
        },
      ],
    ];
    for (const [row, drawn] of paneThreads) {
      const thread = { ...drawn, name: `${drawn.name} in the pane` };
      await selectRow(page, row);
      await openFold(thread);
      await switchBothWays(page, page, thread);
    }

    // Below the split width the opened row's reading view hides the Inbox's bar, View with it.
    // The first tab keeps the thread open while a second tab of the same signed-in
    // browser picks the order in its own View menu at 1440 px. Its read marks are held too, so
    // the row its reading column selects marks nothing read under the first tab.
    const writer = await alice.newPage();
    await holdReadMarks(writer);
    await writer.setViewportSize({ height: 900, width: 1440 });
    await writer.goto("/");
    await expect(inboxList(writer)).toBeVisible();
    for (const width of [PHONE_LAYOUT_WIDTH, 390]) {
      await page.setViewportSize({ height: 900, width });
      for (const [row, drawn] of paneThreads) {
        const thread = { ...drawn, name: `${drawn.name} at ${width} px` };
        await test.step(`reorder ${thread.name} from another tab`, async () => {
          await selectRow(page, row);
          const view = readingViewOf(page, row);
          await expect(inboxList(page)).toBeHidden();
          await expect(view.locator("[data-inbox-reading-bar]")).toHaveCount(1);
          await openFold(thread);
          await switchBothWays(page, writer, thread, view);
          await backToList(page);
        });
      }
    }

    // The page is on the phone's list now, whose one bar holds View under Inbox options.
    await test.step("read Thread order inside Inbox options on the phone list", async () => {
      await showPhoneOptions(page);
      const options = page.getByRole("dialog", { name: "Inbox options" });
      const view = options.getByRole("button", { exact: true, name: "View" });
      await expect(view).toHaveText("View");
      await view.click();
      // The shared display menu portals its panel to the body, outside Inbox options.
      const menu = page.getByRole("dialog", { exact: true, name: "View" });
      const order = await openViewSection(menu, "Thread order");
      await expect(order.getByRole("radio", { name: "Oldest first" })).toBeChecked();
      await expect(order.getByRole("radio", { name: "Newest first" })).toBeVisible();
      // As on main, Thread order is read with Inbox options still open over the list.
      await expect(options).toBeVisible();
    });
  } finally {
    await alice.close();
  }
});
