/** @stack real pictures of a press that the Inbox holds back, on today's page and on a proposal. */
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
import { inboxList, inboxPane, selectRow } from "./inbox-pane";
import { asSession } from "./inbox-threads";
import { inboxRead } from "./pick-writes";
import { expect, test } from "./test";

const PROJECT = "HELD";
const SHOWN_AFTER_MS = 400;
const AFTER_THE_HOLD_MS = 1_100;

const SPEC = (title: string) =>
  `# ${title}\n\nThe ledger and the lease mirror move from the old cluster to the new one.\n\n## Steps\n\n1. The mirror moves first and runs for a day.\n2. The ledger follows once the mirror has kept up for 24 hours.\n3. The old cluster stays read-only for a week.\n\n## The way back\n\nStep 2 can be undone in about 25 minutes from the last snapshot.\n`;

async function approval(title: string): Promise<string> {
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: SPEC(title),
    title,
  });
  const opened = withOpenedAsk(
    await requestApproval(
      issue.primary_artifact_id,
      { summary: "The move plan, with the hand-back during the move and the way back." },
      asSession()
    )
  );
  return opened.ask.id;
}

async function question(title: string, words: string): Promise<string> {
  const issue = await createIssue({ assignee: "alice", force: true, project: PROJECT, title });
  const ask = await createAsk(
    issue.key,
    {
      options: [
        { description: "The mirror retries for up to 60 seconds.", label: "Keep retrying" },
        { description: "The mirror asks again on its next cycle.", label: "Hand back at once" },
      ],
      question: words,
    },
    asSession()
  );
  return ask.id;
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

interface Box extends Spot {
  readonly height: number;
  readonly width: number;
}

async function boxOf(control: Locator): Promise<Box> {
  await expect(control).toBeVisible();
  const box = await control.boundingBox();
  if (box === null) throw new Error("the control has no box");
  return box;
}

async function centreOf(control: Locator): Promise<Spot> {
  const { height, width, x, y } = await boxOf(control);
  return { x: x + width / 2, y: y + height / 2 };
}

async function freeAt(page: Page, control: Locator, spot: Spot): Promise<number> {
  await control.waitFor({ state: "visible" });
  const handle = await control.elementHandle();
  if (handle === null) throw new Error("the control is not drawn");
  await page.waitForFunction(
    ({ control: drawn, spot: { x, y } }) =>
      drawn.getAttribute("aria-disabled") !== "true" &&
      drawn.contains(document.elementFromPoint(x, y)),
    { control: handle, spot },
    { polling: "raf" }
  );
  return Date.now();
}

function emit(name: string, shot: Buffer): void {
  const text = shot.toString("base64");
  for (let at = 0; at < text.length; at += 900) {
    console.log(`PIC ${name} ${text.slice(at, at + 900)}`);
  }
}

async function record(
  page: Page,
  name: string,
  control: Locator,
  before: Box,
  heldAfterMs: number
): Promise<void> {
  await page.waitForTimeout(SHOWN_AFTER_MS);
  const after = await control.boundingBox();
  const line = page.locator("[data-held-press]");
  const lines = await line.count();
  const words = lines === 0 ? null : await line.first().textContent();
  const role = lines === 0 ? null : await line.first().getAttribute("role");
  const foot = page.locator("[data-held-foot]");
  const footAria = (await foot.count()) === 0 ? null : await foot.first().ariaSnapshot();
  console.log(
    `HELD ${name} ${JSON.stringify({ after, before, footAria, heldAfterMs, lines, role, words })}`
  );
  emit(name, await page.screenshot());
}

const paneApprove = (page: Page, askId: string) =>
  inboxPane(page)
    .locator(`[data-ask-card="${askId}"]`)
    .getByRole("button", { exact: true, name: "Approve" });

const stateOf = async (askId: string) => (await getAsk(askId)).ask.state;

test.use({ hasTouch: true });

test("pictures: Approve pressed twice at 1440", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Held" });
  const asked = [await approval("Ledger cluster move"), await approval("Mirror clock at noon")];
  await page.goto("/");
  const [first, next] = await inListOrder(inboxList(page), asked);
  for (const id of [next, first]) {
    await selectRow(page, id);
    await expect(paneApprove(page, id)).not.toHaveAttribute("aria-disabled", "true");
  }
  const spot = await centreOf(paneApprove(page, first));
  const before = await boxOf(paneApprove(page, first));
  await page.mouse.click(spot.x, spot.y);
  const came = await freeAt(page, paneApprove(page, next), spot);
  await page.mouse.click(spot.x, spot.y);
  await record(page, "approve-1440", paneApprove(page, next), before, Date.now() - came);
  await page.waitForTimeout(AFTER_THE_HOLD_MS);
  expect(await stateOf(first)).toBe("answered");
  expect(await stateOf(next)).toBe("open");
});

test("pictures: Answer pressed twice at 1440", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Held" });
  const asked = [
    await question(
      "Lease mirror: hand back a refused lease",
      "When the ledger refuses a lease while it moves to the new cluster, should the mirror keep retrying or hand the lease back at once?"
    ),
    await question(
      "Cold start of the lease mirror",
      "Should a cold start of the mirror on the new cluster replay the whole lease log, or start from the last snapshot?"
    ),
  ];
  await page.goto("/");
  const [first, next] = await inListOrder(inboxList(page), asked);
  const card = (id: string) => inboxPane(page).locator(`[data-ask-card="${id}"]`);
  for (const [id, choice] of [
    [next, "Hand back at once"],
    [first, "Keep retrying"],
  ] as const) {
    await selectRow(page, id);
    await card(id).getByRole("radio", { name: choice }).check();
  }
  const answer = (id: string) => card(id).getByRole("button", { exact: true, name: "Answer" });
  const spot = await centreOf(answer(first));
  const before = await boxOf(answer(first));
  await page.mouse.click(spot.x, spot.y);
  const came = await freeAt(page, answer(next), spot);
  await page.mouse.click(spot.x, spot.y);
  await record(page, "answer-1440", answer(next), before, Date.now() - came);
  await page.waitForTimeout(AFTER_THE_HOLD_MS);
  expect(await stateOf(first)).toBe("answered");
  expect(await stateOf(next)).toBe("open");
});

const readsTheRequest = (url: URL): boolean =>
  inboxRead(url) || /^\/api\/v1\/(asks|artifacts)\//.test(url.pathname);

async function newVersionAsPressed(
  page: Page,
  asked: string,
  control: Locator,
  press: (spot: Spot) => Promise<void>
): Promise<{ readonly before: Box; readonly spot: Spot }> {
  const artifact = (await getAsk(asked)).ask.approval?.artifact_id;
  if (artifact === undefined) throw new Error("the request names no document");
  const spot = await centreOf(control);
  const before = await boxOf(control);
  const { promise: drawn, resolve: draw } = Promise.withResolvers<void>();
  await page.route(readsTheRequest, async (route) => {
    if (route.request().method() === "GET") await drawn;
    await route.continue();
  });
  await editArtifact(
    artifact,
    {
      ops: [{ find: "runs for a day.", op: "replace", with: "runs for two days." }],
      summary: "The mirror runs for two days.",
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
  console.log(`HELD refusal ${(await refused).status()}`);
  draw();
  await expect(page.getByLabel("Document version 2")).toBeVisible();
  return { before, spot };
}

async function newVersionOfTheNext(
  page: Page,
  name: string,
  [first, next]: readonly [string, string],
  approve: (askId: string) => Locator,
  press: (spot: Spot) => Promise<void>
): Promise<void> {
  const spot = await centreOf(approve(first));
  const before = await boxOf(approve(first));
  await press(spot);
  await freeAt(page, approve(next), spot);
  await page.waitForTimeout(1_500);
  const artifact = (await getAsk(next)).ask.approval?.artifact_id;
  if (artifact === undefined) throw new Error("the request names no document");
  await editArtifact(
    artifact,
    {
      ops: [{ find: "runs for a day.", op: "replace", with: "runs for two days." }],
      summary: "The mirror runs for two days.",
    },
    asSession()
  );
  await expect.poll(async () => (await getAsk(next)).ask.approval?.version).toBe(2);
  const label = page.getByLabel("Document version 2");
  const seen = await label
    .waitFor({ timeout: 5_000 })
    .then(() => true)
    .catch(() => false);
  if (!seen) {
    await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
    await label.waitFor();
  }
  const drawn = await freeAt(page, approve(next), spot);
  await press(spot);
  await record(page, name, approve(next), before, Date.now() - drawn);
  console.log(`HELD ${name}-label-without-a-nudge ${seen}`);
  await page.waitForTimeout(AFTER_THE_HOLD_MS);
  expect(await stateOf(first)).toBe("answered");
  expect(await stateOf(next)).toBe("open");
}

test("pictures: Approve pressed as a new version of the request is drawn, at 1440", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Held" });
  const asked = [await approval("Ledger cluster move"), await approval("Mirror clock at noon")];
  await page.goto("/");
  const order = await inListOrder(inboxList(page), asked);
  for (const id of [order[1], order[0]]) {
    await selectRow(page, id);
    await expect(paneApprove(page, id)).not.toHaveAttribute("aria-disabled", "true");
  }
  await newVersionOfTheNext(
    page,
    "version-1440",
    order,
    (id) => paneApprove(page, id),
    ({ x, y }) => page.mouse.click(x, y)
  );
});

test("pictures: what a refused approval does to Approve, at 1440", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Held" });
  const asked = await approval("Ledger cluster move");
  await page.goto(`/?item=${asked}`);
  const approve = paneApprove(page, asked);
  await expect(approve).not.toHaveAttribute("aria-disabled", "true");
  const { before } = await newVersionAsPressed(page, asked, approve, ({ x, y }) =>
    page.mouse.click(x, y)
  );
  await page.waitForTimeout(600);
  await record(page, "refused-1440", approve, before, -1);
  await page.unrouteAll({ behavior: "ignoreErrors" });
});

test.describe("on a phone", () => {
  test.use({ deviceScaleFactor: 2, isMobile: true, viewport: { height: 844, width: 390 } });

  const approve = (page: Page, askId: string) =>
    page
      .getByTestId("inbox-reading-view")
      .locator(`[data-ask-card="${askId}"]`)
      .getByRole("button", { exact: true, name: "Approve" });

  test("pictures: Approve tapped twice at 390", async ({ page }) => {
    await createProject({ default_assignee: "alice", key: PROJECT, name: "Held" });
    const asked = [await approval("Ledger cluster move"), await approval("Mirror clock at noon")];
    await page.goto("/");
    const rows = page.locator("[data-inbox-row]");
    await expect(rows).toHaveCount(asked.length);
    const listed = await rows.evaluateAll((all) =>
      all.map((row) => row.getAttribute("data-inbox-row") ?? "")
    );
    const [first = "", next = ""] = listed;
    await rows.first().locator("time").first().tap();
    await expect(approve(page, first)).not.toHaveAttribute("aria-disabled", "true");
    const spot = await centreOf(approve(page, first));
    const before = await boxOf(approve(page, first));
    await page.touchscreen.tap(spot.x, spot.y);
    const came = await freeAt(page, approve(page, next), spot);
    await page.touchscreen.tap(spot.x, spot.y);
    await record(page, "approve-390", approve(page, next), before, Date.now() - came);
    await page.waitForTimeout(AFTER_THE_HOLD_MS);
    expect(await stateOf(first)).toBe("answered");
    expect(await stateOf(next)).toBe("open");
  });

  test("pictures: Approve tapped as a new version of the request is drawn, at 390", async ({
    page,
  }) => {
    await createProject({ default_assignee: "alice", key: PROJECT, name: "Held" });
    const asked = [await approval("Ledger cluster move"), await approval("Mirror clock at noon")];
    await page.goto("/");
    const rows = page.locator("[data-inbox-row]");
    await expect(rows).toHaveCount(asked.length);
    const [first = "", next = ""] = await rows.evaluateAll((all) =>
      all.map((row) => row.getAttribute("data-inbox-row") ?? "")
    );
    await rows.first().locator("time").first().tap();
    await expect(approve(page, first)).not.toHaveAttribute("aria-disabled", "true");
    await newVersionOfTheNext(
      page,
      "version-390",
      [first, next],
      (id) => approve(page, id),
      ({ x, y }) => page.touchscreen.tap(x, y)
    );
  });
});
