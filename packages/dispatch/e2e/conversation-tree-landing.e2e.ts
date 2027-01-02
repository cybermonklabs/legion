/** @stack real where a reader lands in the Conversation tree, at 1440 px and on a phone by touch:
 *  the address of a question, a comment, a reply or a message that stands in the tree opens the
 *  tree with the focus on its row and no field open, and Back returns to the page before; an item
 *  that stands nowhere in the tree opens its thread. A reply read at the row its link opened marks
 *  its thread read. The end of the tree on screen for a second marks the issue read, and an empty
 *  tree marks nothing */

import { DASHBOARD_WORDS } from "../web/src/features/issue-page/page-words";
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  getIssueEvents,
  getMyState,
  listMyReplies,
} from "./api";
import { expectView, viewPanel } from "./issue-views";
import { watchWrites } from "./keyed-writes";
import { spendTwoDwells } from "./round-trips";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { watchApiRequests } from "./traffic";
import { ask, comment, requirement } from "./tree-arrivals";
import { stillFaults, takeFrames, watchRow } from "./tree-still";

const PROJECT = "LAND";

const QUESTION = "Which store keeps the order?";

const NAMED = "dana@example.test";

const DEVICES = [
  { name: "at 1440 px", touch: false, use: { viewport: { height: 900, width: 1440 } } },
  {
    name: "on a phone by touch",
    touch: true,
    use: { hasTouch: true, isMobile: true, viewport: { height: 844, width: 390 } },
  },
] as const;

interface Item {
  readonly address: string;
  readonly row: string;
}

test.use({ conversation: "rule" });

test.beforeEach(async () => {
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  await createProject({ key: PROJECT, name: "Where the reader lands" });
});

async function newIssue(title: string): Promise<string> {
  return (await createIssue({ project: PROJECT, title })).key;
}

async function thoughts(key: string, count: number): Promise<void> {
  for (let at = 1; at <= count; at += 1) {
    await comment(key, `dispatch://${key}`, `Thought ${at}: the log keeps its order.`, false);
  }
}

async function seedItems(key: string): Promise<readonly Item[]> {
  const top = `dispatch://${key}`;
  const question = await ask(key, top, QUESTION);
  const post = await comment(key, top, "Every reader sees one order.", false);
  const reply = await comment(key, `${top}/comment/${post}`, "A late reader too.", true);
  const message = await createMessage(
    key,
    { body: "The store restarts at night." },
    { login: "alice" }
  );
  await requirement(key, `${top}/message/${message.id}`, "The store restarts at night alone.");
  return [
    { address: `asks/${question}`, row: `ask/${question}` },
    { address: `comments/${post}`, row: `comment/${post}` },
    { address: `comments/${reply}`, row: `comment/${reply}` },
    { address: `messages/${message.id}`, row: `message/${message.id}` },
  ];
}

function rowOf(page: Page, id: string): Locator {
  return page.getByTestId("tree-tab").locator(`[data-tree-row="${id}"]`);
}

async function expectLanded(page: Page, key: string, id: string): Promise<void> {
  const row = rowOf(page, id);
  await expect(row, `the focus stands on ${id}`).toBeFocused();
  await expect(row, `${id} is marked`).toHaveAttribute("aria-selected", "true");
  await expect(row, `${id} stands in the window`).toBeInViewport();
  await expect(
    page.getByTestId("tree-tab").getByRole("textbox", { name: "Row words" }),
    "no field opens"
  ).toHaveCount(0);
  const at = new URL(page.url());
  expect(at.pathname).toBe(`/issues/${key}/conversation`);
  expect(at.searchParams.get("row")).toBe(id);
}

const readThrough = async (key: string, login?: string) =>
  (await getMyState(login))[key]?.last_read_seq ?? 0;

async function expectReadAtItsRow(
  page: Page,
  key: string,
  { login, post, row }: { readonly login?: string; readonly post: string; readonly row: string }
): Promise<void> {
  const unread = async () =>
    ((await listMyReplies({ issue: key, state: "unread" }, { login })).rows ?? []).map(
      (each) => each.thread_id
    );
  await expect.poll(unread, { message: "the seed leaves the thread unread" }).toEqual([post]);
  const [head] = await getIssueEvents(key, { limit: 1, order: "desc" });
  if (head === undefined) throw new Error("the seed wrote no event");

  await page.clock.install();
  const traffic = watchApiRequests(page);
  const writes = watchWrites(page, "PUT", `/api/v1/me/threads/${post}/read`);
  await page.goto(`/issues/${key}/comments/${row}`);
  await expectLanded(page, key, `comment/${row}`);
  await spendTwoDwells(page, traffic);
  await expect.poll(unread, { message: "the row on screen marks its thread read" }).toEqual([]);
  expect(writes, "the thread's mark is written once").toHaveLength(1);
  await expect
    .poll(() => readThrough(key, login), { message: "the end of the tree marks the issue read" })
    .toBe(head.seq);
}

for (const device of DEVICES) {
  test.describe(device.name, () => {
    test.use(device.use);

    const press = (control: Locator) => (device.touch ? control.tap() : control.click());

    // SLOW(>=2s): two dozen posts seeded around the items, then a page load for each of four addresses.
    test("tree-landing-address: the address of a question, a comment, a reply or a message that stands in the tree puts the focus on its row, in the window, and opens no field", async ({
      page,
    }) => {
      const key = await newIssue("Open an item where it stands");
      await thoughts(key, 12);
      const items = await seedItems(key);
      await thoughts(key, 12);
      for (const { address, row } of items) {
        await page.goto(`/issues/${key}/${address}`);
        await expectLanded(page, key, row);
      }
    });

    // SLOW(>=2s): one issue with an item in its tree and two outside it, and two page loads.
    test("tree-landing-thread: an item that stands nowhere in the tree opens its thread", async ({
      page,
    }) => {
      const key = await newIssue("Open an item outside the tree");
      await ask(key, `dispatch://${key}`, QUESTION);
      const outside = await createAsk(key, { question: "Who reads the log?" });
      const said = await createComment(key, { body: "Nobody placed this one." });
      for (const [address, id] of [
        ["asks", outside.id],
        ["comments", said.id],
      ]) {
        await page.goto(`/issues/${key}/${address}/${id}`);
        await expect(page).toHaveURL(new RegExp(`/issues/${key}/threads/${id}$`));
        await expect(page.locator("#issue-threads-tab")).toHaveAttribute("aria-selected", "true");
      }
    });

    // SLOW(>=2s): a question and a post that names it, one page load of Threads, two presses on the link and a zoom.
    test("tree-landing-again: a page opened in Threads reads no tree, a press there on the link of a question opens its row, and the same link pressed from another branch of the tree opens the row again", async ({
      page,
    }) => {
      const key = await newIssue("Follow one reference twice");
      const question = await ask(key, `dispatch://${key}`, QUESTION);
      const post = await comment(
        key,
        `dispatch://${key}`,
        `The answer to dispatch://${key}/ask/${question} decides it.`,
        false
      );
      const reads = watchApiRequests(page);
      const treeReads = () =>
        reads.requests.filter((each) => each.path.startsWith(`/api/v2/issues/${key}/tree`));
      const link = `a[href*="/asks/${question}"]`;
      await page.goto(`/issues/${key}/threads/${post}`);
      const named = page.locator("#issue-threads-panel").locator(link).first();
      await expect(named).toBeVisible();
      await page.waitForLoadState("networkidle");
      expect(treeReads(), "a page in Threads read the tree").toEqual([]);
      await press(named);
      await expectLanded(page, key, `ask/${question}`);

      const from = rowOf(page, `comment/${post}`);
      await press(from.locator("[data-tree-bullet]"));
      await press(page.getByRole("menuitem", { name: /^Zoom in/ }));
      await expect(rowOf(page, `ask/${question}`)).toHaveCount(0);
      await press(from.locator(link).first());
      await expectLanded(page, key, `ask/${question}`);
    });

    // SLOW(>=2s): one issue with a question among two dozen posts, a page load, a press and Back.
    test("tree-landing-back: a press on an open question in Decisions lands on its row, which stands still from its first frame on, and Back returns to Decisions", async ({
      page,
    }) => {
      const key = await newIssue("Come from a list and go back");
      await thoughts(key, 12);
      const question = await ask(key, `dispatch://${key}`, QUESTION);
      await thoughts(key, 12);
      await page.goto(`/issues/${key}/decisions`);
      await expectView(page, "Decisions");
      const open = viewPanel(page, "Decisions").getByRole("region", { name: "Open questions" });
      await watchRow(page, `[data-tree-row="ask/${question}"]`);
      await press(open.getByRole("link", { exact: true, name: QUESTION }));
      await expectLanded(page, key, `ask/${question}`);
      await page.waitForTimeout(500);
      const drawn = (await takeFrames(page)).filter(({ place }) => place !== null);
      expect(stillFaults(drawn, drawn.at(-1)?.place ?? Number.NaN)).toEqual([]);
      await page.goBack();
      await expect(page).toHaveURL(new RegExp(`/issues/${key}/decisions$`));
      await expectView(page, "Decisions");
    });

    // SLOW(>=2s): one post with a reply, and a page load of the Dashboard.
    test("tree-landing-whole: Open the whole thread on the Dashboard opens the thread in Threads, where the tree holds it too", async ({
      page,
    }) => {
      const key = await newIssue("Open the thread a reply waits in");
      const post = await comment(key, `dispatch://${key}`, "Every reader sees one order.", false);
      await comment(key, `dispatch://${key}/comment/${post}`, "A late reader too?", false, "bob");
      await page.goto(`/issues/${key}/dashboard`);
      const whole = page.getByRole("link", { name: DASHBOARD_WORDS.thread_link });
      await expect(whole, "the link names the thread, also in a new tab").toHaveAttribute(
        "href",
        `/issues/${key}/threads/${post}`
      );
      await press(whole);
      await expect(page).toHaveURL(new RegExp(`/issues/${key}/threads/${post}$`));
      await expect(page.locator("#issue-threads-panel")).toContainText("A late reader too?");
    });

    // SLOW(>=2s): one post with a reply, a page load, and two read marks read from the server.
    test("tree-landing-reply: a reply read at the row its link opened marks its thread read, and the issue", async ({
      page,
    }) => {
      const key = await newIssue("Read a reply where it stands");
      const post = await comment(key, `dispatch://${key}`, "Every reader sees one order.", false);
      const under = `dispatch://${key}/comment/${post}`;
      const reply = await comment(key, under, "A late reader too?", false, "bob");
      await expectReadAtItsRow(page, key, { post, row: reply });
    });

    test.describe("for a person whose login is an email", () => {
      test.use({ signedIn: NAMED });

      // SLOW(>=2s): one post, a page load, and two read marks read from the server.
      test("tree-landing-named: a post that names the reader and has no reply, read at the row its link opened, marks its thread read, and the issue", async ({
        page,
      }) => {
        const key = await newIssue("Read a post that names you");
        const named = `[@Dana](dispatch://person/${NAMED}), does a late reader see one order?`;
        const post = await comment(key, `dispatch://${key}`, named, false, "bob");
        await expectReadAtItsRow(page, key, { login: NAMED, post, row: post });
      });
    });

    // SLOW(>=2s): a question and thirty posts seeded, two page loads, each read mark read from the server.
    test("tree-landing-read: the end of the tree on screen for a second marks the issue read once, the tree above its end marks nothing, and an empty tree marks nothing", async ({
      page,
    }) => {
      const key = await newIssue("Read the conversation to its end");
      await ask(key, `dispatch://${key}`, QUESTION);
      await thoughts(key, 30);
      const empty = await newIssue("An empty tree with a thread outside it");
      await createComment(empty, { body: "Nobody placed this one." }, { login: "bob" });
      const [head] = await getIssueEvents(key, { limit: 1, order: "desc" });
      if (head === undefined) throw new Error("the seed wrote no event");
      const before = await readThrough(key);
      expect(before, "the seed leaves the issue unread").toBeLessThan(head.seq);

      await page.clock.install();
      const traffic = watchApiRequests(page);
      const writes = watchWrites(page, "PUT", `/api/v1/me/issues/${key}/state`);
      const emptyWrites = watchWrites(page, "PUT", `/api/v1/me/issues/${empty}/state`);
      await page.goto(`/issues/${key}/conversation`);
      const last = page.locator("[data-tree-blank]");
      await expect(last).toHaveCount(1);
      await expect(last, "the tree opens above its end").not.toBeInViewport();
      await spendTwoDwells(page, traffic);
      expect(writes, "the end off screen wrote the mark").toEqual([]);

      await last.scrollIntoViewIfNeeded();
      await spendTwoDwells(page, traffic);
      await expect
        .poll(() => readThrough(key), { message: "the end on screen marks the issue read" })
        .toBe(head.seq);
      expect(writes, "the mark is written once").toHaveLength(1);

      const unread = await readThrough(empty);
      await page.goto(`/issues/${empty}/conversation`);
      await expect(page.getByTestId("tree-tab")).toBeVisible();
      await spendTwoDwells(page, traffic);
      expect(emptyWrites, "an empty tree wrote the mark").toEqual([]);
      expect(await readThrough(empty)).toBe(unread);
    });
  });
}
