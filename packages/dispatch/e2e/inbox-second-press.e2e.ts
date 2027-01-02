/** @stack real a second press like the first meets the item that took its place. */
import type { Locator, Page } from "@playwright/test";

import {
  createAsk,
  createIssue,
  createProject,
  editArtifact,
  getAsk,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { expectRootFont, setDefaultFont } from "./default-font";
import { drawer, peekTrigger } from "./inbox-drawer";
import { inboxList, inboxPane, readingView, selectRow } from "./inbox-pane";
import { asSession, openThread, seedAskThread } from "./inbox-threads";
import { inboxRead } from "./pick-writes";
import { hasReadingPane } from "./reading-pane";
import { expect, test } from "./test";

const PROJECT = "TWICE";
const AFTER_THE_HOLD_MS = 1_100;
const DOCUMENT_HELD_MS = 3_000;

const stateOf = async (askId: string) => (await getAsk(askId)).ask.state;

async function question(title: string): Promise<string> {
  const issue = await createIssue({ assignee: "alice", force: true, project: PROJECT, title });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: `Ship the ${title}?` },
    asSession()
  );
  return ask.id;
}

async function approval(title: string): Promise<string> {
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: `# ${title}\n\nThe ledger moves to the mirror clock.\n`,
    title,
  });
  const opened = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "Ready to read." }, asSession())
  );
  return opened.ask.id;
}

async function inListOrder(scope: Locator, askIds: readonly string[]): Promise<[string, string]> {
  for (const id of askIds) await expect(scope.locator(`[data-inbox-row="${id}"]`)).toBeAttached();
  const rows = await scope
    .locator("[data-inbox-row]")
    .evaluateAll((all) => all.map((row) => row.getAttribute("data-inbox-row") ?? ""));
  const [first, next] = [...askIds].sort((a, b) => rows.indexOf(a) - rows.indexOf(b));
  if (first === undefined || next === undefined) throw new Error("two items are needed");
  return [first, next];
}

interface Spot {
  readonly x: number;
  readonly y: number;
}

const POINTERS = {
  click: (page: Page, { x, y }: Spot) => page.mouse.click(x, y),
  tap: (page: Page, { x, y }: Spot) => page.touchscreen.tap(x, y),
} as const;

async function boxOf(control: Locator) {
  await expect(control).toBeVisible();
  const box = await control.boundingBox();
  if (box === null) throw new Error("the control has no box");
  return box;
}

async function centreOf(control: Locator): Promise<Spot> {
  const { height, width, x, y } = await boxOf(control);
  return { x: x + width / 2, y: y + height / 2 };
}

const paneApprove = (page: Page, askId: string) =>
  inboxPane(page)
    .locator(`[data-ask-card="${askId}"]`)
    .getByRole("button", { exact: true, name: "Approve" });

async function freeAt(page: Page, control: Locator, spot: Spot): Promise<void> {
  await control.waitFor({ state: "visible" });
  const drawn = await control.elementHandle();
  if (drawn === null) throw new Error("the control is not drawn");
  await page.waitForFunction(
    ({ control: free, spot: { x, y } }) =>
      free.getAttribute("aria-disabled") !== "true" &&
      free.contains(document.elementFromPoint(x, y)),
    { control: drawn, spot },
    { polling: "raf" }
  );
}

async function pressTwice(
  page: Page,
  press: (page: Page, spot: Spot) => Promise<void>,
  spot: Spot,
  next: Locator,
  second: Spot = spot
): Promise<() => Promise<void>> {
  await press(page, spot);
  await freeAt(page, next, second);
  await press(page, second);
  return () => press(page, second);
}

async function twoPicked(
  page: Page,
  place: "drawer" | "reading pane",
  size = { height: 900, width: 1280 }
) {
  await page.setViewportSize(size);
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Twice" });
  const asked = [await question("ledger"), await question("mirror")];
  await page.goto(place === "drawer" ? "/agents" : "/");
  if (place === "drawer") await peekTrigger(page).click();
  const list = place === "drawer" ? drawer(page) : inboxList(page);
  const [first, next] = await inListOrder(list, asked);
  const card = (id: string) =>
    place === "drawer"
      ? list.locator(`[data-inbox-row="${id}"]`)
      : inboxPane(page).locator(`[data-ask-card="${id}"]`);
  for (const [id, choice] of [
    [next, "Hold"],
    [first, "Ship"],
  ] as const) {
    if (place === "reading pane") await selectRow(page, id);
    await card(id).getByRole("radio", { name: choice }).check();
  }
  const answer = (id: string) => card(id).getByRole("button", { exact: true, name: "Answer" });
  return { answer, card, first, next };
}

async function expectOnlyTheFirst(page: Page, first: string, next: string): Promise<void> {
  await expect.poll(() => stateOf(first)).toBe("answered");
  await page.waitForTimeout(AFTER_THE_HOLD_MS);
  expect(await stateOf(next)).toBe("open");
}

test.use({ hasTouch: true });

for (const [place, pointer] of [
  ["drawer", "click"],
  ["reading pane", "click"],
  ["reading pane", "tap"],
] as const) {
  // SLOW(>=2s): seeds two questions, answers one, and waits out the hold on the other.
  // If this test fails because it is brittle, delete it.
  test(`in the ${place}, the second ${pointer} on Answer never sends the next question's saved choice`, async ({
    page,
  }) => {
    const { answer, card, first, next } = await twoPicked(page, place);
    const spot = await centreOf(answer(first));
    const pressAgain = await pressTwice(page, POINTERS[pointer], spot, answer(next));
    await expectOnlyTheFirst(page, first, next);
    await expect(card(next).getByRole("radio", { name: "Hold" })).toBeChecked();

    await pressAgain();
    await expect.poll(() => stateOf(next)).toBe("answered");
  });
}

for (const keys of ["Enter", "Control+Enter"] as const) {
  // SLOW(>=2s): seeds two questions, answers one, and waits out the hold on the other.
  // If this test fails because it is brittle, delete it.
  test(`${keys} pressed twice never sends the next question's saved choice`, async ({ page }) => {
    const { answer, card, first, next } = await twoPicked(page, "reading pane");
    const from = (id: string) =>
      keys === "Enter" ? answer(id) : card(id).getByRole("radio", { checked: true });
    await from(first).press(keys);
    await expect(answer(next)).not.toHaveAttribute("aria-disabled", "true");
    await from(next).press(keys);
    await expectOnlyTheFirst(page, first, next);

    await from(next).press(keys);
    await expect.poll(() => stateOf(next)).toBe("answered");
  });
}

// SLOW(>=2s): seeds two documents, approves one, and waits out the hold on the other.
// If this test fails because it is brittle, delete it.
test("the second press on Approve never approves the next request", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Twice" });
  const asked = [await approval("Ledger"), await approval("Mirror")];
  await page.goto("/");
  const [first, next] = await inListOrder(inboxList(page), asked);
  for (const id of [next, first]) {
    await selectRow(page, id);
    await expect(paneApprove(page, id)).not.toHaveAttribute("aria-disabled", "true");
  }

  const spot = await centreOf(paneApprove(page, first));
  const pressAgain = await pressTwice(page, POINTERS.click, spot, paneApprove(page, next));
  await expectOnlyTheFirst(page, first, next);

  await expect(paneApprove(page, next)).not.toHaveAttribute("aria-disabled", "true");
  await pressAgain();
  await expect.poll(() => stateOf(next)).toBe("answered");
});

// SLOW(>=2s): seeds two documents, holds the next one's read for 3 s, approves the first, and waits out the hold.
// If this test fails because it is brittle, delete it.
test("a click beside Approve and one on its other side as soon as the next request's document lands never approve it", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Twice" });
  const asked = [await approval("Ledger"), await approval("Mirror")];
  await page.goto("/");
  const [first, next] = await inListOrder(inboxList(page), asked);
  await selectRow(page, first);
  await expect(paneApprove(page, first)).not.toHaveAttribute("aria-disabled", "true");
  await page.route(/\/api\/v[12]\/artifacts\//u, async (route) => {
    const { promise: held, resolve: release } = Promise.withResolvers<void>();
    setTimeout(release, DOCUMENT_HELD_MS);
    await held;
    await route.continue();
  });

  const spot = await centreOf(paneApprove(page, first));
  const across = { x: spot.x - 12, y: spot.y };
  await POINTERS.click(page, spot);
  await POINTERS.click(page, { x: spot.x + 20, y: spot.y });
  await expect(paneApprove(page, next)).toHaveAttribute("aria-disabled", "true");
  const nextControl = await paneApprove(page, next).elementHandle();
  await page.waitForFunction(
    ({ control, spot: { x, y } }) =>
      control?.getAttribute("aria-disabled") !== "true" &&
      control?.contains(document.elementFromPoint(x, y)) === true,
    { control: nextControl, spot: across },
    { polling: "raf" }
  );
  await POINTERS.click(page, across);
  await expectOnlyTheFirst(page, first, next);

  await POINTERS.click(page, across);
  await expect.poll(() => stateOf(next)).toBe("answered");
  await page.unrouteAll({ behavior: "ignoreErrors" });
});

// SLOW(>=2s): seeds two documents, asks back on one, approves the other, and waits out the hold.
// If this test fails because it is brittle, delete it.
test("a click at the spot that approved the next request never approves the one drawn back as its question back lands", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Twice" });
  const asked = [await approval("Ledger"), await approval("Mirror")];
  await page.goto("/");
  const [first, next] = await inListOrder(inboxList(page), asked);
  await selectRow(page, first);
  await expect(paneApprove(page, first)).not.toHaveAttribute("aria-disabled", "true");
  const { promise: held, resolve: release } = Promise.withResolvers<void>();
  await page.route("**/api/v1/issues/*/comments", async (route) => {
    if (route.request().method() === "POST") await held;
    await route.continue();
  });
  const foot = inboxPane(page).locator("[data-held-foot]");
  await foot.getByRole("textbox", { name: "Note (optional)" }).fill("Which section changed?");
  await foot.getByRole("button", { exact: true, name: "Reply" }).click();
  await expect(paneApprove(page, first)).toHaveAttribute("aria-disabled", "true");

  await selectRow(page, next);
  await expect(paneApprove(page, next)).not.toHaveAttribute("aria-disabled", "true");
  const spot = await centreOf(paneApprove(page, next));
  await POINTERS.click(page, spot);
  await expect.poll(() => stateOf(next)).toBe("answered");
  await expect(paneApprove(page, first)).toHaveAttribute("aria-disabled", "true");
  await page.waitForTimeout(AFTER_THE_HOLD_MS);
  await POINTERS.click(page, spot);
  release();
  await page.waitForFunction(
    ({ id, spot: { x, y } }) => {
      const control = [...document.querySelectorAll(`[data-ask-card="${id}"] button`)].find(
        (button) => button.textContent?.trim() === "Approve"
      );
      return (
        control !== undefined &&
        control.getAttribute("aria-disabled") !== "true" &&
        control.contains(document.elementFromPoint(x, y))
      );
    },
    { id: first, spot },
    { polling: "raf" }
  );
  await POINTERS.click(page, spot);
  await page.waitForTimeout(AFTER_THE_HOLD_MS);
  expect(await stateOf(first)).toBe("open");

  await POINTERS.click(page, spot);
  await expect.poll(() => stateOf(first)).toBe("answered");
  await page.unrouteAll({ behavior: "ignoreErrors" });
});

async function askBackByTap(page: Page, askId: string): Promise<Spot> {
  const foot = inboxPane(page).locator("[data-held-foot]");
  await foot.getByRole("textbox", { name: "Note (optional)" }).fill("Which section changed?");
  const reply = await boxOf(foot.getByRole("button", { exact: true, name: "Reply" }));
  const replied = { x: reply.x + reply.width - 4, y: reply.y + reply.height / 2 };
  await POINTERS.tap(page, replied);
  await expect(paneApprove(page, askId)).toHaveAttribute("aria-disabled", "true");
  return replied;
}

async function approveFreeBeside(page: Page, askId: string, replied: Spot): Promise<Spot> {
  const free = await page.waitForFunction(
    (id) => {
      const control = [...document.querySelectorAll(`[data-ask-card="${id}"] button`)].find(
        (button) => button.textContent?.trim() === "Approve"
      );
      if (control === undefined || control.getAttribute("aria-disabled") === "true") return null;
      const { height, x, y } = control.getBoundingClientRect();
      const spot = { x: x + 4, y: y + height / 2 };
      return control.contains(document.elementFromPoint(spot.x, spot.y)) ? spot : null;
    },
    askId,
    { polling: "raf" }
  );
  const spot = (await free.jsonValue()) as Spot;
  expect(Math.hypot(spot.x - replied.x, spot.y - replied.y)).toBeLessThan(100);
  return spot;
}

// SLOW(>=2s): seeds a document, holds its read for 3 s, asks back on it, and waits out the hold.
// If this test fails because it is brittle, delete it.
test("a tap on Approve like the tap on Reply that asked back never approves the request as its document lands", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Twice" });
  const asked = await approval("Ledger");
  await page.route(/\/api\/v[12]\/artifacts\//u, async (route) => {
    const { promise: held, resolve: release } = Promise.withResolvers<void>();
    setTimeout(release, DOCUMENT_HELD_MS);
    await held;
    await route.continue();
  });
  await page.goto(`/?item=${asked}`);
  const landed = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      /\/issues\/[^/]+\/comments(\?|$)/.test(response.url())
  );
  const replied = await askBackByTap(page, asked);
  await landed;
  await expect(paneApprove(page, asked)).toHaveAttribute("aria-disabled", "true");

  const spot = await approveFreeBeside(page, asked, replied);
  await POINTERS.tap(page, spot);
  await page.waitForTimeout(AFTER_THE_HOLD_MS);
  expect(await stateOf(asked)).toBe("open");

  await POINTERS.tap(page, spot);
  await expect.poll(() => stateOf(asked)).toBe("answered");
  await page.unrouteAll({ behavior: "ignoreErrors" });
});

// SLOW(>=2s): seeds a document, holds a question back on it, and waits out the hold.
// If this test fails because it is brittle, delete it.
test("a tap on Approve like the tap on Reply that asked back never approves the request as the question back lands", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Twice" });
  const asked = await approval("Ledger");
  await page.goto(`/?item=${asked}`);
  await expect(paneApprove(page, asked)).not.toHaveAttribute("aria-disabled", "true");
  const { promise: held, resolve: release } = Promise.withResolvers<void>();
  await page.route("**/api/v1/issues/*/comments", async (route) => {
    if (route.request().method() === "POST") await held;
    await route.continue();
  });
  const replied = await askBackByTap(page, asked);
  release();

  const spot = await approveFreeBeside(page, asked, replied);
  await POINTERS.tap(page, spot);
  await page.waitForTimeout(AFTER_THE_HOLD_MS);
  expect(await stateOf(asked)).toBe("open");

  await POINTERS.tap(page, spot);
  await expect.poll(() => stateOf(asked)).toBe("answered");
  await page.unrouteAll({ behavior: "ignoreErrors" });
});

// SLOW(>=2s): seeds a question and an answered one, answers the first, and waits out the hold.
// If this test fails because it is brittle, delete it.
test("the second click on Answer never posts the reply typed on the next item", async ({
  page,
}) => {
  const words = "Not meant to go yet.";
  await page.setViewportSize({ width: 1280, height: 900 });
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Twice" });
  const first = await question("ledger");
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    title: "mirror",
  });
  const next = await seedAskThread(issue.key, "Ship the mirror?", "Which window do you mean?");
  const posted = async () =>
    ((await getAsk(next)).replies ?? []).filter(({ body }) => body === words).length;

  const pane = await openThread(page, next);
  const nextCard = pane.locator(`[data-ask-card="${next}"]`);
  await nextCard.getByRole("textbox", { name: "Reply" }).fill(words);
  const reply = nextCard.getByRole("button", { exact: true, name: "Reply" });
  const replyBox = await boxOf(reply);
  await selectRow(page, first);
  const card = pane.locator(`[data-ask-card="${first}"]`);
  await card.getByRole("radio", { name: "Ship" }).check();
  const answerBox = await boxOf(card.getByRole("button", { exact: true, name: "Answer" }));

  const left = Math.max(answerBox.x, replyBox.x);
  const right = Math.min(answerBox.x + answerBox.width, replyBox.x + replyBox.width);
  expect(right - left).toBeGreaterThan(4);
  const drop = replyBox.y - answerBox.y;
  const [higher, by] = drop > 0 ? [first, drop] : [next, -drop];
  await page.addStyleTag({ content: `[data-ask-card="${higher}"] { margin-top: ${by}px; }` });
  const spot = {
    x: (left + right) / 2,
    y: Math.max(answerBox.y, replyBox.y) + answerBox.height / 2,
  };

  const pressAgain = await pressTwice(page, POINTERS.click, spot, reply);
  await expect.poll(() => stateOf(first)).toBe("answered");
  await page.waitForTimeout(AFTER_THE_HOLD_MS);
  expect(await posted()).toBe(0);
  await expect(nextCard.getByRole("textbox", { name: "Reply" })).toHaveValue(words);

  await pressAgain();
  await expect.poll(posted).toBe(1);
});

// SLOW(>=2s): seeds a document, presses Cancel twice, and waits out the hold on Reply.
// If this test fails because it is brittle, delete it.
test("the second click on Cancel never posts the reason as a reply", async ({ page }) => {
  const words = "The clock section is wrong.";
  await page.setViewportSize({ width: 1280, height: 900 });
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Twice" });
  const asked = await approval("Ledger");
  await page.goto("/");
  await selectRow(page, asked);
  const card = inboxPane(page).locator(`[data-ask-card="${asked}"]`);
  const button = (name: string) => card.getByRole("button", { exact: true, name });
  await expect(button("Approve")).not.toHaveAttribute("aria-disabled", "true");
  await button("Request changes").click();
  await card.locator("textarea:visible").fill(words);
  const { height, width, x, y } = await boxOf(button("Cancel"));
  const posted = async () =>
    ((await getAsk(asked)).replies ?? []).filter(({ body }) => body === words).length;

  const spot = { x: x + width / 4, y: y + height / 2 };
  const pressAgain = await pressTwice(page, POINTERS.click, spot, button("Reply"));
  await page.waitForTimeout(AFTER_THE_HOLD_MS);
  expect(await posted()).toBe(0);

  await pressAgain();
  await expect.poll(posted).toBe(1);
});

// SLOW(>=2s): seeds a question, opens and closes its Decline dialog, and waits out the hold.
// If this test fails because it is brittle, delete it.
test("the second click beside the Decline dialog never presses the Answer under it", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Twice" });
  const asked = await question("ledger");
  await page.goto("/");
  await selectRow(page, asked);
  const card = inboxPane(page).locator(`[data-ask-card="${asked}"]`);
  await card.getByRole("radio", { name: "Ship" }).check();
  const answer = card.getByRole("button", { exact: true, name: "Answer" });
  const spot = await centreOf(answer);
  await card.getByRole("button", { exact: true, name: "Decline to answer" }).click();
  const dialog = page.getByRole("dialog", { name: "Decline to answer" });
  await expect(dialog).toBeVisible();
  const pressAgain = await pressTwice(page, POINTERS.click, spot, answer);
  await expect(dialog).toHaveCount(0);
  await page.waitForTimeout(AFTER_THE_HOLD_MS);
  expect(await stateOf(asked)).toBe("open");

  await pressAgain();
  await expect.poll(() => stateOf(asked)).toBe("answered");
});

const CHANGES_REASON = "Name the step.";

const readsTheRequest = (url: URL): boolean =>
  inboxRead(url) || /^\/api\/(v1\/asks|v[12]\/artifacts)\//.test(url.pathname);

async function changesRefusedForANewVersion(
  page: Page,
  asked: string,
  card: Locator,
  by: "click" | "Enter" | "tap"
): Promise<void> {
  const artifact = (await getAsk(asked)).ask.approval?.artifact_id;
  if (artifact === undefined) throw new Error("the request names no document");
  await card.getByRole("button", { exact: true, name: "Request changes" }).click();
  const reason = card.getByRole("textbox", { name: "Reason (required)" });
  await reason.click();
  await page.keyboard.type(CHANGES_REASON);
  const send = card.getByRole("button", { exact: true, name: "Send request for changes" });
  const spot = await centreOf(send);
  const press = async ({ x, y }: Spot) => {
    if (by === "tap") {
      await page.touchscreen.tap(x, y);
      return;
    }
    if (by === "click") {
      await page.mouse.click(x, y);
      return;
    }
    await expect(send).toBeFocused();
    await page.keyboard.press("Enter");
  };
  if (by === "Enter") await send.focus();
  const { promise: drawn, resolve: draw } = Promise.withResolvers<void>();
  await page.route(readsTheRequest, async (route) => {
    if (route.request().method() === "GET") await drawn;
    await route.continue();
  });
  await editArtifact(
    artifact,
    {
      ops: [{ find: "mirror clock.", op: "replace", with: "mirror clock at noon." }],
      summary: "The clock moves at noon.",
    },
    asSession()
  );
  await expect.poll(async () => (await getAsk(asked)).ask.approval?.version).toBe(2);
  const refused = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === `/api/v1/asks/${asked}/answer`
  );
  await press(spot);
  expect((await refused).status()).toBe(409);
  draw();

  await expect(page.getByLabel("Document version 2")).toBeVisible();
  await expect(send).not.toHaveAttribute("aria-disabled", "true");
  const moved = await centreOf(send);
  if (by === "tap") expect(Math.hypot(moved.x - spot.x, moved.y - spot.y)).toBeLessThan(100);
  if (by === "click") expect(Math.hypot(moved.x - spot.x, moved.y - spot.y)).toBeGreaterThan(24);
  await press(moved);
  await page.waitForTimeout(AFTER_THE_HOLD_MS);
  expect(await stateOf(asked)).toBe("open");
  await expect(reason).toHaveValue(CHANGES_REASON);

  await press(moved);
  await expect
    .poll(async () => (await getAsk(asked)).ask.answer?.selected)
    .toEqual(["Request changes"]);
  expect((await getAsk(asked)).ask.answer?.text).toBe(CHANGES_REASON);
  await page.unrouteAll({ behavior: "ignoreErrors" });
}

// SLOW(>=2s): seeds a document, saves a second version under the open request, and waits out the hold.
// If this test fails because it is brittle, delete it.
test("Enter pressed again on the Send request for changes that Dispatch refused for a new version stores nothing until a second after the new version is drawn", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Twice" });
  const asked = await approval("Ledger");
  await page.goto(`/?item=${asked}`);
  const card = inboxPane(page).locator(`[data-ask-card="${asked}"]`);
  await expect(paneApprove(page, asked)).not.toHaveAttribute("aria-disabled", "true");
  await changesRefusedForANewVersion(page, asked, card, "Enter");
});

// SLOW(>=2s): seeds a document, saves a second version under the open request, and waits out the hold.
// If this test fails because it is brittle, delete it.
test("a click on the Send request for changes at its new place, after Dispatch refused it for a new version, stores nothing until a second after the new version is drawn", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Twice" });
  const asked = await approval("Ledger");
  await page.goto(`/?item=${asked}`);
  const card = inboxPane(page).locator(`[data-ask-card="${asked}"]`);
  await expect(paneApprove(page, asked)).not.toHaveAttribute("aria-disabled", "true");
  await changesRefusedForANewVersion(page, asked, card, "click");
});

for (const width of [1024, 1440] as const) {
  // SLOW(>=2s): seeds two documents, approves one by its key, and waits out the hold on the other.
  // If this test fails because it is brittle, delete it.
  test(`at ${width} px a second a just after a approved the focused request never approves the request that took its place, and says why`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 900, width });
    await createProject({ default_assignee: "alice", key: PROJECT, name: "Twice" });
    const asked = [await approval("Ledger"), await approval("Mirror")];
    await page.goto("/");
    const [first, next] = await inListOrder(inboxList(page), asked);
    for (const id of [next, first]) {
      await selectRow(page, id);
      await expect(paneApprove(page, id)).not.toHaveAttribute("aria-disabled", "true");
    }
    await inboxList(page).locator(`[data-inbox-row="${first}"]`).focus();

    await page.keyboard.press("a");
    await expect(paneApprove(page, next)).not.toHaveAttribute("aria-disabled", "true");
    await page.keyboard.press("a");
    await expect(
      inboxPane(page)
        .locator(`[data-ask-card="${next}"]`)
        .getByText("Not approved: this appeared just as you pressed. Press again.")
    ).toBeVisible();
    await expectOnlyTheFirst(page, first, next);

    await page.keyboard.press("a");
    await expect.poll(() => stateOf(next)).toBe("answered");
  });
}

test.describe("on a phone", () => {
  test.use({ isMobile: true, viewport: { height: 664, width: 390 } });

  const approve = (page: Page, askId: string) =>
    page
      .getByTestId("inbox-reading-view")
      .locator(`[data-ask-card="${askId}"]`)
      .getByRole("button", { exact: true, name: "Approve" });

  async function openFirst(page: Page, titles: readonly string[]): Promise<string[]> {
    await createProject({ default_assignee: "alice", key: PROJECT, name: "Twice" });
    const asked: string[] = [];
    for (const title of titles) asked.push(await approval(title));
    await page.goto("/");
    const rows = page.locator("[data-inbox-row]");
    await expect(rows).toHaveCount(asked.length);
    const listed = await rows.evaluateAll((all) =>
      all.map((row) => row.getAttribute("data-inbox-row") ?? "")
    );
    await rows.first().locator("time").first().tap();
    await expect(approve(page, listed[0] ?? "")).not.toHaveAttribute("aria-disabled", "true");
    return listed;
  }

  // SLOW(>=2s): seeds a document, opens its request twice, and waits out the hold.
  // If this test fails because it is brittle, delete it.
  test("two taps on a row never approve the request that the first one opens", async ({ page }) => {
    const [asked = ""] = await openFirst(page, ["Ledger"]);
    const spot = await centreOf(approve(page, asked));
    await page.goBack();
    const row = await centreOf(page.locator(`[data-inbox-row="${asked}"]`));
    await page.addStyleTag({
      content: `[data-inbox-row="${asked}"] { transform: translateY(${spot.y - row.y}px); }`,
    });

    const pressAgain = await pressTwice(page, POINTERS.tap, spot, approve(page, asked));
    await page.waitForTimeout(AFTER_THE_HOLD_MS);
    expect(await stateOf(asked)).toBe("open");

    await pressAgain();
    await expect.poll(() => stateOf(asked)).toBe("answered");
  });

  // SLOW(>=2s): seeds two documents, approves one, and waits out the hold on the other.
  // If this test fails because it is brittle, delete it.
  test("a second tap that lands 40 px away never approves the next request", async ({ page }) => {
    const [first = "", next = ""] = await openFirst(page, ["Ledger", "Mirror"]);
    const { height, x, y } = await boxOf(approve(page, first));
    const spot = { x: x + 10, y: y + height / 2 };
    const beside = { x: spot.x + 40, y: spot.y };

    const pressAgain = await pressTwice(page, POINTERS.tap, spot, approve(page, next), beside);
    await expectOnlyTheFirst(page, first, next);

    await pressAgain();
    await expect.poll(() => stateOf(next)).toBe("answered");
  });

  // SLOW(>=2s): seeds two documents, waits out an old Cancel, and waits out the hold.
  // If this test fails because it is brittle, delete it.
  test("after an old Cancel, a refused click beside the one that opened a request does not let the next approve it", async ({
    page,
  }) => {
    const [first = "", next = ""] = await openFirst(page, ["Ledger", "Mirror"]);
    const { height, x, y } = await boxOf(approve(page, first));
    const spot = { x: x + 10, y: y + height / 2 };
    const opening = { x: spot.x + 23, y: spot.y };
    const back = { x: spot.x + 25, y: spot.y };

    const card = page.getByTestId("inbox-reading-view").locator(`[data-ask-card="${first}"]`);
    await card.getByRole("button", { exact: true, name: "Request changes" }).click();
    const cancel = card.getByRole("button", { exact: true, name: "Cancel" });
    const drawn = await centreOf(cancel);
    await cancel.evaluate(
      (button, by) => {
        button.style.position = "relative";
        button.style.transform = `translate(${by.x}px, ${by.y}px)`;
        button.style.zIndex = "99";
      },
      { x: spot.x - drawn.x, y: spot.y - drawn.y }
    );
    await POINTERS.click(page, spot);
    await expect(cancel).toHaveCount(0);

    await page.goBack();
    const row = await centreOf(page.locator(`[data-inbox-row="${next}"]`));
    await page.waitForTimeout(AFTER_THE_HOLD_MS);
    await page.addStyleTag({
      content: `[data-inbox-row="${next}"] { transform: translateY(${spot.y - row.y}px); }`,
    });
    const pressBeside = await pressTwice(page, POINTERS.click, opening, approve(page, next), spot);
    await POINTERS.click(page, back);
    await page.waitForTimeout(AFTER_THE_HOLD_MS);
    expect(await stateOf(first)).toBe("open");
    expect(await stateOf(next)).toBe("open");

    await pressBeside();
    await expect.poll(() => stateOf(next)).toBe("answered");
    expect(await stateOf(first)).toBe("open");
  });

  // SLOW(>=2s): seeds a document, saves a second version under the open request, and waits out the hold.
  // If this test fails because it is brittle, delete it.
  test("a tap on the Send request for changes within a finger's reach of the tap that Dispatch refused for a new version stores nothing until a second after the new version is drawn", async ({
    page,
  }) => {
    const [asked = ""] = await openFirst(page, ["Ledger"]);
    const card = page.getByTestId("inbox-reading-view").locator(`[data-ask-card="${asked}"]`);
    await changesRefusedForANewVersion(page, asked, card, "tap");
  });
});

const BUTTONS = ':is(button, [role="button"])';

interface Placed {
  readonly height: number;
  readonly name: string;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

const boxesOf = (buttons: Locator): Promise<Placed[]> =>
  buttons.evaluateAll(async (controls) => {
    for (const _ of [1, 2]) {
      const { promise: drawn, resolve: draw } = Promise.withResolvers<number>();
      requestAnimationFrame(draw);
      await drawn;
    }
    return controls.map((control) => {
      const { height, width, x, y } = control.getBoundingClientRect();
      const name = control.getAttribute("aria-label") ?? control.textContent?.trim() ?? "";
      return { height, name, width, x, y };
    });
  });

const TOUCH_CLEAR_PX = 24;

async function freeSpotIn(frame: Locator, clear: number): Promise<Spot | null> {
  return frame.evaluate((box, least) => {
    const taken = [
      ...document.querySelectorAll(
        'a, button, input, textarea, select, label, summary, [contenteditable], [data-held-press], [data-inbox-row], [role="button"], [role="link"], [role="radio"], [role="checkbox"], [role="menuitem"], [role="option"], [role="tab"], [role="textbox"], [role="combobox"]'
      ),
    ]
      .map((element) => element.getBoundingClientRect())
      .filter(({ height, width }) => height > 0 && width > 0);
    const dialog = box.matches('dialog, [role="dialog"]');
    const { bottom, left, right, top } = box.getBoundingClientRect();
    let best: { readonly clear: number; readonly x: number; readonly y: number } | null = null;
    for (let y = Math.max(top, 0) + 2; y < Math.min(bottom, innerHeight) - 2; y += 4) {
      for (let x = Math.max(left, 0) + 2; x < Math.min(right, innerWidth) - 2; x += 4) {
        const around = Math.min(
          ...taken.map((near) =>
            Math.hypot(
              Math.max(near.left - x, 0, x - near.right),
              Math.max(near.top - y, 0, y - near.bottom)
            )
          )
        );
        if (around <= 0 || around < least || (best !== null && around <= best.clear)) continue;
        const at = document.elementFromPoint(x, y);
        if (at !== null && box.contains(at) && !(dialog && at === box)) {
          best = { clear: around, x, y };
        }
      }
    }
    return best === null ? null : { x: best.x, y: best.y };
  }, clear);
}

async function emptySpotIn(within: Locator, clear: number): Promise<Spot> {
  const foot = within.locator("[data-held-foot]");
  const frames = (await foot.count()) === 0 ? [within] : [foot, within];
  for (const frame of frames) {
    const spot = await freeSpotIn(frame, clear);
    if (spot !== null) return spot;
  }
  throw new Error(`no spot ${clear} px or more from every control`);
}

interface HeldBoxes {
  readonly after: readonly Placed[];
  readonly before: readonly Placed[];
  readonly during: readonly Placed[];
}

async function heldLine(
  page: Page,
  {
    buttons,
    control,
    items: [first, next],
    press,
    within,
    words,
  }: {
    readonly buttons: Locator;
    readonly control: (askId: string) => Locator;
    readonly items: readonly [string, string];
    readonly press: (page: Page, spot: Spot) => Promise<void>;
    readonly within: Locator;
    readonly words: string;
  }
): Promise<HeldBoxes> {
  const spot = await centreOf(control(first));
  await press(page, spot);
  await freeAt(page, control(next), spot);
  const before = await boxesOf(buttons);
  await press(page, spot);
  const line = page.locator("[data-held-press]");
  await expect(line).toBeVisible();
  await expect(line).toHaveText(words);
  const during = await boxesOf(buttons);
  await press(page, await emptySpotIn(within, press === POINTERS.tap ? TOUCH_CLEAR_PX : 0));
  await expect(line).toHaveCount(0);
  return { after: await boxesOf(buttons), before, during };
}

function expectStill({ after, before, during }: HeldBoxes, named: readonly string[]): void {
  expect(before.map(({ name }) => name)).toEqual(expect.arrayContaining([...named]));
  expect(during, "the buttons while the line shows").toEqual(before);
  expect(after, "the buttons after the line goes").toEqual(before);
}

for (const width of [390, 1023, 1024, 1440] as const) {
  test.describe(`at ${width} px`, () => {
    const height = width === 390 ? 844 : 900;
    test.use(
      width === 390
        ? { isMobile: true, viewport: { height, width } }
        : { viewport: { height, width } }
    );
    const press = width === 390 ? POINTERS.tap : POINTERS.click;

    for (const look of ["light", "dark", "32 px font"] as const) {
      // SLOW(>=2s): seeds two documents, approves one, holds a press on the other, and waits out the hold.
      // If this test fails because it is brittle, delete it.
      test(`the line over a held Approve comes and goes and moves no button: ${width} px, ${look}`, async ({
        page,
      }) => {
        await page.emulateMedia({ colorScheme: look === "dark" ? "dark" : "light" });
        if (look === "32 px font") await setDefaultFont(page, 32);
        await createProject({ default_assignee: "alice", key: PROJECT, name: "Twice" });
        const asked = [await approval("Ledger"), await approval("Mirror")];
        await page.goto("/");
        if (look === "32 px font") await expectRootFont(page, 32);
        const pane = hasReadingPane(page);
        const [first, next] = await inListOrder(page.locator("body"), asked);
        const card = (id: string) =>
          (pane ? inboxPane(page) : readingView(page)).locator(`[data-ask-card="${id}"]`);
        const approve = (id: string) =>
          card(id).getByRole("button", { exact: true, name: "Approve" });
        for (const id of pane ? [next, first] : [first]) {
          await selectRow(page, id);
          await expect(approve(id)).not.toHaveAttribute("aria-disabled", "true");
        }
        await expect(readingView(page)).toHaveCount(pane ? 0 : 1);

        const held = await heldLine(page, {
          buttons: card(next).locator(`[data-ask-box-controls] ${BUTTONS}`),
          control: approve,
          items: [first, next],
          press,
          within: card(next),
          words: "Not approved: this appeared just as you pressed. Press again.",
        });
        const layout = pane ? "pane" : "reading view";
        console.log(`HELD-ROW ${JSON.stringify({ ...held, layout, look, width })}`);
        expectStill(held, ["Reply", "More actions", "Approve", "Request changes"]);
        await expectOnlyTheFirst(page, first, next);
      });
    }

    if (width === 1440) {
      // SLOW(>=2s): seeds two questions, answers one, holds a press on the other, and waits out the hold.
      // If this test fails because it is brittle, delete it.
      test(`the line under a held Answer in the drawer comes and goes and moves no button: ${width} px`, async ({
        page,
      }) => {
        const { answer, card, first, next } = await twoPicked(page, "drawer", { height, width });
        const held = await heldLine(page, {
          buttons: card(next).locator(BUTTONS),
          control: answer,
          items: [first, next],
          press,
          within: drawer(page),
          words: "Not sent: this appeared just as you pressed. Press again.",
        });
        console.log(
          `HELD-ROW ${JSON.stringify({ ...held, layout: "drawer", look: "light", width })}`
        );
        expectStill(held, ["Answer"]);
        await expectOnlyTheFirst(page, first, next);
      });
    }
  });
}
