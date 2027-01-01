/** @stack real
 *  The threads an issue's Threads lists and opens, the asks and comments an item address names,
 *  the messages New thread sends and the parties it offers are the server's: its paged thread
 *  reads, its single reads, its message route and the issue's collaborators. */

import { NO_ROUTE_ROLLING_RELEASE_MESSAGE } from "@legion/contracts/dispatch-api-constants";
import type { BrowserContext, Locator, Page, Response } from "@playwright/test";
import { plainDelivery } from "../web/src/features/conversation/delivery";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  getIssue,
  getMessage,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { nextFrames } from "./frames";
import { asSession, seedMessageThread } from "./inbox-threads";
import { chooserParties, seedParties, seedThreads } from "./issue-page-threads";
import {
  chooseIssuePage,
  ISSUE_PAGES,
  type IssuePageName,
  threadsAt,
  threadsBox,
} from "./issue-threads-pages";
import { answerTo } from "./keyed-writes";
import { type Browser, expect, test } from "./test";
import { asUser } from "./users";

const ISSUE_TITLE = "Mirror catch-up after a restart";

const REPLY_BOX = ":is([data-inbox-thread-body], [data-held-foot]) textarea";

function pane(page: Page): Locator {
  return threadsBox(page).locator("[data-testid='inbox-pane']");
}

function row(page: Page, id: string): Locator {
  return threadsBox(page).locator(`[data-inbox-row="${id}"]`);
}

function replyBox(page: Page): Locator {
  return pane(page).locator(REPLY_BOX).first();
}

async function createdId(response: Response): Promise<string> {
  const body: unknown = await response.json();
  if (typeof body !== "object" || body === null || !("id" in body) || typeof body.id !== "string") {
    throw new Error(`the write answered no id: ${JSON.stringify(body)}`);
  }
  return body.id;
}

async function expectAt(page: Page, path: string): Promise<void> {
  await expect.poll(() => new URL(page.url()).pathname).toBe(path);
}

async function seedIssue(): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Mirror catch-up\n\nThe mirror replays the last hour after a restart.\n",
    title: ISSUE_TITLE,
  });
  return issue.key;
}

async function seedReplies(
  key: string,
  count: number
): Promise<{ root: string; replies: string[] }> {
  const root = await createComment(key, { body: "Which window does the mirror replay?" });
  const replies: string[] = [];
  for (let index = 1; index <= count; index += 1) {
    const reply = await createComment(
      key,
      {
        body: `Reply ${index}: the mirror replays the window it last saw.\n\nIt keeps its own clock, and the ledger copy is rebuilt.`,
        reply_to: root.id,
      },
      asSession()
    );
    replies.push(reply.id);
  }
  return { replies, root: root.id };
}

async function openAs(
  browser: Browser,
  issuePage: IssuePageName,
  seedStorage?: (context: BrowserContext) => Promise<unknown>
): Promise<{ readonly context: BrowserContext; readonly page: Page }> {
  const context = await asUser(browser, "alice");
  await chooseIssuePage(context, "alice", issuePage);
  if (seedStorage !== undefined) await seedStorage(context);
  return { context, page: await context.newPage() };
}

// SLOW(>=2s): it seeds a comment thread and an ask, then loads four item addresses.
test("on the new page, the address of an ask, of a reply in a comment thread and a short id of that reply open Threads at that thread, the reply focused", async ({
  browser,
}) => {
  const key = await seedIssue();
  const { replies, root } = await seedReplies(key, 2);
  const reply = replies[1] ?? "";
  const ask = await createAsk(
    key,
    {
      options: [{ label: "Ship" }, { label: "Hold" }],
      question: "Ship the checkpoint writer today?",
    },
    asSession()
  );
  const { context, page } = await openAs(browser, "the new page");
  try {
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(buildIssuePath({ id: ask.id, key, kind: "ask" }));
    await expectAt(page, buildIssuePath({ key, kind: "threads", record: ask.id }));
    await expect(pane(page).locator(`[data-ask-card="${ask.id}"]`)).toBeVisible();

    for (const address of [reply, reply.slice(0, 8)]) {
      await page.goto(buildIssuePath({ id: address, key, kind: "comment" }));
      await expectAt(page, buildIssuePath({ key, kind: "threads", record: root }));
      await expect(
        pane(page).locator(`[data-inbox-reply="${reply}"]`),
        `the address /comment/${address} focused no reply`
      ).toBeFocused();
    }
  } finally {
    await context.close();
  }
});

for (const issuePage of ISSUE_PAGES) {
  // SLOW(>=2s): it opens a thread of the reader's own comment and edits it twice.
  test(`on ${issuePage}, Edit on the reader's own comment in an open thread saves the new words, and Escape closes the box with the focus back on Edit`, async ({
    browser,
  }) => {
    const key = await seedIssue();
    const own = await createComment(key, { body: "The mirror replays one hour." });
    await createComment(key, { body: "Agreed.", reply_to: own.id }, asSession());
    const { context, page } = await openAs(browser, issuePage);
    try {
      await page.setViewportSize({ height: 900, width: 1440 });
      await page.goto(threadsAt(key, own.id));
      const edit = pane(page).locator(`[data-comment-edit="${own.id}"]`);
      await expect(edit).toBeVisible();
      await edit.click();
      const field = pane(page).getByLabel("Edit comment");
      await field.fill("The mirror replays two hours.");
      await pane(page).getByRole("button", { exact: true, name: "Save" }).click();
      await expect(pane(page).getByText("The mirror replays two hours.")).toBeVisible();
      await expect(edit, "Edit is not back after the save").toBeVisible();

      await edit.click();
      await field.focus();
      await page.keyboard.press("Escape");
      await expect(field).toHaveCount(0);
      await expect(edit, "Escape left the focus off Edit").toBeFocused();
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): the threads seed with two parties, then New thread sends a message to each.
  test(`on ${issuePage}, New thread sends a message to a live role and to a role no live session holds, and opens each new thread`, async ({
    browser,
  }) => {
    test.setTimeout(240_000);
    const seed = await seedThreads();
    await seedParties(seed);
    const parties = await chooserParties(seed.key);
    const live = parties.find((party) => party.target === "role:planner");
    const stopped = parties.find(
      (party) => party.target.startsWith("role:") && party.capabilities.length === 0
    );
    expect(live, "the seed's live planner holds no role the chooser offers").toBeDefined();
    expect(stopped, "the seed holds no role that no live session holds").toBeDefined();
    if (live === undefined || stopped === undefined) return;
    const { context, page } = await openAs(browser, issuePage);
    try {
      await page.setViewportSize({ height: 900, width: 1440 });
      for (const [party, delivery] of [
        [live, plainDelivery([live.capabilities])],
        [stopped, "aside"],
      ] as const) {
        await page.goto(threadsAt(seed.key));
        await threadsBox(page).getByRole("button", { exact: true, name: "New thread" }).click();
        const panel = threadsBox(page).locator("[data-issue-threads-new]");
        await expect(panel).toBeVisible();
        await panel.getByRole("button", { exact: true, name: "Message" }).click();
        const chooser = panel.getByRole("listbox", { exact: true, name: "Agent" });
        const option = chooser.locator(`[data-thread-party="${party.target}"]`);
        await option.click();
        await expect(option).toHaveAttribute("aria-selected", "true");
        const words = `A new thread to ${party.title}.`;
        await panel.getByRole("textbox", { exact: true, name: "Message" }).fill(words);
        const answered = answerTo(page, "POST", `/api/v1/issues/${seed.key}/messages`);
        await panel.getByRole("button", { exact: true, name: "Send" }).click();
        const response = await answered;
        expect(response.status(), "New thread's send was not stored").toBe(201);
        expect(response.request().postDataJSON()).toMatchObject({
          body: words,
          delivery,
          target: party.target,
        });
        const id = await createdId(response);
        await expectAt(page, buildIssuePath({ key: seed.key, kind: "threads", record: id }));
        await expect(pane(page).getByText(words).first()).toBeVisible();
        const stored = await getMessage(seed.key, id);
        expect(stored.message.target).toBe(party.target);
      }
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): it opens a long thread and changes the window across the split twice.
  test(`on ${issuePage}, a change of layout either way keeps the open thread, its place, the words typed in its reply box and the focus there`, async ({
    browser,
  }) => {
    const key = await seedIssue();
    const { replies, root } = await seedReplies(key, 14);
    const { context, page } = await openAs(browser, issuePage);
    try {
      await page.setViewportSize({ height: 900, width: 1440 });
      await page.goto(threadsAt(key, root));
      await expect(threadsBox(page)).toHaveAttribute("data-issue-threads", "columns");
      const middle = replies[6] ?? "";
      await pane(page).locator(`[data-inbox-reply="${middle}"]`).scrollIntoViewIfNeeded();
      await pane(page)
        .getByTestId("inbox-pane-scroller")
        .evaluate((scroller, id) => {
          const turn = scroller.querySelector<HTMLElement>(`[data-inbox-reply="${id}"]`);
          if (turn !== null)
            scroller.scrollTop +=
              turn.getBoundingClientRect().top - scroller.getBoundingClientRect().top;
        }, middle);
      const box = replyBox(page);
      await box.click();
      await box.pressSequentially("half a reply");
      for (const [width, layout] of [
        [800, "single"],
        [1440, "columns"],
      ] as const) {
        await page.setViewportSize({ height: 900, width });
        await expect(threadsBox(page)).toHaveAttribute("data-issue-threads", layout);
        await nextFrames(page);
        await expectAt(page, buildIssuePath({ key, kind: "threads", record: root }));
        await expect(replyBox(page), `the words at ${width} px`).toHaveValue("half a reply");
        await expect(replyBox(page), `the focus at ${width} px`).toBeFocused();
      }
      await page.keyboard.press("Escape");
      await pane(page).getByTestId("inbox-pane-scroller").focus();
      await page.setViewportSize({ height: 900, width: 800 });
      await expect(threadsBox(page)).toHaveAttribute("data-issue-threads", "single");
      await nextFrames(page);
      const firstShown = await pane(page)
        .getByTestId("inbox-pane-scroller")
        .evaluate((scroller) => {
          const top = scroller.getBoundingClientRect().top;
          return (
            [...scroller.querySelectorAll<HTMLElement>("[data-inbox-reply]")]
              .find((turn) => turn.getBoundingClientRect().bottom > top + 1)
              ?.getAttribute("data-inbox-reply") ?? ""
          );
        });
      expect(
        replies.indexOf(firstShown),
        "the open thread's place moved by more than one reply across the change of layout"
      ).toBeGreaterThanOrEqual(5);
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): it opens an approval request and two questions, none asked under a node.
  test(`on ${issuePage}, an approval request, an open question and an answered question, none asked under a node of the tree, stand in Threads and each opens with its card`, async ({
    browser,
  }) => {
    const key = await seedIssue();
    const primary = (await getIssue(key)).primary_artifact_id;
    const approval = withOpenedAsk(
      await requestApproval(primary, { summary: "The mirror-first plan." }, asSession())
    ).ask.id;
    const open = await createAsk(
      key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the move tonight?" },
      asSession()
    );
    const answered = await createAsk(
      key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Keep the old cluster a week?" },
      asSession()
    );
    await answerAsk(answered.id, { expected_edited_at: null, selected: ["Ship"] });
    const { context, page } = await openAs(browser, issuePage);
    try {
      await page.setViewportSize({ height: 900, width: 1440 });
      await page.goto(threadsAt(key));
      for (const [id, kind] of [
        [approval, "approval"],
        [open.id, "question"],
        [answered.id, "question"],
      ] as const) {
        await expect(row(page, id), `Threads lists no row of the ${kind} ${id}`).toBeVisible();
        await row(page, id).click();
        await expect(
          pane(page).locator(`[data-ask-card="${id}"] [data-ask-kind="${kind}"]`),
          `the ${kind} ${id} opened without its card`
        ).toBeVisible();
      }
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): it loads Threads once with the messages read refused as an older build refuses it.
  test(`on ${issuePage}, a thread read the server does not offer yet says that the server runs an older build`, async ({
    browser,
  }) => {
    const key = await seedIssue();
    await createComment(key, { body: "The mirror replays one hour." });
    const { context, page } = await openAs(browser, issuePage);
    try {
      await page.route(/\/api\/v1\/issues\/[^/]+\/messages\?/, (route) =>
        route.fulfill({
          json: { code: "NOT_FOUND", error: NO_ROUTE_ROLLING_RELEASE_MESSAGE },
          status: 404,
        })
      );
      await page.setViewportSize({ height: 900, width: 1440 });
      await page.goto(threadsAt(key));
      await expect(threadsBox(page).locator("[data-issue-threads-older-build]")).toBeVisible();
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): it opens a thread beside the list and moves the divider by the keyboard.
  test(`on ${issuePage}, the divider between the list and the open thread is a separator the arrow keys move, and the list's width follows it`, async ({
    browser,
  }) => {
    const key = await seedIssue();
    const { root } = await seedReplies(key, 1);
    const { context, page } = await openAs(browser, issuePage);
    try {
      await page.setViewportSize({ height: 900, width: 1440 });
      await page.goto(threadsAt(key, root));
      const divider = threadsBox(page).getByRole("separator", { name: "Resize the list" });
      await expect(divider).toBeVisible();
      const list = threadsBox(page).locator("[data-issue-threads-scroller]");
      const before = await list.evaluate((element) => element.getBoundingClientRect().width);
      const valued = Number(await divider.getAttribute("aria-valuenow"));
      await divider.focus();
      await page.keyboard.press("ArrowLeft");
      await expect
        .poll(async () => Number(await divider.getAttribute("aria-valuenow")))
        .toBeLessThan(valued);
      await expect
        .poll(() => list.evaluate((element) => element.getBoundingClientRect().width))
        .toBeLessThan(before);
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): it loads Threads of an issue with no thread, then with its reads held.
  test(`on ${issuePage}, Threads says "Loading threads…" while its reads are out, then that the issue holds no thread, and Waiting on me says that nothing waits on the reader`, async ({
    browser,
  }) => {
    const key = await seedIssue();
    const { context, page } = await openAs(browser, issuePage);
    try {
      await page.setViewportSize({ height: 900, width: 1440 });
      const held = Promise.withResolvers<void>();
      await page.route(/\/api\/v1\/issues\/[^/]+\/comments\?/, async (route) => {
        await held.promise;
        await route.fallback();
      });
      await page.goto(threadsAt(key));
      await expect(threadsBox(page).getByText("Loading threads…")).toBeVisible();
      held.resolve();
      await expect(threadsBox(page).getByText("No threads on this issue yet.")).toBeVisible();
      await threadsBox(page).getByRole("button", { exact: true, name: "Waiting on me" }).click();
      await expect(threadsBox(page).getByText("Nothing on this issue waits on you.")).toBeVisible();
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): it seeds three threads, writes the old page's drafts of each and loads Threads once per thread.
test("on the new page, a reply the new page's old Threads kept for a comment, a message or an ask stands in that thread's reply box", async ({
  browser,
}) => {
  const key = await seedIssue();
  const { root } = await seedReplies(key, 1);
  const messageRoot = await seedMessageThread(key, "Is the ledger copy rebuilt?", "Rebuilt.");
  const ask = await createAsk(
    key,
    {
      options: [{ label: "Ship" }, { label: "Hold" }],
      question: "Ship the checkpoint writer today?",
    },
    asSession()
  );
  const old = [
    { family: "threads-reply", record: root, words: "A kept reply to the comment." },
    { family: "threads-message", record: messageRoot, words: "A kept reply to the message." },
    { family: "threads-reply", record: ask.id, words: "A kept reply to the ask." },
  ];
  const { context, page } = await openAs(browser, "the new page", (opened) =>
    opened.addInitScript((drafts) => {
      if (sessionStorage.getItem("old-drafts-seeded") !== null) return;
      sessionStorage.setItem("old-drafts-seeded", "1");
      for (const draft of drafts) {
        sessionStorage.setItem(
          `dispatch.draft:unsent:${JSON.stringify([draft.family, draft.record, "foot"])}`,
          JSON.stringify({
            login: "alice",
            text: JSON.stringify({ body: draft.words, replacement: "" }),
            version: 1,
          })
        );
      }
    }, old)
  );
  try {
    await page.setViewportSize({ height: 900, width: 1440 });
    for (const draft of old) {
      await page.goto(threadsAt(key, draft.record));
      await expect(replyBox(page), `the kept words of ${draft.record}`).toHaveValue(draft.words);
    }
    const left = await page.evaluate(() =>
      Object.keys(sessionStorage).filter((name) => name.includes('"foot"'))
    );
    expect(left, "the old drafts stay kept under their old names").toEqual([]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): it opens a comment thread on the new page and follows its link.
test("on the new page, Open in Conversation on an open comment thread is a link to that comment in Conversation", async ({
  browser,
}) => {
  const key = await seedIssue();
  const { root } = await seedReplies(key, 1);
  const { context, page } = await openAs(browser, "the new page");
  try {
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(threadsAt(key, root));
    const link = threadsBox(page).locator("[data-thread-conversation-link]");
    await expect(link).toHaveRole("link");
    const href = new URL((await link.getAttribute("href")) ?? "", "http://dispatch");
    expect(href.pathname).toBe(`/issues/${key}`);
    expect(href.searchParams.get("comment")).toBe(root);
    await link.click();
    await expect.poll(() => new URL(page.url()).pathname).not.toContain("/threads");
    await expect(page.getByText("Which window does the mirror replay?").first()).toBeVisible();
  } finally {
    await context.close();
  }
});
