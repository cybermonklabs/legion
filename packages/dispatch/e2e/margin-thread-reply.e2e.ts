/** @stack real margin replies in flight with server refusals */
import { createComment, createIssue, createProject, resolveComment } from "./api";
import { documentEditor, marginCard, openSpec } from "./editor";
import {
  distinctKeys,
  dropFirstAnswer,
  replayed,
  runClockUntil,
  watchWrites,
} from "./keyed-writes";
import { navigateInApp } from "./navigate";
import { answeredPost, refusePosts, WRITE_REFUSED, WRITE_REFUSED_TEXT } from "./sends";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

// A margin thread's own reply holds its draft until the server answers, like every composer.
// These rows put each thing that would move or unmount its card in the middle of the reply's send
// - someone else resolving the thread, the reader opening another one, the reader's own Resolve,
// the Pinned tab, the margin's rail, another page - and expect the draft and the refusal back in
// the thread the reply was sent from.
const spec = "The quick brown fox";
const refused = WRITE_REFUSED_TEXT;

/** An issue whose spec carries two comment threads, and the route a reply to either posts to. */
async function seed(title: string) {
  await createProject({ key: "HOLD", name: "Margin replies" });
  const issue = await createIssue({ project: "HOLD", spec, title });
  const first = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "On brown",
  });
  const second = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "quick" },
    body: "On quick",
  });
  return { comments: `**/api/v1/issues/${issue.key}/comments`, first, issueKey: issue.key, second };
}

/** The refusal `refusePosts` hands the reply, once the page has it. */
function refusal(page: Page, issueKey: string) {
  return answeredPost(page, `/api/v1/issues/${issueKey}/comments`, WRITE_REFUSED.status);
}

/** Opens a margin thread, expanded beside the document. */
async function openThread(page: Page, rootId: string): Promise<Locator> {
  const card = marginCard(page, rootId);
  await card.getByRole("button", { expanded: false }).click();
  await expect(card).toHaveAttribute("aria-expanded", "true");
  return card;
}

/** Sends `body` from the thread's own reply composer and returns its form and field. */
async function sendReply(card: Locator, body: string): Promise<{ field: Locator; form: Locator }> {
  const form = card.getByRole("form", { name: "Comment composer" });
  const field = form.getByRole("textbox", { name: "Reply" });
  await field.fill(body);
  await form.getByRole("button", { exact: true, name: "Send" }).click();
  await expect(field).toBeDisabled();
  return { field, form };
}

// @pr: A write on the wire: somebody else's Resolve under an open margin reply must keep that reply's draft and refusal.
test("a margin thread someone else resolves while its reply is out keeps the reply's draft and refusal @pr", async ({
  browser,
}) => {
  const { comments, first, issueKey } = await seed("Resolved under a margin reply");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await openSpec(page, issueKey, spec);
    const card = await openThread(page, first.id);
    const refuse = await refusePosts(page, comments);
    const { field, form } = await sendReply(card, "Reply under a resolve");

    await resolveComment(first.id, { login: "bob" });
    await expect(card.getByText(/^Resolved by bob/)).toBeVisible();
    await expect(field).toHaveValue("Reply under a resolve");

    refuse();
    await expect(form.getByText(refused)).toBeVisible();
    await expect(field).toHaveValue("Reply under a resolve");
    await expect(field).toBeEnabled();
  } finally {
    await alice.close();
  }
});

// The margin expands one thread at a time, so opening another collapses this one: its card keeps
// the reply composer, hidden, for the return.
test("leaving a margin thread while its reply is out keeps the reply's draft and refusal for the return", async ({
  browser,
}) => {
  const { comments, first, issueKey, second } = await seed("Left under a margin reply");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await openSpec(page, issueKey, spec);
    const card = await openThread(page, first.id);
    const refuse = await refusePosts(page, comments);
    const { field, form } = await sendReply(card, "Reply left behind");

    await marginCard(page, second.id).getByRole("button", { expanded: false }).click();
    await expect(marginCard(page, second.id)).toHaveAttribute("aria-expanded", "true");
    await expect(card).toHaveAttribute("aria-expanded", "false");
    refuse();
    await card.getByRole("button", { expanded: false }).click();
    await expect(card).toHaveAttribute("aria-expanded", "true");
    await expect(form.getByText(refused)).toBeVisible();
    await expect(field).toHaveValue("Reply left behind");
    await expect(field).toBeEnabled();
  } finally {
    await alice.close();
  }
});

// The reader's own Resolve moves a thread to the resolved ones, but not while its reply is out:
// the thread stays, with the reply's draft and its refusal, until the reader drops the reply.
test("the reader's own Resolve while a margin reply is out keeps the reply's draft and refusal", async ({
  browser,
}) => {
  const { comments, first, issueKey, second } = await seed("Own resolve under a margin reply");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await openSpec(page, issueKey, spec);
    const card = await openThread(page, first.id);
    const refuse = await refusePosts(page, comments);
    const { field, form } = await sendReply(card, "Reply under my resolve");

    await card.getByRole("button", { exact: true, name: "Resolve" }).click();
    await expect(card.getByText(/^Resolved by alice/)).toBeVisible();
    await expect(field).toHaveValue("Reply under my resolve");

    refuse();
    await expect(form.getByText(refused)).toBeVisible();
    await expect(field).toHaveValue("Reply under my resolve");

    // Cancel reply keeps the reply for its thread, so the resolved thread stays among the open
    // ones, saying so, until the reader drops the reply: Discard draft does, and the thread then
    // leaves the open ones, where the other thread still is. (Closing a resolved thread shows the
    // resolved ones on a desktop, so the card may be on screen there.)
    await form.getByRole("button", { name: "Cancel reply" }).click();
    const openCard = (id: string) =>
      page.locator(`section[aria-label="Anchored comments"] [data-margin-item="${id}"]`);
    await expect(openCard(first.id).getByRole("status")).toHaveText(/ is kept\. /);
    await openCard(first.id).getByRole("button", { exact: true, name: "Reply" }).click();
    await form.getByRole("button", { name: "Discard draft" }).click();
    await expect(openCard(second.id)).toHaveCount(1);
    await expect(openCard(first.id)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// Cancel reply is the reader's own move, and a margin thread has no other composer to take its
// reply to: the reply is kept for its thread, the closed card says so, and the card's Reply puts
// the text and its refusal back in the field. Nothing is sent until the reader presses, and the
// Retry then posts the reply to the thread.
// SLOW(>=2s): The row opens the spec, closes and reopens a refused draft, and waits for Retry to replay.
test("Cancel reply keeps a margin thread's refused reply, and the card's Reply brings it back", async ({
  browser,
}) => {
  const { comments, first, issueKey } = await seed("Cancelled margin reply");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.clock.install();
    const path = `/api/v1/issues/${issueKey}/comments`;
    const posts = watchWrites(page, "POST", path);
    await openSpec(page, issueKey, spec);
    const card = await openThread(page, first.id);
    const refuse = await refusePosts(page, comments);
    const { field, form } = await sendReply(card, "Reply kept through Cancel reply");
    refuse();
    await expect(form.getByText(refused)).toBeVisible();

    await form.getByRole("button", { name: "Cancel reply" }).click();
    await expect(card).toHaveAttribute("aria-expanded", "false");
    await expect(field).toHaveCount(0);
    await expect(card.getByRole("status")).toHaveText(
      /^Your reply to the comment by .+ is kept\. Press Reply to go on with it\.$/
    );

    await card.getByRole("button", { exact: true, name: "Reply" }).click();
    await expect(card).toHaveAttribute("aria-expanded", "true");
    await expect(field).toHaveValue("Reply kept through Cancel reply");
    await expect(form.getByText(refused)).toBeVisible();
    await expect(card.getByText(/ is kept\. /)).toHaveCount(0);
    expect(distinctKeys(posts)).toEqual([expect.any(String)]);

    await page.unroute(comments);
    const firstAnswer = dropFirstAnswer(page, comments, "POST");
    const replay = replayed(page, "POST", path);
    await form.getByRole("button", { name: "Retry" }).click();
    expect((await runClockUntil(page, replay)).status()).toBe(201);
    expect(await firstAnswer).toBe(201);
    await expect(
      card.getByRole("list", { name: "Replies" }).getByText("Reply kept through Cancel reply")
    ).toBeVisible();
    const keys = distinctKeys(posts);
    expect(posts.length).toBeGreaterThan(keys.length);
    expect(keys).toEqual([expect.any(String), expect.any(String)]);
  } finally {
    await alice.close();
  }
});

// The Pinned tab takes the Comments tab's place, its threads' cards with it; the reply is the
// margin's, so the thread finds it again.
test("the Pinned tab while a margin thread's reply is out keeps the reply's draft and refusal", async ({
  browser,
}) => {
  const { comments, first, issueKey } = await seed("Pinned under a margin reply");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await openSpec(page, issueKey, spec);
    await openThread(page, first.id);
    const refuse = await refusePosts(page, comments);
    await sendReply(marginCard(page, first.id), "Reply under the Pinned tab");

    const margin = page.getByTestId("margin-sheet");
    await margin.getByRole("tab", { name: "Pinned" }).click();
    await expect(marginCard(page, first.id)).toHaveCount(0);
    const answered = refusal(page, issueKey);
    refuse();
    await answered;
    await margin.getByRole("tab", { name: "Comments" }).click();

    const card = marginCard(page, first.id);
    await expect(card).toHaveAttribute("aria-expanded", "true");
    const form = card.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Reply" });
    await expect(form.getByText(refused)).toBeVisible();
    await expect(field).toHaveValue("Reply under the Pinned tab");
    await expect(field).toBeEnabled();
  } finally {
    await alice.close();
  }
});

// Collapsing the desktop margin to its rail takes its tabs off screen, the threads' cards with
// them; the reply is the margin's, so the thread finds it again when the margin comes back.
test("collapsing the margin to its rail while a thread's reply is out keeps the reply's draft and refusal", async ({
  browser,
}) => {
  const { comments, first, issueKey } = await seed("Rail under a margin reply");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await openSpec(page, issueKey, spec);
    // The test sets a desktop viewport itself, so the margin is the desktop margin, not the
    // sheet, whatever the window started at.
    const card = await openThread(page, first.id);
    const refuse = await refusePosts(page, comments);
    const { field, form } = await sendReply(card, "Reply under the rail");

    await page.getByRole("button", { name: "Hide margin" }).click();
    await expect(page.getByTestId("margin-rail")).toBeVisible();
    await expect(card).toBeHidden();
    const answered = refusal(page, issueKey);
    refuse();
    await answered;
    await page.getByRole("button", { name: "Show margin" }).click();

    await expect(card).toHaveAttribute("aria-expanded", "true");
    await expect(form.getByText(refused)).toBeVisible();
    await expect(field).toHaveValue("Reply under the rail");
    await expect(field).toBeEnabled();
  } finally {
    await alice.close();
  }
});

// Leaving the document takes its margin's cards with it; the reply is the margin's, and it holds
// the send while the reader is away, so the thread they come back to has the draft, the refusal
// and a Retry that still answers the thread.
test("leaving the document while a margin thread's reply is out keeps the reply's draft and refusal for the return", async ({
  browser,
}) => {
  const { comments, first, issueKey } = await seed("Left under a margin reply");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await openSpec(page, issueKey, spec);
    await openThread(page, first.id);
    const refuse = await refusePosts(page, comments);
    await sendReply(marginCard(page, first.id), "Reply left on another page");

    // The Inbox has no margin at all, so nothing of the thread is on screen there.
    await navigateInApp(page, "/");
    await expect(page.locator("main").getByRole("heading", { name: "Inbox" })).toBeVisible();
    await expect(page.getByRole("form", { name: "Comment composer" })).toHaveCount(0);
    const answered = refusal(page, issueKey);
    refuse();
    await answered;

    // The thread the reader left is open again on their return, with its reply.
    await navigateInApp(page, `/issues/${issueKey}/spec`);
    await expect(documentEditor(page)).toContainText(spec);
    const card = marginCard(page, first.id);
    await expect(card).toHaveAttribute("aria-expanded", "true");
    const form = card.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Reply" });
    await expect(form.getByText(refused)).toBeVisible();
    await expect(field).toHaveValue("Reply left on another page");
    await expect(field).toBeEnabled();

    await page.unroute(comments);
    await form.getByRole("button", { name: "Retry" }).click();
    await expect(
      card.getByRole("list", { name: "Replies" }).getByText("Reply left on another page")
    ).toBeVisible();
    await expect(field).toHaveValue("");
  } finally {
    await alice.close();
  }
});

// A thread opens with its reply field focused, the second time as much as the first: the reader
// expands a thread from the keyboard to type into it.
test("a margin thread expanded a second time from the keyboard has its reply field focused", async ({
  browser,
}) => {
  const { first, issueKey } = await seed("Reopened from the keyboard");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await openSpec(page, issueKey, spec);
    const card = marginCard(page, first.id);
    const field = card.getByRole("textbox", { name: "Reply" });
    for (const expansion of ["first", "second"]) {
      await card.getByRole("button", { expanded: false }).focus();
      await page.keyboard.press("Enter");
      await expect(card).toHaveAttribute("aria-expanded", "true");
      await expect(field, `the ${expansion} expansion`).toBeFocused();
      // Escape in the reply cancels it, which collapses the thread.
      await page.keyboard.press("Escape");
      await expect(card).toHaveAttribute("aria-expanded", "false");
    }
  } finally {
    await alice.close();
  }
});
