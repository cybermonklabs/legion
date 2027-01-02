/** @stack real margin replies in flight with server refusals */
import {
  createArtifactComment,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  resolveComment,
} from "./api";
import { connectedDot, documentEditor, marginCard, openSpec } from "./editor";
import { nextFrames } from "./frames";
import { closeDetails, detailsControl, marginShell } from "./issue-page";
import {
  distinctKeys,
  dropFirstAnswer,
  replayed,
  runClockUntil,
  watchWrites,
} from "./keyed-writes";
import {
  answeredPost,
  navigateInApp,
  refusePosts,
  WRITE_REFUSED,
  WRITE_REFUSED_TEXT,
} from "./sends";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const spec = "The quick brown fox";
const refused = WRITE_REFUSED_TEXT;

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

function refusal(page: Page, issueKey: string) {
  return answeredPost(page, `/api/v1/issues/${issueKey}/comments`, WRITE_REFUSED.status);
}

async function openThread(page: Page, rootId: string): Promise<Locator> {
  const card = marginCard(page, rootId);
  await card.getByRole("button", { expanded: false }).click();
  await expect(card).toHaveAttribute("aria-expanded", "true");
  return card;
}

async function sendReply(card: Locator, body: string): Promise<{ field: Locator; form: Locator }> {
  const form = card.getByRole("form", { name: "Comment composer" });
  const field = form.getByRole("textbox", { name: "Reply" });
  await field.fill(body);
  await form.getByRole("button", { exact: true, name: "Send" }).click();
  await expect(field).toBeDisabled();
  return { field, form };
}

test("a margin thread someone else resolves while its reply is out keeps the reply's draft and refusal", async ({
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

    const margin = marginShell(page).getByTestId("margin-sheet");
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

test("closing Details while a margin thread's reply is out keeps the reply's draft and refusal", async ({
  browser,
}) => {
  const { comments, first, issueKey } = await seed("Details shut under a margin reply");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await openSpec(page, issueKey, spec);
    const card = await openThread(page, first.id);
    const refuse = await refusePosts(page, comments);
    const { field, form } = await sendReply(card, "Reply while Details is shut");

    await closeDetails(page);
    await expect(card).toBeHidden();
    const answered = refusal(page, issueKey);
    refuse();
    await answered;
    await detailsControl(page).click();
    await expect(marginShell(page), "Details did not open again").toBeVisible();

    await expect(card).toHaveAttribute("aria-expanded", "true");
    await expect(form.getByText(refused)).toBeVisible();
    await expect(field).toHaveValue("Reply while Details is shut");
    await expect(field).toBeEnabled();
  } finally {
    await alice.close();
  }
});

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

    await navigateInApp(page, "/");
    await expect(page.locator("main").getByRole("heading", { name: "Inbox" })).toBeVisible();
    await expect(page.getByRole("form", { name: "Comment composer" })).toHaveCount(0);
    const answered = refusal(page, issueKey);
    refuse();
    await answered;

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
      await page.keyboard.press("Escape");
      await expect(card).toHaveAttribute("aria-expanded", "false");
    }
  } finally {
    await alice.close();
  }
});

for (const sender of ["the reader", "another person"] as const) {
  // SLOW(>=2s): opens a live project document and waits for a reply to move its thread.
  test(`on a project document's page, a reply by ${sender} that reopens a resolved thread leaves the reader in its reply box`, async ({
    browser,
  }) => {
    await createProject({ key: "HOLD", name: "Margin replies" });
    const { artifact } = await createProjectDocument("HOLD", {
      content: spec,
      name: "reopened.md",
    });
    const root = await createArtifactComment(artifact.id, {
      anchor: { artifact: artifact.slug, quote: "brown" },
      body: "On brown",
    });
    await resolveComment(root.id, { login: "bob" });
    const alice = await asUser(browser, "alice");

    try {
      const page = await alice.newPage();
      await page.goto(`/projects/HOLD/documents/${artifact.slug}`);
      await expect(connectedDot(page)).toHaveText("connected");
      const margin = page.getByTestId("margin-sheet");
      await margin.getByRole("button", { exact: true, name: "Resolved (1)" }).click();
      const card = await openThread(page, root.id);
      const field = card.getByRole("textbox", { name: "Reply" });
      await expect(field).toBeFocused();
      const words = "This needs one more look";
      await page.keyboard.type(words);
      await expect(field).toHaveValue(words);

      const own = sender === "the reader";
      const theirs = "Bob is not done with it";
      if (own) await page.keyboard.press("Control+Enter");
      else {
        await createArtifactComment(
          artifact.id,
          { body: theirs, reply_to: root.id },
          { login: "bob" }
        );
      }
      await expect(
        margin
          .getByRole("region", { exact: true, name: "Anchored comments" })
          .locator(`[data-margin-item="${root.id}"]`)
          .getByRole("list", { name: "Replies" })
      ).toContainText(own ? words : theirs);
      const kept = own ? "" : words;
      await expect(field).toHaveValue(kept);
      await expect(field).toBeEditable();
      await nextFrames(page);
      await expect(field).toBeFocused();
      const rest = " / next words";
      await page.keyboard.type(rest);
      await expect(field).toHaveValue(kept + rest);
    } finally {
      await alice.close();
    }
  });
}
