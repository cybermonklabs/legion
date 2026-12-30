/** @stack real the card draws the server's ask, its thread, its issue and its approval request */
import { type FakeSession, setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getAsk,
  getInbox,
  latestVersion,
  patchIssue,
  renameArtifact,
  requestApproval,
  reviewArtifact,
  rewriteAsk,
  snoozeAsk,
  withOpenedAsk,
} from "./api";
import { badgeOf, rewriteRule, rewriteText } from "./ask-card";
import { CARD_PARTS, drawnParts, expectOnePlaceEach, settledParts, watchParts } from "./card-parts";
import { recordClipboard } from "./clipboard";
import { releaseModelCalls, setModelRules } from "./fake-model-helpers";
import { listOf, listTrigger, pickFromList } from "./filters";
import { expectNoteOverTheHead, expectWholeReason, headBand } from "./head-note";
import {
  DONE,
  dragDividerTo,
  headControls,
  inboxPane,
  inboxRow,
  openCardMore,
  readingView,
  selectRow,
} from "./inbox-pane";
import { headRoom } from "./inbox-pane-scroll";
import { asSession, replyRowId, seedAskThread, THREAD_SESSION } from "./inbox-threads";
import { TYPEFACE } from "./issue-page-typeface";
import { openInboxDrawer } from "./pick-writes";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, type Locator, type Page, type Route, test } from "./test";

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

function twoFrames(page: Page): Promise<unknown> {
  return page.evaluate(
    () =>
      new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(() => done(null))))
  );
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

async function seedApproval({
  specApproved = false,
  withVerification = false,
} = {}): Promise<{ id: string }> {
  await createProject({ key: "LDG", name: "Ledger" });
  const issue = await createIssue({
    project: "LDG",
    spec: `# ${SPEC_HEADING}\n\nThe mirror moves first and the ledger one day later.\n`,
    title: "Ledger cluster move",
  });
  const spec = issue.primary_artifact_id;
  if (withVerification) {
    await createIssueArtifact(
      issue.key,
      { content: "# Verification\n\nThe ledger reads each lease once.\n", name: "verification.md" },
      agent
    );
  }
  if (specApproved) await reviewArtifact(spec, { state: "approved" }, { login: "alice" });
  const { ask } = withOpenedAsk(
    await requestApproval(
      spec,
      { include_verification: withVerification, summary: "The mirror-first plan." },
      agent
    )
  );
  await createComment(issue.key, { ask_id: ask.id, body: ALICE_ASKS }, { login: "alice" });
  await createComment(issue.key, { ask_id: ask.id, body: AGENT_ANSWERS }, agent);
  return { id: ask.id };
}

// SLOW(>=2s): one question seeded, its card read at 1440 with the sidebar shown, then hidden.
test("the card head names the issue first, then priority, urgency, status and actions, with the kind, Previous, Next and the list button at its top right, and is one 44 px line once the card is 44 rem wide", async ({
  page,
}) => {
  const { id } = await seedQuestion();
  const card = await openCard(page, 1440, id);
  const head = card.locator("[data-ask-card-head]");
  const line = card.locator("[data-pane-head]");
  const parts = {
    issue: head.locator("[data-ask-head-issue]"),
    kind: head.locator("[data-ask-kind]"),
    list: line.getByRole("button", { exact: true, name: "Hide the list" }),
    more: head.locator("[data-ask-more]"),
    next: line.getByRole("button", { exact: true, name: "Next item" }),
    previous: line.getByRole("button", { exact: true, name: "Previous item" }),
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
    return { boxes, head: await boxOf(line, "the head's first line") };
  };
  const narrow = await measure();
  const padRight = await line.evaluate((root) =>
    Number.parseFloat(getComputedStyle(root.firstElementChild ?? root).paddingRight)
  );
  const part = (name: keyof typeof parts): Box => {
    const box = narrow.boxes[name];
    if (box === undefined) throw new Error(`the head lost ${name}`);
    return box;
  };
  const issue = part("issue");
  const list = part("list");
  expect(
    Math.abs(narrow.head.right - padRight - list.right),
    "the list button at the right edge"
  ).toBeLessThanOrEqual(1);
  const rightEnd = [
    ["the kind", part("kind")],
    ["Previous", part("previous")],
    ["Next", part("next")],
    ["the list button", list],
  ] as const;
  for (let at = 1; at < rightEnd.length; at++) {
    const [beforeName, before] = rightEnd[at - 1] ?? rightEnd[0];
    const [afterName, after] = rightEnd[at] ?? rightEnd[0];
    expect(after.left, `${afterName} after ${beforeName}`).toBeGreaterThanOrEqual(
      before.right - 0.5
    );
  }
  for (const [name, box] of rightEnd) {
    expect(
      Math.abs(box.top + box.height / 2 - (issue.top + issue.height / 2)),
      `${name} on the issue's line`
    ).toBeLessThanOrEqual(2);
  }
  for (let at = 1; at < order.length - 1; at++) {
    const before = narrow.boxes[order[at] ?? ""];
    const after = narrow.boxes[order[at + 1] ?? ""];
    if (before === undefined || after === undefined) throw new Error("the head lost a part");
    expect(after.left, `${order[at + 1]} after ${order[at]}`).toBeGreaterThan(before.left);
  }

  await page.getByRole("button", { name: "Hide sidebar" }).click();
  await dragDividerTo(page, 0);
  await expect
    .poll(async () => (await boxOf(line, "the head's first line")).height, {
      message: "the head of a card 44 rem wide is one 44 px line",
    })
    .toBe(44);
  const wide = await measure();
  for (const [name, box] of Object.entries(wide.boxes)) {
    expect(box.top, `${name} inside the one line`).toBeGreaterThanOrEqual(wide.head.top);
    expect(box.bottom, `${name} inside the one line`).toBeLessThanOrEqual(wide.head.bottom);
  }
});

for (const name of ["Priority", "Snooze", "More"] as const) {
  // SLOW(>=2s): one question seeded, its column taken across 44 rem and back with a head control focused, then open.
  test(`the head's ${name} keeps the focus and its open menu while the column crosses the width of a one-line head`, async ({
    page,
  }) => {
    const { id, key } = await seedQuestion();
    const card = await openCard(page, 1440, id);
    await page.getByRole("button", { name: "Hide sidebar" }).click();
    await dragDividerTo(page, 0);
    const head = card.locator("[data-ask-card-head]");
    const control = {
      More: head.locator("[data-ask-more]"),
      Priority: listTrigger(head, `Priority of ${key}`),
      Snooze: listTrigger(head, new RegExp(`^Snooze ${key}\\b`)),
    }[name];
    const cross = async (width: number, lines: number) => {
      await page.setViewportSize({ height: 900, width });
      await expect(
        card.locator("[data-pane-head-second]"),
        `at ${width} px the head stands on ${lines} line(s)`
      ).toHaveCount(lines - 1);
      await twoFrames(page);
      const line = await boxOf(card.locator("[data-pane-head-line]"), "the head's first line");
      expect(line.height, `at ${width} px the first line's height`).toBe(44);
      const frame = await boxOf(card, `the card at ${width} px`);
      expect(line.top - frame.top, `at ${width} px the first line opens the card`).toBe(1);
      const stands = await boxOf(control, `${name} at ${width} px`);
      const over = (stands.top + stands.bottom) / 2 < line.bottom;
      expect(over, `at ${width} px ${name} stands on the first line`).toBe(lines === 1);
    };
    await cross(1440, 1);

    await control.focus();
    for (const [width, lines] of [
      [1024, 2],
      [1440, 1],
    ] as const) {
      await cross(width, lines);
      await expect.soft(control, `${name} keeps the focus at ${width} px`).toBeFocused();
    }

    await control.click();
    const menu = name === "More" ? head.locator("[data-ask-more-menu]") : listOf(control).first();
    await expect(menu, `${name} opens`).toBeVisible();
    for (const [width, lines] of [
      [1024, 2],
      [1440, 1],
    ] as const) {
      await cross(width, lines);
      await expect(menu, `${name} is open at ${width} px`).toBeVisible();
      const under = await boxOf(menu, `${name}'s menu at ${width} px`);
      const from = await boxOf(control, `${name} at ${width} px`);
      expect(
        Math.abs(under.top - from.bottom),
        `${name}'s menu hangs from it at ${width} px`
      ).toBeLessThanOrEqual(60);
      expect(under.right, `${name}'s menu is on the screen at ${width} px`).toBeLessThanOrEqual(
        width
      );
    }
    await page.keyboard.press("Escape");
    await expect(menu, `Escape shuts ${name}`).toBeHidden();
    await expect(control, `Escape leaves the focus on ${name}`).toBeFocused();
  });
}

// SLOW(>=2s): two approvals seeded, and the head of each read at 1024 px.
test("at 1024 px an approval's head keeps its kind in words beside a short issue title, and leaves half the head to a long one", async ({
  page,
}) => {
  await createProject({ key: "LEDGER", name: "Ledger" });
  const approvalOf = async (title: string): Promise<string> => {
    const issue = await createIssue({
      project: "LEDGER",
      spec: `# ${SPEC_HEADING}\n\nThe mirror moves first and the ledger one day later.\n`,
      title,
    });
    return withOpenedAsk(
      await requestApproval(issue.primary_artifact_id, { summary: "The mirror-first plan." }, agent)
    ).ask.id;
  };
  const short = "Dry-run flag spec";
  const long = "Move the ledger cluster to the mirror before the export window closes on Sunday";
  const shortId = await approvalOf(short);
  const longId = await approvalOf(long);
  const head = async (id: string) => {
    const band = (await openCard(page, 1024, id)).locator("[data-ask-card-head]");
    return {
      band,
      title: band.locator("[data-card-issue-title]"),
      word: band.locator("[data-ask-kind-word]"),
    };
  };

  const beside = await head(shortId);
  await expect(beside.title, "the short title is whole").toHaveText(short);
  await expect(beside.word).toHaveText("Approval request");
  await expect
    .poll(async () => (await boxOf(beside.word, "the kind's word")).height, {
      message: "the kind's word is drawn beside the short title",
    })
    .toBeGreaterThan(10);

  const under = await head(longId);
  await expect(under.title, "the long title is cut after a whole word").toHaveText(/ \S+…$/u);
  await expect
    .poll(async () => (await boxOf(under.word, "the kind's word")).height, {
      message: "the kind gives its word's room to the long title",
    })
    .toBeLessThanOrEqual(1);
  await expect
    .poll(
      () =>
        under.band.evaluate((band) => {
          const wide = (part: string) =>
            band.querySelector(part)?.getBoundingClientRect().width ?? Number.NaN;
          return wide("[data-card-issue-title]") / wide("[data-pane-head-line]");
        }),
      { message: "the long title keeps at least half the head" }
    )
    .toBeGreaterThanOrEqual(0.5);
});

async function questionAndFirstControl(
  card: Locator,
  at: string
): Promise<{ box: Box; part: Locator; what: string }[]> {
  const parts = [
    ["the question", card.locator("[data-ask-question]")],
    ["the first answer control", card.locator("[data-ask-option]").first()],
  ] as const;
  const drawn: { box: Box; part: Locator; what: string }[] = [];
  for (const [what, part] of parts)
    drawn.push({ box: await boxOf(part, `${at} ${what}`), part, what });
  return drawn;
}

for (const width of [1440, 1024, 390]) {
  // SLOW(>=2s): one question seeded, its snooze refused, and the refusal read with More opened over it.
  test(`at ${width} px a refused snooze lies over the head band with Retry and Discard, moves nothing and leaves More's Copy reference to the press`, async ({
    page,
  }) => {
    const { id, key } = await seedQuestion();
    const reason = "snoozed_until must be in the future, and this deployment refuses a past moment";
    await page.route(`**/api/v1/me/asks/${id}/snooze`, (route: Route) =>
      route.fulfill({
        body: JSON.stringify({ code: "INVALID_SNOOZE", error: reason }),
        contentType: "application/json",
        status: 400,
      })
    );
    const at = `at ${width} px`;
    const card = await openCard(page, width, id);
    const still = await questionAndFirstControl(card, at);
    await pickFromList(listTrigger(card, new RegExp(`^Snooze ${key}\\b`)), "Tomorrow");

    const note = card.locator("[data-ask-head-refusal]");
    const discard = note.getByRole("button", { exact: true, name: "Discard" });
    await expect(
      note.getByRole("button", { exact: true, name: "Retry" }),
      `${at} Retry`
    ).toBeVisible();
    await expect(discard, `${at} Discard`).toBeVisible();
    await expect(note, `${at} the refusal names its reason`).toContainText("snoozed_until");
    await expectNoteOverTheHead(page, card, at, still);

    await discard.click();
    await expect(discard, `${at} Discard clears the refusal`).toHaveCount(0);
  });
}

// SLOW(>=2s): six issues of one question each, every strip title read at 390 px.
function drawInAppTypeface(page: Page): Promise<unknown> {
  return page.addInitScript((family) => {
    document.addEventListener("DOMContentLoaded", () => {
      const drawn = document.createElement("style");
      drawn.textContent = `* { font-family: "${family}" !important; }`;
      document.head.append(drawn);
    });
  }, TYPEFACE);
}

test("at 390 px a short issue title that has the room stands whole in the head @phone", async ({
  page,
}) => {
  await drawInAppTypeface(page);
  await createProject({ key: "CARD", name: "Card" });
  const seeded: { id: string; title: string }[] = [];
  for (const title of ["Ledger", "Rollback", "Runbook", "Leases", "Release train", "Audit log"]) {
    const issue = await createIssue({ project: "CARD", title });
    const ask = await createAsk(issue.key, { options: OPTIONS, question: QUESTION }, agent);
    seeded.push({ id: ask.id, title });
  }
  for (const { id, title } of seeded) {
    await openCard(page, 390, id);
    const widths = await page.evaluate(async (family) => {
      await Promise.all(
        [400, 500].map((weight) => document.fonts.load(`${weight} 14px "${family}"`))
      );
      const context = document.createElement("canvas").getContext("2d");
      return [400, 500].map((weight) => {
        if (context === null) return 0;
        context.font = `${weight} 14px "${family}"`;
        return context.measureText("Release train").width;
      });
    }, TYPEFACE);
    expect(widths[1], "the medium weight is wider than the normal one").toBeGreaterThan(
      (widths[0] ?? 0) + 0.5
    );
    await twoFrames(page);
    await expect(
      readingView(page).locator("[data-inbox-reading-title] [data-card-issue-title]")
    ).toHaveText(title);
  }
});

for (const width of [1440, 1024]) {
  // SLOW(>=2s): two questions seeded, one marked, and the other's held foot read under the selection bar.
  test(`at ${width} px the selection bar leaves every control of the open card's foot free`, async ({
    page,
  }) => {
    const { id, key } = await seedQuestion();
    const other = await createAsk(
      key,
      { options: OPTIONS, question: "Which mirror first?" },
      agent
    );
    const card = await openCard(page, width, id);
    await page.locator(`[data-inbox-row="${other.id}"]`).getByRole("checkbox").check();
    const bar = await boxOf(page.locator('[aria-label="Selected rows"]'), "the selection bar");
    const foot = card.locator("[data-held-foot]");
    await expect
      .poll(async () => (await boxOf(foot, "the held foot")).bottom, {
        message: "the foot ends above the bar",
      })
      .toBeLessThanOrEqual(bar.top);
    await foot.getByRole("button", { exact: true, name: "Decline to answer" }).click();
    const shot = test.info().outputPath(`foot-over-bar-${width}.png`);
    await page.screenshot({ path: shot });
    await test.info().attach(`foot-over-bar-${width}`, { contentType: "image/png", path: shot });
  });
}

for (const width of [1440, 1024, 390]) {
  // SLOW(>=2s): one question seeded on an issue nobody holds, its assign write refused once, and More opened over the refusal.
  test(`at ${width} px a refused Assign to me lies over the head band, moves nothing and leaves More's Copy reference to the press`, async ({
    page,
  }) => {
    const { id, key } = await seedQuestion();
    await sql(`UPDATE issues SET assignee = '' WHERE key = ${sqlLiteral(key)}`);
    const reason = "the issue holds another assignee already, so this write stands down";
    let refused = false;
    await page.route(`**/api/v1/issues/${key}`, async (route: Route) => {
      if (route.request().method() !== "PATCH" || refused) return route.fallback();
      refused = true;
      await route.fulfill({ json: { code: "CONFLICT", error: reason }, status: 409 });
    });
    const at = `at ${width} px`;
    const card = await openCard(page, width, id);
    const still = await questionAndFirstControl(card, at);
    const name = `Assign ${key} to me`;
    const more = card.locator("[data-ask-card-head] [data-ask-more]").first();
    if (width < 768) {
      await more.click();
      await card.getByRole("menuitem", { exact: true, name }).click();
    } else await card.getByRole("button", { exact: true, name }).click();

    const note = card.locator("[data-ask-head-refusal]");
    await expect(note, `${at} the refusal names its reason`).toContainText("another assignee");
    await expect(note.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
    expect(refused).toBe(true);
    await expect(more, `${at} Assign to me shuts More`).toHaveAttribute("aria-expanded", "false");
    await expectNoteOverTheHead(page, card, at, still);
  });
}

// SLOW(>=2s): one question opened at 390 px three times: not snoozed, snoozed until a time, and snoozed until cleared.
test("at 390 px the question stands where it stood when its ask is snoozed, and the head says when it is back", async ({
  page,
}) => {
  const { id } = await seedQuestion();
  const card = await openCard(page, 390, id);
  const still = await questionAndFirstControl(card, "not snoozed");
  const head = await headBand(card);
  for (const [until, words] of [
    [
      new Date(Date.now() + 13 * 3_600_000 - 60_000).toISOString(),
      /^Snoozed: Back in 1[23] hours$/,
    ],
    ["9999-12-31T00:00:00.000Z", "Snoozed: Until you clear it"],
  ] as const) {
    await snoozeAsk(id, until);
    await page.goto(INBOX);
    const later = page.getByRole("button", { name: /^Snoozed \(1\)/ });
    const row = inboxRow(page, id);
    await expect(later.or(row).first()).toBeVisible();
    if (!(await row.isVisible())) await later.click();
    await selectRow(page, id);
    await expect(card.locator("[data-ask-card-head] [data-ask-snoozed]")).toHaveText(words);
    const snoozed = await questionAndFirstControl(card, String(words));
    expect(snoozed.map(({ box }) => box.top)).toEqual(still.map(({ box }) => box.top));
    const band = await headBand(card);
    expect(band.height, `${words}: the head keeps its height`).toBe(head.height);
    expect(
      await card
        .locator("[data-ask-card-head]")
        .first()
        .evaluate((element) => {
          const parts = [...element.querySelectorAll("button, [data-ask-snoozed], [data-ask-kind]")]
            .map((part) => part.getBoundingClientRect())
            .filter((box) => box.width > 0);
          return parts.some((box) => box.right > document.documentElement.clientWidth);
        }),
      `${words}: nothing of the head leaves the screen`
    ).toBe(false);
  }
});

const THREAD_HEAD_PARTS = [
  "[data-ask-head-issue]",
  "[data-ask-head-priority]",
  "[data-ask-head-status]",
  "[data-inbox-dismiss]",
  "[data-ask-more]",
  "[data-ask-kind]",
];

async function threadHead(pane: Locator): Promise<Record<string, number[]>> {
  const band = await headBand(pane);
  const parts = await pane
    .locator("[data-ask-card-head]")
    .first()
    .evaluate((head, names) => {
      const boxes: Record<string, number[]> = {};
      for (const name of names) {
        const box = head.querySelector(name)?.getBoundingClientRect();
        if (box !== undefined && box.width > 0) {
          boxes[name] = [Math.round(box.left), Math.round(box.top)];
        }
      }
      return boxes;
    }, THREAD_HEAD_PARTS);
  return { ...parts, "the head's top and height": [Math.round(band.top), Math.round(band.height)] };
}

async function expectThreadHeadStill(
  page: Page,
  width: number,
  id: string,
  landed: (pane: Locator) => Promise<void>
): Promise<void> {
  const gate = Promise.withResolvers<void>();
  await page.route(
    (url) => url.pathname === `/api/v1/asks/${id}`,
    async (route) => {
      await gate.promise;
      await route.fallback();
    }
  );
  await page.setViewportSize({ height: 900, width });
  await page.goto("/");
  await selectRow(page, replyRowId(id));
  const pane = width >= 1024 ? inboxPane(page) : readingView(page);
  const opening = pane.getByRole("status", { name: "Opening the thread" });
  await expect(opening).toBeVisible();
  const before = await threadHead(pane);
  expect(Object.keys(before), "the head before the read lands").toContain("[data-ask-more]");
  gate.resolve();
  await expect(opening).toHaveCount(0);
  await landed(pane);
  await twoFrames(page);
  const after = await threadHead(pane);
  expect
    .soft(
      Object.fromEntries(Object.entries(after).filter(([name]) => name in before)),
      "what the head drew before the read lands"
    )
    .toEqual(before);
}

for (const width of [1440, 1024, 390, 360]) {
  const phone = width < 1024 ? " @phone" : "";
  // SLOW(>=2s): one answered question's thread seeded, its read held while the head is measured, then let go.
  test(`at ${width} px the head of an answered question's thread stands still when its read lands${phone}`, async ({
    page,
  }) => {
    if (width < 1024) await drawInAppTypeface(page);
    await createProject({ key: "CARD", name: "Card" });
    const issue = await createIssue({
      project: "CARD",
      title: "Lease mirror: hand a refused lease back",
    });
    const id = await seedAskThread(issue.key, QUESTION, AGENT_ANSWERS);
    await expectThreadHeadStill(page, width, id, (pane) =>
      expect(pane.locator("[data-ask-head-status]")).toContainText("Answered")
    );
  });

  // SLOW(>=2s): four open questions the reader replied to, each opened with its read held, then let go.
  test(`at ${width} px the head of an open question's thread stands still when its read lands, at each urgency${phone}`, async ({
    page,
  }) => {
    if (width < 1024) await drawInAppTypeface(page);
    await createProject({ key: "CARD", name: "Card" });
    await setLiveSessions([THREAD_SESSION]);
    for (const [urgency, word] of [
      ["low", "Low"],
      ["med", "Medium"],
      ["high", "High"],
      ["blocking", "Blocking"],
    ] as const) {
      const issue = await createIssue({ assignee: "bob", project: "CARD", title: `${word} lease` });
      await patchIssue(issue.key, { priority: 1 });
      const ask = await createAsk(
        issue.key,
        { options: OPTIONS, question: QUESTION, urgency },
        asSession()
      );
      await createComment(issue.key, { ask_id: ask.id, body: ALICE_ASKS }, { login: "alice" });
      await createComment(issue.key, { ask_id: ask.id, body: AGENT_ANSWERS }, asSession());
      await test.step(word, () =>
        expectThreadHeadStill(page, width, ask.id, async (pane) => {
          const head = pane.locator("[data-ask-card-head]").first();
          await expect(head.locator("[data-ask-head-urgency]")).toHaveText(word);
          await expect(head.locator("[data-inbox-snooze]")).toBeVisible();
        })
      );
    }
  });
}

const LONG_REASON =
  "Dispatch refuses this change: CORE-1 is closed, the project it belongs to was archived on Thursday, and a closed issue takes no priority, no snooze and no assignee until a person reopens it.";

for (const control of ["snooze", "priority", "Assign to me"] as const) {
  // SLOW(>=2s): one question seeded, its head write refused with a reason of three lines, and the note read at 390 px.
  test(`at 390 px a refused ${control} draws Dispatch's whole reason over the card and moves nothing`, async ({
    page,
  }) => {
    const { id, key } = await seedQuestion();
    const reason = LONG_REASON.replace("CORE-1", key);
    if (control === "Assign to me") {
      await sql(`UPDATE issues SET assignee = '' WHERE key = ${sqlLiteral(key)}`);
    }
    if (control === "snooze") {
      await page.route(`**/api/v1/me/asks/${id}/snooze`, (route: Route) =>
        route.fulfill({ json: { code: "ISSUE_CLOSED", error: reason }, status: 409 })
      );
    } else {
      await page.route(`**/api/v1/issues/${key}`, async (route: Route) => {
        if (route.request().method() !== "PATCH") return route.fallback();
        await route.fulfill({ json: { code: "ISSUE_CLOSED", error: reason }, status: 409 });
      });
    }
    const at = `at 390 px, ${control}`;
    const card = await openCard(page, 390, id);
    const still = await questionAndFirstControl(card, at);
    if (control === "snooze") {
      await pickFromList(listTrigger(card, new RegExp(`^Snooze ${key}\\b`)), "Tomorrow");
    } else if (control === "priority") {
      await pickFromList(listTrigger(card, `Priority of ${key}`), "P0");
    } else {
      const more = card.locator("[data-ask-card-head] [data-ask-more]").first();
      await more.click();
      await card.getByRole("menuitem", { exact: true, name: `Assign ${key} to me` }).click();
    }
    await expectWholeReason(card, at, reason);
    await expectNoteOverTheHead(page, card, at, still);
    const shot = test.info().outputPath(`${control}-390.png`);
    await card.screenshot({ path: shot });
    await test.info().attach(`${control}-390`, { contentType: "image/png", path: shot });
  });
}

const QUESTION_PARTS = { ...CARD_PARTS, "an option": "[data-ask-option]" } as const;

// SLOW(>=2s): one question seeded, its card read while its own reads are held, then once they land.
test("the question and its options stay where they are first drawn while the card's own reads are held and once they land", async ({
  page,
}) => {
  const { id, key } = await seedQuestion();
  const gate = Promise.withResolvers<void>();
  const held: string[] = [];
  const ownReads = new RegExp(`^/api/v1/(asks/${id}|issues/${key})(/|$)`, "u");
  await page.route(
    (url) => ownReads.test(url.pathname),
    async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      held.push(new URL(route.request().url()).pathname);
      await gate.promise;
      return route.fallback();
    }
  );
  await watchParts(page, QUESTION_PARTS);
  await openCard(page, 1440, id);
  await expect
    .poll(() => held.length, { message: "a read of the ask or its issue is held" })
    .toBeGreaterThan(0);
  await expect
    .poll(async () => Object.keys(await drawnParts(page)), {
      message: "the parts drawn while the reads are held",
    })
    .toEqual(expect.arrayContaining(["question", "an option", "an option 2"]));
  const at = `1440 px, a question once ${held.join(", ")} landed`;
  await twoFrames(page);
  gate.resolve();
  expectOnePlaceEach(await settledParts(page, at), at);
});

// SLOW(>=2s): one approval request seeded, its document reads held while the card is drawn, then let go.
test("an approval's request, conversation line and Approve stay where they are drawn while its document lands", async ({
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
    card.locator("[data-held-foot] [data-foot-line]"),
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

for (const width of [1440, 390]) {
  // SLOW(>=2s): one answered question seeded, its Done card read while its issue read is held, then once it lands.
  test(`at ${width} px an answered item in Done draws its question only once its issue read lands, with the issue's priority and status in its head, and the question stays there${width < 1024 ? " @phone" : ""}`, async ({
    page,
  }) => {
    const { id, key } = await seedQuestion();
    await answerAsk(id, { expected_edited_at: null, selected: [OPTIONS[0].label], text: null });
    const { promise: held, resolve: release } = Promise.withResolvers<void>();
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${key}`,
      async (route) => {
        await held;
        await route.continue();
      }
    );
    await watchParts(page, RECORD_PARTS);
    await page.setViewportSize({ height: 900, width });
    const askRead = page.waitForResponse(
      (response) => new URL(response.url()).pathname === `/api/v1/asks/${id}`
    );
    await page.goto(DONE);
    await selectRow(page, id);
    await askRead;
    await twoFrames(page);
    const reading = width >= 1024 ? inboxPane(page) : readingView(page);
    const question = reading.locator("[data-ask-record]").getByText(QUESTION);
    await expect(
      reading.getByRole("status", { name: "Loading the ask" }),
      "the skeleton while the issue read is out"
    ).toBeVisible();
    await expect(question, "the question while the issue read is out").toHaveCount(0);
    expect(
      Object.keys(await drawnParts(page)),
      "the parts drawn while the issue read is out"
    ).not.toContain("a line of the record");
    release();
    await expect(
      reading.locator(RECORD_PARTS["a line of the record"]).first(),
      "the record's first line"
    ).toHaveText(QUESTION);
    const head = reading.locator(`[data-answer-card="${id}"] [data-ask-card-head]`).first();
    await expect(head.locator("[data-ask-head-priority]"), "the head's priority").toBeVisible();
    await expect(head.locator("[data-status-glyph]"), "the head's issue status").toBeVisible();
    const at = `${width} px, an answered item in Done`;
    const drawn = await settledParts(page, at);
    expect(Object.keys(drawn), `${at}: the parts drawn`).toEqual(
      expect.arrayContaining(["a line of the record", "head", "the priority", "the status"])
    );
    expectOnePlaceEach(drawn, at);
  });
}

for (const width of [1440, 1024, 390]) {
  // SLOW(>=2s): one approval request with two replies seeded, then read at one width.
  test(`at ${width} px an approval reads its request, then its document, with its conversation above the box in the foot, and Approve, Request changes, Reply and the note inside the card`, async ({
    page,
  }) => {
    const { id } = await seedApproval();
    const card = await openCard(page, width, id);
    const documents = card.locator("[data-ask-documents]");
    await expect(documents.getByRole("heading", { name: SPEC_HEADING })).toBeVisible();
    const request = await boxOf(card.locator("[data-ask-question]"), "the request");
    const document = await boxOf(documents, "the document");
    expect(document.top, "the document under the request").toBeGreaterThan(request.bottom);
    const foot = card.locator("[data-held-foot]");
    const line = await boxOf(foot.locator("[data-foot-line]"), "the conversation's line");
    const scroller = await boxOf(card.getByTestId("inbox-pane-scroller"), "the scroller");
    const note = await boxOf(foot.getByRole("textbox", { name: "Note (optional)" }), "the note");
    expect(line.top, "the conversation under the scroller").toBeGreaterThanOrEqual(
      scroller.bottom - 1
    );
    expect(note.top, "the box under the conversation").toBeGreaterThanOrEqual(line.bottom);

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

// SLOW(>=2s): one approval request seeded, its card read at 1440 in a tall window.
test("an approval card with a short document holds its answer area at the reading column's bottom", async ({
  page,
}) => {
  const { id } = await seedApproval();
  const card = await openCard(page, 1440, id);
  await page.setViewportSize({ height: 1400, width: 1440 });
  await expect(
    card.locator("[data-ask-documents]").getByRole("heading", { name: SPEC_HEADING })
  ).toBeVisible();
  await expect
    .poll(async () => footGap(page, card), {
      message: "the foot stands at the bottom of the reading column and of the pane",
    })
    .toBeLessThanOrEqual(2);
});

const ROLLOUT_NOTES = Array.from(
  { length: 30 },
  (_, index) => `Rollout note ${index + 1}: the mirror holds the lease while the ledger moves.`
);

function rolloutNote(number: number, words: string): { find: string; op: "replace"; with: string } {
  return {
    find: ROLLOUT_NOTES[number - 1] ?? "",
    op: "replace",
    with: `Rollout note ${number}: ${words}`,
  };
}

async function reword(
  id: string,
  summary: string,
  number: number,
  ops: Parameters<typeof editArtifact>[1]["ops"]
): Promise<void> {
  await editArtifact(id, { ops, summary }, agent);
  expect(await latestVersion(id), `${summary} is version ${number}`).toBe(number);
}

interface TwoDocuments {
  readonly askId: string;
}

async function seedTwoDocuments(): Promise<TwoDocuments> {
  await createProject({ key: "PAIR", name: "Pair" });
  const issue = await createIssue({
    project: "PAIR",
    spec: `# ${SPEC_HEADING}\n\n${ROLLOUT_NOTES.join("\n\n")}\n`,
    title: "Ledger cluster move",
  });
  const spec = issue.primary_artifact_id;
  const verification = (
    await createIssueArtifact(issue.key, {
      content: "# Verification\n\nOne check.\n\nTwo checks.\n",
      name: "verification.md",
    })
  ).artifact.id;
  for (const id of [spec, verification]) {
    await reviewArtifact(id, { state: "approved" }, { login: "alice" });
  }
  await reword(spec, "Two notes reworded", 2, [
    rolloutNote(3, "the ledger hands the lease to the mirror."),
    rolloutNote(20, "the ledger waits a day after the mirror."),
  ]);
  await reword(spec, "One note reworded, one added", 3, [
    rolloutNote(25, "the mirror reads the clock before the ledger writes it."),
    {
      find: ROLLOUT_NOTES[9] ?? "",
      op: "replace",
      with: `${ROLLOUT_NOTES[9]}\n\nAdded note: the lease moves with the ledger, never the mirror.`,
    },
  ]);
  await reword(verification, "The first check runs twice", 2, [
    { find: "One check.", op: "replace", with: "One check, run twice." },
  ]);
  await reword(verification, "The second check runs once", 3, [
    { find: "Two checks.", op: "replace", with: "Two checks, run once." },
  ]);
  const { ask } = withOpenedAsk(
    await requestApproval(spec, { include_verification: true, summary: "The pair." }, agent)
  );
  return { askId: ask.id };
}

async function expectFreeAndWhole(part: Locator, what: string): Promise<void> {
  await part.scrollIntoViewIfNeeded();
  const seen = await part.evaluate((element) => {
    const name = (one: Element) =>
      `${one.tagName.toLowerCase()}${[...one.attributes]
        .filter((attribute) => attribute.name.startsWith("data-"))
        .map((attribute) => `[${attribute.name}]`)
        .join("")}`;
    const box = element.getBoundingClientRect();
    const clippedBy: string[] = [];
    for (let around = element.parentElement; around !== null; around = around.parentElement) {
      const style = getComputedStyle(around);
      if (style.overflowX === "visible" && style.overflowY === "visible") continue;
      const edge = around.getBoundingClientRect();
      if (
        box.left < edge.left - 0.5 ||
        box.right > edge.right + 0.5 ||
        box.top < edge.top - 0.5 ||
        box.bottom > edge.bottom + 0.5
      ) {
        clippedBy.push(name(around));
      }
    }
    if (box.left < 0 || box.top < 0 || box.right > innerWidth || box.bottom > innerHeight) {
      clippedBy.push("the window");
    }
    const coveredBy = [0.1, 0.5, 0.9].flatMap((across) => {
      const hit = document.elementFromPoint(
        box.left + box.width * across,
        box.top + box.height / 2
      );
      return hit === null || element.contains(hit) ? [] : [name(hit)];
    });
    return { clippedBy, coveredBy, height: box.height, width: box.width };
  });
  expect(seen.width * seen.height, `${what} draws a box`).toBeGreaterThan(0);
  expect(seen.clippedBy, `${what} is cut by`).toEqual([]);
  expect(seen.coveredBy, `${what} lies under`).toEqual([]);
}

async function expectCountOfMarks(card: Locator, line: string, count: number): Promise<void> {
  const marking = card.locator("[data-approval-marking]");
  await expect(marking, `the marking line of ${line}`).toContainText(
    `${line}: ${count} ${count === 1 ? "change" : "changes"} since v1`
  );
  await expect(
    card
      .locator("[data-inbox-approval-content]")
      .locator(".dispatch-change-block, .dispatch-change-removed"),
    `the marks the editor draws in ${line}`
  ).toHaveCount(count);
}

async function markTops(page: Page, card: Locator): Promise<number[]> {
  const room = await headRoom(page);
  return scroller(page).evaluate(
    (column, stuckEnd) =>
      [...column.querySelectorAll(".dispatch-change-block, .dispatch-change-removed")].map((mark) =>
        Math.round(mark.getBoundingClientRect().top - stuckEnd)
      ),
    stuckTo
  );
}

for (const width of [1440, 390]) {
  // SLOW(>=2s): one request of two documents seeded, each with three versions, then read at one width.
  test(`at ${width} px a request of two documents changes its tab and its version, counts the changes the editor marks, steps through them with Next change, and keeps the tabs and the picker whole and uncovered`, async ({
    page,
  }) => {
    const { askId } = await seedTwoDocuments();
    const card = await openCard(page, width, askId);
    const tabs = card.getByRole("tablist", { name: "Document shown" }).getByRole("tab");
    const picker = card.locator("[data-approval-version]");
    const shown = (version: number) =>
      card.getByRole("region", { exact: true, name: `Document version ${version}` });
    await expect(tabs).toHaveText(["spec.md v3", "verification.md v3"]);
    await expect(tabs.first()).toHaveAttribute("aria-selected", "true");
    await expect(shown(3)).toContainText("Added note: the lease moves with the ledger");
    await expect(picker).toHaveValue("3");
    for (const [part, what] of [
      [tabs.first(), "the spec's tab"],
      [tabs.last(), "the verification's tab"],
      [picker, "the version picker"],
    ] as const) {
      await expectFreeAndWhole(part, `${width} px: ${what}`);
    }
    await expectCountOfMarks(card, "spec.md v3", 4);

    const next = card
      .locator("[data-approval-marking]")
      .getByRole("button", { exact: true, name: "Next change" });
    for (const step of [0, 1]) {
      await next.click();
      await expect
        .poll(async () => (await markTops(page, card))[step], {
          message: `${width} px: Next change ${step + 1} brings change ${step + 1} to the column's top`,
        })
        .toBeLessThanOrEqual(8);
      expect((await markTops(page, card))[step]).toBeGreaterThan(-8);
      await expect(
        next,
        `${width} px: Next change stays in view after press ${step + 1}`
      ).toBeInViewport({
        ratio: 1,
      });
    }

    await tabs.last().click();
    await expect(tabs.last()).toHaveAttribute("aria-selected", "true");
    await expect(shown(3)).toContainText("Two checks, run once.");
    await expect(picker).toHaveValue("3");
    await expectCountOfMarks(card, "verification.md v3", 2);

    await picker.selectOption("2");
    await expect(shown(2)).toContainText("One check, run twice.");
    await expect(shown(2)).toContainText("Two checks.");
    await expectCountOfMarks(card, "verification.md v2", 1);
    for (const [part, what] of [
      [tabs.first(), "the spec's tab"],
      [tabs.last(), "the verification's tab"],
      [picker, "the version picker"],
    ] as const) {
      await expectFreeAndWhole(part, `${width} px, once another version is picked: ${what}`);
    }
  });
}

async function watchText(page: Page): Promise<() => Promise<string[]>> {
  await page.addInitScript(() => {
    const tops: string[] = [];
    Reflect.set(window, "textTops", tops);
    const read = () => {
      const text = document.querySelector("[data-inbox-approval-content] .dispatch-doc");
      const title = text?.querySelector("h1");
      const last = [...(text?.querySelectorAll("p") ?? [])].at(-1);
      if (title == null || last === undefined || title.getBoundingClientRect().height === 0) return;
      if (!title.checkVisibility({ visibilityProperty: true })) return;
      const scrolled = title.closest('[data-testid="inbox-pane-scroller"]')?.scrollTop ?? 0;
      const top = (line: Element) => Math.round(line.getBoundingClientRect().top + scrolled);
      const at = `title ${top(title)}, last line ${top(last)}`;
      if (tops.at(-1) !== at) tops.push(at);
    };
    new MutationObserver(read).observe(document, { childList: true, subtree: true });
    const frame = () => {
      read();
      requestAnimationFrame(frame);
    };
    requestAnimationFrame(frame);
  });
  return () => page.evaluate(() => Reflect.get(window, "textTops") as string[]);
}

function changedWords(page: Page, index: number): Promise<{ over: string; under: number }> {
  return scroller(page).evaluate((column, at) => {
    const mark = column.querySelectorAll(".dispatch-change-block, .dispatch-change-removed")[at];
    if (mark === undefined) return { over: "no such change", under: Number.NaN };
    const range = document.createRange();
    range.selectNodeContents(mark);
    const first = [...range.getClientRects()].find((box) => box.width > 0 && box.height > 0);
    if (first === undefined) return { over: "no words drawn", under: Number.NaN };
    const stuck = document.querySelectorAll(
      "[data-pane-head-line], [data-pane-stuck-line], [data-inbox-reading-bar]:not([data-inbox-strip-hidden])"
    );
    const stuckTo = Math.max(...[...stuck].map((line) => line.getBoundingClientRect().bottom));
    const hit = document.elementFromPoint(first.left + 4, first.top + first.height / 2);
    return {
      over: hit !== null && mark.contains(hit) ? "" : (hit?.textContent ?? "nothing").slice(0, 60),
      under: Math.round(first.top - stuckTo),
    };
  }, index);
}

for (const width of [1440, 1024, 390]) {
  // SLOW(>=2s): one request of two documents seeded, then its four changes stepped through at one width.
  test(`at ${width} px an approval's text stays where it is first drawn when Next change comes, and each press brings the changed words clear below what is stuck over them${width < 1024 ? " @phone" : ""}`, async ({
    page,
  }) => {
    const { askId } = await seedTwoDocuments();
    const tops = await watchText(page);
    const card = await openCard(page, width, askId);
    await expectCountOfMarks(card, "spec.md v3", 4);
    const next = card
      .locator("[data-approval-marking]")
      .getByRole("button", { exact: true, name: "Next change" });
    await expect(next).toBeVisible();
    await page.waitForLoadState("networkidle");
    await twoFrames(page);
    expect.soft(await tops(), "each place the text was drawn at").toHaveLength(1);
    for (const [press, change] of [0, 1, 2, 3, 0].entries()) {
      await next.click();
      const at = `press ${press + 1}, change ${change + 1}`;
      await expect
        .poll(async () => (await changedWords(page, change)).under, {
          message: `${at}: the changed words stand below what is stuck`,
        })
        .toBeGreaterThanOrEqual(0);
      const { over, under } = await changedWords(page, change);
      expect(over, `${at}: what is drawn over the changed words`).toBe("");
      if (change < 2) {
        expect(under, `${at}: the changed words stand at the column's top`).toBeLessThanOrEqual(16);
      }
    }
  });
}

const LEASE_MAP = `<svg xmlns="http://www.w3.org/2000/svg" width="1200" height="900" viewBox="0 0 1200 900"><rect width="1200" height="900" fill="#4a7a6a"/></svg>`;

// SLOW(>=2s): one question with a picture seeded, the picture's read held while the card is measured, then let go.
test("at 1440 px nothing under a picture in the question moves when the picture loads", async ({
  page,
}) => {
  await createProject({ key: "CARD", name: "Card" });
  const issue = await createIssue({
    project: "CARD",
    title: "Lease mirror: hand a refused lease back",
  });
  const ask = await createAsk(
    issue.key,
    {
      options: OPTIONS,
      question: `${QUESTION}\n\n![Lease map](/api/v1/issues/${issue.key}/artifacts/lease-map/versions/1)`,
    },
    agent
  );
  const gate = Promise.withResolvers<void>();
  let asked = 0;
  await page.route(/\/artifacts\/lease-map\/versions\/1/u, async (route) => {
    asked += 1;
    await gate.promise;
    await route.fulfill({ body: LEASE_MAP, contentType: "image/svg+xml" });
  });
  const card = await openCard(page, 1440, ask.id);
  const picture = card.locator("[data-ask-question]").getByRole("img", { name: "Lease map" });
  await expect(picture, "the picture in the question").toHaveCount(1);
  await expect
    .poll(() => asked, { message: "the picture's read is held while the card is measured" })
    .toBeGreaterThan(0);
  const loaded = () =>
    picture.evaluate((drawn) =>
      drawn instanceof HTMLImageElement && drawn.complete ? drawn.naturalWidth : 0
    );
  expect(await loaded(), "the picture before its read lands").toBe(0);
  const under = [
    ["the first option", card.locator("[data-ask-option]").first()],
    ["the last option", card.locator("[data-ask-option]").last()],
    ["the box", heldFoot(card).getByRole("textbox").first()],
  ] as const;
  const before: Record<string, number> = {};
  for (const [what, part] of under) before[what] = (await boxOf(part, what)).top;
  gate.resolve();
  await expect.poll(loaded, { message: "the picture loads" }).toBe(1200);
  await twoFrames(page);
  const after: Record<string, number> = {};
  for (const [what, part] of under) after[what] = (await boxOf(part, what)).top;
  expect(after, "what stands under the picture once it loads").toEqual(before);
});

// SLOW(>=2s): one approval request seeded, then read at 1280, 1024 and 1023.
test("an approval card offers the same actions at 1280, 1024 and 1023 px", async ({ page }) => {
  const { id } = await seedApproval();
  const named: Record<number, string[]> = {};
  for (const width of [1280, 1024, 1023]) {
    const card = await openCard(page, width, id);
    await expect(card.locator("[data-approval-request-approve]")).toBeVisible();
    await page.waitForLoadState("networkidle");
    const footLine = card.locator("[data-held-foot] [data-foot-line]");
    if ((await footLine.getAttribute("aria-expanded")) === "true") await footLine.click();
    await expect(footLine, "the conversation closed at every width").toHaveAttribute(
      "aria-expanded",
      "false"
    );
    const steps =
      width >= 1024
        ? card.locator("[data-pane-head] [data-pane-head-steps]")
        : page.locator("[data-inbox-reading-bar]");
    for (const name of ["Previous item", "Next item"]) {
      await expect(steps.getByRole("button", { exact: true, name }), name).toBeVisible();
    }
    await expect(
      card.getByRole("button", { exact: true, name: "Hide the list" }),
      "the list button where the list stands beside the card"
    ).toHaveCount(width >= 1024 ? 1 : 0);
    named[width] = (
      await card
        .locator(
          "[data-ask-card-head] button:not([data-pane-head-steps] *), [data-held-foot] button"
        )
        .evaluateAll((all) =>
          all.map((one) =>
            one.hasAttribute("data-foot-line")
              ? "the conversation's line"
              : (one.getAttribute("aria-label") ?? one.textContent?.trim() ?? "")
          )
        )
    ).sort();
  }
  expect(named[1024], "1024 px against 1280 px").toEqual(named[1280]);
  expect(named[1023], "1023 px against 1280 px").toEqual(named[1280]);
});

// SLOW(>=2s): one approval request seeded, then its foot read at 1024 and 1280.
test("at 1024 and 1280 px the approval's foot holds its box, then Reaches and every button on one line inside the pane", async ({
  page,
}) => {
  const { id } = await seedApproval();
  for (const width of [1024, 1280]) {
    const card = await openCard(page, width, id);
    const controls = heldFoot(card).locator("[data-ask-box-controls]");
    await expect(controls.locator("[data-approval-request-approve]")).toBeVisible();
    await expect(controls.locator("[data-ask-reaches]")).toHaveText("Reaches 1");
    const row = await controls.evaluate((line) => {
      const pane = line.closest('[data-testid="inbox-pane"]');
      const foot = line.closest("[data-held-foot]");
      if (pane === null || foot === null) throw new Error("the foot is not in the pane");
      const parts = [line.querySelector("[data-ask-reaches]"), ...line.querySelectorAll("button")]
        .filter((one): one is HTMLElement => one instanceof HTMLElement)
        .filter((one, at, all) => all.indexOf(one) === at && one.getClientRects().length > 0)
        .map((one) => {
          const box = one.getBoundingClientRect();
          return {
            middle: Math.round(box.top + box.height / 2),
            name: (one.getAttribute("aria-label") ?? one.textContent ?? "").trim(),
            right: box.right,
          };
        });
      return {
        footSpills: foot.scrollWidth > foot.clientWidth,
        lineRight: line.getBoundingClientRect().right,
        paneRight: pane.getBoundingClientRect().right,
        parts,
      };
    });
    expect(
      row.parts.map(({ name }) => name),
      `${width} px: the foot's controls`
    ).toEqual(["Reaches 1", "Reply", "More actions", "Approve", "Request changes"]);
    const reaches = row.parts[0]?.middle;
    for (const part of row.parts) {
      expect(part.middle, `${width} px: ${part.name} on the line of Reaches`).toBe(reaches);
      expect(part.right, `${width} px: ${part.name} inside the foot`).toBeLessThanOrEqual(
        row.lineRight + 0.5
      );
    }
    expect(row.lineRight, `${width} px: the foot inside the pane`).toBeLessThanOrEqual(
      row.paneRight
    );
    expect(row.footSpills, `${width} px: the foot scrolls sideways`).toBe(false);
  }
});

const REWRITE_WIDTHS = [390, 1024, 1440] as const;
const LONG_ASKER: FakeSession = {
  ...THREAD_SESSION,
  title: "Release bot for the refused-lease handover of the ledger mirror",
};

async function seedRewrites(width: number): Promise<{ broken: string; kept: string }> {
  const ids = { broken: "", kept: "" };
  for (const which of ["kept", "broken"] as const) {
    const issue = await createIssue({
      force: true,
      project: "CARD",
      spec: `# Lease mirror\n\nThe mirror retries refused leases.\n`,
      title: `Lease mirror ${width} ${which}`,
    });
    const ask = await createAsk(
      issue.key,
      { options: OPTIONS, question: `${QUESTION} (${width} ${which})` },
      asSession(LONG_ASKER)
    );
    ids[which] = ask.id;
  }
  return ids;
}

interface BylineSpots {
  readonly line: Readonly<Record<"asked" | "asker" | "time", number>>;
  readonly lineRight: number;
  readonly nameCut: boolean;
  readonly option: Box;
  readonly question: Box;
  readonly spills: boolean;
  readonly time: Box;
}

async function bylineSpots(card: Locator, what: string): Promise<BylineSpots> {
  const spot = (selector: string, name: string) =>
    boxOf(card.locator(selector).first(), `${what}: ${name}`);
  const asked = await spot("[data-byline-asked]", "asked");
  const asker = await spot("[data-byline-name]", "the asker");
  const time = await spot("[data-byline-time] time", "the time");
  const drawn = await card
    .locator("[data-byline-line]")
    .first()
    .evaluate((line) => {
      const name = line.querySelector("[data-byline-name] a");
      return {
        nameCut: name !== null && name.scrollWidth > name.clientWidth,
        right: line.getBoundingClientRect().right,
        spills: line.scrollWidth > line.clientWidth,
      };
    });
  return {
    line: { asked: asked.top, asker: asker.top, time: time.top },
    lineRight: drawn.right,
    nameCut: drawn.nameCut,
    option: await spot("[data-ask-option]", "the first answer control"),
    question: await spot("[data-ask-question]", "the question"),
    spills: drawn.spills,
    time,
  };
}

async function holdsByline(card: Locator, before: BylineSpots, what: string): Promise<void> {
  const now = await bylineSpots(card, what);
  expect(now.question, `${what}: the question`).toEqual(before.question);
  expect(now.option, `${what}: the first answer control`).toEqual(before.option);
  expect(now.line, `${what}: asker, asked and time on the line they were on`).toEqual(before.line);
  expect(now.spills, `${what}: the asker's line runs past its box`).toBe(false);
  const badge = await boxOf(badgeOf(card), `${what}: the badge`);
  expect(badge.left, `${what}: the badge after the time`).toBeGreaterThanOrEqual(
    now.time.right - 0.5
  );
  expect(badge.right, `${what}: the badge inside the asker's line`).toBeLessThanOrEqual(
    now.lineRight + 0.5
  );
}

// SLOW(>=2s): six questions seeded, each read at 390, 1024 or 1440 through a held rewrite
test("while a card is rewriting, rewritten or failed, its byline keeps asked and the time, and the question and first control stay where they were, at 390, 1024 and 1440 px", async ({
  page,
}) => {
  await setLiveSessions([LONG_ASKER]);
  await createProject({ key: "CARD", name: "Card" });
  const seeded = new Map<number, { broken: string; kept: string }>();
  for (const width of REWRITE_WIDTHS) seeded.set(width, await seedRewrites(width));
  await setModelRules(
    REWRITE_WIDTHS.flatMap((width) => [
      rewriteRule(
        rewriteText(
          `${QUESTION} (${width} kept)`,
          OPTIONS.map((option, at) =>
            at === 1 ? { ...option, description: "The lease goes back on the next cycle." } : option
          )
        ),
        { contains: `(${width} kept)`, held: true }
      ),
      rewriteRule(rewriteText(`${QUESTION} (${width} broken)`, OPTIONS.slice(0, 1)), {
        contains: `(${width} broken)`,
      }),
    ])
  );
  for (const width of REWRITE_WIDTHS) {
    const ids = seeded.get(width);
    if (ids === undefined) throw new Error(`no questions seeded for ${width} px`);
    const kept = await openCard(page, width, ids.kept);
    const before = await bylineSpots(kept, `${width} px before a rewrite`);
    expect(before.spills, `${width} px: the asker's line runs past its box`).toBe(false);
    if (width === 390) {
      expect(before.nameCut, "390 px: the long name is the part that gives way").toBe(true);
    }
    await rewriteAsk(ids.kept);
    await expect(badgeOf(kept)).toHaveText("Rewriting…");
    await holdsByline(kept, before, `${width} px rewriting`);
    await expect.poll(releaseModelCalls).toBeGreaterThan(0);
    await expect(badgeOf(kept)).toHaveText("Rewritten", { timeout: 20_000 });
    await holdsByline(kept, before, `${width} px rewritten`);

    const broken = await openCard(page, width, ids.broken);
    const unbroken = await bylineSpots(broken, `${width} px before a failed rewrite`);
    await rewriteAsk(ids.broken);
    await expect(badgeOf(broken)).toHaveText("Rewrite failed", { timeout: 20_000 });
    await holdsByline(broken, unbroken, `${width} px failed`);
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
  const emptyBottom = await frameBottom(box);
  const button = await boxOf(approve, "Approve");
  expect(empty.height, "one line").toBeLessThanOrEqual(46);
  await page.mouse.click((empty.left + empty.right) / 2, (empty.top + empty.bottom) / 2);
  await expect(box).toBeFocused();
  await page.keyboard.type("The rollback step names no owner.");
  for (const line of ["Step 4 says 25 minutes.", "Approve once both are in."]) {
    await page.keyboard.press("Shift+Enter");
    await page.keyboard.type(line);
  }
  const typed = await boxOf(box, "the note box");
  expect(typed.height, "three lines").toBeGreaterThan(empty.height + 20);
  expect(
    Math.abs((await frameBottom(box)) - emptyBottom),
    "the box grows upward"
  ).toBeLessThanOrEqual(1);
  expect(Math.abs((await boxOf(approve, "Approve")).top - button.top)).toBeLessThanOrEqual(0.5);
  for (let line = 0; line < 4; line++) {
    await page.keyboard.press("Shift+Enter");
    await page.keyboard.type(`More line ${line + 1}.`);
  }
  const full = await boxOf(box, "the note box");
  expect(full.height, "the box grows no taller than six lines").toBeGreaterThan(typed.height);
  expect(await shownLines(box), "the box stops at six whole lines and scrolls").toEqual({
    lines: 6,
    scrolls: true,
  });
  expect(Math.abs((await boxOf(approve, "Approve")).top - button.top)).toBeLessThanOrEqual(0.5);
});

async function frameBottom(box: Locator): Promise<number> {
  return box.evaluate((field) => (field.closest("label") ?? field).getBoundingClientRect().bottom);
}

async function shownLines(box: Locator): Promise<{ lines: number; scrolls: boolean }> {
  return box.evaluate((field) => {
    const style = getComputedStyle(field);
    const px = (value: string) => Number.parseFloat(value) || 0;
    const room =
      field.getBoundingClientRect().height -
      px(style.borderTopWidth) -
      px(style.borderBottomWidth) -
      px(style.paddingTop) -
      px(style.paddingBottom);
    return {
      lines: Math.round((room / px(style.lineHeight)) * 10) / 10,
      scrolls: field.scrollHeight > field.clientHeight + 1,
    };
  });
}

// SLOW(>=2s): one question of three paragraphs seeded, its card read in the phone's reading view.
test("on a touch floor the card's question sits on 24 px lines in the reading view @phone @phone-only", async ({
  page,
}) => {
  await createProject({ key: "CARD", name: "Card" });
  const issue = await createIssue({ project: "CARD", title: "Lease mirror" });
  const ask = await createAsk(
    issue.key,
    {
      options: OPTIONS,
      question: [
        QUESTION,
        "",
        "The ledger reads the lease before each write.",
        "",
        "[Upper choice](https://example.invalid/upper)\\\n[Lower choice](https://example.invalid/lower)",
      ].join("\n"),
    },
    agent
  );
  const card = await openCard(page, 390, ask.id);
  expect(
    await page.evaluate(() => matchMedia("(width < 80rem) and (any-pointer: coarse)").matches),
    "the touch floor applies"
  ).toBe(true);
  const paragraphs = card.locator("[data-ask-question] p");
  await expect(paragraphs).toHaveCount(3);
  await expect(paragraphs.last().getByRole("link", { name: "Lower choice" })).toBeVisible();
  const drawn = await paragraphs.evaluateAll((all) =>
    all.map((one) => {
      const style = getComputedStyle(one);
      return `${style.fontSize}/${style.lineHeight}`;
    })
  );
  expect(drawn, "each paragraph's size and line").toEqual(["14px/24px", "14px/24px", "14px/24px"]);
  expect(
    Math.round((await boxOf(paragraphs.last(), "the two-line paragraph")).height),
    "the paragraph of two links takes two 24 px lines"
  ).toBe(48);
});

test.describe("on a touch screen", () => {
  test.use({ hasTouch: true });

  // SLOW(>=2s): one question seeded, then four and six lines typed into its box at 390 px.
  test("at 390 px the held box shows four typed lines whole, stops at five whole lines, and its buttons stay where they are", async ({
    page,
  }) => {
    const { id } = await seedQuestion();
    const card = await openCard(page, 390, id);
    expect(
      await page.evaluate(() => matchMedia("(width < 80rem) and (any-pointer: coarse)").matches),
      "the touch floor applies"
    ).toBe(true);
    const foot = heldFoot(card);
    const box = foot.getByRole("textbox").first();
    const buttonTops = () =>
      foot
        .locator("button:not([data-ask-box-head] *):not([data-ask-reaches])")
        .evaluateAll((all) => all.map((one) => Math.round(one.getBoundingClientRect().top)));
    const before = await buttonTops();
    expect(before.length, "the foot draws its buttons").toBeGreaterThan(0);
    const empty = await boxOf(box, "the box");
    const emptyBottom = await frameBottom(box);
    await page.mouse.click((empty.left + empty.right) / 2, (empty.top + empty.bottom) / 2);
    await expect(box).toBeFocused();
    const lines = [
      "The mirror keeps the lease.",
      "It retries for a minute.",
      "Then it hands it back.",
      "The ledger reads it first.",
    ];
    await page.keyboard.type(lines[0] ?? "");
    for (const line of lines.slice(1)) {
      await page.keyboard.press("Shift+Enter");
      await page.keyboard.type(line);
    }
    const four = await shownLines(box);
    expect(four.scrolls, "four lines need no scroll").toBe(false);
    expect(four.lines, "four lines shown whole").toBeGreaterThanOrEqual(4);
    const typed = await boxOf(box, "the box");
    expect(typed.top, "the box's first line is inside the card").toBeGreaterThanOrEqual(
      (await boxOf(scroller(page), "the reading column")).bottom - 1
    );
    expect(
      Math.abs((await frameBottom(box)) - emptyBottom),
      "the box grows upward"
    ).toBeLessThanOrEqual(1);
    expect(await buttonTops(), "the buttons stay where they are").toEqual(before);
    for (const line of ["One more line.", "And one more."]) {
      await page.keyboard.press("Shift+Enter");
      await page.keyboard.type(line);
    }
    expect(await shownLines(box), "the box stops at five whole lines and scrolls").toEqual({
      lines: 5,
      scrolls: true,
    });
    expect(await buttonTops(), "the buttons stay where they are").toEqual(before);
  });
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

const LONG_NAME = `${"x".repeat(197)}.md`;

for (const width of [1440, 1024, 390]) {
  // SLOW(>=2s): one approval over two documents seeded, the second renamed to 200 characters, its card read before and after that document is picked.
  test(`at ${width} px a document name of 200 characters is cut in its tab and in the list of documents, with its version after it, and nothing of the card scrolls sideways${width < 1024 ? " @phone" : ""}`, async ({
    page,
  }) => {
    await createProject({ key: "LONG", name: "Long" });
    const issue = await createIssue({
      project: "LONG",
      spec: `# ${SPEC_HEADING}\n\nThe mirror moves first and the ledger one day later.\n`,
      title: "Ledger cluster move",
    });
    const verification = await createIssueArtifact(
      issue.key,
      { content: "# Verification\n\nThe ledger reads each lease once.\n", name: "verification.md" },
      agent
    );
    await renameArtifact(verification.artifact.id, { name: LONG_NAME }, agent);
    const { ask } = withOpenedAsk(
      await requestApproval(
        issue.primary_artifact_id,
        { include_verification: true, summary: "The mirror-first plan." },
        agent
      )
    );
    const card = await openCard(page, width, ask.id);
    const tab = card.getByRole("tab", { exact: true, name: `${LONG_NAME} v1` });
    const entry = card.locator("[data-request-document]").last();
    await expect(tab, "the tab's whole name is its accessible name").toHaveCount(1);
    await expect(entry.getByRole("link", { exact: true, name: LONG_NAME })).toHaveCount(1);
    await page.waitForLoadState("networkidle");

    const read = async (when: string) => {
      expect
        .soft(
          await card.evaluate((element) => {
            const above: Element[] = [];
            for (let one = element.parentElement; one !== null; one = one.parentElement)
              above.push(one);
            return [element, ...element.querySelectorAll("*"), ...above]
              .filter((one) => {
                const { overflowX } = getComputedStyle(one);
                const scrolls =
                  overflowX === "auto" ||
                  overflowX === "scroll" ||
                  one === document.scrollingElement;
                return (one === element || scrolls) && one.scrollWidth > one.clientWidth;
              })
              .map((one) => `${one.tagName} ${one.scrollWidth} > ${one.clientWidth}`);
          }),
          `${when} what scrolls sideways`
        )
        .toEqual([]);
      const frame = await boxOf(card, `${when} the card`);
      for (const [what, part] of [
        ["its tab", tab],
        ["the list of documents", entry],
      ] as const) {
        const at = `${when} in ${what}`;
        const words = part.getByText(LONG_NAME, { exact: true });
        const drawn = await boxOf(words, `${at} the name`);
        const version = await boxOf(part.getByText("v1", { exact: true }), `${at} the version`);
        expect(
          await words.evaluate((element) => element.scrollWidth > element.clientWidth),
          `${at} the name is cut`
        ).toBe(true);
        await expect(words, `${at} the whole name is in the tooltip`).toHaveAttribute(
          "title",
          LONG_NAME
        );
        expect(version.left, `${at} the version after the name`).toBeGreaterThanOrEqual(
          drawn.right - 1
        );
        expect(
          Math.abs(version.top + version.bottom - drawn.top - drawn.bottom) / 2,
          `${at} the version on the name's line`
        ).toBeLessThanOrEqual(2);
        expect(version.right, `${at} the version inside the card`).toBeLessThanOrEqual(frame.right);
      }
    };
    const places = async (when: string) => {
      const frame = await boxOf(card, `${when} the card`);
      return Promise.all(
        [card.getByRole("tab").first(), tab].map(async (one, index) => {
          const { left, right, top } = await boxOf(one, `${when} tab ${index + 1}`);
          return [left - frame.left, right - frame.left, top - frame.top].map(Math.round);
        })
      );
    };
    await read("as the card opens,");
    const drawn = await places("as the card opens,");
    await tab.click();
    await expect(tab).toHaveAttribute("aria-selected", "true");
    await expect(
      card.getByRole("heading", { exact: true, name: "Verification" }).first()
    ).toBeVisible();
    await read("with that document picked,");
    expect(
      await places("with that document picked,"),
      "each tab's edges once the other document is picked"
    ).toEqual(drawn);
  });
}

const REPLY_WORDS =
  "The mirror keeps the lease while it retries, and the ledger reads the lease before each write, so a refused lease never reaches the ledger twice.";
const LONG_SPEC = Array.from({ length: 24 }, (_, n) => `Step ${n + 1}: ${REPLY_WORDS}`).join(
  "\n\n"
);
const BLOCK = "lease-window";
const LONG_REPLY = Array.from({ length: 5 }, () => REPLY_WORDS).join(" ");

type CardType = "question" | "decision" | "approval" | "thread";
const CARD_TYPES: readonly CardType[] = ["question", "decision", "approval", "thread"];

interface Seeded {
  readonly card: string;
  readonly row: string;
}

async function seedReplies(key: string, ask: string): Promise<void> {
  for (let n = 1; n <= 6; n++) {
    await createComment(
      key,
      { ask_id: ask, body: `${n}. ${LONG_REPLY}` },
      n % 2 === 1 ? { login: "alice" } : agent
    );
  }
}

async function seedType(type: CardType): Promise<Seeded> {
  await createProject({ key: "HOLD", name: "Hold" });
  if (type === "thread") {
    await setLiveSessions([THREAD_SESSION]);
    const issue = await createIssue({ project: "HOLD", title: "Lease handover" });
    const root = await createComment(issue.key, { body: `Root. ${LONG_REPLY}` });
    for (let n = 1; n <= 6; n++) {
      await createComment(
        issue.key,
        { body: `${n}. ${LONG_REPLY}`, reply_to: root.id },
        n % 2 === 1 ? asSession() : {}
      );
    }
    return { card: "article[data-inbox-thread-card]", row: replyRowId(root.id) };
  }
  if (type === "decision") {
    const seeded = await seedDecision([LONG_SPEC]);
    await seedReplies(seeded.key, seeded.row);
    return seeded;
  }
  if (type === "approval") {
    const issue = await createIssue({
      project: "HOLD",
      spec: `# ${SPEC_HEADING}\n\n${LONG_SPEC}\n`,
      title: "Ledger cluster move",
    });
    const { ask } = withOpenedAsk(
      await requestApproval(issue.primary_artifact_id, { summary: "The mirror-first plan." }, agent)
    );
    await seedReplies(issue.key, ask.id);
    return { card: "article[data-ask-card]", row: ask.id };
  }
  const issue = await createIssue({ project: "HOLD", title: "Lease mirror" });
  const ask = await createAsk(issue.key, { options: OPTIONS, question: QUESTION }, agent);
  await seedReplies(issue.key, ask.id);
  return { card: "article[data-ask-card]", row: ask.id };
}

const LEASE_QUESTION = "Which window does the mirror hold the lease for?";
const WINDOW_HEADING = "Lease window";
const WINDOW_SECTION = [
  LONG_SPEC,
  "",
  `## ${WINDOW_HEADING}`,
  "",
  "The mirror holds the lease while the ledger moves.",
];

interface SeededDecision extends Seeded {
  readonly artifact: string;
  readonly key: string;
}

async function seedDecision(before: readonly string[]): Promise<SeededDecision> {
  const issue = await createIssue({
    project: "HOLD",
    spec: [
      "# Lease handover",
      "",
      ...before,
      "",
      `:::ask{#${BLOCK} urgency="med" multiple="false" state="open"}`,
      LEASE_QUESTION,
      "",
      "- One minute",
      "- One hour",
      ":::",
      "",
      LONG_SPEC,
      "",
    ].join("\n"),
    title: "Lease handover",
  });
  let ask = "";
  await expect
    .poll(async () => {
      ask = (await getInbox()).find((row) => row.block_id === BLOCK)?.id ?? "";
      return ask;
    })
    .not.toBe("");
  return {
    artifact: issue.primary_artifact_id,
    card: "article[data-ask-card]",
    key: issue.key,
    row: ask,
  };
}

function scroller(page: Page): Locator {
  return page.getByTestId("inbox-pane-scroller");
}

function heldFoot(card: Locator): Locator {
  return card.locator("[data-held-foot]").last();
}

async function footGap(page: Page, card: Locator): Promise<number> {
  const frame = await boxOf(card, "the card");
  const column = await boxOf(scroller(page), "the reading column");
  const pane = await boxOf(
    card.locator("xpath=ancestor::*[@data-testid='inbox-pane'][1]"),
    "the reading pane"
  );
  const foot = await boxOf(heldFoot(card), "the held foot");
  return Math.max(
    Math.abs(Math.round(frame.bottom - foot.bottom)),
    Math.round(column.bottom - foot.top),
    Math.abs(Math.round(pane.bottom - foot.bottom))
  );
}

async function openType(page: Page, width: number, seeded: Seeded): Promise<Locator> {
  await page.setViewportSize({ height: 900, width });
  await page.goto(INBOX);
  await selectRow(page, seeded.row);
  const card = inboxPane(page).locator(seeded.card).first();
  await expect(card, "the open card").toBeVisible();
  await expect(heldFoot(card).getByRole("textbox"), "the box in the held foot").toBeVisible();
  return card;
}

async function scrollTo(page: Page, part: number): Promise<number> {
  return scroller(page).evaluate((column, at) => {
    column.scrollTop = Math.round((column.scrollHeight - column.clientHeight) * at);
    return column.scrollTop;
  }, part);
}

for (const type of CARD_TYPES) {
  for (const width of [1440, 1024, 390]) {
    // SLOW(>=2s): one card with six replies seeded, then read at three scroll places.
    test(`a ${type} at ${width} px holds its conversation, box and buttons at the pane's bottom at the start, the middle and the end`, async ({
      page,
    }) => {
      const seeded = await seedType(type);
      const card = await openType(page, width, seeded);
      const overflow = await scroller(page).evaluate(
        (column) => column.scrollHeight - column.clientHeight
      );
      const places = (
        [
          ["start", 0],
          ["middle", 0.5],
          ["end", 1],
        ] as const
      ).filter(([, part]) => part === 0 || overflow > 0);
      const footTops: number[] = [];
      for (const [where, part] of places) {
        await scrollTo(page, part);
        await expect
          .poll(async () => footGap(page, card), {
            message: `${where}: the foot stands at the column's bottom`,
          })
          .toBeLessThanOrEqual(2);
        footTops.push((await boxOf(heldFoot(card), "the held foot")).top);
      }
      expect(
        footTops.map((top) => Math.round(top - (footTops[0] ?? 0))),
        "the foot stands at one place at the start, the middle and the end"
      ).toEqual(places.map(() => 0));
      await expect
        .poll(
          async () => {
            await scrollTo(page, 1);
            return card.evaluate((frame) => {
              const content = frame.querySelector("[data-inbox-pane-content]");
              const foot = [...frame.querySelectorAll("[data-held-foot]")].at(-1);
              return content === null || foot === undefined
                ? Number.NaN
                : content.getBoundingClientRect().bottom - foot.getBoundingClientRect().top;
            });
          },
          { message: "at the end the text stands above the foot" }
        )
        .toBeLessThanOrEqual(1);
    });
  }
}

for (const width of [1440, 390]) {
  // SLOW(>=2s): one decision seeded, its document's read refused through the client's own retries, then read again.
  test(`a decision at ${width} px whose document cannot be read says so with Retry and keeps its options and box, and Retry draws the document`, async ({
    page,
  }) => {
    const seeded = await seedType("decision");
    const refusedRead = "**/api/v1/artifacts/*";
    await page.route(refusedRead, (route) =>
      route.fulfill({
        body: JSON.stringify({
          code: "DOC_SERVICE_UNAVAILABLE",
          error: "document service is unavailable",
        }),
        contentType: "application/json",
        status: 500,
      })
    );
    const card = await openType(page, width, seeded);
    const failure = card.getByRole("alert").filter({ hasText: "Could not open the document." });
    const retry = failure.getByRole("button", { name: "Retry" });
    await expect(retry).toBeVisible({ timeout: 30_000 });
    await card.getByText("One hour", { exact: true }).click();
    await expect(card.getByRole("radio", { name: "One hour" })).toBeChecked();

    await page.unroute(refusedRead);
    await retry.click();
    await expect(card.locator(`[data-block-id="${BLOCK}"]`)).toBeVisible();
    await expect(failure).toHaveCount(0);
    await expect(card.getByRole("radio", { name: "One hour" })).toBeChecked();
  });
}

const SENT = "Noted: the mirror keeps the lease.";

async function countScrollWrites(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const writes: string[] = [];
    Object.assign(window, { scrollWrites: writes });
    const note = (what: string, element: Element) => {
      const column = element.closest("[data-inbox-pane-scroller]");
      if (column !== null && (what !== "scrollIntoView" || column !== element)) writes.push(what);
    };
    const top = Object.getOwnPropertyDescriptor(Element.prototype, "scrollTop");
    if (top?.set !== undefined && top.get !== undefined) {
      const { get, set } = top;
      Object.defineProperty(Element.prototype, "scrollTop", {
        ...top,
        get,
        set(this: Element, value: number) {
          note("scrollTop", this);
          set.call(this, value);
        },
      });
    }
    for (const name of ["scrollTo", "scrollBy", "scrollIntoView"] as const) {
      const original = Element.prototype[name] as (...args: unknown[]) => void;
      Object.defineProperty(Element.prototype, name, {
        configurable: true,
        value(this: Element, ...args: unknown[]) {
          note(name, this);
          return original.apply(this, args);
        },
        writable: true,
      });
    }
  });
}

async function scrollWrites(page: Page, clear = false): Promise<readonly string[]> {
  return page.evaluate((emptied) => {
    const writes: unknown =
      "scrollWrites" in window ? Reflect.get(window, "scrollWrites") : undefined;
    if (!Array.isArray(writes)) throw new Error("the scroll writes are not counted");
    const seen = writes.map(String);
    if (emptied) writes.length = 0;
    return seen;
  }, clear);
}

async function placeAt(page: Page, selector: string, below: number): Promise<void> {
  await scroller(page).evaluate(
    (column, [inside, offset]) => {
      const target = column.querySelector(inside);
      if (target === null) throw new Error(`no ${inside} in the column`);
      column.scrollTop +=
        target.getBoundingClientRect().top - column.getBoundingClientRect().top - offset;
    },
    [selector, below] as const
  );
}

async function footRow(foot: Locator): Promise<{ box: number; buttons: number[] }> {
  return foot.evaluate((held) => {
    const box = held.querySelector("[data-held-foot-box]") ?? held;
    const frame = box.querySelector("textarea")?.closest("label");
    return {
      box: frame?.getBoundingClientRect().bottom ?? Number.NaN,
      buttons: [
        ...new Set(
          [...box.querySelectorAll("button:not([data-ask-box-head] *)")].map((one) =>
            Math.round(one.getBoundingClientRect().top)
          )
        ),
      ].sort((a, b) => a - b),
    };
  });
}

const INBOX_READS = /\/api\/v1\/(inbox|me\/replies)(\?|$)/;

async function sendFromFoot(
  page: Page,
  foot: Locator,
  whileReadHeld: () => Promise<void>
): Promise<void> {
  const box = foot.getByRole("textbox").first();
  const send = await boxOf(
    foot.getByRole("button", { name: /^(Ask back|Reply|Send)$/ }).first(),
    "the send button"
  );
  const gate = Promise.withResolvers<void>();
  let held = 0;
  const hold = async (route: Route) => {
    if (route.request().method() !== "GET") return route.fallback();
    held += 1;
    await gate.promise;
    return route.fallback();
  };
  await page.route(INBOX_READS, hold);
  try {
    await page.mouse.click((send.left + send.right) / 2, (send.top + send.bottom) / 2);
    await expect(box, "the reply landed").toHaveValue("");
    await expect
      .poll(() => held, { message: "the Inbox's read after the send is held" })
      .toBeGreaterThan(0);
    await twoFrames(page);
    await whileReadHeld();
  } finally {
    gate.resolve();
    await page.unroute(INBOX_READS, hold);
  }
  await expect(foot.getByRole("status").filter({ hasText: "Reply sent" })).toBeVisible();
  await page.waitForLoadState("networkidle");
  await expect(foot.getByRole("status").filter({ hasText: "Reply sent" })).toBeVisible();
  await expect(box).toHaveValue("");
}

async function ownReplyPlace(foot: Locator) {
  await expect(foot.locator("[data-foot-conversation]"), "the conversation").toHaveAttribute(
    "data-foot-conversation",
    "open"
  );
  await expect(
    foot.locator("[data-foot-replies]").getByText(SENT, { exact: true }),
    "the reader's own reply"
  ).toBeInViewport({ ratio: 1 });
  return foot.locator("[data-foot-replies]").evaluate((replies, sent) => {
    const area = replies.getBoundingClientRect();
    const last = [...replies.querySelectorAll("[data-reply], [data-inbox-thread-turn]")].at(-1);
    const drawn = last?.getBoundingClientRect();
    return {
      isLast: last?.textContent?.includes(sent) ?? false,
      whole: drawn !== undefined && drawn.top >= area.top - 1 && drawn.bottom <= area.bottom + 1,
    };
  }, SENT);
}

async function typeInFoot(page: Page, foot: Locator): Promise<void> {
  const box = foot.getByRole("textbox").first();
  const field = await boxOf(box, "the box");
  await page.mouse.click((field.left + field.right) / 2, (field.top + field.bottom) / 2);
  await expect(box).toBeFocused();
  await page.keyboard.type(SENT);
}

for (const type of CARD_TYPES) {
  const inDocument = type === "approval" || type === "decision";
  for (const width of [1440, 390]) {
    const what = inDocument
      ? "keeps the line the reader reads in the document to the pixel"
      : "keeps the line the reader reads to the pixel";
    // SLOW(>=2s): one card with six replies seeded, then a reply typed and sent from the foot.
    const before = width === 1440 ? "scrolled up" : "folded";
    test(`a reply sent from a ${type} at ${width} px ${what}${inDocument ? "" : ", writes no scroll position"}, shows the reply in the foot's conversation the reader had ${before}, and says Reply sent in the foot`, async ({
      page,
    }) => {
      await countScrollWrites(page);
      const seeded = await seedType(type);
      const card = await openType(page, width, seeded);
      const foot = heldFoot(card);
      if (inDocument) {
        await expect(
          card
            .locator("[data-ask-documents]")
            .getByText(/^Step 24:/)
            .first(),
          "the document drawn"
        ).toBeVisible();
        await page.waitForLoadState("networkidle");
        await placeAt(page, "[data-ask-documents]", -300);
      } else {
        await scrollTo(page, 0.5);
      }
      const conversation = foot.locator("[data-foot-line]");
      if ((await conversation.getAttribute("aria-expanded")) === String(before === "folded")) {
        await conversation.click();
      }
      if (before === "scrolled up") {
        await foot.getByRole("button", { name: /^Show \d+ earlier repl/ }).click();
        await foot.locator("[data-foot-replies]").evaluate((replies) => {
          replies.scrollTop = 0;
        });
      }
      await expect(conversation).toHaveAttribute("aria-expanded", String(before !== "folded"));
      await twoFrames(page);
      expect(await scrollWrites(page, true), "the test's own scroll").not.toHaveLength(0);
      const row = await footRow(foot);
      const read = async () => {
        await twoFrames(page);
        return scroller(page).evaluate(
          (column, within) => {
            let at = column.querySelector<HTMLElement>("[data-reader-place]");
            if (at === null) {
              const line = column.getBoundingClientRect().top + 120;
              at =
                [...column.querySelectorAll<HTMLElement>(`${within} *`)].find(
                  (one) =>
                    one.childElementCount === 0 &&
                    (one.textContent ?? "").trim().length >= 20 &&
                    one.getBoundingClientRect().top >= line
                ) ?? null;
              at?.setAttribute("data-reader-place", "");
            }
            return at === null
              ? null
              : {
                  text: (at.textContent ?? "").trim().slice(0, 120),
                  top: at.getBoundingClientRect().top,
                };
          },
          inDocument ? "[data-ask-documents]" : "[data-inbox-pane-content]"
        );
      };
      const place = await read();
      expect(place?.text, "a line of text under the reader").toBeTruthy();
      await typeInFoot(page, foot);
      expect(await read(), "the reader's line while they type").toEqual(place);
      const box = foot.getByRole("textbox").first();
      await box.evaluate((node) => (node as HTMLElement).blur());
      await box.evaluate((node) => (node as HTMLElement).focus());
      expect(await read(), "the reader's line once the box takes the focus again").toEqual(place);
      await sendFromFoot(page, foot, async () => {
        expect(
          await footRow(foot),
          "the box and its buttons while the Inbox's read is held"
        ).toEqual(row);
        expect(await read(), "the reader's line while the Inbox's read is held").toEqual(place);
      });
      expect(await read(), "the reader's line once the reply is sent and the reads land").toEqual(
        place
      );
      expect(await footRow(foot), "the box and its buttons stay where they were").toEqual(row);
      expect(await ownReplyPlace(foot), "the reader's own reply after the send").toEqual({
        isLast: true,
        whole: true,
      });
      if (!inDocument) {
        expect(await scrollWrites(page), "scroll positions the app wrote").toEqual([]);
      }
      await foot.getByRole("textbox").first().click();
      await page.keyboard.type("A");
      await expect(foot.getByText("Reply sent")).toHaveCount(0);
    });
  }
}

async function copiesOf(card: Locator, text: string): Promise<{ all: number; inView: number }> {
  return card.evaluate((frame, words) => {
    const column = frame.querySelector("[data-inbox-pane-scroller]")?.getBoundingClientRect();
    if (column === undefined) throw new Error("the card draws no reading column");
    const walk = document.createTreeWalker(frame, NodeFilter.SHOW_TEXT);
    let all = 0;
    let inView = 0;
    for (let node = walk.nextNode(); node !== null; node = walk.nextNode()) {
      const holder = node.parentElement;
      if (holder === null || !(node.textContent ?? "").includes(words)) continue;
      if (!holder.checkVisibility({ visibilityProperty: true })) continue;
      all += 1;
      const box = holder.getBoundingClientRect();
      if (box.bottom > column.top && box.top < column.bottom) inView += 1;
    }
    return { all, inView };
  }, text);
}

function decisionBlock(card: Locator): Locator {
  return card.locator(`[data-dispatch-ask-block="${BLOCK}"]`);
}

async function openDecision(page: Page, width: number, seeded: SeededDecision): Promise<Locator> {
  const card = await openType(page, width, seeded);
  await expect(
    decisionBlock(card).getByText(LEASE_QUESTION, { exact: true }),
    "the question in its block"
  ).toBeInViewport({ ratio: 1 });
  await expect(
    decisionBlock(card).getByRole("radio").last(),
    "the last option in the block"
  ).toBeInViewport({ ratio: 1 });
  return card;
}

async function savedAnswer(ask: string) {
  const { answer } = (await getAsk(ask)).ask;
  return answer == null ? null : { selected: answer.selected, text: answer.text ?? null };
}

for (const width of [1440, 1024, 390]) {
  // SLOW(>=2s): a question and a decision seeded, both opened from the list, then the decision answered.
  test(`a decision at ${width} px stands once, in its block under its section's heading, with its box where a question's is, and the foot's Answer sends the option pressed in the block${width < 1024 ? " @phone" : ""}`, async ({
    page,
  }) => {
    const plain = await seedQuestion();
    await createProject({ key: "HOLD", name: "Hold" });
    const seeded = await seedDecision(WINDOW_SECTION);
    const question = await openType(page, width, { card: "article[data-ask-card]", row: plain.id });
    const plainBox = await boxOf(heldFoot(question).getByRole("textbox"), "a question's box");

    const card = await openDecision(page, width, seeded);
    const block = decisionBlock(card);
    const hour = block.getByRole("radio", { exact: true, name: "One hour" });
    expect(await copiesOf(card, LEASE_QUESTION), "the question's copies in the pane").toEqual({
      all: 1,
      inView: 1,
    });
    expect(await copiesOf(card, "One hour"), "the option's copies in the pane").toEqual({
      all: 1,
      inView: 1,
    });
    const heading = await boxOf(
      card.getByRole("heading", { exact: true, name: WINDOW_HEADING }),
      "the section's heading"
    );
    const head = await boxOf(card.locator("[data-pane-head]"), "the card's head");
    expect(heading.top - head.bottom, "the heading stands under the head").toBeGreaterThan(-1);
    expect(heading.top - head.bottom, "the heading stands under the head").toBeLessThanOrEqual(8);
    await expect(block.locator("[data-ask-answer]"), "a box in the block").toHaveCount(0);
    expect(
      (await boxOf(heldFoot(card).getByRole("textbox"), "the decision's box")).top,
      "the box stands where a question's does"
    ).toBeCloseTo(plainBox.top, 0);

    await scrollTo(page, 0);
    await expect(
      card.getByRole("heading", { exact: true, name: "Lease handover" })
    ).toBeInViewport();
    expect(
      await copiesOf(card, LEASE_QUESTION),
      "the question's copies with the document's start in view"
    ).toEqual({ all: 1, inView: 0 });

    await hour.click();
    await expect(hour).toBeChecked();
    await heldFoot(card).getByRole("button", { exact: true, name: "Answer" }).click();
    await expect
      .poll(() => savedAnswer(seeded.row), { message: "the answer the server holds" })
      .toEqual({ selected: ["One hour"], text: null });
  });
}

for (const width of [1440, 1024, 390]) {
  // SLOW(>=2s): a decision in a long document seeded, read to its end, then brought back.
  test(`at ${width} px Skip to the answer from the document's end brings the decision's question and options back into view, with the focus on the first option`, async ({
    page,
  }) => {
    await createProject({ key: "HOLD", name: "Hold" });
    const seeded = await seedDecision(WINDOW_SECTION);
    const card = await openDecision(page, width, seeded);
    const block = decisionBlock(card);
    await scrollTo(page, 1);
    await expect(block.getByRole("radio").first()).not.toBeInViewport();
    const menu = await openCardMore(await headControls(page));
    await expect(
      menu.getByRole("menuitem", { name: "Show in the document" }),
      "a second way back"
    ).toHaveCount(0);
    await menu.getByRole("menuitem", { name: "Skip to the answer" }).click();
    await expect(block.getByRole("radio").first()).toBeFocused();
    await expect(block.getByText(LEASE_QUESTION, { exact: true })).toBeInViewport({ ratio: 1 });
    await expect(block.getByRole("radio").last()).toBeInViewport({ ratio: 1 });
    const head = await boxOf(card.locator("[data-pane-head]"), "the card's head");
    const question = await boxOf(block.getByText(LEASE_QUESTION, { exact: true }), "the question");
    expect(question.top, "the question stands below the head").toBeGreaterThanOrEqual(head.bottom);
  });
}

// SLOW(>=2s): a decision in a long document seeded, then answered with the keyboard alone.
test("a decision is answered with the keyboard: a digit picks the option in its block, Enter goes to the foot's box, and Ctrl+Enter sends both", async ({
  page,
}) => {
  await createProject({ key: "HOLD", name: "Hold" });
  const seeded = await seedDecision(WINDOW_SECTION);
  const card = await openDecision(page, 1440, seeded);
  await page.keyboard.press("2");
  await expect(
    decisionBlock(card).getByRole("radio", { exact: true, name: "One hour" })
  ).toBeChecked();
  await page.keyboard.press("Enter");
  await expect(heldFoot(card).getByRole("textbox")).toBeFocused();
  await page.keyboard.type("Only for the slow region.");
  await page.keyboard.press("Control+Enter");
  await expect
    .poll(() => savedAnswer(seeded.row), { message: "the answer the server holds" })
    .toEqual({ selected: ["One hour"], text: "Only for the slow region." });
});

const REWORDED_LEASE = "How long does the mirror keep the lease while the ledger moves?";

for (const width of [1440, 390]) {
  // SLOW(>=2s): a decision in a long document seeded, rewritten by the fake model, then read back.
  test(`at ${width} px a decision's rewrite and its earlier wording stand in its block, once each, and the question does not move`, async ({
    page,
  }) => {
    await createProject({ key: "HOLD", name: "Hold" });
    const seeded = await seedDecision(WINDOW_SECTION);
    await setModelRules([
      rewriteRule(rewriteText(REWORDED_LEASE, [{ label: "One minute" }, { label: "One hour" }]), {
        held: true,
      }),
    ]);
    const card = await openDecision(page, width, seeded);
    const block = decisionBlock(card);
    const placed = await boxOf(block.getByText(LEASE_QUESTION, { exact: true }), "the question");
    await rewriteAsk(seeded.row);
    await expect(badgeOf(block), "the block says it is being rewritten").toHaveText("Rewriting…");
    await expect.poll(releaseModelCalls).toBeGreaterThan(0);
    await expect(badgeOf(block)).toHaveText("Rewritten", { timeout: 20_000 });
    const reworded = block.getByText(REWORDED_LEASE, { exact: true });
    await expect(reworded).toBeInViewport({ ratio: 1 });
    expect((await boxOf(reworded, "the new wording")).top, "the question's place").toBeCloseTo(
      placed.top,
      0
    );
    expect(await copiesOf(card, REWORDED_LEASE), "the new wording's copies").toEqual({
      all: 1,
      inView: 1,
    });
    expect((await copiesOf(card, LEASE_QUESTION)).all, "the old wording's copies").toBe(0);

    await badgeOf(block).click();
    await expect(badgeOf(block)).toHaveText("Original");
    const original = block.getByText(LEASE_QUESTION, { exact: true });
    await expect(original).toBeInViewport({ ratio: 1 });
    expect((await boxOf(original, "the earlier wording")).top, "the question's place").toBeCloseTo(
      placed.top,
      0
    );
    expect(await copiesOf(card, LEASE_QUESTION), "the earlier wording's copies").toEqual({
      all: 1,
      inView: 1,
    });
    expect((await copiesOf(card, REWORDED_LEASE)).all, "the new wording's copies").toBe(0);
  });
}

for (const width of [1440, 1024, 390]) {
  // SLOW(>=2s): a decision in a long document seeded and answered, then opened by a reply under it.
  test(`at ${width} px a reply under an answered decision opens at the decision, which stands once, in its block, with its answer`, async ({
    page,
  }) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "HOLD", name: "Hold" });
    const seeded = await seedDecision(WINDOW_SECTION);
    await answerAsk(seeded.row, {
      expected_edited_at: null,
      selected: ["One hour"],
      text: "Only for the slow region.",
    });
    await createComment(
      seeded.key,
      { ask_id: seeded.row, body: "The slow region now holds it for an hour." },
      asSession()
    );
    await page.setViewportSize({ height: 900, width });
    await page.goto(INBOX);
    await selectRow(page, replyRowId(seeded.row));
    const card = inboxPane(page).locator("article[data-ask-card]").first();
    const block = decisionBlock(card);
    await expect(block.getByText(LEASE_QUESTION, { exact: true })).toBeInViewport({ ratio: 1 });
    await expect(block.getByText("Only for the slow region.")).toBeInViewport({ ratio: 1 });
    await expect(block.locator("[data-ask-record]")).toContainText("One hour");
    expect(await copiesOf(card, LEASE_QUESTION), "the question's copies").toEqual({
      all: 1,
      inView: 1,
    });
    await expect(block.getByRole("radio"), "an option to pick").toHaveCount(0);
  });
}

for (const width of [1440, 1024, 390]) {
  // SLOW(>=2s): a decision in a long document seeded, read while its document is refused, then retried and answered.
  test(`at ${width} px a decision whose document cannot be read draws its question with the reason and a Retry, keeps what is typed once the document lands, and is answered`, async ({
    page,
  }) => {
    await createProject({ key: "HOLD", name: "Hold" });
    const seeded = await seedDecision(WINDOW_SECTION);
    const text = (url: URL) => url.pathname === `/api/v1/artifacts/${seeded.artifact}/text`;
    await page.route(text, (route) =>
      route.fulfill({
        body: JSON.stringify({ error: "the document store is down" }),
        contentType: "application/json",
        status: 503,
      })
    );
    const card = await openType(page, width, seeded);
    const refusal = card.getByRole("alert");
    await expect(refusal).toContainText("Could not open the document.");
    const asked = await boxOf(card.locator("[data-ask-byline]"), "who asked");
    const reason = await boxOf(refusal, "the reason");
    expect(Math.round(asked.top - reason.bottom), "the step under the reason").toBe(12);
    await expect(card.getByText(LEASE_QUESTION, { exact: true })).toBeInViewport({ ratio: 1 });
    await expect(card.getByRole("radio").last()).toBeInViewport({ ratio: 1 });
    expect((await copiesOf(card, LEASE_QUESTION)).all, "the question's copies").toBe(1);
    await expect(decisionBlock(card), "no document is drawn").toHaveCount(0);

    await card.getByRole("radio", { exact: true, name: "One hour" }).click();
    const box = heldFoot(card).getByRole("textbox");
    await box.fill("Only for the slow region.");
    await page.unroute(text);
    await refusal.getByRole("button", { exact: true, name: "Retry" }).click();
    const block = decisionBlock(card);
    await expect(block.getByText(LEASE_QUESTION, { exact: true })).toBeInViewport({ ratio: 1 });
    await expect(refusal).toHaveCount(0);
    expect((await copiesOf(card, LEASE_QUESTION)).all, "the question's copies").toBe(1);
    await expect(block.getByRole("radio", { exact: true, name: "One hour" })).toBeChecked();
    await expect(box).toHaveValue("Only for the slow region.");
    await heldFoot(card).getByRole("button", { exact: true, name: "Answer" }).click();
    await expect
      .poll(() => savedAnswer(seeded.row), { message: "the answer the server holds" })
      .toEqual({ selected: ["One hour"], text: "Only for the slow region." });
  });
}
