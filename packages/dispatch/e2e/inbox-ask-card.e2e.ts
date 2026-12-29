/** @stack real the card draws the server's ask, its thread, its issue and its approval request */
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { dragDividerTo, inboxPane, readingView, selectRow } from "./inbox-pane";
import { expect, type Locator, type Page, test } from "./test";

const INBOX = "/?assignee=everyone";
const agent = { actor: { id: "e2e-ask-card", kind: "session" as const }, as: "agent" as const };
const QUESTION = "Should the mirror keep retrying a refused lease, or hand it back at once?";
const OPTIONS = [
  { description: "The mirror retries for up to 60 seconds.", label: "Keep retrying" },
  { description: "The mirror asks again on its next cycle.", label: "Hand back at once" },
];
const ALICE_ASKS = "Step 2 says about 25 minutes. Is that measured?";
const AGENT_ANSWERS = "Measured on staging last Thursday: 23 minutes.";
const SPEC_HEADING = "Ledger cluster move";

interface Box {
  readonly bottom: number;
  readonly height: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

async function boxOf(locator: Locator, what: string): Promise<Box> {
  await expect(locator, what).toBeVisible();
  const box = await locator.boundingBox();
  if (box === null) throw new Error(`${what} is not drawn`);
  return {
    bottom: box.y + box.height,
    height: box.height,
    left: box.x,
    right: box.x + box.width,
    top: box.y,
  };
}

async function openCard(page: Page, width: number, id: string): Promise<Locator> {
  await page.setViewportSize({ height: 900, width });
  await page.goto(INBOX);
  await selectRow(page, id);
  const card = (width >= 1024 ? inboxPane(page) : readingView(page)).locator(
    "article[data-ask-card]"
  );
  await expect(
    card.locator("[data-ask-card-head]"),
    "the card's head inside its frame"
  ).toBeVisible();
  return card;
}

async function seedQuestion(): Promise<{ id: string; key: string }> {
  await createProject({ key: "CARD", name: "Card" });
  const issue = await createIssue({
    project: "CARD",
    spec: `# Lease mirror\n\nThe mirror retries refused leases.\n`,
    title: "Lease mirror: hand a refused lease back",
  });
  await patchIssue(issue.key, { priority: 1 });
  const ask = await createAsk(issue.key, { options: OPTIONS, question: QUESTION }, agent);
  return { id: ask.id, key: issue.key };
}

async function seedApproval(): Promise<{ id: string }> {
  await createProject({ key: "LDG", name: "Ledger" });
  const issue = await createIssue({
    project: "LDG",
    spec: `# ${SPEC_HEADING}\n\nThe mirror moves first and the ledger one day later.\n`,
    title: "Ledger cluster move",
  });
  const { ask } = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The mirror-first plan." }, agent)
  );
  await createComment(issue.key, { ask_id: ask.id, body: ALICE_ASKS }, { login: "alice" });
  await createComment(issue.key, { ask_id: ask.id, body: AGENT_ANSWERS }, agent);
  return { id: ask.id };
}

// SLOW(>=2s): one question seeded, its card read at 1440 with the sidebar shown, then hidden.
test("the card head names the issue first, then priority, urgency, status and actions, with the kind at its top right, and is one 44 px line once the card is 44 rem wide", async ({
  page,
}) => {
  const { id } = await seedQuestion();
  const card = await openCard(page, 1440, id);
  const head = card.locator("[data-ask-card-head]");
  const parts = {
    issue: head.locator("[data-ask-head-issue]"),
    kind: head.locator("[data-ask-kind]"),
    more: head.locator("[data-ask-more]"),
    priority: head.locator("[data-ask-head-priority]"),
    snooze: head.locator("[data-inbox-snooze]"),
    status: head.locator("[data-ask-head-status]"),
    urgency: head.locator("[data-ask-head-urgency]"),
  };
  const order = ["issue", "priority", "urgency", "status", "snooze", "more"] as const;
  const inDocument = await head.evaluate((root) =>
    [
      "[data-ask-head-issue]",
      "[data-ask-head-priority]",
      "[data-ask-head-urgency]",
      "[data-ask-head-status]",
      "[data-inbox-snooze]",
      "[data-ask-more]",
    ].map((selector) => {
      const all = [...root.querySelectorAll("*")];
      const found = root.querySelector(selector);
      return found === null ? -1 : all.indexOf(found);
    })
  );
  expect(
    inDocument.every((at) => at >= 0),
    "every head part is drawn"
  ).toBe(true);
  expect(
    [...inDocument].sort((a, b) => a - b),
    "the head's reading order"
  ).toEqual(inDocument);

  const measure = async () => {
    const boxes: Record<string, Box> = {};
    for (const [name, part] of Object.entries(parts)) boxes[name] = await boxOf(part, name);
    return { boxes, head: await boxOf(head, "the card head") };
  };
  const narrow = await measure();
  const padRight = await head.evaluate((root) =>
    Number.parseFloat(getComputedStyle(root).paddingRight)
  );
  const kind = narrow.boxes.kind;
  const issue = narrow.boxes.issue;
  if (kind === undefined || issue === undefined) throw new Error("the head lost a part");
  expect(
    Math.abs(narrow.head.right - padRight - kind.right),
    "the kind at the right edge"
  ).toBeLessThanOrEqual(1);
  expect(
    Math.abs(kind.top + kind.height / 2 - (issue.top + issue.height / 2)),
    "the kind on the issue's line"
  ).toBeLessThanOrEqual(2);
  for (let at = 1; at < order.length - 1; at++) {
    const before = narrow.boxes[order[at] ?? ""];
    const after = narrow.boxes[order[at + 1] ?? ""];
    if (before === undefined || after === undefined) throw new Error("the head lost a part");
    expect(after.left, `${order[at + 1]} after ${order[at]}`).toBeGreaterThan(before.left);
  }

  await page.getByRole("button", { name: "Hide sidebar" }).click();
  await dragDividerTo(page, 0);
  await expect
    .poll(async () => (await boxOf(head, "the card head")).height, {
      message: "the head of a card 44 rem wide is one 44 px line",
    })
    .toBe(44);
  const wide = await measure();
  for (const [name, box] of Object.entries(wide.boxes)) {
    expect(box.top, `${name} inside the one line`).toBeGreaterThanOrEqual(wide.head.top);
    expect(box.bottom, `${name} inside the one line`).toBeLessThanOrEqual(wide.head.bottom);
  }
});

// SLOW(>=2s): one question seeded, its card read at first sight and once the page is idle.
test("the question and its first option stay where they are first drawn once the page's reads land", async ({
  page,
}) => {
  const { id } = await seedQuestion();
  const card = await openCard(page, 1440, id);
  const question = card.locator("[data-ask-question]");
  const firstOption = card.locator("[data-ask-option]").first();
  const drawn = [
    await boxOf(question, "the question"),
    await boxOf(firstOption, "the first option"),
  ];
  await page.waitForLoadState("networkidle");
  await page.waitForTimeout(1000);
  const landed = [
    await boxOf(question, "the question"),
    await boxOf(firstOption, "the first option"),
  ];
  expect(landed.map((box) => box.top)).toEqual(drawn.map((box) => box.top));
});

// SLOW(>=2s): one approval request seeded, its document reads held while the card is drawn, then let go.
test("an approval's request, conversation and Approve stay where they are drawn while its document lands", async ({
  page,
}) => {
  const { id } = await seedApproval();
  const { promise: held, resolve: release } = Promise.withResolvers<void>();
  await page.route("**/api/v1/artifacts/**", async (route) => {
    await held;
    await route.continue();
  });
  const card = await openCard(page, 1440, id);
  const parts = [
    card.locator("[data-ask-question]"),
    card.getByText(ALICE_ASKS),
    card.locator("[data-approval-request-approve]"),
  ];
  const drawn: number[] = [];
  for (const part of parts) drawn.push((await boxOf(part, `${part}`)).top);
  release();
  await expect(
    card.locator("[data-ask-documents]").getByRole("heading", { name: SPEC_HEADING })
  ).toBeVisible();
  await page.waitForTimeout(1000);
  const landed: number[] = [];
  for (const part of parts) landed.push((await boxOf(part, `${part}`)).top);
  expect(landed).toEqual(drawn);
});

for (const width of [1440, 1024, 390]) {
  // SLOW(>=2s): one approval request with two replies seeded, then read at one width.
  test(`at ${width} px an approval reads its request, its conversation, then its document, with Approve, Request changes, Reply and the note inside the card`, async ({
    page,
  }) => {
    const { id } = await seedApproval();
    const card = await openCard(page, width, id);
    const documents = card.locator("[data-ask-documents]");
    await expect(documents.getByRole("heading", { name: SPEC_HEADING })).toBeVisible();
    const request = await boxOf(card.locator("[data-ask-question]"), "the request");
    const reply = await boxOf(card.getByText(ALICE_ASKS), "the conversation");
    const document = await boxOf(documents, "the document");
    expect(reply.top, "the conversation under the request").toBeGreaterThan(request.bottom);
    expect(document.top, "the document under the conversation").toBeGreaterThan(reply.bottom);

    const frame = await boxOf(card, "the card");
    const controls = [
      card.locator("[data-approval-request-approve]"),
      card.locator("[data-ask-request-changes]"),
      card.getByRole("button", { exact: true, name: "Reply" }),
      card.getByRole("textbox", { name: "Note (optional)" }),
    ];
    for (const control of controls) {
      const box = await boxOf(control, `${control}`);
      expect(box.left, `${control} inside the card`).toBeGreaterThanOrEqual(frame.left);
      expect(box.right, `${control} inside the card`).toBeLessThanOrEqual(frame.right);
      expect(box.top, `${control} inside the card`).toBeGreaterThanOrEqual(frame.top);
      expect(box.bottom, `${control} inside the card`).toBeLessThanOrEqual(frame.bottom);
    }
  });
}

// SLOW(>=2s): one approval request with a short document seeded, then read at 1440.
test("an approval card with a short document ends where its answer area ends", async ({ page }) => {
  const { id } = await seedApproval();
  const card = await openCard(page, 1440, id);
  await page.setViewportSize({ height: 1400, width: 1440 });
  await expect(
    card.locator("[data-ask-documents]").getByRole("heading", { name: SPEC_HEADING })
  ).toBeVisible();
  const foot = card.locator("[data-ask-pinned-answer]");
  await expect
    .poll(
      async () =>
        (await boxOf(card, "the card")).bottom - (await boxOf(foot, "the answer area")).bottom,
      { message: "the card ends at its answer area and its own padding" }
    )
    .toBeLessThanOrEqual(24);
  const column = await boxOf(page.getByTestId("inbox-pane-scroller"), "the reading column");
  expect(
    (await boxOf(card, "the card")).bottom,
    "the card leaves the rest of the column empty"
  ).toBeLessThan(column.bottom - 40);
});

// SLOW(>=2s): one approval request seeded, then read at 1280, 1024 and 1023.
test("an approval card offers the same actions at 1280, 1024 and 1023 px", async ({ page }) => {
  const { id } = await seedApproval();
  const named: Record<number, string[]> = {};
  for (const width of [1280, 1024, 1023]) {
    const card = await openCard(page, width, id);
    await expect(card.locator("[data-approval-request-approve]")).toBeVisible();
    named[width] = (
      await card
        .locator("[data-ask-card-head] button, [data-ask-pinned-answer] button")
        .evaluateAll((all) =>
          all.map((one) => one.getAttribute("aria-label") ?? one.textContent?.trim() ?? "")
        )
    ).sort();
  }
  expect(named[1024], "1024 px against 1280 px").toEqual(named[1280]);
  expect(named[1023], "1023 px against 1280 px").toEqual(named[1280]);
});

// SLOW(>=2s): one question seeded, then read at 390 and at 1440 with a badge put in its place.
test("a rewrite badge in the asker's line moves nothing: below 768 px it takes the place of asked and the time, at 1440 it stands after them", async ({
  page,
}) => {
  const { id } = await seedQuestion();
  for (const width of [390, 1440]) {
    const card = await openCard(page, width, id);
    const spots = async () => ({
      name: await boxOf(card.locator("[data-byline-name]"), "the asker"),
      question: await boxOf(card.locator("[data-ask-question]"), "the question"),
    });
    const asked = card.locator("[data-byline-asked]");
    const before = await spots();
    await expect(asked).toBeVisible();
    await card.locator("[data-byline-badge]").evaluate((slot) => {
      const pill = document.createElement("span");
      pill.textContent = "Rewritten";
      slot.append(pill);
    });
    if (width < 768) await expect(asked).toBeHidden();
    else await expect(asked).toBeVisible();
    expect(await spots(), `${width} px with the badge`).toEqual(before);
  }
});

// SLOW(>=2s): one approval request seeded, then three and seven lines typed into its note.
test("the note box of a held answer area starts at one line and grows upward from typing, its buttons where they are", async ({
  page,
}) => {
  const { id } = await seedApproval();
  const card = await openCard(page, 1440, id);
  await expect(
    card.locator("[data-ask-documents]").getByRole("heading", { name: SPEC_HEADING })
  ).toBeVisible();
  const box = card.getByRole("textbox", { name: "Note (optional)" });
  const approve = card.locator("[data-approval-request-approve]");
  const empty = await boxOf(box, "the note box");
  const button = await boxOf(approve, "Approve");
  expect(empty.height, "one line").toBeLessThanOrEqual(46);
  await box.click();
  await page.keyboard.type("The rollback step names no owner.");
  for (const line of ["Step 4 says 25 minutes.", "Approve once both are in."]) {
    await page.keyboard.press("Shift+Enter");
    await page.keyboard.type(line);
  }
  const typed = await boxOf(box, "the note box");
  expect(typed.height, "three lines").toBeGreaterThan(empty.height + 20);
  expect(typed.bottom, "the box grows upward").toBeCloseTo(empty.bottom, 0);
  expect((await boxOf(approve, "Approve")).top).toBeCloseTo(button.top, 0);
  for (let line = 0; line < 4; line++) {
    await page.keyboard.press("Shift+Enter");
    await page.keyboard.type(`More line ${line + 1}.`);
  }
  const full = await boxOf(box, "the note box");
  expect(full.height, "the box stops at its old height and scrolls").toBeLessThanOrEqual(96);
  expect(await box.evaluate((field) => field.scrollHeight > field.clientHeight)).toBe(true);
  expect((await boxOf(approve, "Approve")).top).toBeCloseTo(button.top, 0);
});

for (const width of [1440, 390]) {
  // SLOW(>=2s): an issue with a spec and a Verification document, one request for both, read at one width.
  test(`at ${width} px a request for two documents names both with their states, and each name opens its document`, async ({
    page,
  }) => {
    await createProject({ key: "TWO", name: "Two documents" });
    const issue = await createIssue({
      project: "TWO",
      spec: "# Spec\n\n:::requirement{#keeps-messages}\nDispatch keeps each message for 72 hours.\n:::\n",
      title: "A spec with Verification",
    });
    await createIssueArtifact(
      issue.key,
      {
        content:
          "# Verification\n\n:::check{#keeps-messages-check}\nDispatch keeps each message for 72 hours.\n:::\n",
        name: "verification.md",
      },
      agent
    );
    const { ask } = withOpenedAsk(
      await requestApproval(issue.primary_artifact_id, { include_verification: true }, agent)
    );
    const card = await openCard(page, width, ask.id);
    const named = card.locator("[data-request-document]");
    await expect(named).toHaveCount(2);
    await expect(named.nth(0)).toContainText("spec.md");
    await expect(named.nth(1)).toContainText("verification.md");
    for (const one of [named.nth(0), named.nth(1)]) {
      await expect(one).toContainText(/v\d/);
      await expect(one).toContainText("Awaiting approval");
    }
    for (const [at, heading] of [
      [1, "Verification"],
      [0, "Spec"],
    ] as const) {
      const link = named.nth(at).getByRole("link");
      await expect(link).toBeVisible();
      await link.click();
      await expect(page.getByRole("heading", { level: 1, name: heading }).first()).toBeVisible();
      await page.goBack();
      await expect(card.locator("[data-request-document]")).toHaveCount(2);
    }
  });
}
