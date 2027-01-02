/** @stack real the Spec, its comments on text and the open question the server seeded, and what a
 *  reply sent from the Spec's margin stores; one send is refused by a route */
import type { Response } from "@playwright/test";

import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  editArtifact,
  getComment,
  getIssue,
  resolveComment,
} from "./api";
import { documentEditor, expectMark, markSpan } from "./editor";
import { nextFrames } from "./frames";
import { asSession, THREAD_SESSION } from "./inbox-threads";
import { closeDetails, detailsControl, marginShell, openDetails, viewportAt } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";

const SPEC = [
  ":::requirement{#r1}",
  "The list reads three routes and merges them by last activity.",
  ":::",
  "",
  ":::requirement{#r2}",
  "Each row names who is in the thread and counts what is new.",
  ":::",
  "",
  ":::requirement{#r3}",
  "A press opens the whole thread, and the list keeps the pages it drew.",
  ":::",
  "",
].join("\n");

const COMMENTED = "The list reads three routes and merges them by last activity.";
const SIBLING = "The sibling paragraph stays under the first requirement.";
const THIRD = "Read the third requirement";
const REFUSAL = "The first send is refused.";
const WRITER = asSession();

interface Seed {
  readonly agentText: string;
  readonly artifact: string;
  readonly key: string;
  readonly open: string;
  readonly paragraph: string;
  readonly path: string;
  readonly text: string;
}

async function seed(): Promise<Seed> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "TEXT", name: "Comments on text" });
  const { key } = await createIssue({ project: "TEXT", spec: SPEC, title: "The Spec's margin" });
  const text = await createComment(key, {
    anchor: { artifact: "spec", quote: "merges them by last activity" },
    body: "Is a tie broken by the id?",
  });
  await createComment(key, { body: "Yes, the larger id comes first.", reply_to: text.id }, WRITER);
  const agentText = await createComment(
    key,
    {
      anchor: { artifact: "spec", quote: "counts what is new" },
      body: "This count needs the events read.",
    },
    WRITER
  );
  const open = await createAsk(
    key,
    { question: "Should Waiting on me leave out the daemon's threads?" },
    WRITER
  );
  const anchor = (await getComment(text.id)).comment.anchor;
  const spec = (await getIssue(key)).artifacts?.find(({ id }) => id === anchor?.artifact_id);
  if (spec === undefined || !anchor?.block_id) throw new Error("the comment has no Spec paragraph");
  return {
    agentText: agentText.id,
    artifact: spec.id,
    key,
    open: open.id,
    paragraph: anchor.block_id,
    path: `/issues/${key}/artifacts/${encodeURIComponent(spec.slug)}`,
    text: text.id,
  };
}

async function linkTheThird({ artifact, key, paragraph }: Seed): Promise<void> {
  await editArtifact(
    artifact,
    {
      ops: [
        {
          after: `block:${paragraph}`,
          markdown: `[${THIRD}](dispatch://${key}/artifact/spec#b-r3)`,
          op: "insert",
        },
      ],
    },
    WRITER
  );
}

async function onTheSpec(page: Page, width: number, path: string): Promise<void> {
  await withIssuePage(page.context(), "alice");
  await page.setViewportSize(viewportAt(width));
  await page.goto(path);
  await expect(documentEditor(page)).toContainText(COMMENTED);
}

function card(scope: Page | Locator, id: string): Locator {
  return scope.locator(`[data-margin-item="${id}"]`);
}

function form(within: Locator): Locator {
  return within.getByRole("form", { name: "Comment composer" });
}

async function openCard(
  scope: Page | Locator,
  id: string,
  shown: Page | Locator = scope
): Promise<Locator> {
  const toggle = card(scope, id).getByRole("button", { expanded: false }).first();
  if ((await toggle.count()) > 0) await toggle.click();
  const opened = card(shown, id);
  await expect(form(opened).getByRole("textbox")).toBeVisible();
  return opened;
}

function answerTo(page: Page, method: string, path: string): Promise<Response> {
  return page.waitForResponse(
    (response) =>
      response.request().method() === method && new URL(response.url()).pathname === path
  );
}

async function refuseReply(page: Page, key: string, within: Locator, words: string): Promise<void> {
  const path = `/api/v1/issues/${key}/comments`;
  let refused = false;
  await page.route(
    (url) => url.pathname === path,
    (route) => {
      if (route.request().method() !== "POST" || refused) return route.fallback();
      refused = true;
      return route.fulfill({ json: { code: "UNAVAILABLE", error: REFUSAL }, status: 409 });
    }
  );
  await form(within).getByRole("textbox").fill(words);
  const [answer] = await Promise.all([
    answerTo(page, "POST", path),
    form(within).getByRole("button", { exact: true, name: "Send" }).click(),
  ]);
  expect(answer.status()).toBe(409);
  expect(answer.request().postDataJSON()).toMatchObject({ body: words });
  await expectRefused(within, words);
}

async function expectRefused(within: Locator, words: string): Promise<void> {
  await expect(form(within).getByRole("textbox")).toHaveValue(words);
  await expect(form(within).getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
}

function caretAtEnd(field: Locator): Promise<boolean> {
  return field.evaluate((input) => {
    const area = input as HTMLTextAreaElement;
    return area.selectionStart === area.value.length && area.selectionEnd === area.value.length;
  });
}

async function followTheThird(page: Page): Promise<void> {
  await documentEditor(page).getByRole("link", { exact: true, name: THIRD }).click();
  await expect.poll(() => new URL(page.url()).hash).toBe("#b-r3");
  await expect(
    documentEditor(page).getByText(
      "A press opens the whole thread, and the list keeps the pages it drew."
    )
  ).toBeInViewport();
}

async function repliesTo(id: string): Promise<string[]> {
  return ((await getComment(id)).replies ?? []).map(({ body }) => body);
}

function visibleCards(page: Page): Promise<string[]> {
  return marginShell(page)
    .locator("[data-margin-item]:visible")
    .evaluateAll((cards) =>
      cards.map((each) => each.getAttribute("data-margin-item") ?? "").sort()
    );
}

for (const width of [1440, 390]) {
  // SLOW(>=2s): a refused send in the Spec's margin, then a link between requirements of the Spec.
  test(`on the new page closing Details keeps it closed at another requirement of the same Spec at ${width} px`, async ({
    page,
  }) => {
    const seeded = await seed();
    await linkTheThird(seeded);
    const words = "Keep this reply while I read another requirement.";
    await onTheSpec(page, width, seeded.path);
    const thread = page.getByRole("dialog", { exact: true, name: "Thread" });
    const details = page.getByRole("dialog", { exact: true, name: "Details" });
    await openDetails(page);
    const drawer = width === 390 ? thread : marginShell(page);
    const opened = await openCard(marginShell(page), seeded.text, drawer);
    await refuseReply(page, seeded.key, opened, words);
    await expect(detailsControl(page)).toHaveAttribute("aria-expanded", "true");

    if (width === 390) {
      await expect(thread).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(thread).toBeHidden();
      await expect(details).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(details).toBeHidden();
      await expect(thread).toBeHidden();
    } else {
      await closeDetails(page);
    }
    await expect(detailsControl(page)).toHaveAttribute("aria-expanded", "false");

    await followTheThird(page);
    await expect(detailsControl(page)).toHaveAttribute("aria-expanded", "false");
    await expect(drawer).toBeHidden();
    await expect(details).toBeHidden();
  });
}

// SLOW(>=2s): a refused send, a load of a card's address and a link in the same Spec.
test("on the new page Details that a card's address opened stays closed at another requirement of its Spec", async ({
  page,
}) => {
  const seeded = await seed();
  await linkTheThird(seeded);
  const words = "Keep this reply after I close its card.";
  await onTheSpec(page, 1440, seeded.path);
  await openDetails(page);
  await refuseReply(page, seeded.key, await openCard(marginShell(page), seeded.text), words);

  await page.goto(`${seeded.path}?mark=${seeded.text}`);
  await expect(detailsControl(page)).toHaveAttribute("aria-expanded", "true");
  await expectRefused(card(marginShell(page), seeded.text), words);
  await closeDetails(page);

  await followTheThird(page);
  await expect(detailsControl(page)).toHaveAttribute("aria-expanded", "false");
  await expect(marginShell(page)).toBeHidden();
});

// SLOW(>=2s): a refused send, then the Spec's comments held until the reader has moved on.
test("on the new page late comments leave a closed Details closed, with the refused reply in it", async ({
  page,
}) => {
  const seeded = await seed();
  await linkTheThird(seeded);
  const words = "Keep this reply until I open Details.";
  await onTheSpec(page, 1440, seeded.path);
  await openDetails(page);
  await refuseReply(page, seeded.key, await openCard(marginShell(page), seeded.text), words);

  const path = `/api/v1/issues/${seeded.key}/comments`;
  const gate = Promise.withResolvers<void>();
  let held = 0;
  await page.route(
    (url) => url.pathname === path,
    async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      held += 1;
      await gate.promise;
      return route.fallback();
    }
  );
  const traffic = watchApiRequests(page);
  try {
    await page.goto(seeded.path);
    await expect.poll(() => held).toBeGreaterThan(0);
    await expect(documentEditor(page)).toContainText(COMMENTED);
    await openDetails(page);
    await closeDetails(page);
    await followTheThird(page);

    gate.resolve();
    await expectQueriesSettled(page, traffic, async () => {
      await expect(card(page, seeded.text)).toHaveCount(1);
    });
    await expect(detailsControl(page)).toHaveAttribute("aria-expanded", "false");
    await expect(marginShell(page)).toBeHidden();
    await detailsControl(page).click();
    await expect(marginShell(page), "Details is not open").toBeVisible();
    await expectRefused(card(marginShell(page), seeded.text), words);
  } finally {
    gate.resolve();
  }
});

// SLOW(>=2s): a resolved thread, a refused send to it, and the retry landing while the reader types.
test("on the new page a retried reply that reopens its thread leaves the reader's other answer alone", async ({
  page,
}) => {
  const seeded = await seed();
  await resolveComment(seeded.text, { login: "bob" });
  const words = "Send this reply to the resolved thread.";
  const path = `/api/v1/issues/${seeded.key}/comments`;
  await onTheSpec(page, 1440, seeded.path);
  await openDetails(page);
  const drawer = marginShell(page);
  const resolved = drawer.getByRole("region", { exact: true, name: "Resolved" });
  const anchored = drawer.getByRole("region", { exact: true, name: "Anchored comments" });
  await drawer.getByRole("button", { name: /^Resolved \(\d+\)$/ }).click();
  const thread = await openCard(resolved, seeded.text);
  await refuseReply(page, seeded.key, thread, words);

  const gate = Promise.withResolvers<void>();
  let held = 0;
  await page.route(
    (url) => url.pathname === path,
    async (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      held += 1;
      await gate.promise;
      return route.fallback();
    }
  );
  try {
    await form(thread).getByRole("button", { exact: true, name: "Retry" }).click();
    await expect.poll(() => held, { message: "Retry sent one held POST" }).toBe(1);
    const answer = card(drawer, seeded.open).getByRole("textbox", {
      exact: true,
      name: "Your answer",
    });
    const first = "I started this answer";
    const rest = " while the reply reopened its thread.";
    await answer.click();
    await page.keyboard.type(first);
    await expect(answer).toHaveValue(first);

    const sent = answerTo(page, "POST", path);
    gate.resolve();
    expect((await sent).status()).toBe(201);
    await expect.poll(() => repliesTo(seeded.text)).toContain(words);
    await expect(card(anchored, seeded.text).getByText(words, { exact: true })).toBeVisible();
    await nextFrames(page);
    await expect(answer).toBeFocused();
    await page.keyboard.type(rest);
    await expect(answer).toHaveValue(first + rest);
  } finally {
    gate.resolve();
  }
});

// SLOW(>=2s): the Spec with Details open, and a sent reply that moves its thread.
test("on the new page a reply that reopens a resolved thread leaves the reader in its reply box", async ({
  page,
}) => {
  const seeded = await seed();
  await resolveComment(seeded.text, { login: "bob" });
  await onTheSpec(page, 1440, seeded.path);
  await openDetails(page);
  const drawer = marginShell(page);
  await drawer.getByRole("button", { name: /^Resolved \(\d+\)$/ }).click();
  const thread = await openCard(drawer, seeded.text);
  const field = form(thread).getByRole("textbox");
  await field.click();
  await expect(field).toBeFocused();
  const words = "The tie needs one more look.";
  await page.keyboard.type(words);
  await page.keyboard.press("Control+Enter");

  const anchored = drawer.getByRole("region", { exact: true, name: "Anchored comments" });
  await expect(card(anchored, seeded.text).getByText(words, { exact: true })).toBeVisible();
  await expect(field).toHaveValue("");
  await expect(field).toBeEditable();
  await nextFrames(page);
  await expect(field).toBeFocused();
  await page.keyboard.type("next words");
  await expect(field).toHaveValue("next words");
});

// SLOW(>=2s): a refused send, then another card picked in the real list.
test("on the new page selecting another Spec thread leaves the Details list open", async ({
  page,
}) => {
  const seeded = await seed();
  const words = "Keep the list when I open the other thread.";
  await onTheSpec(page, 1440, seeded.path);
  await openDetails(page);
  const drawer = marginShell(page);
  await refuseReply(page, seeded.key, await openCard(drawer, seeded.text), words);
  const other = card(drawer, seeded.agentText);
  const select = other.getByRole("button", { name: /This count needs the events read/ });
  await expect(select).toHaveAttribute("aria-expanded", "false");
  const before = await visibleCards(page);
  expect(before).toEqual(expect.arrayContaining([seeded.text, seeded.agentText, seeded.open]));

  await select.click();
  await expect(other.getByRole("button", { exact: true, name: "Resolve" })).toBeVisible();
  await expect(drawer).toBeVisible();
  await expect.poll(() => visibleCards(page)).toEqual(before);
});

// SLOW(>=2s): the Spec's real highlight, clicked with Details closed.
test("on the new page clicking the highlight of a refused reply reopens Details in the Spec editor", async ({
  page,
}) => {
  const seeded = await seed();
  const mark = (await getComment(seeded.text)).comment.anchor?.mark_id;
  if (!mark) throw new Error("the commented words have no editor highlight");
  const words = "Keep these words until I click the highlight.";
  await onTheSpec(page, 1440, seeded.path);
  await openDetails(page);
  const drawer = marginShell(page);
  const thread = await openCard(drawer, seeded.text);
  await refuseReply(page, seeded.key, thread, words);

  await expectMark(page, mark, "merges them by last activity");
  await closeDetails(page);
  await expect(documentEditor(page)).toBeVisible();
  await expect(detailsControl(page)).toHaveAttribute("aria-expanded", "false");
  await expect(drawer).toBeHidden();

  await markSpan(page, mark).first().click();
  await expect(detailsControl(page)).toHaveAttribute("aria-expanded", "true");
  await expect(drawer).toBeVisible();
  await expectRefused(card(drawer, seeded.text), words);
  await expect(card(drawer, seeded.agentText)).toBeVisible();
});

// SLOW(>=2s): a live deletion of the commented paragraph, then of its requirement, with a draft open.
test("on the new page a margin reply stays focused when its commented paragraph is deleted", async ({
  page,
}) => {
  const seeded = await seed();
  await editArtifact(
    seeded.artifact,
    { ops: [{ after: `block:${seeded.paragraph}`, markdown: SIBLING, op: "insert" }] },
    WRITER
  );
  const traffic = watchApiRequests(page);
  await onTheSpec(page, 1440, seeded.path);
  await expect(documentEditor(page)).toContainText(SIBLING);
  await openDetails(page);
  const thread = await openCard(marginShell(page), seeded.text);
  const field = form(thread).getByRole("textbox");
  await field.click();
  await expect(field).toBeFocused();
  const first = "Keep this draft";
  const rest = " after the paragraph is gone.";
  await page.keyboard.type(first);
  await expect(field).toHaveValue(first);
  await field.evaluate((input) => input.setAttribute("data-test-kept-draft", ""));

  await editArtifact(seeded.artifact, { ops: [{ block: seeded.paragraph, op: "delete" }] }, WRITER);
  await expectQueriesSettled(page, traffic, async () => {
    await expect(documentEditor(page).getByText(COMMENTED, { exact: true })).toHaveCount(0);
    await expect(documentEditor(page)).toContainText(SIBLING);
  });
  await expect(
    marginShell(page)
      .getByRole("region", { exact: true, name: "Discussion" })
      .locator(`[data-margin-item="${seeded.text}"]`)
  ).toHaveCount(1);
  await expect(field).toBeFocused();
  await expect(field).toHaveAttribute("data-test-kept-draft", "");
  await expect.poll(() => caretAtEnd(field)).toBe(true);
  await page.keyboard.type(rest);
  await expect(field).toHaveValue(first + rest);

  await editArtifact(seeded.artifact, { ops: [{ block: "r1", op: "delete" }] }, WRITER);
  await expectQueriesSettled(page, traffic, async () => {
    await expect(documentEditor(page)).not.toContainText(SIBLING);
  });
  await expect(field).toBeFocused();
  await expect(field).toHaveAttribute("data-test-kept-draft", "");
  await expect.poll(() => caretAtEnd(field)).toBe(true);
  await page.keyboard.type(" Still typing.");
  await expect(field).toHaveValue(`${first}${rest} Still typing.`);
});
