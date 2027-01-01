/** @stack real each row reads the threads, asks, comments on text and conversation tree that the
 *  server seeded, and what a reply sent on the new page stores */
import { conversationItemId, pinnedItemMarker } from "../web/src/features/issue/pins";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  getComment,
  putIssueState,
} from "./api";
import { openMarginCard } from "./editor";
import { asSession, OTHER_SESSION, replyRowId, THREAD_SESSION } from "./inbox-threads";
import { marginShell, openDetails, viewportAt } from "./issue-page";
import { expect, type Locator, type Page, test } from "./test";
import { comment } from "./tree-arrivals";
import { asUser } from "./users";

type Kind = "conversation" | "dashboard" | "spec" | "threads";

function at(key: string, kind: Kind, record?: string, more = ""): string {
  const path =
    kind === "threads" ? buildIssuePath({ key, kind, record }) : buildIssuePath({ key, kind });
  return `${path}?issue_page=new${more}`;
}

function messageAt(key: string, id: string): string {
  return `${buildIssuePath({ id, key, kind: "message" })}?issue_page=new`;
}

function list(page: Page): Locator {
  return page.getByRole("list", { name: "Threads" });
}

function row(page: Page, id: string): Locator {
  return list(page).locator(`[data-inbox-row="${id}"]`);
}

function rowIds(page: Page): Promise<(string | null)[]> {
  return list(page)
    .locator("[data-inbox-row]")
    .evaluateAll((rows) => rows.map((element) => element.getAttribute("data-inbox-row")));
}

function pane(page: Page): Locator {
  return page.locator("#issue-threads-panel [data-testid='inbox-pane']");
}

function tabs(page: Page): Locator {
  return page.getByTestId("issue-tabs");
}

function treeTab(page: Page): Locator {
  return page.getByTestId("tree-tab");
}

function treeRow(page: Page, id: string): Locator {
  return treeTab(page).locator(`[data-tree-row="comment/${id}"]`);
}

async function pathOf(page: Page): Promise<string> {
  return new URL(page.url()).pathname;
}

async function sidewaysFrom(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const root = document.scrollingElement ?? document.documentElement;
    const limit = root.clientWidth + 1;
    if (root.scrollWidth <= limit) return [];
    const past = (element: Element | null) =>
      element !== null && element.getBoundingClientRect().right > limit;
    const starts = [...document.querySelectorAll("body *")].filter(
      (element) => past(element) && !past(element.parentElement)
    );
    return [
      `scrollWidth ${root.scrollWidth} over ${root.clientWidth}`,
      ...starts.slice(0, 6).map((element) => {
        const box = element.getBoundingClientRect();
        const names = [...element.attributes]
          .filter(({ name }) => name === "id" || name.startsWith("data-"))
          .map(({ name, value }) => `${name}=${value.slice(0, 40)}`)
          .join(" ");
        return `${element.tagName.toLowerCase()} ${names} right ${Math.round(box.right)} width ${Math.round(box.width)}`;
      }),
    ];
  });
}

async function expectCount(page: Page, width: number, waiting: number): Promise<void> {
  if (width > 1024) {
    const name = waiting === 0 ? "Threads" : `Threads ${waiting}`;
    await expect(tabs(page).getByRole("tab", { exact: true, name })).toBeVisible();
    return;
  }
  await tabs(page).locator("[data-tabs-menu]").click();
  await expect(page.getByRole("menuitemradio", { name: "Threads" })).toHaveText(
    new RegExp(waiting === 0 ? "^Threads$" : `^Threads\\s*${waiting}$`)
  );
  await page.keyboard.press("Escape");
  await expect(page.getByRole("menuitemradio")).toHaveCount(0);
}

async function openThreads(page: Page, width: number): Promise<void> {
  if (width > 1024) {
    await tabs(page)
      .getByRole("tab", { name: /^Threads/ })
      .click();
    return;
  }
  await tabs(page).locator("[data-tabs-menu]").click();
  await page.getByRole("menuitemradio", { name: /^Threads/ }).click();
}

for (const width of [1280, 390]) {
  // SLOW(>=2s): seeds four threads, then loads the new page three times and waits for a read mark.
  test(`at ${width} px on the new page a press and t t open Threads, whose count is the threads that wait on the reader and drops when one is read, and Threads scrolls no way but down`, async ({
    page,
  }) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "ONE", name: "One issue page" });
    const { key } = await createIssue({ project: "ONE", title: "Threads that wait" });
    const mine = await createComment(key, { body: "Should the mirror keep its own clock?" });
    await createComment(
      key,
      { body: "Its own clock, one per mirror.", reply_to: mine.id },
      asSession()
    );
    const ask = await createAsk(
      key,
      { question: "Ship the retry budget change today?", urgency: "blocking" },
      asSession()
    );
    const note = await createMessage(key, { body: "The ledger copy is rebuilt." }, asSession());
    await page.setViewportSize(viewportAt(width));
    const threadsAddress = new RegExp(`^/issues/${key}/threads(/|$)`);

    await page.goto(at(key, "dashboard"));
    await expectCount(page, width, 2);
    await openThreads(page, width);
    await expect.poll(() => pathOf(page)).toMatch(threadsAddress);
    await expect(row(page, ask.id)).toBeVisible();
    await expect(row(page, replyRowId(mine.id))).toBeVisible();
    await expect(row(page, replyRowId(note.id))).toBeVisible();
    expect(await sidewaysFrom(page), `the list at ${width} px scrolls sideways`).toEqual([]);

    await page.goto(at(key, "dashboard"));
    await expect(page.getByRole("tabpanel", { name: "Dashboard" })).toBeVisible();
    await page.keyboard.press("t");
    await page.keyboard.press("t");
    await expect.poll(() => pathOf(page)).toMatch(threadsAddress);
    await expect(list(page)).toBeVisible();

    await row(page, replyRowId(mine.id)).locator("time").first().click();
    await expect.poll(() => pathOf(page)).toBe(`/issues/${key}/threads/${mine.id}`);
    await expect(pane(page).getByText("Its own clock, one per mirror.")).toBeVisible();
    expect(await sidewaysFrom(page), `an open thread at ${width} px scrolls sideways`).toEqual([]);
    await expectCount(page, width, 1);
  });
}

// SLOW(>=2s): seeds two issues and opens nine addresses of the new page, each a page load.
test("on the new page /threads, /threads/<id> and the address of a message open Threads at that thread, and at 390 px Back and Escape return to the list", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "ONE", name: "One issue page" });
  const here = await createIssue({ project: "ONE", title: "Addresses of threads" });
  const there = await createIssue({ project: "ONE", title: "Another issue" });
  const root = await createComment(here.key, { body: "Which clock does the mirror use?" });
  const reply = await createComment(
    here.key,
    { body: "Its own clock, one per mirror.", reply_to: root.id },
    asSession()
  );
  const message = await createMessage(
    here.key,
    { body: "The clock drifted by two seconds." },
    asSession()
  );
  const answer = await createMessage(here.key, {
    body: "Two seconds is inside what the ledger allows.",
    in_reply_to: message.id,
  });
  const nested = await createMessage(
    here.key,
    { body: "Then the mirror needs no change.", in_reply_to: answer.id },
    asSession()
  );
  const ask = await createAsk(here.key, { question: "Keep the drift alarm?" }, asSession());
  const agents = await createMessage(
    here.key,
    {
      body: "Which window does the replay read?",
      delivery: "aside",
      target: `session:${THREAD_SESSION.session_id}`,
    },
    asSession(OTHER_SESSION)
  );
  const elsewhere = await createComment(there.key, { body: "The digest check runs at start." });
  await page.setViewportSize(viewportAt(1440));

  await page.goto(at(here.key, "threads"));
  await expect(list(page).locator("[data-inbox-row]")).toHaveCount(3);
  for (const [id, words] of [
    [root.id, "Which clock does the mirror use?"],
    [message.id, "Then the mirror needs no change."],
    [ask.id, "Keep the drift alarm?"],
    [agents.id, "Which window does the replay read?"],
  ] as const) {
    await page.goto(at(here.key, "threads", id));
    await expect(
      pane(page).getByText(words, { exact: true }).first(),
      `/threads/${id}`
    ).toBeVisible();
  }
  await page.goto(at(here.key, "threads", reply.id));
  await expect.poll(() => pathOf(page)).toBe(`/issues/${here.key}/threads/${root.id}`);
  await expect(pane(page).getByText("Its own clock, one per mirror.")).toBeVisible();
  await page.goto(messageAt(here.key, nested.id));
  await expect.poll(() => pathOf(page)).toBe(`/issues/${here.key}/threads/${message.id}`);
  await expect(pane(page).getByText("Then the mirror needs no change.")).toBeVisible();
  await page.goto(at(here.key, "threads", elsewhere.id));
  await expect(page.locator("[data-issue-threads-pane-note]")).toHaveText(
    `That thread is not on this issue. It is on ${there.key}.`
  );

  await page.setViewportSize(viewportAt(390));
  await page.goto(at(here.key, "threads"));
  await expect(list(page)).toBeVisible();
  await row(page, replyRowId(root.id)).locator("time").first().click();
  await expect.poll(() => pathOf(page)).toBe(`/issues/${here.key}/threads/${root.id}`);
  await expect(pane(page).getByText("Its own clock, one per mirror.")).toBeVisible();
  await page.goBack();
  await expect.poll(() => pathOf(page)).toBe(`/issues/${here.key}/threads`);
  await expect(row(page, replyRowId(root.id))).toBeVisible();
  await row(page, replyRowId(root.id)).locator("time").first().click();
  await expect(pane(page).getByText("Its own clock, one per mirror.")).toBeVisible();
  await expect(pane(page).getByTestId("inbox-pane-scroller")).toBeFocused();
  await page.keyboard.press("Escape");
  await expect.poll(() => pathOf(page)).toBe(`/issues/${here.key}/threads`);
  await expect(row(page, replyRowId(root.id))).toBeVisible();
});

// SLOW(>=2s): seeds an agent's note, a thread between agents, the daemon's thread and a post, then
// reads Threads, the tree and the history.
test("on the new page an agent's note stands under All and a thread between agents under Agents, and neither in the tree or in the history in Details", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", title: "Threads only" });
  const post = await comment(key, `dispatch://${key}`, "A post in the tree.", false);
  const note = await createMessage(
    key,
    { body: "The planner reads the spec before it writes the plan." },
    asSession()
  );
  const agents = await createMessage(
    key,
    {
      body: "Which reads does the list send?",
      delivery: "aside",
      target: `session:${THREAD_SESSION.session_id}`,
    },
    asSession(OTHER_SESSION)
  );
  await createMessage(
    key,
    { body: "Three reads, one per kind.", in_reply_to: agents.id },
    asSession()
  );
  const daemon = await createMessage(
    key,
    { body: "Planning started." },
    { actor: { id: "legion-daemon:CORE", kind: "session" }, as: "agent" }
  );
  await createMessage(key, { body: "Thank you.", in_reply_to: daemon.id });
  await createComment(key, { body: "Status: the plan is written." }, asSession());
  await page.setViewportSize(viewportAt(1440));

  await page.goto(at(key, "threads"));
  await expect(row(page, replyRowId(note.id))).toBeVisible();
  expect(await rowIds(page), "All").not.toContain(replyRowId(agents.id));
  const sections = page
    .locator("[data-issue-threads-head]")
    .getByRole("group", { name: "Threads section" });
  await sections.getByRole("button", { exact: true, name: "Agents" }).click();
  await expect(row(page, replyRowId(agents.id))).toBeVisible();
  expect(await rowIds(page), "Agents").not.toContain(replyRowId(note.id));

  await page.goto(at(key, "conversation", undefined, "&conversation=tree"));
  await expect(treeRow(page, post)).toHaveCount(1);
  for (const words of [
    "The planner reads the spec before it writes the plan.",
    "Which reads does the list send?",
    "Three reads, one per kind.",
  ]) {
    await expect(treeTab(page).getByText(words), words).toHaveCount(0);
  }

  await openDetails(page);
  await marginShell(page).getByRole("button", { exact: true, name: "Show the history" }).click();
  const history = marginShell(page).locator("[data-history-item]");
  for (const words of ["Planning started.", "Status: the plan is written."]) {
    await expect(history.filter({ hasText: words }).first(), words).toBeVisible();
  }
  for (const words of [
    "The planner reads the spec before it writes the plan.",
    "Which reads does the list send?",
  ]) {
    await expect(history.filter({ hasText: words }), words).toHaveCount(0);
  }
});

// SLOW(>=2s): a post written through the tree's route and a comment on the Spec's words, one reply
// sent in Threads to each and one in the tree, each read back from the server and the other place.
test("on the new page a thread is one record: a reply sent in Threads stands in the tree under its post and in the Spec's margin, and one written in the tree stands in Threads", async ({
  page,
}) => {
  await createProject({ key: "ONE", name: "One issue page" });
  const { key } = await createIssue({
    project: "ONE",
    spec: ":::requirement{#r1}\nThe list merges the threads by last activity.\n:::\n",
    title: "One record",
  });
  const post = await comment(key, `dispatch://${key}`, "A post in the tree.", false);
  const onWords = await createComment(key, {
    anchor: { artifact: "spec", quote: "merges the threads" },
    body: "Is a tie broken by the id?",
  });
  await page.setViewportSize(viewportAt(1440));

  await page.goto(at(key, "threads", post));
  await expect(pane(page).getByText("A post in the tree.").first()).toBeVisible();
  const fromThreads = "A reply sent in Threads.";
  await pane(page).getByRole("textbox", { name: "Reply" }).fill(fromThreads);
  await pane(page).getByRole("button", { name: "Send" }).click();
  await expect
    .poll(async () => ((await getComment(post)).replies ?? []).map((one) => one.body))
    .toContain(fromThreads);

  await page.goto(at(key, "conversation", undefined, "&conversation=tree"));
  const postRow = treeRow(page, post);
  await expect(postRow).toBeVisible();
  const level = Number(await postRow.getAttribute("aria-level"));
  const sentRow = treeTab(page).locator("[data-tree-row]").filter({ hasText: fromThreads });
  await expect(sentRow).toHaveCount(1);
  await expect(sentRow).toHaveAttribute("aria-level", String(level + 1));

  const fromTree = "A reply written in the tree.";
  await postRow.getByRole("button", { exact: true, name: "Menu of this row" }).click();
  await page.getByRole("menuitem", { name: /^Write under it/ }).click();
  const line = treeTab(page).getByRole("textbox", { name: "Row words" });
  await expect(line).toBeFocused();
  await page.keyboard.type(fromTree);
  await line.press("Escape");
  await expect
    .poll(async () => ((await getComment(post)).replies ?? []).map((one) => one.body))
    .toContain(fromTree);

  await page.goto(at(key, "threads", post));
  await expect(pane(page).getByText(fromTree, { exact: true })).toBeVisible();

  await page.goto(at(key, "threads", onWords.id));
  await expect(pane(page).getByText("Is a tie broken by the id?").first()).toBeVisible();
  const toWords = "A reply to the words, sent in Threads.";
  await pane(page).getByRole("textbox", { name: "Reply" }).fill(toWords);
  await pane(page).getByRole("button", { name: "Send" }).click();
  await expect
    .poll(async () => ((await getComment(onWords.id)).replies ?? []).map((one) => one.body))
    .toContain(toWords);
  await page.goto(at(key, "spec"));
  const card = await openMarginCard(page, onWords.id);
  await expect(card.getByText(toWords, { exact: true })).toBeVisible();
});

// SLOW(>=2s): real message and pin writes, then signed-in loads of a thread, the list and Details.
test("on the new page Threads and the pins in Details draw a session's stored time in the reader's zone, and a person's message as written", async ({
  browser,
}) => {
  const utc = "2026-03-08T06:30:00Z";
  const local = "3/8/2026, 1:30:00 AM EST";
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Deployment window" });
  const human = await createMessage(issue.key, { body: `The window opens at ${utc}.` });
  await createMessage(
    issue.key,
    { body: `I will check it at ${utc}.`, in_reply_to: human.id },
    asSession()
  );
  const sessionRoot = await createMessage(
    issue.key,
    { body: `Window ${utc} with \`${utc}\` and [${utc}](https://example.test).` },
    asSession()
  );
  const context = await asUser(browser, "alice", {
    locale: "en-US",
    timezoneId: "America/New_York",
  });
  try {
    const page = await context.newPage();
    await page.setViewportSize(viewportAt(1440));
    const stamp = `time[datetime="${utc}"]`;
    await page.goto(at(issue.key, "threads", human.id));
    await expect(pane(page).getByText(`I will check it at ${local}.`)).toBeVisible();
    await expect(pane(page).locator(stamp).first()).toHaveText(local);
    await expect(pane(page).getByText(`The window opens at ${utc}.`)).toBeVisible();

    const sessionHead = row(page, replyRowId(sessionRoot.id)).locator("[data-inbox-row-head]");
    const humanHead = row(page, replyRowId(human.id)).locator("[data-inbox-row-head]");
    await expect(sessionHead.locator(stamp).first()).toHaveText(local);
    await expect(sessionHead).toContainText(`Window ${local} with ${utc} and ${utc}.`);
    await expect(humanHead).toContainText(`The window opens at ${utc}.`);
    await expect(humanHead.locator(stamp)).toHaveCount(0);

    const pinnedSession = conversationItemId("message", sessionRoot.id);
    const pinnedHuman = conversationItemId("message", human.id);
    await putIssueState(issue.key, {
      dismissed: [pinnedItemMarker(pinnedSession), pinnedItemMarker(pinnedHuman)],
    });
    await page.goto(at(issue.key, "dashboard"));
    const pins = page.getByTestId("issue-pins");
    const sessionPin = pins.locator(`[data-pin="${pinnedSession}"]`).getByRole("link");
    const humanPin = pins.locator(`[data-pin="${pinnedHuman}"]`).getByRole("link");
    await expect(sessionPin.locator(stamp)).toHaveText(local);
    await expect(sessionPin).toHaveText(`Window ${local} with ${utc} and ${utc}.`);
    await expect(humanPin).toHaveText(`The window opens at ${utc}.`);
    await expect(humanPin.locator(stamp)).toHaveCount(0);
  } finally {
    await context.close();
  }
});
