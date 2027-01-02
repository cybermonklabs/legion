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
import { displayChoice, displayField, displayTrigger } from "./filters";
import { settledScrollTop } from "./frames";
import { showPhoneOptions } from "./inbox-filter";
import {
  backToList,
  inboxList,
  inboxPane,
  openFootConversation,
  paneScroller,
  readingViewOf,
  selectRow,
} from "./inbox-pane";
import { asSession, holdReadMarks, replyRowId, THREAD_SESSION } from "./inbox-threads";
import { PHONE_LAYOUT_WIDTH } from "./reading-pane";
import { expect, type Locator, type Page, test } from "./test";
import { verticalOrder } from "./threads-order";
import { asUser } from "./users";

type Order = "newest" | "oldest";

const MARKER = "threadOrderMarker";

function replyLines(kind: string, count: number): string[] {
  return Array.from(
    { length: count },
    (_, index) => `${kind} reply ${index + 1} on the replay budget.`
  );
}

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

interface Drawn {
  readonly box: Locator;
  readonly choices?: readonly string[];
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
  for (const line of replyLines("Ask", 3)) {
    await createComment(askIssue.key, { ask_id: ask.id, body: reply(line) }, asSession());
  }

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

function footReplies(thread: Drawn): Locator {
  return thread.scope.locator("[data-held-foot] [data-foot-replies]");
}

function parts(thread: Drawn): { item: Record<string, Locator>; replies: Record<string, Locator> } {
  const item: Record<string, Locator> = {};
  if (thread.root !== undefined) {
    item.root = thread.scope.getByText(thread.root).filter({ visible: true }).first();
  }
  thread.choices?.forEach((label, index) => {
    item[`option-${index + 1}`] = thread.scope.getByRole("radio", { exact: true, name: label });
  });
  const replies: Record<string, Locator> = {};
  thread.replies.forEach((line, index) => {
    replies[`reply-${index + 1}`] = footReplies(thread).getByText(line).first();
  });
  return { item, replies };
}

function placesIn(thread: Drawn, order: Order): string[] {
  const root = thread.root === undefined ? [] : ["root"];
  const choices = thread.choices?.map((_, index) => `option-${index + 1}`) ?? [];
  const replies = thread.replies.map((_, index) => `reply-${index + 1}`);
  return [...root, ...choices, ...(order === "oldest" ? replies : replies.reverse())];
}

async function expectOrder(thread: Drawn, order: Order): Promise<void> {
  await expect
    .poll(
      async () => {
        const { item, replies } = parts(thread);
        return [...(await verticalOrder(item)), ...(await verticalOrder(replies))];
      },
      { message: `${thread.name}, ${order}` }
    )
    .toEqual(placesIn(thread, order));
  await expect(thread.box, `${thread.name}, ${order}: its box`).toBeVisible();
  expect(
    await thread.box.evaluate((box) => box.closest("[data-held-foot]") !== null),
    `${thread.name}, ${order}: its box stands in the foot held at the column's bottom`
  ).toBe(true);
}

async function expectFoldOpen(thread: Drawn): Promise<void> {
  await expect(
    footReplies(thread).getByRole("button", { name: "Show fewer replies" }),
    `${thread.name}'s fold`
  ).toHaveAttribute("aria-expanded", "true");
}

async function openFold(thread: Drawn): Promise<void> {
  const count = thread.folded;
  await openFootConversation(thread.scope);
  await footReplies(thread)
    .getByRole("button", { name: `Show ${count} earlier ${count === 1 ? "reply" : "replies"}` })
    .click();
  await expectFoldOpen(thread);
  await expectOrder(thread, "oldest");
}

async function scrollPositions(
  page: Page,
  boxes: Readonly<Record<string, Locator>>
): Promise<Record<string, number>> {
  const positions: Record<string, number> = { page: await settledScrollTop(page) };
  for (const [name, box] of Object.entries(boxes)) positions[name] = await settledScrollTop(box);
  return positions;
}

function scriptClick(target: Locator): Promise<void> {
  return target.evaluate((node) => (node as HTMLElement).click());
}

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
    expect(
      await page.evaluate((name) => Reflect.get(window, name), MARKER),
      `the page after ${order}`
    ).toBe(true);
  };
  const orders = ["newest", "oldest"] as const;
  const trigger = await displayTrigger(writer);
  const menu = writer.getByRole("dialog", { name: "View" });
  await expect(trigger, "the View menu before it opens").toHaveAttribute("aria-expanded", "false");
  await scriptClick(trigger);
  await expect(menu).toHaveCount(1);
  const row = displayField(menu, "Thread order");
  for (const order of orders) {
    await expect(row).toHaveAttribute("aria-expanded", "false");
    await scriptClick(row);
    await scriptClick(displayChoice(menu, "Thread order", order));
    await expectAfterSwitch(order);
    await expect(menu, `the View menu after ${order}`).toBeVisible();
    await expect(row).toHaveText(`Thread order${order === "newest" ? "Newest" : "Oldest"} first`);
  }
  await scriptClick(trigger);
  await expect(menu).toHaveCount(0);

  if (item !== undefined) {
    await expect(
      item.getByRole("button", { name: /Thread order/ }),
      `${thread.name}: the foot has no Thread order control`
    ).toHaveCount(0);
  }
}

// SLOW(>=2s): twelve long replies seeded over three threads, then both orders read part by part
test("the thread order switch reorders the open thread with no reload", async ({ browser }) => {
  test.slow();
  const seeded = await seedThreads();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/");
    await page.evaluate((name) => {
      Reflect.set(window, name, true);
    }, MARKER);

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
          choices: ["Ship", "Hold"],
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

    await test.step("read Thread order inside Inbox options on the phone list", async () => {
      await showPhoneOptions(page);
      const options = page.getByRole("dialog", { name: "Inbox options" });
      const order = options.getByRole("button", { exact: true, name: "Thread order" });
      await expect(order).toHaveText("Thread orderOldest first");
      await order.click();
      const choices = options.getByRole("listbox", { exact: true, name: "Thread order options" });
      await expect(choices.getByRole("option", { name: "Oldest first" })).toHaveAttribute(
        "aria-selected",
        "true"
      );
      await expect(choices.getByRole("option", { name: "Newest first" })).toBeVisible();
      await expect(options).toBeVisible();
    });
  } finally {
    await alice.close();
  }
});
