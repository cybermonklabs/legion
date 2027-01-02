/** @stack real the card draws the server's ask, its thread, its issue and its approval request */
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { type FakeSession, setLiveSessions, setSessionSendState } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  editArtifact,
  getAsk,
  getInbox,
  getIssue,
  latestVersion,
  patchIssue,
  renameArtifact,
  requestApproval,
  reviewArtifact,
  rewriteAsk,
  snoozeAsk,
  uploadIssueFile,
  withOpenedAsk,
} from "./api";
import { badgeOf, rewriteRule, rewriteText } from "./ask-card";
import { CARD_PARTS, drawnParts, expectOnePlaceEach, settledParts, watchParts } from "./card-parts";
import { recordClipboard } from "./clipboard";
import { readsDocument } from "./document-reads";
import { releaseModelCalls, setModelRules } from "./fake-model-helpers";
import { versionPath } from "./file-kinds";
import { listOf, listTrigger, pickFromList } from "./filters";
import { nextFrames } from "./frames";
import { expectNoteOverTheHead, expectWholeReason, headBand } from "./head-note";
import { attachShot, drawer } from "./inbox-drawer";
import {
  DONE,
  dragDividerTo,
  firstWordPlace,
  headControls,
  headMenu,
  inboxPane,
  inboxRow,
  openCardMore,
  openFootConversation,
  readingView,
  selectRow,
} from "./inbox-pane";
import { headRoom } from "./inbox-pane-scroll";
import {
  agentRowId,
  asSession,
  holdReadMarks,
  replyRowId,
  seedAgentThread,
  seedAskThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { TYPEFACE } from "./issue-page-typeface";
import { inboxRead, openInboxDrawer } from "./pick-writes";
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

// SLOW(>=2s): one question seeded, its card read at 1440 with the sidebar shown, then hidden with the list dragged away.
test("the card head is one line from 768 px: the priority, urgency, status, issue and actions, with the kind last at its right edge", async ({
  page,
}) => {
  const { id } = await seedQuestion();
  const card = await openCard(page, 1440, id);
  const head = card.locator("[data-ask-card-head]");
  const line = card.locator("[data-pane-head-line]");
  const selectors = {
    priority: "[data-ask-head-priority]",
    urgency: "[data-ask-head-urgency]",
    status: "[data-ask-head-status]",
    issue: "[data-ask-head-issue]",
    snooze: "[data-inbox-snooze]",
    more: "[data-ask-more]",
    kind: "[data-ask-kind]",
  } as const;
  const order = Object.keys(selectors) as (keyof typeof selectors)[];
  const inDocument = await head.evaluate(
    (root, wanted) =>
      wanted.map((selector) => {
        const all = [...root.querySelectorAll("*")];
        const found = root.querySelector(selector);
        return found === null ? -1 : all.indexOf(found);
      }),
    order.filter((name) => name !== "kind").map((name) => selectors[name])
  );
  expect(
    inDocument.every((at) => at >= 0),
    "every head part is drawn"
  ).toBe(true);
  expect(
    [...inDocument].sort((a, b) => a - b),
    "the head's reading order"
  ).toEqual(inDocument);

  const read = async (at: string): Promise<Box> => {
    const drawn = await boxOf(line, `${at}: the head's line`);
    await expect(card.locator("[data-pane-head-second]"), `${at}: no second line`).toHaveCount(0);
    expect(drawn.height, `${at}: the head's one line`).toBe(44);
    const pad = await line.evaluate((root) => {
      const style = getComputedStyle(root.firstElementChild ?? root);
      return {
        left: Number.parseFloat(style.paddingLeft),
        right: Number.parseFloat(style.paddingRight),
      };
    });
    const boxes = new Map<string, Box>();
    for (const name of order) {
      const box = await boxOf(head.locator(selectors[name]).first(), `${at}: the ${name}`);
      expect(box.top, `${at}: the ${name} on the head's line`).toBeGreaterThanOrEqual(drawn.top);
      expect(box.bottom, `${at}: the ${name} on the head's line`).toBeLessThanOrEqual(drawn.bottom);
      boxes.set(name, box);
    }
    for (let index = 1; index < order.length; index++) {
      const before = boxes.get(order[index - 1] ?? "");
      const after = boxes.get(order[index] ?? "");
      if (before === undefined || after === undefined) throw new Error("the head lost a part");
      expect(
        after.left,
        `${at}: the ${order[index]} after the ${order[index - 1]}`
      ).toBeGreaterThanOrEqual(before.right - 1);
    }
    const priority = boxes.get("priority");
    const kind = boxes.get("kind");
    if (priority === undefined || kind === undefined) throw new Error("the head lost a part");
    expect(priority.left, `${at}: the priority at the head's left edge`).toBeLessThanOrEqual(
      drawn.left + pad.left
    );
    expect(
      Math.abs(drawn.right - pad.right - kind.right),
      `${at}: the kind at the right edge`
    ).toBeLessThanOrEqual(1);
    return drawn;
  };
  const narrow = await read("at 1440 px");

  await page.getByRole("button", { name: "Hide sidebar" }).click();
  await dragDividerTo(page, 0);
  await expect
    .poll(async () => (await boxOf(line, "the head's line")).left, {
      message: "the card is wider",
    })
    .toBeLessThan(narrow.left);
  await read("at 1440 px with the list dragged away");
});

for (const name of ["Priority", "Snooze", "More"] as const) {
  // SLOW(>=2s): one question seeded, its issue's Threads tab taken from 1728 to 1024 px and back with a head control focused, then open.
  test(`in an issue's Threads tab the head's ${name} keeps the focus and its open menu while the head crosses its width steps between 1728 and 1024 px on its one line`, async ({
    page,
  }) => {
    const { id, key } = await seedQuestion();
    await page.setViewportSize({ height: 900, width: 1728 });
    await page.goto(`${buildIssuePath({ key, kind: "threads", record: id })}?threads=1`);
    const card = page.locator(`article[data-ask-card="${id}"]`).filter({ visible: true });
    const head = card.locator("[data-ask-card-head]");
    const control = {
      More: head.locator("[data-ask-more]"),
      Priority: listTrigger(head, `Priority of ${key}`),
      Snooze: listTrigger(head, new RegExp(`^Snooze ${key}\\b`)),
    }[name];
    const cross = async (width: number) => {
      await page.setViewportSize({ height: 900, width });
      await expect(
        card.locator("[data-pane-head-second]"),
        `at ${width} px the head stands on one line`
      ).toHaveCount(0);
      await twoFrames(page);
      const line = await boxOf(card.locator("[data-pane-head-line]"), "the head's first line");
      expect(line.height, `at ${width} px the first line's height`).toBe(44);
      const frame = await boxOf(card, `the card at ${width} px`);
      expect(line.top - frame.top, `at ${width} px the first line opens the card`).toBe(1);
      const stands = await boxOf(control, `${name} at ${width} px`);
      const over = (stands.top + stands.bottom) / 2 < line.bottom;
      expect(over, `at ${width} px ${name} stands on the head's line`).toBe(true);
    };
    await cross(1728);

    await control.focus();
    for (const width of [1024, 1728]) {
      await cross(width);
      await expect.soft(control, `${name} keeps the focus at ${width} px`).toBeFocused();
    }

    await control.click();
    const menu = name === "More" ? headMenu(page) : listOf(control).first();
    await expect(menu, `${name} opens`).toBeVisible();
    for (const width of [1024, 1728]) {
      await cross(width);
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

// SLOW(>=2s): two approvals seeded, and the head of each read at 1024 and 1920 px.
test("an approval's head draws its kind in words or as the icon by the head's width alone, whatever the title, and the issue keeps at least 30% of the head", async ({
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
  const ids = new Map([
    [long, await approvalOf(long)],
    [short, await approvalOf(short)],
  ]);
  for (const width of [1024, 1920]) {
    for (const title of [short, long]) {
      const at = `at ${width} px with ${title === short ? "a short" : "a long"} title`;
      const band = (await openCard(page, width, ids.get(title) ?? "")).locator(
        "[data-ask-card-head]"
      );
      const word = band.locator("[data-ask-kind-word]");
      await expect(word, at).toHaveText("Approval request");
      const wordHeight = async () => (await boxOf(word, `${at}: the kind's word`)).height;
      if (width === 1920) {
        await expect
          .poll(wordHeight, { message: `${at}: the kind's word is drawn` })
          .toBeGreaterThan(10);
      } else {
        await expect
          .poll(wordHeight, { message: `${at}: the kind's word is left to its tooltip` })
          .toBeLessThanOrEqual(1);
      }
      const drawn = band.locator("[data-card-issue-title]");
      if (title === short && width === 1920) await expect(drawn, at).toHaveText(short);
      if (title === long && width === 1024) await expect(drawn, at).toHaveText(/ \S+…$/u);
      await expect
        .poll(
          () =>
            band.evaluate((head) => {
              const wide = (part: string) =>
                head.querySelector(part)?.getBoundingClientRect().width ?? Number.NaN;
              return wide("[data-ask-head-issue]") / wide("[data-pane-head-line]");
            }),
          { message: `${at}: the issue's share of the head` }
        )
        .toBeGreaterThanOrEqual(0.3);
    }
  }
});

// SLOW(>=2s): one question seeded and its head read at two widths of the page and three of the drawer.
test("the issue key stands 4 px more than a space before the title in the card's head, and copied text keeps the space", async ({
  page,
}) => {
  const { id, key } = await seedQuestion();
  const expectGap = async (card: Locator, at: string) => {
    const issue = card.locator(`[data-ask-card-head] [data-issue-unit="${key}"]`).first();
    await expect(issue, `${at}: the head names the issue`).toBeVisible();
    const read = await issue.evaluate((link) => {
      const drawnKey = link.querySelector("[data-ask-issue-key]");
      const title = link.querySelector("[data-card-issue-title]");
      const text = drawnKey?.firstChild;
      if (!(drawnKey instanceof HTMLElement) || title === null || !(text instanceof Text)) {
        return null;
      }
      const box = (from: Node, start: number, end: number) => {
        const range = document.createRange();
        range.setStart(from, start);
        range.setEnd(from, end);
        return range.getBoundingClientRect();
      };
      const letters = text.data.trimEnd().length;
      const words = document.createRange();
      words.selectNodeContents(title);
      const space = box(text, letters, text.data.length).width;
      return {
        gap: words.getBoundingClientRect().left - box(text, 0, letters).right,
        space,
        text: text.data,
      };
    });
    if (read === null) throw new Error(`${at}: the head draws no key and title`);
    expect(read.text, `${at}: the key ends with a no-break space`).toBe(`${key}\u00a0`);
    expect(read.space, `${at}: the space is drawn`).toBeGreaterThan(1);
    expect(read.gap - read.space, `${at}: the gap after the space`).toBeCloseTo(4, 0);
  };
  for (const width of [1440, 1024]) {
    await expectGap(await openCard(page, width, id), `at ${width} px`);
  }
  for (const width of [1440, 1024, 390]) {
    await page.setViewportSize({ height: 900, width });
    await page.goto(`/issues/${key}`);
    await openInboxDrawer(page);
    await expectGap(drawer(page), `in the drawer at ${width} px`);
  }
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
    await page.route(`**/api/v2/me/marks/ask/${id}`, (route: Route) =>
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

for (const width of [2560, 1440, 1024, 390]) {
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
    if (width < 2560) {
      await more.click();
      await page.getByRole("menuitem", { exact: true, name }).click();
    } else await card.getByRole("button", { exact: true, name }).click();

    const note = card.locator("[data-ask-head-refusal]");
    await expect(note, `${at} the refusal names its reason`).toContainText("another assignee");
    await expect(note.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
    expect(refused).toBe(true);
    await expect(more, `${at} Assign to me shuts More`).toHaveAttribute("aria-expanded", "false");
    await expectNoteOverTheHead(page, card, at, still);
  });
}

for (const { fits, width } of [
  { fits: true, width: 2560 },
  { fits: false, width: 1440 },
] as const) {
  // SLOW(>=2s): one question seeded on an issue nobody holds, then taken from the keyboard.
  test(`at ${width} px Assign to me ${fits ? "stands on the head's line after the issue" : "is a row of More"} beside a Blocking question, once for a screen reader, and the keyboard takes the issue with it`, async ({
    page,
  }) => {
    const { id, key } = await seedQuestion();
    await patchIssue(key, { priority: null });
    await sql(
      `UPDATE issues SET assignee = '' WHERE key = ${sqlLiteral(key)}`,
      `UPDATE asks SET urgency = 'blocking' WHERE id = ${sqlLiteral(id)}`
    );
    const card = await openCard(page, width, id);
    const head = card.locator("[data-ask-card-head]");
    const more = head.locator("[data-ask-more]");
    const name = { exact: true, name: `Assign ${key} to me` };
    const inHead = head.getByRole("button", name);
    const inMenu = page.getByRole("menuitem", name);
    await expect(inHead, "the button in the head").toHaveCount(fits ? 1 : 0);
    await openCardMore(card);
    await expect(inMenu, "the row of More").toHaveCount(fits ? 0 : 1);
    await page.keyboard.press("Escape");
    await expect(more, "Escape shuts More").toBeFocused();

    if (fits) {
      const line = await boxOf(card.locator("[data-pane-head-line]"), "the head's line");
      const button = await boxOf(inHead, "Assign to me");
      expect(button.top, "Assign to me on the head's line").toBeGreaterThanOrEqual(line.top);
      expect(button.bottom, "Assign to me on the head's line").toBeLessThanOrEqual(line.bottom);
      await head.locator(`[data-issue-unit="${key}"]`).focus();
      await page.keyboard.press("Tab");
      await expect(inHead, "Tab goes from the issue to Assign to me").toBeFocused();
    } else {
      await page.keyboard.press("Enter");
      await expect(inMenu, "Enter on More goes to its first row").toBeFocused();
    }
    await page.keyboard.press("Enter");
    await expect.poll(async () => (await getIssue(key)).assignee).toBe("alice");
    if (!fits) await expect(more, "the landed write shuts More").toBeFocused();
  });
}

// SLOW(>=2s): one question seeded, then More of its head opened and shut by six keys.
test("More of the card's head opens on its first row by Enter and ArrowDown and on its last by ArrowUp, arrows, Home, End and letters walk it, and Tab and Shift+Tab shut it @webkit @firefox", async ({
  page,
}) => {
  const { id } = await seedQuestion();
  const card = await openCard(page, 1440, id);
  const more = card.locator("[data-ask-card-head] [data-ask-more]").first();
  const rows = headMenu(page).getByRole("menuitem");
  await more.focus();
  for (const [key, row] of [
    ["Enter", rows.first()],
    ["ArrowDown", rows.first()],
    ["ArrowUp", rows.last()],
  ] as const) {
    await page.keyboard.press(key);
    await expect(row, `${key} on More`).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(rows, "Escape shuts More").toHaveCount(0);
    await expect(more, "Escape leaves the focus on More").toBeFocused();
  }
  await page.keyboard.press("ArrowUp");
  await expect(rows.last()).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(rows.first(), "ArrowDown goes round to the first row").toBeFocused();
  await page.keyboard.press("End");
  await expect(rows.last(), "End goes to the last row").toBeFocused();
  await page.keyboard.press("Home");
  await expect(rows.first(), "Home goes to the first row").toBeFocused();
  const copy = headMenu(page).getByRole("menuitem", { name: /^Copy reference / });
  await expect(copy).not.toBeFocused();
  await page.keyboard.press("c");
  await expect(copy, "a letter goes to the row that starts with it").toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await expect(rows, "Shift+Tab shuts More").toHaveCount(0);
  await expect(more, "Shift+Tab leaves the focus on More").toBeFocused();
  await page.keyboard.press("Enter");
  await expect(rows.first()).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(rows, "Tab shuts More").toHaveCount(0);
  await expect(more, "Tab goes on from More").not.toBeFocused();
});

// SLOW(>=2s): one question seeded on an issue nobody holds, and the window narrowed under its focused control.
test("a window that narrows until Assign to me moves into More gives More the focus, and the next key opens it", async ({
  page,
}) => {
  const { id, key } = await seedQuestion();
  await patchIssue(key, { priority: null });
  await sql(
    `UPDATE issues SET assignee = '' WHERE key = ${sqlLiteral(key)}`,
    `UPDATE asks SET urgency = 'blocking' WHERE id = ${sqlLiteral(id)}`
  );
  const card = await openCard(page, 2560, id);
  const head = card.locator("[data-ask-card-head]");
  const more = head.locator("[data-ask-more]");
  const name = { exact: true, name: `Assign ${key} to me` };
  const inHead = head.getByRole("button", name);
  await inHead.focus();
  await expect(inHead, "the button in the head").toBeFocused();
  const line = await boxOf(card.locator("[data-pane-head-line]"), "the head's line");
  const button = await boxOf(inHead, "Assign to me");
  expect(button.bottom, "Assign to me on the head's line").toBeLessThanOrEqual(line.bottom);
  await page.setViewportSize({ height: 900, width: 1440 });
  await expect(inHead, "the head has no room for the button").toHaveCount(0);
  await expect(more, "the focus follows Assign to me to More").toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("menuitem", name), "Assign to me is a row of More").toBeVisible();
});

// SLOW(>=2s): one question seeded on an issue nobody holds, and the window narrowed and widened under its open More.
test("More that stands open takes Assign to me in when the window narrows, and gives it back when it widens", async ({
  page,
}) => {
  const { id, key } = await seedQuestion();
  await patchIssue(key, { priority: null });
  await sql(
    `UPDATE issues SET assignee = '' WHERE key = ${sqlLiteral(key)}`,
    `UPDATE asks SET urgency = 'blocking' WHERE id = ${sqlLiteral(id)}`
  );
  const card = await openCard(page, 2560, id);
  const name = { exact: true, name: `Assign ${key} to me` };
  const inHead = card.locator("[data-ask-card-head]").getByRole("button", name);
  const menu = await openCardMore(card);
  const row = menu.getByRole("menuitem", name);
  await expect(inHead, "Assign to me in a wide head").toBeVisible();
  await expect(row, "no second Assign to me in More").toHaveCount(0);
  await page.setViewportSize({ height: 900, width: 1440 });
  await expect(inHead, "the head has no room for the button").toHaveCount(0);
  await expect(row, "the open More takes it in").toBeVisible();
  await page.setViewportSize({ height: 900, width: 2560 });
  await expect(inHead, "the head has room again").toBeVisible();
  await expect(row, "the open More gives it back").toHaveCount(0);
});

// SLOW(>=2s): one question of an agent with a long tmux target seeded, and its card opened at 320 px.
test("at 320 px a long tmux target with no hyphen in More breaks, and its copy sign stands inside the menu", async ({
  page,
}) => {
  const { key } = await seedQuestion();
  const tmux = `dispatch_release_candidate_${"planner_".repeat(8)}window:4.7`;
  const ask = await createAsk(
    key,
    { question: "Should the canary run overnight?" },
    { ...agent, actor: { ...agent.actor, origin: { session_title: "Planner", tmux } } }
  );
  const menu = await openCardMore(await openCard(page, 320, ask.id));
  const row = menu.getByRole("menuitem", { exact: true, name: `Copy tmux target ${tmux}` });
  const box = await boxOf(menu, "More");
  const sign = await boxOf(row.locator("[data-icon]"), "the copy sign");
  expect(sign.right, "the copy sign inside More").toBeLessThanOrEqual(box.right);
  expect(box.right, "More inside the window").toBeLessThanOrEqual(320);
  expect(sign.right - sign.left, "the copy sign keeps its size").toBe(16);
});

// SLOW(>=2s): one question seeded and opened in its issue's Threads tab at 1728 px, then the window narrowed under its focused Pin.
test("in an issue's Threads tab a window that narrows until Pin moves into More gives More the focus, and the next key opens it with Pin as a row", async ({
  page,
}) => {
  const { id, key } = await seedQuestion();
  await page.setViewportSize({ height: 900, width: 1728 });
  await page.goto(`${buildIssuePath({ key, kind: "threads", record: id })}?threads=1`);
  const head = page
    .locator(`article[data-ask-card="${id}"]`)
    .filter({ visible: true })
    .locator("[data-ask-card-head]");
  const pin = head.locator("[data-card-pin]");
  const more = head.locator("[data-ask-more]");
  await expect(pin, "Pin in a head of 37 rem or more").toBeVisible();
  await pin.focus();
  await expect(pin, "Pin in the head").toBeFocused();
  await page.setViewportSize({ height: 900, width: 1024 });
  await expect(pin, "a head under 37 rem has no room for Pin").toBeHidden();
  await expect(more, "the focus follows Pin to More").toBeFocused();
  await page.keyboard.press("Enter");
  await expect(
    page.getByRole("menuitem", { exact: true, name: "Pin" }),
    "Pin is a row of More"
  ).toBeVisible();
});

// SLOW(>=2s): one comment thread seeded and opened at 1146 px, then the window narrowed under its focused Mute.
test("a window that narrows the card's head under 32.25 rem until Mute moves into More gives More the focus, and the next key opens it with Mute as a row", async ({
  page,
}) => {
  const thread = await seedThread("comment", SUBJECT, [SPARE_FIRST]);
  await holdReadMarks(page);
  await page.setViewportSize({ height: 900, width: 1146 });
  await page.goto(INBOX);
  await selectRow(page, thread.row);
  const head = inboxPane(page).locator("[data-ask-card-head]").first();
  const mute = head.locator("[data-head-mute]").getByRole("button", { name: /^Mute: / });
  const more = head.locator("[data-ask-more]");
  await expect(mute, "Mute in a head of 32.25 rem or more").toBeVisible();
  await mute.focus();
  await expect(mute, "Mute in the head").toBeFocused();
  await page.setViewportSize({ height: 900, width: 1024 });
  await expect
    .poll(() => head.evaluate((band) => band.getBoundingClientRect().width), {
      message: "the head narrowed under 516 px",
    })
    .toBeLessThan(516);
  await expect(mute, "a head under 32.25 rem has no room for Mute").toBeHidden();
  await expect(more, "the focus follows Mute to More").toBeFocused();
  await page.keyboard.press("Enter");
  await expect(
    page.getByRole("menuitem", { name: /^Mute: / }),
    "Mute is a row of More"
  ).toBeVisible();
});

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
  test(`at ${width} px the head of an answered question's thread stands still when its read lands and names no end word${phone}`, async ({
    page,
  }) => {
    if (width < 1024) await drawInAppTypeface(page);
    await createProject({ key: "CARD", name: "Card" });
    const issue = await createIssue({
      project: "CARD",
      title: "Lease mirror: hand a refused lease back",
    });
    const id = await seedAskThread(issue.key, QUESTION, AGENT_ANSWERS);
    await expectThreadHeadStill(page, width, id, async (pane) => {
      await expect(pane.locator("[data-ask-result-headline]")).toBeVisible();
      await expect(pane.locator("[data-ask-card-head] [data-ask-state]")).toHaveCount(0);
    });
  });

  // SLOW(>=2s): four open questions that wait on another person and that the reader replied to, each opened with its read held, then let go.
  test(`at ${width} px the head of the thread of an open question that waits on another person stands still when its read lands and offers no Snooze, at each urgency${phone}`, async ({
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
          await expect(
            head.locator("[data-inbox-snooze]"),
            `${word}: a question that waits on bob offers alice no Snooze`
          ).toHaveCount(0);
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
      await page.route(`**/api/v2/me/marks/ask/${id}`, (route: Route) =>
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
      await page.getByRole("menuitem", { exact: true, name: `Assign ${key} to me` }).click();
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
  const ownReads = new RegExp(`^/api/v[12]/(asks/${id}|issues/${key})(/|$)`, "u");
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

const APPROVAL_PARTS = {
  ...CARD_PARTS,
  Approve: "[data-approval-request-approve]",
  "a document's name": "[data-request-document] > :first-child",
  "a document's tab": "[data-approval-document-tab]",
  "a reply's words": "[data-ask-thread] [data-reply] p:not([data-quote-skip])",
  "the change line": "[data-approval-marking]",
  "the document tabs": '[role="tablist"][aria-label="Document shown"]',
  "the version picker": "[data-approval-version]",
} as const;

for (const { covers, width } of [
  { covers: "one document", width: 1440 },
  { covers: "one document", width: 390 },
  { covers: "two documents", width: 1440 },
  { covers: "two documents", width: 1024 },
  { covers: "two documents", width: 390 },
  { covers: "two documents, the first approved,", width: 390 },
] as const) {
  const two = covers !== "one document";
  // SLOW(>=2s): one approval request seeded, its document reads held while the card is drawn, then let go.
  test(`at ${width} px the request, the conversation's line and Approve of an approval of ${covers} stay where they are drawn while its documents land${width < 1024 ? " @phone" : ""}`, async ({
    page,
  }) => {
    const firstApproved = covers === "two documents, the first approved,";
    const { id } = await seedApproval({ specApproved: firstApproved, withVerification: two });
    const { promise: held, resolve: release } = Promise.withResolvers<void>();
    await page.route(/\/api\/v[12]\/artifacts\//u, async (route) => {
      await held;
      await route.continue();
    });
    await watchParts(page, APPROVAL_PARTS);
    const card = await openCard(page, width, id);
    const named = card.locator("[data-request-document]");
    const document = card
      .locator("[data-ask-documents]")
      .getByRole("heading", { level: 1, name: firstApproved ? "Verification" : SPEC_HEADING });
    const room = card.locator("[data-held-foot] [data-foot-line-room]");
    await expect(room, "the conversation's line keeps its room while the item draws").toBeVisible();
    const roomPlace = await boxOf(room, "the line's room");
    await expect(named.first().getByText("spec.md")).toBeVisible();
    await expect
      .poll(async () => Object.keys(await drawnParts(page)), {
        message: "the parts drawn while the documents' reads are held",
      })
      .toEqual(
        expect.arrayContaining([
          "Approve",
          "a document's name",
          "question",
          ...(two
            ? ["a document's name 2", "a document's tab", "a document's tab 2", "the document tabs"]
            : []),
        ])
      );
    await expect(document, "the document while its reads are held").toHaveCount(0);
    await twoFrames(page);
    release();
    await expect(document).toBeVisible();
    const line = card.locator("[data-held-foot] [data-foot-line]");
    await expect(line, "the conversation's line once the item has drawn").toBeVisible();
    expect(
      Math.abs((await boxOf(line, "the line")).bottom - roomPlace.bottom),
      "the line stands in the room kept for it"
    ).toBeLessThanOrEqual(1);
    if (two) {
      await expect(named).toHaveText([
        `spec.md v1 · ${firstApproved ? "Approved" : "Awaiting approval"}`,
        "verification.md v1 · Awaiting approval",
      ]);
    }
    const at = `${width} px, an approval of ${covers}`;
    expectOnePlaceEach(await settledParts(page, at), at);
  });
}

const RECORD_PARTS = {
  ...CARD_PARTS,
  "a line of the record": "[data-ask-record] [data-ask-body] p",
  "the priority": "[data-ask-card-head] [data-ask-head-priority]",
  "the status": "[data-ask-card-head] [data-status-glyph]",
} as const;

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
  // SLOW(>=2s): one approval request with two replies seeded, then read at one width and its replies opened.
  test(`at ${width} px an approval reads its request, then its document, with its conversation at the foot above the note, and Approve, Request changes, Reply and the note inside the card`, async ({
    page,
  }) => {
    const { id } = await seedApproval();
    const card = await openCard(page, width, id);
    const documents = card.locator("[data-ask-documents]");
    await expect(documents.getByRole("heading", { name: SPEC_HEADING })).toBeVisible();
    const request = await boxOf(card.locator("[data-ask-question]"), "the request");
    const document = await boxOf(documents, "the document");
    expect(document.top, "the document under the request").toBeGreaterThan(request.bottom);
    const foot = card.locator("[data-held-foot]").last();
    await openFootConversation(foot);
    const reply = await boxOf(foot.getByText(ALICE_ASKS), "the conversation");
    const note = await boxOf(card.getByRole("textbox", { name: "Note (optional)" }), "the note");
    expect(reply.bottom, "the conversation above the note").toBeLessThanOrEqual(note.top);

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
  readonly spec: string;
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
  return { askId: ask.id, spec };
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
  const stuckTo = await card.evaluate((frame) =>
    Math.max(
      ...[...frame.querySelectorAll("[data-pane-head-line], [data-pane-stuck-line]")].map(
        (line) => line.getBoundingClientRect().bottom
      )
    )
  );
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
    await expect(picker).toHaveText("Version 3");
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
    await expect(picker).toHaveText("Version 3");
    await expectCountOfMarks(card, "verification.md v3", 2);

    await picker.click();
    await page
      .getByRole("listbox", { exact: true, name: "Version options" })
      .getByRole("option", { exact: true, name: "Version 2" })
      .click();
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

for (const { hasTouch, height, width } of [
  { hasTouch: false, height: 900, width: 1440 },
  { hasTouch: true, height: 664, width: 390 },
]) {
  test.describe(`${width} px, ${hasTouch ? "by touch" : "with a mouse"}`, () => {
    test.use({ hasTouch });

    // SLOW(>=2s): one request of two documents seeded, 24 versions of its spec, and one card read.
    test("the version choice gives the focus back, a held Enter picks no version, and 24 versions scroll inside the window", async ({
      page,
    }) => {
      const { askId, spec } = await seedTwoDocuments();
      for (let number = 4; number <= 24; number += 1) {
        await reword(spec, `Note 5, time ${number}`, number, [
          {
            find: number === 4 ? (ROLLOUT_NOTES[4] ?? "") : `Rollout note 5: time ${number - 1}.`,
            op: "replace",
            with: `Rollout note 5: time ${number}.`,
          },
        ]);
      }
      const card = await openCard(page, width, askId);
      await page.setViewportSize({ height, width });
      const picker = card.locator("[data-approval-version]");
      const list = page.getByRole("listbox", { exact: true, name: "Version options" });
      const version = (number: number) =>
        list.getByRole("option", { exact: true, name: `Version ${number}` });
      const drawn = (number: number) =>
        card.getByRole("region", { exact: true, name: `Document version ${number}` });
      const opened = Number((await picker.innerText()).replace("Version ", ""));
      await expect(drawn(opened)).toBeVisible();

      await picker.focus();
      await page.keyboard.down("Enter");
      await expect(list).toBeVisible();
      for (let repeat = 1; repeat <= 6; repeat += 1) {
        await page.keyboard.down("Enter");
        await nextFrames(page);
      }
      await page.keyboard.up("Enter");
      await expect(picker, "a held Enter picked a version").toHaveText(`Version ${opened}`);
      await expect(list).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(list).toBeHidden();
      await expect(picker).toBeFocused();

      await picker.press("ArrowDown");
      const search = page.getByRole("combobox", { exact: true, name: "Search versions" });
      await expect(search).toBeFocused();
      const marked = async (number: number) => {
        const id = await version(number).getAttribute("id");
        if (id === null) throw new Error(`UNKNOWN: the row of version ${number} has no id`);
        await expect(search, `the marked row is not version ${number}`).toHaveAttribute(
          "aria-activedescendant",
          id
        );
      };
      await marked(opened);
      const panel = await picker.getAttribute("aria-controls");
      if (panel === null) throw new Error("UNKNOWN: the button names no open panel");
      const box = await boxOf(page.locator(`[id="${panel}"]`), "the panel of versions");
      expect(box.top, "the panel starts above the window").toBeGreaterThanOrEqual(0);
      expect(box.bottom, "the panel ends below the window").toBeLessThanOrEqual(height);
      await search.fill("version 2");
      await expect(list.getByRole("option")).toHaveCount(6);
      await page.keyboard.press("ArrowUp");
      await marked(2);
      await page.keyboard.press("Enter");
      await expect(list).toBeHidden();
      await expect(picker).toHaveText("Version 2");
      await expect(drawn(2)).toBeVisible();
      await expect(picker, "the choice left the focus nowhere").toBeFocused();

      await (hasTouch ? picker.tap() : picker.click());
      await version(1).scrollIntoViewIfNeeded();
      await (hasTouch ? version(1).tap() : version(1).click());
      await expect(drawn(1)).toBeVisible();
      await expect(picker).toBeFocused();
    });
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
  const { artifact } = await uploadIssueFile(issue.key, {
    bytes: new TextEncoder().encode(LEASE_MAP),
    contentType: "image/svg+xml",
    name: "lease-map",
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
  await page.route(
    ({ pathname }) => pathname === versionPath(artifact),
    async (route) => {
      asked += 1;
      await gate.promise;
      await route.fulfill({ body: LEASE_MAP, contentType: "image/svg+xml" });
    }
  );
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
    await expect(card.getByRole("button", { exact: true, name: "Reaches 1" })).toBeVisible();
    await expect(
      heldFoot(card).locator("[data-foot-line]"),
      `${width} px: the conversation's line`
    ).toBeVisible();
    named[width] = (
      await card
        .locator("[data-ask-card-head] button, [data-held-foot] button")
        .evaluateAll((all) =>
          all.map((one) =>
            one.hasAttribute("data-foot-line")
              ? `the conversation's line: ${/\d+ repl(?:y|ies)/u.exec(one.textContent ?? "")?.[0] ?? ""}`
              : (one.getAttribute("aria-label") ?? one.textContent?.trim() ?? "")
          )
        )
    ).sort();
  }
  expect(named[1280], "1280 px").toContain("the conversation's line: 2 replies");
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

async function expectOneHeadLine(card: Locator, width: number, at: string): Promise<void> {
  if (width < 1024) return;
  await expect(card.locator("[data-pane-head-second]"), `${at}: no second head line`).toHaveCount(
    0
  );
  const line = await boxOf(card.locator("[data-pane-head-line]"), `${at}: the head's line`);
  expect(line.height, `${at}: the head's one line`).toBe(44);
}

// SLOW(>=2s): six questions seeded, each read at 390, 1024 or 1440 through a held rewrite
test("while a card is rewriting, rewritten or failed, its byline keeps asked and the time, the question and first control stay where they were, and from 1024 px its head keeps one line, at 390, 1024 and 1440 px", async ({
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
    await expectOneHeadLine(kept, width, `${width} px rewriting`);
    await expect.poll(releaseModelCalls).toBeGreaterThan(0);
    await expect(badgeOf(kept)).toHaveText("Rewritten", { timeout: 20_000 });
    await holdsByline(kept, before, `${width} px rewritten`);
    await expectOneHeadLine(kept, width, `${width} px rewritten`);

    const broken = await openCard(page, width, ids.broken);
    const unbroken = await bylineSpots(broken, `${width} px before a failed rewrite`);
    await rewriteAsk(ids.broken);
    await expect(badgeOf(broken)).toHaveText("Rewrite failed", { timeout: 20_000 });
    await holdsByline(broken, unbroken, `${width} px failed`);
    await expectOneHeadLine(broken, width, `${width} px failed`);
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
  await page.mouse.click((empty.left + empty.right) / 2, (empty.top + empty.bottom) / 2);
  await expect(box).toBeFocused();
  await page.keyboard.type("The rollback step names no owner.");
  for (const line of ["Step 4 says 25 minutes.", "Approve once both are in."]) {
    await page.keyboard.press("Shift+Enter");
    await page.keyboard.type(line);
  }
  const typed = await boxOf(box, "the note box");
  expect(typed.height, "three lines").toBeGreaterThan(empty.height + 20);
  expect(Math.abs(typed.bottom - empty.bottom), "the box grows upward").toBeLessThanOrEqual(1);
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

// SLOW(>=2s): one approval of a 40-step spec seeded, then a draft past the held box's six lines typed key by key.
test("a draft that grows the held box to its six lines and past them moves no word of the reading column, at its end or in its middle", async ({
  page,
}) => {
  await createProject({ key: "LDG", name: "Ledger" });
  const steps = Array.from(
    { length: 40 },
    (_, step) => `Step ${step + 1}: the mirror moves one shard, and the ledger reads it back.`
  );
  const issue = await createIssue({
    project: "LDG",
    spec: `# ${SPEC_HEADING}\n\n${steps.join("\n\n")}\n`,
    title: "Ledger cluster move",
  });
  const { ask } = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The mirror-first plan." }, agent)
  );
  const card = await openCard(page, 1440, ask.id);
  const column = scroller(page);
  await expect(card.getByText(steps.at(-1) ?? "")).toHaveCount(1);
  await expect
    .poll(() => column.evaluate((element) => element.scrollHeight - element.clientHeight))
    .toBeGreaterThan(300);
  const box = card.getByRole("textbox", { name: "Note (optional)" });
  await expect(box.locator("xpath=ancestor::*[@data-held-foot]")).toHaveCount(1);
  const empty = await boxOf(box, "the held box");
  await page.mouse.click((empty.left + empty.right) / 2, (empty.top + empty.bottom) / 2);
  await expect(box).toBeFocused();
  for (const where of ["end", "middle"] as const) {
    await box.fill("");
    await column.evaluate((element, atEnd) => {
      element.scrollTop = atEnd
        ? element.scrollHeight
        : (element.scrollHeight - element.clientHeight) / 2;
    }, where === "end");
    await twoFrames(page);
    const read = await column.evaluateHandle((element) => {
      const frame = element.getBoundingClientRect();
      const hit = document.elementFromPoint(
        frame.left + frame.width / 2,
        frame.top + frame.height / 3
      );
      if (hit === null || !element.contains(hit)) throw new Error("the column draws no word there");
      return hit;
    });
    const place = async () => ({
      column: Math.round(await column.evaluate((element) => element.scrollTop)),
      words: Math.round(await read.evaluate((element) => element.getBoundingClientRect().top)),
    });
    const before = await place();
    await page.keyboard.type("Line 1 of a long draft.");
    for (let line = 2; line <= 8; line++) {
      await page.keyboard.press("Shift+Enter");
      await twoFrames(page);
      expect(await place(), `${where}: line ${line} grows the box`).toEqual(before);
      await page.keyboard.type(`Line ${line} of a long draft.`);
    }
    expect(await shownLines(box), `${where}: the box stops at six lines`).toEqual({
      lines: 6,
      scrolls: true,
    });
    for (const press of ["a", "n", "d", "Space", "m", "o", "r", "e", "Backspace", "Backspace"]) {
      await page.keyboard.press(press);
      await twoFrames(page);
      expect(await place(), `${where}: ${press} in the long draft`).toEqual(before);
    }
  }
});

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
        .getByRole("button")
        .evaluateAll((all) => all.map((one) => Math.round(one.getBoundingClientRect().top)));
    const before = await buttonTops();
    expect(before.length, "the foot draws its buttons").toBeGreaterThan(0);
    const empty = await boxOf(box, "the box");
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
    expect(Math.abs(typed.bottom - empty.bottom), "the box grows upward").toBeLessThanOrEqual(1);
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
const TALL_QUESTION = [QUESTION, ...Array.from({ length: 40 }, (_, n) => `Step ${n + 1}.`)].join(
  "\n\n"
);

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

async function seedType(type: CardType, documentEnd = ""): Promise<Seeded> {
  await createProject({ key: "HOLD", name: "Hold" });
  if (type === "thread") {
    await setLiveSessions([THREAD_SESSION]);
    const issue = await createIssue({ project: "HOLD", title: "Lease handover" });
    const root = await createComment(issue.key, { body: `Root.\n\n${LONG_SPEC}` });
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
    const seeded = await seedDecision([LONG_SPEC], documentEnd);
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
  const ask = await createAsk(issue.key, { options: OPTIONS, question: TALL_QUESTION }, agent);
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

async function seedDecision(before: readonly string[], end = ""): Promise<SeededDecision> {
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
      ...(end === "" ? [] : [end, ""]),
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
  await expect(
    card.locator("[data-reply-box-before-read]"),
    "the box drawn before the thread's read landed"
  ).toHaveCount(0);
  return card;
}

async function readInOrder(page: Page, order: "oldest" | "newest"): Promise<void> {
  if (order === "oldest") return;
  await page.addInitScript(() => {
    window.localStorage.setItem("dispatch.inbox.thread-order:alice", "newest");
  });
}

async function scrollTo(page: Page, part: number): Promise<number> {
  return scroller(page).evaluate((column, at) => {
    column.scrollTop = Math.round((column.scrollHeight - column.clientHeight) * at);
    return column.scrollTop;
  }, part);
}

for (const type of CARD_TYPES) {
  for (const width of [1440, 1024, 390]) {
    for (const order of ["oldest", "newest"] as const) {
      // SLOW(>=2s): one card with six replies seeded, then read at three scroll places.
      test(`a ${type} at ${width} px, ${order} first, holds its box and buttons at the pane's bottom at the start, the middle and the end`, async ({
        page,
      }) => {
        const seeded = await seedType(type);
        await readInOrder(page, order);
        const card = await openType(page, width, seeded);
        await expect
          .poll(
            () => scroller(page).evaluate((column) => column.scrollHeight - column.clientHeight),
            { message: "the card is longer than the column" }
          )
          .toBeGreaterThan(200);
        const footTops: number[] = [];
        for (const [where, part] of [
          ["start", 0],
          ["middle", 0.5],
          ["end", 1],
        ] as const) {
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
        ).toEqual([0, 0, 0]);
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
}

for (const width of [1440, 390]) {
  // SLOW(>=2s): one decision seeded, its document's read refused through the client's own retries, then read again.
  test(`a decision at ${width} px whose document cannot be read says so with Retry and keeps its options and box, and Retry draws the document`, async ({
    page,
  }) => {
    const seeded = await seedType("decision");
    const refusedRead = (url: URL) => readsDocument(url);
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

const SUBJECT = "Which server should be restarted?";
const SPARE_FIRST = "Restart the spare first.";
const LONG_SUBJECT = `${SUBJECT}\n\n${REPLY_WORDS}\n\n1. The primary, which holds the lease.\n2. The spare.`;

type ThreadKind = "agent" | "ask" | "comment";

interface SeededThread {
  readonly failure: string;
  readonly id: string;
  readonly read: string;
  readonly row: string;
}

async function seedThread(
  kind: ThreadKind,
  first: string,
  replies: readonly string[]
): Promise<SeededThread> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "SUBJ", name: "Subject" });
  const { key } = await createIssue({ project: "SUBJ", title: "Restart runbook" });
  const failure = `Could not load this ${kind === "agent" ? "conversation" : "thread"}.`;
  if (kind === "agent") {
    const id = await seedAgentThread({ body: first, replies });
    const read = `/api/v2/agents/${THREAD_SESSION.session_id}/comments`;
    return { failure, id, read, row: agentRowId(id) };
  }
  if (kind === "ask") {
    const id = await seedAskThread(key, first, replies.join("\n\n"));
    return { failure, id, read: `/api/v1/asks/${id}`, row: replyRowId(id) };
  }
  const { id } = await createComment(key, { body: first });
  for (const body of replies) await createComment(key, { body, reply_to: id }, asSession());
  return { failure, id, read: `/api/v1/comments/${id}`, row: replyRowId(id) };
}

async function openHeldThread(
  page: Page,
  width: number,
  thread: SeededThread,
  answer: (route: Route) => Promise<void>
): Promise<Locator> {
  await holdReadMarks(page);
  await page.route(
    (url) => url.pathname === thread.read,
    (route) => (route.request().method() === "GET" ? answer(route) : route.fallback())
  );
  await page.setViewportSize({ height: 900, width });
  await page.goto(INBOX);
  await selectRow(page, thread.row);
  return width >= 1024 ? inboxPane(page) : readingView(page);
}

async function expectSubjectOnce(pane: Locator, at: string): Promise<void> {
  const heading = pane.getByRole("heading", { level: 2 });
  await expect(heading, `${at}: the level-two headings`).toHaveCount(1);
  await expect(heading, `${at}: the heading's words`).toHaveText(SUBJECT);
  await expect(
    pane.locator(":not(.sr-only)").and(pane.getByText(SUBJECT, { exact: true })),
    `${at}: the subject to the eye`
  ).toHaveCount(1);
}

for (const kind of ["comment", "agent", "ask"] as const) {
  for (const width of [1440, 390]) {
    // SLOW(>=2s): one thread seeded, its read refused through the client's own retries, then let through.
    test(`at ${width} px ${kind === "ask" ? "an answered question's thread" : `the thread of ${kind === "agent" ? "an agent message" : `a ${kind}`}`} that cannot be read shows its subject over the error, and Retry brings the conversation${width < 1024 ? " @phone" : ""}`, async ({
      page,
    }) => {
      const thread = await seedThread(kind, SUBJECT, [SPARE_FIRST]);
      let refuses = true;
      const pane = await openHeldThread(page, width, thread, (route) =>
        refuses
          ? route.fulfill({
              json: { code: "OVERLOADED", error: "the detail read is refused" },
              status: 503,
            })
          : route.fallback()
      );
      const failure = pane.getByRole("alert").filter({ hasText: thread.failure });
      await expect(failure).toBeVisible({ timeout: 30_000 });
      await expect(pane.getByText(SUBJECT, { exact: true }).last()).toBeVisible();
      const at = `${width} px, ${kind}`;
      await expectSubjectOnce(pane, `${at}, refused`);
      const before = await firstWordPlace(pane, SUBJECT);
      expect(
        (await boxOf(failure, "the error")).top,
        `${at}: the error stands under the subject`
      ).toBeGreaterThan(before.top);
      const shot = test.info().outputPath(`${kind}-${width}-refused.png`);
      await page.screenshot({ path: shot });
      await test
        .info()
        .attach(`${kind}-${width}-refused`, { contentType: "image/png", path: shot });

      refuses = false;
      await failure.getByRole("button", { name: "Retry" }).click();
      await expect(pane.getByText(SPARE_FIRST, { exact: true })).toBeVisible();
      await expect(failure).toHaveCount(0);
      await expect(pane.getByRole("textbox", { name: /^(Reply|Comment)$/ })).toBeVisible();
      await expectSubjectOnce(pane, `${at}, read again`);
      if (kind !== "ask") {
        expect(
          await firstWordPlace(pane, SUBJECT),
          `${at}: the subject's place after Retry`
        ).toEqual(before);
      }
    });
  }
}

const SUBJECT_PARTS = {
  card: CARD_PARTS.card,
  head: CARD_PARTS.head,
  kind: CARD_PARTS.kind,
  "the subject": "[data-inbox-thread-turn] .dispatch-markdown > p:first-child",
} as const;

const TWO_REPLIES = [SPARE_FIRST, "Then restart the primary."];

for (const { kind, replies } of [
  { kind: "comment", replies: TWO_REPLIES },
  { kind: "comment", replies: [SPARE_FIRST] },
  { kind: "agent", replies: TWO_REPLIES },
] as const) {
  for (const width of [1440, 1024, 390]) {
    // SLOW(>=2s): one thread seeded, its read held while the subject is drawn, then let go.
    test(`at ${width} px the subject of ${kind === "agent" ? "an agent message" : `a ${kind}`} with ${replies.length === 1 ? "one reply" : "two replies"} stands at one place from its first drawing, while its thread's read is held, to the drawn conversation${width < 1024 ? " @phone" : ""}`, async ({
      page,
    }) => {
      const thread = await seedThread(kind, LONG_SUBJECT, replies);
      const gate = Promise.withResolvers<void>();
      await watchParts(page, SUBJECT_PARTS);
      const pane = await openHeldThread(page, width, thread, async (route) => {
        await gate.promise;
        await route.fallback();
      });
      const at = `${width} px, ${kind}, ${replies.length} replies`;
      const opening = pane.getByRole("status", { name: /^Opening the/ });
      await expect(opening).toBeVisible();
      await expectSubjectOnce(pane, `${at}, held`);
      await twoFrames(page);
      const before = await firstWordPlace(pane, SUBJECT);
      const held = Object.keys(await drawnParts(page));
      expect(held, `${at}: the parts drawn while the read is held`).toContain("the subject");
      gate.resolve();
      await expect(pane.getByText(SPARE_FIRST, { exact: true })).toBeVisible();
      await expect(opening).toHaveCount(0);
      await expectSubjectOnce(pane, `${at}, drawn`);
      const drawn = await settledParts(page, at);
      expectOnePlaceEach(
        Object.fromEntries(Object.entries(drawn).filter(([part]) => held.includes(part))),
        at
      );
      expect(await firstWordPlace(pane, SUBJECT), `${at}: the subject's first word`).toEqual(
        before
      );
    });
  }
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
  return foot.evaluate((held) => ({
    box: held.querySelector("textarea")?.getBoundingClientRect().top ?? Number.NaN,
    buttons: [
      ...new Set(
        [...held.querySelectorAll("button")]
          .filter((one) => one.closest("[data-foot-replies]") === null)
          .map((one) => Math.round(one.getBoundingClientRect().top))
      ),
    ].sort((a, b) => a - b),
  }));
}

const INBOX_READS = (url: URL): boolean => inboxRead(url) || url.pathname === "/api/v1/me/replies";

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

async function typeInFoot(page: Page, foot: Locator): Promise<void> {
  const box = foot.getByRole("textbox").first();
  const field = await boxOf(box, "the box");
  await page.mouse.click((field.left + field.right) / 2, (field.top + field.bottom) / 2);
  await expect(box).toBeFocused();
  await page.keyboard.type(SENT);
}

for (const type of CARD_TYPES) {
  const inDocument = type === "approval" || type === "decision";
  for (const [width, order] of [
    [1440, "oldest"],
    [1440, "newest"],
    [390, "oldest"],
    [390, "newest"],
  ] as const) {
    const listFirst = !inDocument && order === "newest";
    const what = listFirst
      ? "with the list in view shows the reply at its top and moves the older replies down by the reply's height"
      : inDocument
        ? "keeps the line the reader reads in the document to the pixel"
        : "keeps the line the reader reads to the pixel";
    // SLOW(>=2s): one card with six replies seeded, then a reply typed and sent from the foot.
    test(`a reply sent from a ${type} at ${width} px, ${order} first, ${what}${inDocument ? "" : ", writes no scroll position"}, and says Reply sent in the foot`, async ({
      page,
    }) => {
      await countScrollWrites(page);
      const seeded = await seedType(type);
      await readInOrder(page, order);
      const card = await openType(page, width, seeded);
      const foot = heldFoot(card);
      const replies = "[data-foot-replies] li[data-reply], [data-foot-replies] [data-inbox-reply]";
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
      } else if (listFirst) {
        await openFootConversation(foot);
        await card.locator(replies).nth(1).waitFor();
        await card.evaluate((frame, all) => {
          const [newest, next] = frame.querySelectorAll(all);
          newest?.setAttribute("data-test-newest", "");
          next?.setAttribute("data-test-next", "");
        }, replies);
        await expect(
          card.locator("[data-test-newest]"),
          "the newest reply in view"
        ).toBeInViewport();
        await scrollTo(page, 0.5);
      } else {
        await scrollTo(page, 0.5);
      }
      await twoFrames(page);
      expect(await scrollWrites(page, true), "the test's own scroll").not.toHaveLength(0);
      const row = await footRow(foot);
      if (listFirst) {
        const newest = card.locator("[data-test-newest]");
        await expect(newest).toHaveCount(1);
        const before = await boxOf(newest, "the newest reply");
        const gap =
          (await boxOf(card.locator("[data-test-next]"), "the next reply")).top - before.bottom;
        await typeInFoot(page, foot);
        await twoFrames(page);
        expect((await boxOf(newest, "the newest reply")).top, "while they type").toBe(before.top);
        await sendFromFoot(page, foot, async () => {
          expect(
            await footRow(foot),
            "the box and its buttons while the Inbox's read is held"
          ).toEqual(row);
        });
        const sent = card.locator(replies).filter({ hasText: SENT });
        await expect(sent, "the reply sent").toHaveCount(1);
        await twoFrames(page);
        const mine = await boxOf(sent, "the reply sent");
        expect(mine.top, "the reply sent stands where the newest reply stood").toBe(before.top);
        expect(
          (await boxOf(newest, "the newest reply")).top - before.top,
          "the older replies move down by the sent reply's height and the list's gap"
        ).toBeCloseTo(mine.bottom - mine.top + gap, 1);
      } else {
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
      }
      expect(await footRow(foot), "the box and its buttons stay where they were").toEqual(row);
      if (!inDocument) {
        expect(await scrollWrites(page), "scroll positions the app wrote").toEqual([]);
      }
      await foot.getByRole("textbox").first().click();
      await page.keyboard.type("A");
      await expect(foot.getByText("Reply sent")).toHaveCount(0);
    });
  }
}

for (const width of [1440, 390]) {
  // SLOW(>=2s): one decision with six replies seeded, then read while its document still changes.
  test(`a control the reader tabs to from a decision's foot at ${width} px stays in sight while the document still changes`, async ({
    page,
  }) => {
    await page.addInitScript(() => {
      const plain = window.setTimeout;
      window.setTimeout = ((run: TimerHandler, ms?: number, ...rest: unknown[]) =>
        plain(run, ms === 3_000 ? 60_000 : ms, ...rest)) as typeof window.setTimeout;
      let changes = 0;
      window.setInterval(() => {
        const heading = document.querySelector("[data-ask-documents] h1");
        if (heading === null) return;
        changes += 1;
        heading.setAttribute("data-test-change", String(changes));
      }, 50);
      Object.assign(window, { documentChanges: () => changes });
    });
    const changes = () => page.evaluate<number>("documentChanges()");
    const card = await openType(
      page,
      width,
      await seedType(
        "decision",
        "The lease log: [the mirror's record](https://example.com/lease-log)."
      )
    );
    await expect(
      card
        .locator("[data-ask-documents]")
        .getByText(/^Step 24:/)
        .first(),
      "the document drawn"
    ).toBeVisible();
    await heldFoot(card).getByRole("textbox").first().focus();
    const inColumn = () =>
      scroller(page).evaluate((column) => column.contains(document.activeElement));
    const path: string[] = [];
    for (let press = 0; press < 40 && !(await inColumn()); press++) {
      await page.keyboard.press("Shift+Tab");
      path.push(
        await page.evaluate(() => {
          const at = document.activeElement;
          if (at === null) return "nothing";
          const name = (at.getAttribute("aria-label") ?? at.textContent ?? "").trim().slice(0, 40);
          return `${at.localName}${at.closest("[data-held-foot]") === null ? "" : " in the foot"}: ${name}`;
        })
      );
    }
    expect(
      await inColumn(),
      `Shift+Tab from the foot's box reached the column, through ${path.join(" | ")}`
    ).toBe(true);
    await expect(page.locator(":focus"), "the control the focus reached").toHaveText(
      "the mirror's record"
    );
    const below = await scroller(page).evaluate((column) => {
      const at = document.activeElement;
      if (!(at instanceof HTMLElement)) return -1;
      const place =
        at.getBoundingClientRect().top - column.getBoundingClientRect().top + column.scrollTop;
      return Math.round(place - column.clientHeight);
    });
    expect(below, "px by which the control lies below the column's first screen").toBeGreaterThan(
      0
    );
    const seen = await changes();
    await expect.poll(changes, { message: "later changes" }).toBeGreaterThan(seen + 4);
    await expect(page.locator(":focus"), "the control with the focus").toBeInViewport();
  });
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

async function headBottom(page: Page): Promise<number> {
  const column = page.getByTestId("inbox-pane-scroller").filter({ visible: true }).first();
  const [{ top }, room] = await Promise.all([boxOf(column, "the reading column"), headRoom(page)]);
  return top + room;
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
    const head = await headBottom(page);
    expect(heading.top - head, "the heading stands under the head").toBeGreaterThan(-1);
    expect(heading.top - head, "the heading stands under the head").toBeLessThanOrEqual(8);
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
    const head = await headBottom(page);
    const question = await boxOf(block.getByText(LEASE_QUESTION, { exact: true }), "the question");
    expect(question.top, "the question stands below the head").toBeGreaterThanOrEqual(head - 1);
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

for (const width of [1440, 390]) {
  // SLOW(>=2s): one thread to an agent seeded, then three replies sent from its foot.
  test(`at ${width} px a reply to an agent says Reply sent only once the agent's session took it, and else that it waits or why it failed`, async ({
    page,
  }) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "HOLD", name: "Hold" });
    const issue = await createIssue({ project: "HOLD", title: "Lease handover" });
    const root = await createMessage(issue.key, {
      body: "Which mirror holds the lease?",
      delivery: "steer",
      target: `session:${THREAD_SESSION.session_id}`,
    });
    await createMessage(issue.key, { body: "The second one.", in_reply_to: root.id }, asSession());
    const card = await openType(page, width, {
      card: "article[data-inbox-thread-card]",
      row: replyRowId(root.id),
    });
    const foot = heldFoot(card);
    const said = foot.getByRole("status");
    const send = async (body: string) => {
      await foot.getByRole("textbox").fill(body);
      await expect(said.filter({ hasText: /\S/ })).toHaveCount(0);
      await foot.getByRole("button", { name: /^(Reply|Send)$/ }).click();
      await expect(foot.getByRole("textbox")).toHaveValue("");
    };
    const expectWhole = async (words: string | RegExp) => {
      const line = said.filter({ hasText: words });
      await expect(line).toBeVisible();
      await expect(said.filter({ hasText: "Reply sent" })).toHaveCount(0);
      expect(
        await line.evaluate((node) => {
          const { left, right } = node.getBoundingClientRect();
          return {
            cut: node.scrollWidth - node.clientWidth,
            inside: left >= 0 && right <= window.innerWidth,
          };
        }),
        "the whole line is drawn"
      ).toEqual({ cut: 0, inside: true });
    };

    await send("Keep it there.");
    await expect(said.filter({ hasText: "Reply sent" })).toBeVisible();

    await setSessionSendState(THREAD_SESSION.session_id, "stopped");
    await send("Hand it back tonight.");
    await expectWhole(
      /^Queued: .+ is stopped; it gets the message if it runs again within 72 hours$/
    );
    await attachShot(page, test.info(), `reply-queued-${width}`);

    await setLiveSessions([{ ...THREAD_SESSION, capabilities: ["btw"] }]);
    await send("Then tell the ledger.");
    await expectWhole(/^Failed: .*does not advertise steer/);
  });
}

// SLOW(>=2s): one snoozed question, read beside the list and then in the drawer.
test("at 1024 px Un-snooze hands its focus to Snooze, More copies the reference and the drawer's card shows the priority", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Lease handover" });
  await patchIssue(issue.key, { priority: 1 });
  const ask = await createAsk(issue.key, { question: QUESTION }, asSession());
  await snoozeAsk(ask.id, new Date(Date.now() + 24 * 3_600_000).toISOString());
  const copied = await recordClipboard(page);
  await page.setViewportSize({ height: 768, width: 1024 });
  await page.goto(`/?item=${ask.id}`);
  const card = await headControls(page);

  const unsnooze = card.getByRole("button", { name: new RegExp(`^Un-snooze ${issue.key}:`) });
  await unsnooze.focus();
  await page.keyboard.press("Enter");
  await expect(
    card.getByRole("button", { name: new RegExp(`^Snooze ${issue.key}:`) })
  ).toBeFocused();

  const menu = await openCardMore(card);
  await menu.getByRole("menuitem", { name: /^Copy reference / }).click();
  await expect.poll(copied).toEqual([`dispatch://${issue.key}/ask/${ask.id}`]);

  await page.goto("/agents");
  await openInboxDrawer(page);
  await expect(listTrigger(drawer(page), `Priority of ${issue.key}`)).toHaveAccessibleName(
    `Priority of ${issue.key} P1`
  );
});

// SLOW(>=2s): one question seeded, its card read at 1024 and 1360 px awake and snoozed, and its clock pressed at each.
test("in a head too narrow for Snooze's words, a snoozed question's clock wears the tint of a control that is on, in the box of the clock that snoozes, and one press takes the snooze back", async ({
  page,
}) => {
  await createProject({ key: "CARD", name: "Card" });
  const issue = await createIssue({
    project: "CARD",
    title: "Lease mirror: hand a refused lease back",
  });
  const ask = await createAsk(issue.key, { options: OPTIONS, question: QUESTION }, agent);
  const look = async (control: Locator, what: string) => {
    await expect(control, what).toBeVisible();
    return control.evaluate((node) => {
      const box = node.getBoundingClientRect();
      const band = node.closest("[data-ask-card-actions]");
      return {
        band: band === null ? "" : getComputedStyle(band).backgroundColor,
        fill: getComputedStyle(node).backgroundColor,
        height: box.height,
        ink: getComputedStyle(node).color,
        width: box.width,
      };
    });
  };
  for (const width of [1024, 1360]) {
    const at = `at ${width} px`;
    await page.setViewportSize({ height: 900, width });
    await page.goto(`${INBOX}&item=${ask.id}`);
    await page.mouse.move(0, 0);
    const head = (await headControls(page)).locator("[data-ask-card-head]");
    const awake = await look(head.locator("[data-inbox-snooze]"), `${at} the clock that snoozes`);
    expect(awake.width, `${at} Snooze is its clock alone`).toBeLessThanOrEqual(36);

    await snoozeAsk(ask.id, new Date(Date.now() + 13 * 3_600_000).toISOString());
    await page.reload();
    await page.mouse.move(0, 0);
    const back = head.locator("[data-inbox-unsnooze]");
    const snoozed = await look(back, `${at} the clock that takes the snooze back`);
    expect.soft(snoozed.fill, `${at} the snoozed clock's fill`).not.toBe(awake.fill);
    expect.soft(snoozed.fill, `${at} the snoozed clock against the head`).not.toBe(snoozed.band);
    expect.soft(snoozed.ink, `${at} the snoozed clock's ink`).not.toBe(awake.ink);
    expect
      .soft({ height: snoozed.height, width: snoozed.width }, `${at} the snoozed clock's box`)
      .toEqual({ height: awake.height, width: awake.width });

    await back.click();
    await expect(
      head.locator("[data-inbox-snooze]"),
      `${at} one press takes the snooze back`
    ).toBeVisible();
  }
});

// SLOW(>=2s): one question on an issue with no priority seeded, its card opened at 1440, 1024 and 390 px.
test("the head's priority of an issue with no priority says so in its name at every width, through its drawn empty bars", async ({
  page,
}) => {
  await createProject({ key: "CARD", name: "Card" });
  const issue = await createIssue({
    project: "CARD",
    title: "Lease mirror: hand a refused lease back",
  });
  const ask = await createAsk(issue.key, { options: OPTIONS, question: QUESTION }, agent);
  for (const width of [1440, 1024, 390]) {
    const card = await openCard(page, width, ask.id);
    const priority = card.locator(
      "[data-ask-card-head] [data-ask-head-priority] [data-issue-priority]"
    );
    await expect
      .soft(priority, `at ${width} px the priority's name`)
      .toHaveAccessibleName(`Priority of ${issue.key} No priority`);
    await expect
      .soft(priority.getByRole("img", { name: "No priority" }), `at ${width} px the empty bars`)
      .toBeVisible();
  }
});

// SLOW(>=2s): a question on an issue that takes its priority from its parent seeded, its card read at 1440, 1024 and 390 px.
test("an inherited priority's origin is centred on the priority it follows and stands clear of the urgency word, and the priority's description still names it", async ({
  page,
}) => {
  await createProject({ key: "CARD", name: "Card" });
  const parent = await createIssue({ project: "CARD", title: "Rotate every signing key" });
  await patchIssue(parent.key, { priority: 1 });
  const child = await createIssue({
    parent: parent.key,
    project: "CARD",
    title: "Revoke the leaked deploy token",
  });
  const ask = await createAsk(child.key, { options: OPTIONS, question: QUESTION }, agent);
  await sql(`UPDATE asks SET urgency = 'high' WHERE id = ${sqlLiteral(ask.id)}`);
  for (const width of [1440, 1024, 390]) {
    const at = `at ${width} px`;
    const card = await openCard(page, width, ask.id);
    const head = card.locator("[data-ask-card-head]");
    await expect
      .soft(head.locator("[data-ask-head-priority] [data-issue-priority]"), `${at} its description`)
      .toHaveAccessibleDescription(new RegExp(`from ${parent.key}\\b`));
    await expect(head.locator("[data-ask-head-urgency]"), `${at} the urgency word`).toBeVisible();
    const read = await head.evaluate((node) => {
      const control = node.querySelector("[data-ask-head-priority] [data-priority-control]");
      const press = control?.querySelector("[data-issue-priority]");
      const source = [...(control?.children ?? [])].find(
        (part) => !part.classList.contains("sr-only") && (part.textContent ?? "").includes("from")
      );
      const urgency = node.querySelector("[data-ask-head-urgency]");
      if (press == null || source === undefined || urgency === null) return null;
      const words = document.createRange();
      words.selectNodeContents(source);
      const text = words.getBoundingClientRect();
      const button = press.getBoundingClientRect();
      const next = urgency.getBoundingClientRect();
      return {
        gap: next.left - text.right,
        offset: Math.abs((text.top + text.bottom) / 2 - (button.top + button.bottom) / 2),
        sameLine: next.top < button.bottom && next.bottom > button.top,
      };
    });
    expect(read, `${at} the origin, the priority and the urgency word`).not.toBeNull();
    if (read === null) continue;
    expect.soft(read.offset, `${at} the origin off the priority's centre`).toBeLessThanOrEqual(1);
    expect
      .soft(read.sameLine || width < 768, `${at} the urgency word on the priority's line`)
      .toBe(true);
    if (read.sameLine) {
      expect.soft(read.gap, `${at} the origin's gap to the urgency word`).toBeGreaterThanOrEqual(4);
    }
  }
});

for (const width of [1440, 1024, 390]) {
  // SLOW(>=2s): a decision in a long document seeded and answered, then opened by a reply under it.
  test(`at ${width} px a reply under an answered decision opens at the decision, which stands once, in its block, with its answer as the result and the other option under Not chosen`, async ({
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
    await expect(block.locator("[data-ask-record] [data-ask-result-headline]")).toContainText(
      "One hour"
    );
    await expect(block.getByRole("list", { name: "Not chosen" }).getByRole("listitem")).toHaveText([
      "One minute",
    ]);
    expect((await copiesOf(card, "One hour")).all, "the answer's copies").toBe(1);
    await expect(
      card.locator("[data-ask-card-head]").filter({ hasText: "One hour" }),
      "the answer in the head"
    ).toHaveCount(0);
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
    await expect(refusal).toContainText("Could not open spec.md.");
    const asked = await boxOf(card.locator("[data-ask-byline]"), "who asked");
    const reason = await boxOf(refusal, "the reason");
    expect(Math.round(asked.top - reason.bottom), "the step under the reason").toBe(
      width < 768 ? 8 : 12
    );
    await expect(card.getByText(LEASE_QUESTION, { exact: true })).toBeInViewport({ ratio: 1 });
    await expect(card.getByRole("radio").last()).toBeInViewport({ ratio: 1 });
    expect((await copiesOf(card, LEASE_QUESTION)).all, "the question's copies").toBe(1);
    await expect(decisionBlock(card), "no document is drawn").toHaveCount(0);

    await card.getByRole("radio", { exact: true, name: "One hour" }).click();
    const box = heldFoot(card).getByRole("textbox");
    await box.fill("Only for the slow region.");
    await page.unroute(text);
    const lands = Promise.withResolvers<void>();
    await page.route(text, async (route) => {
      await lands.promise;
      await route.continue().catch(() => undefined);
    });
    await refusal.getByRole("button", { exact: true, name: "Retry" }).click();
    await box.click();
    await box.press("End");
    const typing = await box.elementHandle();
    lands.resolve();
    const block = decisionBlock(card);
    await expect(block.getByText(LEASE_QUESTION, { exact: true })).toBeInViewport({ ratio: 1 });
    await expect(refusal).toHaveCount(0);
    expect((await copiesOf(card, LEASE_QUESTION)).all, "the question's copies").toBe(1);
    await expect(block.getByRole("radio", { exact: true, name: "One hour" })).toBeChecked();
    await expect(box).toHaveValue("Only for the slow region.");
    expect(
      await typing?.evaluate((field) =>
        field instanceof HTMLTextAreaElement
          ? [field.isConnected, field === document.activeElement, field.selectionStart]
          : []
      ),
      "the box typed in before the document landed: still drawn, focused, its caret at the end"
    ).toEqual([true, true, "Only for the slow region.".length]);
    await heldFoot(card).getByRole("button", { exact: true, name: "Answer" }).click();
    await expect
      .poll(() => savedAnswer(seeded.row), { message: "the answer the server holds" })
      .toEqual({ selected: ["One hour"], text: "Only for the slow region." });
  });
}
