/** @stack real each send is a write the server delivers through the fake listener, and the
 *  outcomes it draws are the server's own deliveries, its broadcast's exclusions and its
 *  recorder's queued envelope, which only a live server makes */
import { setTimeout as sleep } from "node:timers/promises";
import type { Comment } from "@legion/contracts";
import type { BroadcastCreated } from "@legion/contracts/dispatch-api-v2";
import { KEYED_SEND_ATTEMPT_MS, SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import {
  agentRow,
  boxSession,
  type FakeSession,
  isBroadcastInput,
  openAgents,
  pollAgentListEvery,
  setLiveSessions,
  setSessionLastSeen,
  setSessionRecord,
  setSessionSendState,
  setSessionState,
  toggleAgentGroup,
} from "./agents";
import {
  createIssue,
  createProject,
  getBroadcast,
  getComment,
  listComments,
  queuedEnvelopesOf,
  replyToDirectPost,
} from "./api";
import { controlRow, listTrigger } from "./filters";
import { describeFocus, frameAndTask, holdsFocus } from "./focus";
import { heldFrameCount, holdFrames, releaseFrames } from "./held-frames";
import { holdRequests } from "./held-press";
import { drawer } from "./inbox-drawer";
import { inboxList, inboxPane } from "./inbox-pane";
import { agentRowId, seedAgentThread } from "./inbox-threads";
import { answerTo, keptWrites, keyedWrite, pendingWrites } from "./keyed-writes";
import { expectClearPresses } from "./press-areas";
import { PHONE_LAYOUT_WIDTH } from "./reading-pane";
import { refPicker } from "./ref-picker";
import { expectRoomOfLateLine, holdPosts, navigateInApp } from "./sends";
import { sessionIds } from "./session-ids";
import { INBOX_TOP, readBar, resetScroll, topOf } from "./table-controls";
import { expect, type Locator, type Page, type Request, type Response, test } from "./test";
import { asUser } from "./users";

const ABSENCE_MARGIN_MS = 150;

const REGISTRY_MS = 30_000;

function newMessage(within: Locator | Page): Locator {
  return controlRow(within).getByRole("button", { exact: true, name: "New message" });
}

async function expectNewMessageLast(within: Locator | Page): Promise<void> {
  const names = (await readBar(controlRow(within))).controls.map((one) => one.name);
  expect(names.at(-1), `the control bar's controls: ${names.join(", ")}`).toBe("New message");
}

function session(key: keyof typeof sessionIds, title: string): FakeSession {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: `/workspaces/${key}`,
    machine_id: "build-host",
    roles: [],
    session_id: sessionIds[key],
    title,
  };
}

const crowdOf = (count: number) =>
  Array.from({ length: count }, (_, index): FakeSession => {
    const number = String(index + 1).padStart(3, "0");
    return {
      capabilities: ["aside", "btw", "steer"],
      dir: `/workspaces/crowd-${number}`,
      machine_id: "build-host",
      roles: [],
      session_id: `crowd-${number}-session`,
      title: `Crowd ${number}`,
    };
  });

const builder = session("planner", "Builder");
const checker = session("tester", "Checker");
const scribe = session("reviewer", "Scribe");

function composeDialog(page: Page): Locator {
  return page.getByRole("dialog", { name: "New message" });
}

function stateOf(page: Page, sessionId: string): Locator {
  return composeDialog(page).locator(`[data-compose-state="${sessionId}"]`);
}

function outcomeOf(page: Page, sessionId: string): Locator {
  return composeDialog(page).locator(`[data-compose-outcome="${sessionId}"]`);
}

function recipientsList(page: Page): Locator {
  return page.getByRole("listbox", { name: "Recipients options" });
}

async function openRecipients(page: Page): Promise<Locator> {
  await composeDialog(page)
    .getByRole("button", { name: /^Recipients/ })
    .click();
  const list = recipientsList(page);
  await expect(list).toBeVisible();
  return list;
}

function placeOf(
  list: Locator,
  title: string
): Promise<{ scrolled: number | undefined; top: number | undefined }> {
  return list.evaluate((rows, name) => {
    let box = rows.parentElement;
    while (box !== null && !/auto|scroll/.test(getComputedStyle(box).overflowY)) {
      box = box.parentElement;
    }
    const row = [...rows.querySelectorAll('[role="option"]')].find((one) =>
      one.textContent?.includes(name)
    );
    return { scrolled: box?.scrollTop, top: row?.getBoundingClientRect().top };
  }, title);
}

async function closeRecipients(page: Page): Promise<void> {
  await page.keyboard.press("Escape");
  await expect(recipientsList(page)).toHaveCount(0);
  await expect(composeDialog(page)).toBeVisible();
}

async function pickRecipients(page: Page, titles: readonly string[]): Promise<void> {
  const list = await openRecipients(page);
  for (const title of titles) {
    const option = list.getByRole("option", { exact: true, name: title });
    await expect(option).toBeVisible({ timeout: REGISTRY_MS });
    await option.click();
  }
  await closeRecipients(page);
}

async function untilRegistryReads(page: Page, check: () => Promise<void>): Promise<void> {
  await expect(async () => {
    await openRecipients(page);
    await closeRecipients(page);
    await check();
  }).toPass({ timeout: REGISTRY_MS });
}

function blurFocus(page: Page): Promise<void> {
  return page.evaluate(() => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  });
}

function isCommentInput(body: unknown): body is { body: string } {
  return (
    typeof body === "object" && body !== null && "body" in body && typeof body.body === "string"
  );
}

function watchAgentWrites(page: Page, includeComments = false): Request[] {
  const writes: Request[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (
      request.method() === "POST" &&
      (path === "/api/v2/broadcasts" ||
        /^\/api\/v2\/agents\/[^/]+\/comments$/.test(path) ||
        (includeComments && /^\/api\/v1\/issues\/[^/]+\/comments$/.test(path)))
    ) {
      writes.push(request);
    }
  });
  return writes;
}

async function pickIssue(page: Page, issue: { key: string; title: string }): Promise<void> {
  await composeDialog(page)
    .getByRole("button", { name: /^Choose issue/ })
    .click();
  await page
    .getByRole("listbox", { name: "Issue options" })
    .getByRole("option", { exact: true, name: `${issue.key} · ${issue.title}` })
    .click();
}

function described(writes: readonly Request[]): string {
  return writes
    .map((request) => `${new URL(request.url()).pathname} ${request.postData() ?? ""}`)
    .join("\n");
}

function nextPostRead(page: Page) {
  return page.waitForResponse(
    (response) =>
      response.request().method() === "GET" &&
      /^\/api\/v1\/comments\/[^/]+$/.test(new URL(response.url()).pathname)
  );
}

interface PostRead {
  readonly comment: Comment;
}
async function deliveredCopies(id: string): Promise<BroadcastCreated["recipients"]> {
  let recipients: BroadcastCreated["recipients"] = [];
  await expect
    .poll(
      async () => {
        recipients = (await getBroadcast(id)).recipients ?? [];
        return recipients.map((recipient) => recipient.message.deliveries?.at(-1)?.state);
      },
      { timeout: 15_000 }
    )
    .toEqual(["sent", "sent", "sent"]);
  return recipients;
}

function outcomeWordsIn(read: BroadcastCreated, sessionId: string): string {
  const left = (read.excluded ?? []).find((item) => item.session_id === sessionId);
  if (left !== undefined) return `Left out: ${left.reason}`;
  const copy = (read.recipients ?? []).find((recipient) => recipient.session_id === sessionId);
  return attemptWords(copy?.message.deliveries?.at(-1));
}

function attemptWords(attempt: { state: string; error: string | null } | undefined): string {
  switch (attempt?.state) {
    case undefined:
    case "pending":
      return "On its way";
    case "queued":
      return "Stored for later: the session is stopped; it gets the message if it runs again within 72 hours";
    case "failed":
      return `Failed: ${attempt.error ?? "no reason was recorded"}`;
    default:
      return "Sent";
  }
}

// SLOW(>=2s): load the Agents page and wait for a real send while the pointer is down.
test("a Safari-style press selects Checker when a direct send lands before mouse-up", async ({
  browser,
}) => {
  await setLiveSessions([builder, checker, scribe]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/agents");
    const row = agentRow(page, builder.session_id);
    await row.getByRole("button", { exact: true, name: builder.title }).click();
    const composer = row.getByRole("textbox", { name: "Comment" });
    const message = "Rebuild the cache, please.";
    const heldSend = await holdRequests(
      page,
      "POST",
      new RegExp(`/api/v2/agents/${builder.session_id}/comments$`)
    );
    const sent = row
      .getByRole("list", { name: `Conversation with ${builder.title}` })
      .getByText(message, { exact: true });
    await composer.fill(message);
    await composer.press("Control+Enter");
    await expect.poll(heldSend.count).toBe(1);
    await expect(sent).toHaveCount(0);

    await page.getByRole("checkbox", { name: `Select ${builder.title} for broadcast` }).check();
    const checkbox = page.getByRole("checkbox", { name: `Select ${checker.title} for broadcast` });
    await checkbox.check({ trial: true });
    await composer.evaluate((field) => field.focus({ preventScroll: true }));
    const point = await checkbox.evaluate((node) => {
      node.addEventListener("mousedown", (event) => event.preventDefault(), { once: true });
      const box = node.getBoundingClientRect();
      return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
    });
    await page.mouse.move(point.x, point.y);
    expect(
      await checkbox.evaluate((node, { x, y }) => document.elementFromPoint(x, y) === node, point)
    ).toBe(true);
    await page.mouse.down();
    try {
      await expect(
        composer,
        "the Safari-style press leaves focus in Builder's composer"
      ).toBeFocused();
      await heldSend.release();
      await expect(sent).toBeVisible();
      await frameAndTask(page);
    } finally {
      await page.mouse.up();
    }
    await expect(checkbox, "Checker's Safari-style press survives the send").toBeChecked();
  } finally {
    await alice.close();
  }
});

async function holdBuilderMessage(page: Page): Promise<() => Promise<void>> {
  const row = agentRow(page, builder.session_id);
  await row.getByRole("button", { exact: true, name: builder.title }).click();
  const composer = row.getByRole("textbox", { name: "Comment" });
  const message = "Rebuild the cache, please.";
  const path = `/api/v2/agents/${builder.session_id}/comments`;
  const heldSend = await holdRequests(page, "POST", new RegExp(`${path}$`));
  const sent = row
    .getByRole("list", { name: `Conversation with ${builder.title}` })
    .getByText(message, { exact: true });
  await composer.fill(message);
  await composer.press("Control+Enter");
  await expect.poll(heldSend.count).toBe(1);
  await expect(sent).toHaveCount(0);

  return async () => {
    const response = answerTo(page, "POST", path);
    await heldSend.release();
    expect((await response).status()).toBe(201);
    await expect(sent).toBeVisible();
    await frameAndTask(page);
  };
}

async function pressRecipient(page: Page, checkbox: Locator): Promise<{ x: number; y: number }> {
  const point = await checkbox.evaluate((node) => {
    const box = node.getBoundingClientRect();
    return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
  });
  await page.mouse.move(point.x, point.y);
  expect(
    await checkbox.evaluate((node, { x, y }) => document.elementFromPoint(x, y) === node, point),
    "the pointer is on the recipient before the press"
  ).toBe(true);
  await page.mouse.down();
  return point;
}

// SLOW(>=2s): The selected row can move while a real direct send lands.
test("releasing a recipient while the secondary button is held ends the broadcast press", async ({
  browser,
}) => {
  await setLiveSessions([builder, checker, scribe]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/agents");
    await page.addStyleTag({ content: "html { overflow-anchor: none }" });
    const finishSend = await holdBuilderMessage(page);
    const checkbox = page.getByRole("checkbox", { name: `Select ${checker.title} for broadcast` });
    await page.getByRole("checkbox", { name: `Select ${builder.title} for broadcast` }).check();
    await checkbox.check({ trial: true });
    await page.evaluate(() => {
      window.addEventListener("contextmenu", (event) => event.preventDefault(), { once: true });
      window.addEventListener(
        "mouseup",
        (event) => {
          document.documentElement.dataset.releasedButtons = String(event.buttons);
        },
        { capture: true, once: true }
      );
    });

    const point = await pressRecipient(page, checkbox);
    await page.mouse.down({ button: "right" });
    const before = await page.evaluate(() => window.scrollY);
    const top = () =>
      checkbox.evaluate((node) => node.getBoundingClientRect().top + window.scrollY);
    const beforeTop = await top();
    try {
      await page.mouse.move(point.x + 80, point.y);
      await page.mouse.up({ button: "left" });
      await expect(page.locator("html")).toHaveAttribute("data-released-buttons", "2");
      await finishSend();
      await expect.poll(top, "the send grows the row above Checker").toBeGreaterThan(beforeTop);
      const after = await page.evaluate(() => window.scrollY);
      expect(after, "scroll after the primary release").toBe(before);
    } finally {
      await page.mouse.up({ button: "right" });
    }
    await expect(checkbox).not.toBeChecked();
    await expect(page.locator('[data-agent-select][aria-checked="true"]')).toHaveCount(1);
    await checkbox.click();
    await expect(checkbox).toBeChecked();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): The registry must report both live changes while the page stays open.
test("a live fold drops the press on a connected broadcast recipient row", async ({ browser }) => {
  const workers = Array.from({ length: 12 }, (_, index) =>
    boxSession(`01a0e812-0c12-7000-8000-${String(index).padStart(12, "0")}`, `Worker ${index}`)
  );
  await setLiveSessions([builder, checker, scribe, ...workers]);
  const alice = await asUser(browser, "alice");
  try {
    await pollAgentListEvery(alice, 500);
    const page = await alice.newPage();
    await page.setViewportSize({ height: 600, width: 1440 });
    await page.goto("/agents");
    await page.addStyleTag({ content: "html { overflow-anchor: none }" });
    await toggleAgentGroup(page, "quiet");
    await agentRow(page, builder.session_id)
      .getByRole("button", { exact: true, name: builder.title })
      .click();
    const row = agentRow(page, checker.session_id);
    await row.getByRole("button", { exact: true, name: checker.title }).click();
    const checkbox = row.getByRole("checkbox", { name: `Select ${checker.title} for broadcast` });
    await checkbox.evaluate((node) => node.scrollIntoView({ block: "center" }));
    const heldRow = await row.elementHandle();
    if (heldRow === null) throw new Error("Checker's row is missing");
    const before = await page.evaluate(() => window.scrollY);
    expect(before).toBeGreaterThan(0);

    await pressRecipient(page, checkbox);
    let afterFold: number;
    try {
      await setSessionLastSeen(checker.session_id, Date.now() - 60 * 60_000);
      await expect(row).toHaveAttribute("data-agent-section", "quiet");
      await expect(row).toBeHidden();
      expect(
        await heldRow.evaluate((node) => node.isConnected && node.getClientRects().length === 0)
      ).toBe(true);
      await frameAndTask(page);
      const scroll = await page.evaluate(() => ({
        max: document.documentElement.scrollHeight - document.documentElement.clientHeight,
        y: window.scrollY,
      }));
      expect(
        scroll.max,
        "the remaining rows still leave the previous scroll offset in range"
      ).toBeGreaterThanOrEqual(before);
      afterFold = scroll.y;
    } finally {
      await page.mouse.up();
    }

    await setSessionLastSeen(checker.session_id, Date.now());
    await expect(row).toHaveAttribute("data-agent-section", "idle");
    await expect(checkbox).toBeVisible();
    expect(await heldRow.evaluate((node) => node.isConnected && !node.hasAttribute("hidden"))).toBe(
      true
    );
    expect(afterFold, "scroll while the pressed row is folded").toBe(before);
    expect(await page.evaluate(() => window.scrollY), "scroll after the row returns").toBe(before);
    await expect(page.locator('[data-agent-select][aria-checked="true"]')).toHaveCount(0);
    await checkbox.click();
    await expect(checkbox).toBeChecked();
    await expect(page.locator('[data-agent-select][aria-checked="true"]')).toHaveCount(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): Let a real send move Checker in a viewport with no scroll range.
test("a fresh broadcast press works when a send moves Checker beyond the pressed point without scroll room", async ({
  browser,
}) => {
  await setLiveSessions([builder, checker, scribe]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 1800, width: 1440 });
    await page.goto("/agents");
    const finishSend = await holdBuilderMessage(page);
    const checkbox = page.getByRole("checkbox", { name: `Select ${checker.title} for broadcast` });
    await page.getByRole("checkbox", { name: `Select ${builder.title} for broadcast` }).check();
    const scroll = () =>
      page.evaluate(() => ({
        max: document.documentElement.scrollHeight - document.documentElement.clientHeight,
        y: window.scrollY,
      }));
    expect(await scroll()).toEqual({ max: 0, y: 0 });
    const point = await pressRecipient(page, checkbox);
    try {
      await finishSend();
      await expect(checkbox).toBeVisible();
      expect(await scroll()).toEqual({ max: 0, y: 0 });
      expect(
        await checkbox.evaluate((node, { x, y }) => document.elementFromPoint(x, y) === node, point)
      ).toBe(false);
    } finally {
      await page.mouse.up();
    }
    await expect(checkbox).not.toBeChecked();
    await expect(page.locator('[data-agent-select][aria-checked="true"]')).toHaveCount(1);
    await checkbox.click();
    await expect(checkbox).toBeChecked();
    await expect(page.locator('[data-agent-select][aria-checked="true"]')).toHaveCount(2);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the Agents page's two sends and the dialog's, three sessions' replies, and the
test("the n key opens a message to one or more agents from the Inbox", async ({ browser }) => {
  test.setTimeout(150_000);
  await setLiveSessions([builder, checker, scribe]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });

    const single = "Rebuild the cache, please.";
    const many = "Release at noon; hold your merges.";
    await page.goto("/agents");
    const row = agentRow(page, builder.session_id);
    await row.getByRole("button", { exact: true, name: builder.title }).click();
    const rowBox = row.getByRole("textbox", { name: "Comment" });
    await rowBox.fill(single);
    const agentsSingle = page.waitForRequest(
      (request) =>
        request.method() === "POST" &&
        new URL(request.url()).pathname === `/api/v2/agents/${builder.session_id}/comments`
    );
    const heldSend = await holdRequests(
      page,
      "POST",
      new RegExp(`/api/v2/agents/${builder.session_id}/comments$`)
    );
    const sent = row
      .getByRole("list", { name: `Conversation with ${builder.title}` })
      .getByText(single, { exact: true });
    const recipient = (title: string) =>
      page.getByRole("checkbox", { name: `Select ${title} for broadcast` });
    const checkerBox = recipient(checker.title);
    await rowBox.press("Control+Enter");
    const agentsSingleInput = keyedWrite(await agentsSingle).input;
    await expect.poll(heldSend.count).toBe(1);
    await expect(sent).toHaveCount(0);
    await recipient(builder.title).check();
    await checkerBox.check({ trial: true });
    const point = await checkerBox.evaluate((node) => {
      const box = node.getBoundingClientRect();
      return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
    });
    await page.mouse.move(point.x, point.y);
    expect(
      await checkerBox.evaluate(
        (node, { x, y }) => document.elementFromPoint(x, y) === node,
        point
      ),
      "Checker receives the pointer before the direct send lands"
    ).toBe(true);
    await page.mouse.down();
    try {
      await heldSend.release();
      await expect(sent).toBeVisible();
      await frameAndTask(page);
    } finally {
      await page.mouse.up();
    }
    await expect(checkerBox, "Checker's press survives the direct send landing").toBeChecked();
    await recipient(scribe.title).check();
    const composer = page.getByRole("region", { name: "Broadcast" });
    await composer.getByRole("textbox", { name: "Broadcast message" }).fill(many);
    const agentsMany = page.waitForRequest(
      (request) =>
        request.method() === "POST" && new URL(request.url()).pathname === "/api/v2/broadcasts"
    );
    await composer.getByRole("button", { name: "Send to 3" }).click();
    const agentsManyInput = keyedWrite(await agentsMany).input;
    await expect
      .poll(() => keptWrites(page), {
        message: "the Agents page's writes the tab keeps for a reload",
        timeout: 0,
      })
      .toBe(0);
    await expect(page, "the Agents page opens the broadcast it sent").toHaveURL(
      /\/agents\/broadcasts\/[^/?#]+$/,
      { timeout: 0 }
    );

    await page.goto("/");
    await expect(newMessage(page)).toBeVisible();
    await blurFocus(page);
    await page.keyboard.press("n");
    const dialog = composeDialog(page);
    await expect(dialog).toBeVisible();

    const trigger = dialog.getByRole("button", { name: /^Recipients/ });
    await expect(trigger.locator("svg")).toHaveCount(1);
    await expect(trigger.locator("svg")).toBeVisible();
    const offered = await openRecipients(page);
    await expect(offered.getByRole("option"), "the sessions the list offers").toHaveCount(3, {
      timeout: REGISTRY_MS,
    });
    for (const each of [builder, checker, scribe]) {
      await expect(offered.getByRole("option", { exact: true, name: each.title })).toHaveCount(1);
    }

    const search = page.getByRole("combobox", { name: "Search agents" });
    await search.fill(builder.title);
    await expect(
      recipientsList(page).getByRole("option", { exact: true, name: builder.title })
    ).toBeVisible({ timeout: REGISTRY_MS });
    await search.press("Enter");
    await closeRecipients(page);
    await dialog.getByRole("textbox", { name: "Comment" }).fill(single);
    const writes = watchAgentWrites(page, true);
    const singleAnswer = answerTo(page, "POST", `/api/v2/agents/${builder.session_id}/comments`);
    await dialog.getByRole("button", { name: "Send" }).click();
    await singleAnswer;
    await expect(dialog.getByRole("region", { name: "Where your message went" })).toBeVisible();
    expect(writes.length, `the writes the dialog sent:\n${described(writes)}`).toBe(1);
    expect(new URL(writes[0]?.url() ?? "").pathname).toBe(
      `/api/v2/agents/${builder.session_id}/comments`
    );
    expect(writes.map((request) => keyedWrite(request).input)).toEqual([agentsSingleInput]);

    await dialog.getByRole("button", { name: "Done" }).click();
    await page.mouse.move(0, 0);
    await expect(dialog).toHaveCount(0);
    await newMessage(page).click();
    await pickRecipients(page, [builder.title, checker.title, scribe.title]);
    await dialog.getByRole("textbox", { name: "Broadcast message" }).fill(many);
    writes.length = 0;
    await dialog.getByRole("button", { name: "Send to 3" }).click();
    const outcomes = dialog.getByRole("region", { name: "Where your message went" });
    await expect(outcomes.or(dialog.getByRole("alert"))).toBeVisible();
    expect(
      writes.map((request) => new URL(request.url()).pathname),
      `the writes the dialog sent for three recipients:\n${described(writes)}`
    ).toEqual(["/api/v2/broadcasts"]);
    await expect(outcomes).toBeVisible();
    const [broadcastWrite] = writes;
    if (broadcastWrite === undefined) throw new Error("the dialog sent no broadcast");
    expect(keyedWrite(broadcastWrite).input).toEqual(agentsManyInput);
    expect(keyedWrite(broadcastWrite, isBroadcastInput).input.session_ids).toEqual([
      builder.session_id,
      checker.session_id,
      scribe.session_id,
    ]);
    const created = (await (await broadcastWrite.response())?.json()) as BroadcastCreated;
    await dialog.getByRole("button", { name: "Done" }).click();
    await page.mouse.move(0, 0);
    await expect(dialog).toHaveCount(0);

    const copies = await deliveredCopies(created.id);
    const documentMarker = `compose-${created.id}`;
    await page.evaluate((marker) => {
      Object.assign(window, { __noReload: marker });
    }, documentMarker);
    const documentLoads: string[] = [];
    page.on("load", (loaded) => documentLoads.push(loaded.url()));
    const replies = new Map<string, string>();
    for (const copy of copies ?? []) {
      const reply = `${copy.session_id} has it in hand.`;
      replies.set(copy.message.id, reply);
      await replyToDirectPost(
        copy.message.id,
        { attempt: 1, body: reply },
        { id: copy.session_id, kind: "session" }
      );
    }
    for (const messageId of replies.keys()) {
      await expect(
        inboxList(page).locator(`[data-inbox-row="${agentRowId(messageId)}"]`)
      ).toBeVisible();
    }
    await expect(
      inboxList(page).locator(`[data-inbox-row^="${agentRowId("")}"]`),
      "the Inbox's Agent rows"
    ).toHaveCount(3);
    for (const [messageId, reply] of replies) {
      const agentRowOf = inboxList(page).locator(`[data-inbox-row="${agentRowId(messageId)}"]`);
      await agentRowOf.locator("time").first().click();
      await page.mouse.move(0, 0);
      await expect(agentRowOf).toHaveAttribute("data-inbox-selected", "true");
      await expect(inboxPane(page)).toContainText(reply);
    }
    expect(
      await page.evaluate(() => Reflect.get(window, "__noReload")),
      "the Inbox document survives all three replies"
    ).toBe(documentMarker);
    expect(documentLoads, "documents loaded during the three replies").toEqual([]);

    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Prepare the release" });
    await newMessage(page).click();
    const sessions = [builder, checker, scribe];
    await pickRecipients(
      page,
      sessions.map((agent) => agent.title)
    );
    await pickIssue(page, issue);
    const mode = listTrigger(dialog, "Delivery mode");
    await expect(mode).toHaveAccessibleName("Delivery mode BTW");
    await mode.click();
    await page
      .getByRole("listbox", { name: "Delivery mode options" })
      .getByRole("option", { exact: true, name: "Aside" })
      .click();
    await expect(mode).toHaveAccessibleName("Delivery mode Aside");
    const commentBody = "Write the release notes here.";
    await dialog.getByRole("textbox", { name: "Broadcast message" }).fill(commentBody);
    const commentPath = `/api/v1/issues/${issue.key}/comments`;
    writes.length = 0;
    const postedComment = answerTo(page, "POST", commentPath);
    await dialog.getByRole("button", { name: "Send to 3" }).click();
    await expect(outcomes.or(dialog.getByRole("alert"))).toBeVisible();
    expect(
      writes.map((request) => new URL(request.url()).pathname),
      `the writes with an issue picked:\n${described(writes)}`
    ).toEqual([commentPath]);
    const commentResponse = await postedComment;
    expect(commentResponse.ok(), `comment POST returned ${commentResponse.status()}`).toBe(true);
    const comment = (await commentResponse.json()) as Comment;
    const recorded = await listComments(issue.key);
    expect(recorded.map((each) => each.id)).toEqual([comment.id]);
    expect(comment.body).toBe(commentBody);
    expect((comment.mentions ?? []).map(({ target }) => target)).toEqual(
      sessions.map((agent) => `session:${agent.session_id}`)
    );
    const modes = (comment.mentions ?? []).map(({ target, delivery }) => [target, delivery]);
    console.log("Issue comment mention modes:", JSON.stringify(modes));
    expect(modes).toEqual(sessions.map((agent) => [`session:${agent.session_id}`, "aside"]));

    let deliveries: NonNullable<Comment["deliveries"]> = [];
    await expect
      .poll(
        async () => {
          deliveries = (await getComment(comment.id)).comment.deliveries ?? [];
          return sessions.map(
            (agent) =>
              deliveries.filter((each) => each.session_id === agent.session_id).at(-1)?.state
          );
        },
        { timeout: 15_000 }
      )
      .toEqual(["sent", "sent", "sent"]);
    for (const agent of sessions) {
      await expect(outcomeOf(page, agent.session_id)).toContainText(
        attemptWords(deliveries.filter((each) => each.session_id === agent.session_id).at(-1))
      );
    }
    await dialog.getByRole("button", { name: "Done" }).click();
    await page.mouse.move(0, 0);
    const issuePage = await alice.newPage();
    try {
      await issuePage.goto(`/issues/${issue.key}/conversation`);
      await expect(issuePage.getByRole("list", { name: "Conversation turns" })).toContainText(
        commentBody
      );
    } finally {
      await issuePage.close();
    }

    const extra = Array.from(
      { length: 8 },
      (_, index): FakeSession => ({
        ...builder,
        session_id: `compose-extra-${index}-session`,
        title: `Extra recipient ${index + 1}`,
      })
    );
    await setLiveSessions([...sessions, ...extra]);
    await newMessage(page).click();
    await untilRegistryReads(page, async () => {
      await openRecipients(page);
      const count = await recipientsList(page).getByRole("option").count();
      await closeRecipients(page);
      expect(count).toBe(11);
    });
    await pickRecipients(
      page,
      [...sessions, ...extra].map((agent) => agent.title)
    );
    await pickIssue(page, issue);
    await dialog.getByRole("textbox", { name: "Broadcast message" }).fill(commentBody);
    const refused = dialog.getByRole("button", { name: "Send to 11" });
    await expect(
      dialog.getByText("At most 10 recipients per issue comment; this one would reach 11.")
    ).toBeVisible();
    await expect(refused).toHaveAttribute("aria-disabled", "true");
    writes.length = 0;
    await refused.click({ force: true });
    await frameAndTask(page);
    expect(writes, `the writes a refused issue comment made:\n${described(writes)}`).toEqual([]);
    await dialog.getByRole("button", { name: "Cancel" }).click();
    await dialog.getByRole("button", { name: "Discard", exact: true }).click();
    await page.mouse.move(0, 0);
    await expect(dialog).toHaveCount(0);

    const box = page.getByRole("searchbox", { name: "Search asks" });
    await box.click();
    await page.keyboard.press("n");
    await expect(box).toHaveValue("n");
    await expect(dialog).toHaveCount(0);
    await box.fill("");

    await blurFocus(page);
    await page.keyboard.press("?");
    const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(
      help
        .getByRole("region", { name: "Inbox" })
        .getByRole("listitem")
        .filter({ hasText: "Write a message to one or more agents" })
        .locator("kbd")
    ).toHaveText(["n"]);
    await page.keyboard.press("Escape");
    await expect(help).toHaveCount(0);
    await blurFocus(page);
    await page.keyboard.press("Control+k");
    const actions = page
      .getByRole("dialog", { name: "Search" })
      .getByRole("group", { name: "Actions" });
    const composeAction = actions.getByRole("option", {
      name: "Write a message to one or more agents",
    });
    await expect(composeAction).toHaveCount(1);
    await expect(composeAction.locator("kbd"), "the palette's compose shortcut").toHaveText(["n"]);
    await page.keyboard.press("Escape");

    const firstRow = page.locator("[data-inbox-row]").first();
    for (const size of [
      { height: 900, width: 1440 },
      { height: 800, width: 1280 },
    ]) {
      await page.setViewportSize(size);
      await page.goto("/");
      await expect(firstRow).toBeVisible();
      await expectNewMessageLast(page);
      await resetScroll(page, firstRow);
      const top = await topOf(firstRow);
      expect(
        top,
        `${size.width}x${size.height}: the first item starts ${top}px down`
      ).toBeLessThanOrEqual(INBOX_TOP);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): four sends, registry reads after sessions end, and a picked registry of 101.
test("the compose dialog shows where a message to each agent went", async ({ browser }) => {
  test.setTimeout(240_000);
  const running = builder;
  const stalled = checker;
  const unknown = scribe;
  await setLiveSessions([running, stalled, unknown]);
  await setSessionState(stalled.session_id, "unresponsive");
  await setSessionSendState(stalled.session_id, "stopped");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/");
    const dialog = composeDialog(page);
    await newMessage(page).click();
    await pickRecipients(page, [running.title, stalled.title, unknown.title]);

    await setSessionRecord(unknown.session_id, "absent");
    await untilRegistryReads(page, async () => {
      await expect(stateOf(page, unknown.session_id)).toContainText(
        "Not listed: the message is stored for it if the Envoy listener knows it; otherwise the send leaves it out",
        { timeout: 1_000 }
      );
    });
    await expect(stateOf(page, running.session_id)).toHaveText(/·\s*Running$/);
    await expect(stateOf(page, stalled.session_id)).toContainText("Unresponsive");
    await expect(stateOf(page, stalled.session_id)).toContainText(
      "It has not ended: messages sent to it are stored until it answers"
    );
    const stalledLine = (await stateOf(page, stalled.session_id).textContent()) ?? "";
    expect(stalledLine, "the unresponsive recipient's line").not.toContain("stopped");
    expect(stalledLine, "the unresponsive recipient's line").not.toContain("Not running");
    await expect(listTrigger(dialog, "Delivery mode")).toBeVisible();
    const broadcastBox = dialog.getByRole("textbox", { name: "Broadcast message" });
    await expect(broadcastBox).toBeVisible();
    const picker = dialog.getByRole("button", { name: /^Choose issue/ });
    await expect(picker).toBeVisible();
    await expect(picker).toHaveText("Issue: No issue");
    expect((await picker.boundingBox())?.y ?? 0).toBeLessThan(
      (await broadcastBox.boundingBox())?.y ?? 0
    );

    const body = "Freeze at five, please.";
    await broadcastBox.fill(body);
    await dialog.getByTitle(`Remove ${running.title} from this broadcast`).click();
    await dialog.getByTitle(`Remove ${stalled.title} from this broadcast`).click();
    const single = dialog.getByRole("textbox", { name: "Comment" });
    await expect(single, "the message after two recipients were taken off").toHaveValue(body);
    await expect(picker).toBeVisible();
    expect((await picker.boundingBox())?.y ?? 0).toBeLessThan((await single.boundingBox())?.y ?? 0);
    await pickRecipients(page, [running.title, stalled.title]);
    await expect(broadcastBox, "the message after they were added back").toHaveValue(body);

    const { promise: readHeld, resolve: releaseRead } = Promise.withResolvers<void>();
    await page.route(/\/api\/v2\/broadcasts\/[^/]+$/, async (route) => {
      await readHeld;
      await route.continue();
    });
    const answer = answerTo(page, "POST", "/api/v2/broadcasts");
    await dialog.getByRole("button", { name: "Send to 3" }).click();
    const created = (await (await answer).json()) as BroadcastCreated;
    await expect(dialog).toBeVisible();
    expect(outcomeWordsIn(created, unknown.session_id)).toBe("Left out: no live session");
    for (const each of [running, stalled, unknown]) {
      await expect(outcomeOf(page, each.session_id)).toContainText(
        outcomeWordsIn(created, each.session_id)
      );
    }
    const broadcastRead = page.waitForResponse(
      (response) => new URL(response.url()).pathname === `/api/v2/broadcasts/${created.id}`
    );
    releaseRead();
    await broadcastRead;
    await page.unroute(/\/api\/v2\/broadcasts\/[^/]+$/);
    await expect(outcomeOf(page, running.session_id)).toContainText("Sent");
    await expect(outcomeOf(page, stalled.session_id)).toContainText(
      "Stored for later: the session is stopped; it gets the message if it runs again within 72 hours"
    );
    await expect(outcomeOf(page, unknown.session_id)).toContainText("Left out: no live session");
    await dialog.getByRole("button", { name: "Done" }).click();
    await page.mouse.move(0, 0);
    await expect(dialog).toHaveCount(0);

    const pickUnknownAlone = async () => {
      await setLiveSessions([running, stalled, unknown]);
      await newMessage(page).click();
      await pickRecipients(page, [unknown.title]);
      await setSessionRecord(unknown.session_id, "absent");
      await untilRegistryReads(page, async () => {
        await expect(stateOf(page, unknown.session_id)).toContainText(
          "Not listed: the receipt will say whether delivery was stored or failed",
          { timeout: 1_000 }
        );
      });
      expect(await stateOf(page, unknown.session_id).textContent()).not.toContain("leaves it out");
      await dialog
        .getByRole("textbox", { name: "Comment" })
        .fill("Pick this up when you are back.");
    };

    await pickUnknownAlone();
    const reads = await holdRequests(page, "GET", /\/api\/v1\/comments\/[^/]+$/);
    let queuedMessage: Comment;
    let queuedReadAnswer: Promise<Response>;
    try {
      const queuedAnswer = answerTo(page, "POST", `/api/v2/agents/${unknown.session_id}/comments`);
      queuedReadAnswer = nextPostRead(page);
      void queuedReadAnswer.catch(() => undefined);
      await dialog.getByRole("button", { name: "Send" }).click();
      queuedMessage = (await (await queuedAnswer).json()) as Comment;
      await expect
        .poll(
          async () => {
            const answer = await page.request.get(`/api/v1/comments/${queuedMessage.id}`);
            expect(answer.ok(), `the post read answered ${answer.status()}`).toBe(true);
            return ((await answer.json()) as PostRead).comment.deliveries?.at(-1)?.state;
          },
          { message: "the server never settled the message", timeout: 20_000 }
        )
        .not.toBe("pending");
      await expect
        .poll(reads.count, { message: "the hold caught no read of the message by the page" })
        .toBeGreaterThan(0);
    } finally {
      await reads.release();
    }
    const queuedReadResponse = await queuedReadAnswer;
    expect(new URL(queuedReadResponse.url()).pathname).toBe(`/api/v1/comments/${queuedMessage.id}`);
    const queuedRead = (await queuedReadResponse.json()) as PostRead;
    expect(queuedRead.comment.deliveries?.at(-1)?.state).toBe("queued");
    const envelopes = await queuedEnvelopesOf(queuedMessage.id);
    expect(envelopes.map((envelope) => envelope.subject)).toEqual([
      `notifications.agent.${unknown.session_id}`,
    ]);
    const queuedOutcome = outcomeOf(page, unknown.session_id);
    await expect(queuedOutcome).toContainText(
      "Stored for later: the session is stopped; it gets the message if it runs again within 72 hours"
    );
    await expect(queuedOutcome).toContainText(unknown.session_id);
    expect(await queuedOutcome.textContent()).not.toContain("Left out");
    await dialog.getByRole("button", { name: "Done" }).click();
    await page.mouse.move(0, 0);
    await expect(dialog).toHaveCount(0);

    await pickUnknownAlone();
    const failure = `no live session ${unknown.session_id}`;
    await page.route(/\/api\/v1\/comments\/[^/]+$/, async (route) => {
      if (route.request().method() !== "GET") return route.continue();
      const response = await route.fetch();
      const read = (await response.json()) as PostRead;
      const deliveries = (read.comment.deliveries ?? []).map((delivery) => ({
        ...delivery,
        error: failure,
        state: "failed",
      }));
      await route.fulfill({
        json: { ...read, comment: { ...read.comment, deliveries } },
        response,
      });
    });
    await dialog.getByRole("button", { name: "Send" }).click();
    const failedOutcome = outcomeOf(page, unknown.session_id);
    await expect(failedOutcome).toContainText(`Failed: ${failure}`);
    const failedLabel = (await failedOutcome.textContent()) ?? "";
    expect(failedLabel, "the failed send's outcome").toContain(unknown.session_id);
    expect(failedLabel, "the failed send's outcome").not.toContain("Stored");
    expect(failedLabel, "the failed send's outcome").not.toContain("Left out");
    await page.unroute(/\/api\/v1\/comments\/[^/]+$/);
    await dialog.getByRole("button", { name: "Done" }).click();
    await page.mouse.move(0, 0);
    await expect(dialog).toHaveCount(0);

    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Check the delivery" });
    await setLiveSessions([running, stalled, unknown]);
    await setSessionState(stalled.session_id, "unresponsive");
    await setSessionSendState(stalled.session_id, "stopped");
    await newMessage(page).click();
    await pickRecipients(page, [running.title, stalled.title, unknown.title]);
    await pickIssue(page, issue);
    await setSessionRecord(unknown.session_id, "absent");
    const issueState = stateOf(page, unknown.session_id);
    await untilRegistryReads(page, async () => {
      await expect(issueState).toContainText("Not listed:", { timeout: 1_000 });
    });
    await expect(issueState).toHaveText(
      /·\s*Not listed: the message is stored for it if the Envoy listener knows it; otherwise its delivery fails$/
    );

    await broadcastBox.fill(body);
    const commentAnswer = answerTo(page, "POST", `/api/v1/issues/${issue.key}/comments`);
    await dialog.getByRole("button", { name: "Send to 3" }).click();
    const commentResponse = await commentAnswer;
    expect(commentResponse.ok(), `comment POST returned ${commentResponse.status()}`).toBe(true);
    const comment = (await commentResponse.json()) as Comment;
    await expect
      .poll(
        async () =>
          (await getComment(comment.id)).comment.deliveries
            ?.filter((delivery) => delivery.target === `session:${unknown.session_id}`)
            .at(-1),
        { timeout: 15_000 }
      )
      .toMatchObject({ error: failure, state: "failed" });
    const failedMention = outcomeOf(page, unknown.session_id);
    await expect(failedMention).toContainText(`Failed: ${failure}`);
    await expect(failedMention).not.toContainText(/left out/i);
    await dialog.getByRole("button", { name: "Done" }).click();
    await page.mouse.move(0, 0);
    await expect(dialog).toHaveCount(0);

    const crowd = crowdOf(101);
    await setLiveSessions(crowd);
    await newMessage(page).click();
    let list = await openRecipients(page);
    await expect(async () => {
      await closeRecipients(page);
      list = await openRecipients(page);
      await expect(list.getByRole("option").first()).toHaveAttribute("aria-setsize", "101", {
        timeout: 1_000,
      });
    }).toPass({ timeout: REGISTRY_MS });
    const search = page.getByRole("combobox", { name: "Search agents" });
    for (let picks = 0; picks < 101; picks += 1) {
      await search.press("Enter");
      await search.press("ArrowDown");
    }
    await closeRecipients(page);
    await expect(
      dialog.getByText("At most 100 recipients per broadcast; this one would reach 101.")
    ).toBeVisible();
    const crowdSend = dialog.getByRole("button", { name: "Send to 101" });
    await expect(crowdSend).toHaveAttribute("aria-disabled", "true");
    const crowdWrites = watchAgentWrites(page);
    await crowdSend.click({ force: true });
    await sleep(ABSENCE_MARGIN_MS);
    expect(crowdWrites, `the writes a refused Send made:\n${described(crowdWrites)}`).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the registry is read again after an agent has gone.
test("a long list of recipients stays where the reader scrolled it when they pick a row and when its first agent goes", async ({
  browser,
}) => {
  const crowd = crowdOf(103);
  await setLiveSessions(crowd);
  const alice = await asUser(browser, "alice");
  try {
    await pollAgentListEvery(alice, 500);
    const page = await alice.newPage();
    await page.goto("/");
    await newMessage(page).click();
    const list = await openRecipients(page);
    const expectSize = (size: number) =>
      expect(list.getByRole("option").last()).toHaveAttribute("aria-setsize", String(size), {
        timeout: REGISTRY_MS,
      });
    await expectSize(103);
    await list.getByRole("option").nth(2).hover();
    await page.mouse.wheel(0, 1_300);
    await expect.poll(async () => (await placeOf(list, "Crowd 050")).scrolled).toBe(1_300);

    const row = list.getByRole("option", { exact: true, name: "Crowd 050" });
    const before = await placeOf(list, "Crowd 050");
    expect(before.top, "the row to pick is in the page").toBeDefined();
    await row.click();
    await expect(row).toHaveAttribute("aria-selected", "true");
    await frameAndTask(page);
    expect(await placeOf(list, "Crowd 050"), "the picked row and its list").toEqual(before);
    await row.click();
    await expect(row).toHaveAttribute("aria-selected", "false");

    await closeRecipients(page);
    await openRecipients(page);
    await expectSize(103);
    await list.getByRole("option").nth(2).hover();
    await page.mouse.wheel(0, 1_300);
    await expect.poll(async () => (await placeOf(list, "Crowd 050")).scrolled).toBe(1_300);
    await setLiveSessions(crowd.slice(1));
    await expectSize(102);
    await frameAndTask(page);
    expect((await placeOf(list, "Crowd 050")).scrolled, "the list after its first agent went").toBe(
      1_300
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the registry is read again after an agent has come.
test("by touch, a list of 100 recipients that is scrolled to its end stays there when the 101st comes", async ({
  browser,
}) => {
  const crowd = crowdOf(101);
  await setLiveSessions(crowd.slice(0, 100));
  const alice = await asUser(browser, "alice", {
    hasTouch: true,
    isMobile: true,
    viewport: { height: 900, width: 1440 },
  });
  try {
    await pollAgentListEvery(alice, 500);
    const page = await alice.newPage();
    await page.goto("/");
    await newMessage(page).click();
    const list = await openRecipients(page);
    const options = list.getByRole("option");
    await expect(options).toHaveCount(100, { timeout: REGISTRY_MS });
    await options.last().scrollIntoViewIfNeeded();
    const before = await placeOf(list, "Crowd 095");
    expect(before.scrolled, "how far the list is scrolled").toBeGreaterThan(3_500);
    await setLiveSessions(crowd);
    await expect(options.last()).toHaveAttribute("aria-setsize", "101", { timeout: REGISTRY_MS });
    await frameAndTask(page);
    expect(await placeOf(list, "Crowd 095"), "the list after the 101st agent came").toEqual(before);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): three sends, the first two each held two seconds by the test.
test("Send is held until the answer and Done returns the focus", async ({ browser }) => {
  await setLiveSessions([builder, checker]);
  await seedAgentThread({
    body: "Is the mirror warm?",
    replies: ["Warming it."],
    session: builder,
  });
  await seedAgentThread({
    body: "Is the index fresh?",
    replies: ["Rebuilding it."],
    session: checker,
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 800, width: PHONE_LAYOUT_WIDTH });
    await page.goto("/");
    const rows = inboxList(page).locator("[data-inbox-row]");
    await expect(rows).toHaveCount(2);
    const dialog = composeDialog(page);
    const send = dialog.locator('form button[type="submit"]');

    const writeAndSend = async () => {
      await pickRecipients(page, [builder.title]);
      await dialog.getByRole("textbox", { name: "Comment" }).fill("Ping me when it is warm.");
      await send.focus();
      await page.keyboard.press("Enter");
    };

    await blurFocus(page);
    await page.keyboard.press("j");
    const inHand = rows.first();
    expect(await holdsFocus(inHand), `the focus after j is on ${await describeFocus(page)}`).toBe(
      true
    );
    const scrolled = await page.evaluate(() => window.scrollY);
    await page.keyboard.press("n");
    await expect(dialog).toBeVisible();

    await page.route(`**/api/v2/agents/${builder.session_id}/comments`, async (route) => {
      if (route.request().method() !== "POST") return route.continue();
      const response = await route.fetch();
      await sleep(2_000);
      await route.fulfill({ response });
    });
    const answer = answerTo(page, "POST", `/api/v2/agents/${builder.session_id}/comments`);
    await writeAndSend();
    await expect(send).toHaveAttribute("aria-disabled", "true");
    await frameAndTask(page);
    await expect(send).toHaveAttribute("aria-disabled", "true");
    expect(
      await holdsFocus(send),
      `while the send is out the focus is on ${await describeFocus(page)}`
    ).toBe(true);
    await (await answer).finished();
    await frameAndTask(page);
    await expect(dialog).toBeVisible();
    await expect(dialog.getByRole("region", { name: "Where your message went" })).toBeVisible();
    await expect(outcomeOf(page, builder.session_id)).toBeVisible();
    await expect(dialog.locator("form")).toHaveCount(0);
    await expect(dialog.getByRole("button", { name: /^Recipients/ })).toHaveCount(0);
    const done = dialog.getByRole("button", { name: "Done" });
    expect(
      await holdsFocus(done),
      `once the answer landed the focus is on ${await describeFocus(page)}`
    ).toBe(true);
    await page.unroute(`**/api/v2/agents/${builder.session_id}/comments`);

    await page.keyboard.press("Enter");
    await expect(dialog).toHaveCount(0);
    expect(
      await holdsFocus(inHand),
      `after Done the focus is on ${await describeFocus(page)}`
    ).toBe(true);
    expect(await page.evaluate(() => window.scrollY)).toBe(scrolled);

    const control = newMessage(page);
    await control.click();
    await expect(dialog).toBeVisible();
    await pickRecipients(page, [builder.title, checker.title]);
    await dialog
      .getByRole("textbox", { name: "Broadcast message" })
      .fill("Freeze at five, please.");
    const mode = listTrigger(dialog, "Delivery mode");
    await expect(mode).toHaveAccessibleName("Delivery mode BTW");
    await page.route("**/api/v2/broadcasts", async (route) => {
      if (route.request().method() !== "POST") return route.continue();
      const response = await route.fetch();
      await sleep(2_000);
      await route.fulfill({ response });
    });
    const broadcastAnswer = answerTo(page, "POST", "/api/v2/broadcasts");
    await dialog.getByRole("button", { name: "Send to 2" }).click();
    await expect(mode).toHaveAttribute("aria-disabled", "true");
    await mode.click({ force: true });
    await page.keyboard.press("ArrowDown");
    await frameAndTask(page);
    await expect(mode).toHaveAttribute("aria-disabled", "true");
    expect(
      await mode.getAttribute("aria-expanded"),
      "the held Delivery mode list after a click and ArrowDown"
    ).toBe("false");
    await expect(mode).toHaveAccessibleName("Delivery mode BTW");
    await (await broadcastAnswer).finished();
    await page.unroute("**/api/v2/broadcasts");

    await done.click();
    await page.mouse.move(0, 0);
    await expect(dialog).toHaveCount(0);
    expect(
      await holdsFocus(control),
      `after Done the focus is on ${await describeFocus(page)}`
    ).toBe(true);

    await blurFocus(page);
    await page.keyboard.press("n");
    await expect(dialog).toBeVisible();
    await writeAndSend();
    await done.click();
    await expect(dialog).toHaveCount(0);
    expect(await describeFocus(page)).toBe("the page's body");
  } finally {
    await alice.close();
  }
});

test("a message to one agent with an issue picked is the comment that mentions it", async ({
  browser,
}) => {
  await setLiveSessions([builder]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Warm the mirror" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/");
    await newMessage(page).click();
    const dialog = composeDialog(page);
    await pickRecipients(page, [builder.title]);
    await dialog.getByRole("button", { name: /^Choose issue/ }).click();
    await page
      .getByRole("listbox", { name: "Issue options" })
      .getByRole("option", { name: `${issue.key} · ${issue.title}` })
      .click();
    const mention = `[@${builder.title}](dispatch://agent/${builder.session_id})`;
    const body = "Is the mirror warm yet?";
    const box = dialog.getByRole("textbox", { name: "Comment" });
    await expect.poll(async () => (await box.inputValue()).trim()).toBe(mention);
    await box.press("End");
    await box.pressSequentially(body);
    const writes = watchAgentWrites(page);
    const commentAnswer = answerTo(page, "POST", `/api/v1/issues/${issue.key}/comments`);
    const commentRead = page.waitForResponse(
      (read) =>
        read.request().method() === "GET" &&
        /^\/api\/v1\/comments\/[^/]+$/.test(new URL(read.url()).pathname)
    );
    await dialog.getByRole("button", { name: "Send" }).click();
    const response = await commentAnswer;
    const posted = keyedWrite(response.request(), isCommentInput).input;
    expect(posted.body).toContain(mention);
    expect(posted.body).toContain(body);
    expect(writes, `the writes to agents:\n${described(writes)}`).toEqual([]);
    const comment = (await response.json()) as Comment;
    expect(new URL((await commentRead).url()).pathname).toBe(`/api/v1/comments/${comment.id}`);
    await expect(outcomeOf(page, builder.session_id)).toContainText("Sent", { timeout: 15_000 });
    expect(await outcomeOf(page, builder.session_id).textContent()).not.toContain("Left out");
  } finally {
    await alice.close();
  }
});

test("the drawer opens the same dialog with n", async ({ browser }) => {
  await setLiveSessions([builder]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await openAgents(page);
    await blurFocus(page);
    await page.keyboard.press("i");
    const drawer = page.getByTestId("inbox-drawer");
    await expect(drawer).toBeVisible();
    const close = drawer.getByRole("button", { name: "Close" });
    await expect(close).toBeFocused();
    await expect(newMessage(drawer)).toBeVisible();

    await page.keyboard.press("n");
    const dialog = composeDialog(page);
    await expect(dialog).toBeVisible();
    await pickRecipients(page, [builder.title]);
    await dialog.getByRole("textbox", { name: "Comment" }).fill("Status of the mirror?");
    const answer = answerTo(page, "POST", `/api/v2/agents/${builder.session_id}/comments`);
    await dialog.getByRole("button", { name: "Send" }).click();
    await answer;
    await dialog.getByRole("button", { name: "Done" }).click();
    await expect(dialog).toHaveCount(0);
    await expect(drawer).toBeVisible();
    await expect(close).toBeFocused();
  } finally {
    await alice.close();
  }
});

test("New Message opens with no network, from the Inbox and from the drawer", async ({
  page,
  context,
}) => {
  await page.goto("/");
  await expect(newMessage(page)).toBeVisible();
  await page.waitForLoadState("networkidle");
  await context.setOffline(true);
  try {
    await blurFocus(page);
    await page.keyboard.press("n");
    await expect(composeDialog(page).getByRole("button", { name: /^Recipients/ })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(composeDialog(page)).toHaveCount(0);
  } finally {
    await context.setOffline(false);
  }

  await openAgents(page);
  await blurFocus(page);
  await page.keyboard.press("i");
  const drawer = page.getByTestId("inbox-drawer");
  await expect(newMessage(drawer)).toBeVisible();
  await context.setOffline(true);
  try {
    await newMessage(drawer).click();
    await expect(composeDialog(page).getByRole("button", { name: /^Recipients/ })).toBeVisible();
  } finally {
    await context.setOffline(false);
  }
});

test("a cold drawer stays closed after navigating while its chunk loads", async ({ page }) => {
  const asset = /\/assets\/inbox-surface-[\w-]+\.js$/;
  const requested = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  await page.route(asset, async (route) => {
    requested.resolve();
    await release.promise;
    await route.continue();
  });
  await openAgents(page);
  await blurFocus(page);
  const loaded = page.waitForResponse((response) => asset.test(response.url()));
  try {
    await page.keyboard.press("i");
    await requested.promise;
    await page.getByRole("link", { name: "Settings", exact: true }).first().click();
    await expect(page).toHaveURL(/\/settings/);
  } finally {
    release.resolve();
  }
  expect((await loaded).ok()).toBe(true);
  const drawer = page.getByTestId("inbox-drawer");
  await expect(drawer).toHaveCount(0);
  await blurFocus(page);
  await page.keyboard.press("i");
  await expect(newMessage(drawer)).toBeVisible();
});

test("Compose keeps a stopped issue comment through recipient changes until Discard", async ({
  page,
}) => {
  await setLiveSessions([builder, checker]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Hold the comment answer" });
  await page.clock.install();
  const held = await holdPosts(page, `**/api/v1/issues/${issue.key}/comments`);
  try {
    await page.goto("/");
    await newMessage(page).click();
    await pickRecipients(page, [builder.title]);
    await pickIssue(page, issue);
    const dialog = composeDialog(page);
    const field = dialog.getByRole("textbox", { name: "Comment" });
    const word = "Check the relay before the release";
    const note = dialog.getByText(
      /^Dispatch has not confirmed your comment: it may have been posted\./
    );
    const pending = pendingWrites(page);
    await field.fill(word);
    await dialog.getByRole("button", { exact: true, name: "Send" }).click();
    await expect.poll(held.posts).toBeGreaterThan(0);
    await expect(pending).toHaveCount(0);

    await page.clock.fastForward(SEND_DEADLINE_MS);
    await dialog.getByRole("button", { name: "Stop trying" }).click();
    await page.clock.fastForward(KEYED_SEND_ATTEMPT_MS);
    await expect(note).toBeVisible();
    await expect(field).toHaveValue(word);
    await expect(pending).toHaveCount(0);
    await held.settled();
    const attempts = held.posts();
    const keys = held.keys();
    expect(keys).not.toContain(null);
    expect(new Set(keys).size).toBe(1);

    await pickRecipients(page, [checker.title]);
    await expect(dialog.getByRole("textbox", { name: "Broadcast message" })).toHaveValue(word);
    await expect(note).toHaveCount(0);
    await expect(pending).toHaveCount(0);
    await pickRecipients(page, [checker.title]);
    await expect(field).toHaveValue(new RegExp(word));
    await expect(note).toBeVisible();
    await expect(pending).toHaveCount(0);

    await dialog.getByRole("button", { name: "Cancel" }).click();
    await expect(dialog.getByText("Discard draft?")).toBeVisible();
    await dialog.getByRole("button", { exact: true, name: "Discard" }).click();
    await expect(dialog).toHaveCount(0);
    await expect(pending).toHaveCount(0);
    expect(held.posts()).toBe(attempts);
    expect(await listComments(issue.key)).toEqual([]);
  } finally {
    held.release();
  }
});

test("by touch at 1280 px, Delivery mode and Issue of a broadcast take a 44 px press that meets neither each other nor the chosen agents", async ({
  browser,
}) => {
  await setLiveSessions([builder, checker]);
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1280 },
  });
  try {
    const page = await context.newPage();
    await page.goto("/");
    await newMessage(page).tap();
    await pickRecipients(page, [builder.title, checker.title]);
    const lists = composeDialog(page).getByRole("button", {
      name: /^(Delivery mode|Choose issue)/u,
    });
    await expect(lists).toHaveCount(2);
    await expectClearPresses(lists, "in a broadcast at 1280 px");
  } finally {
    await context.close();
  }
});

for (const width of [1280, 390]) {
  // SLOW(>=2s): a send is held past its deadline in the live view, then two more from the dialog.
  test(`by touch at ${width} px, Stop trying in the New message dialog takes a 44 px press clear of its neighbours, and its line takes room only where its box is lower than the press`, async ({
    browser,
  }) => {
    const room = width === 1280 ? 12 : 0;
    await setLiveSessions([builder, checker]);
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width },
    });
    try {
      const page = await context.newPage();
      await page.clock.install();
      const messages = await holdPosts(page, `**/api/v2/agents/${builder.session_id}/comments`);
      const broadcasts = await holdPosts(page, "**/api/v2/broadcasts");
      try {
        const dialog = composeDialog(page);
        const stopTrying = dialog.getByRole("button", { exact: true, name: "Stop trying" });
        await page.goto(`/agents/${builder.session_id}/live`);
        await page.getByTestId("agent-composer").locator("textarea").fill("The first message");
        await page.getByRole("button", { exact: true, name: "Send" }).tap();
        await expect.poll(messages.posts).toBeGreaterThan(0);
        await page.clock.fastForward(SEND_DEADLINE_MS);
        await expect(page.getByRole("button", { exact: true, name: "Stop trying" })).toBeVisible();

        await navigateInApp(page, "/");
        await newMessage(page).tap();
        await pickRecipients(page, [builder.title]);
        await dialog.getByRole("textbox", { name: "Comment" }).fill("The second message");
        await dialog.getByRole("button", { exact: true, name: "Send" }).tap();
        await expect(
          dialog.getByText("Waiting for an earlier message to this agent.")
        ).toBeVisible();
        await expectRoomOfLateLine(stopTrying, room, "Stop trying under a waiting message");

        await page.goto("/");
        await newMessage(page).tap();
        await pickRecipients(page, [builder.title, checker.title]);
        await dialog.getByRole("textbox", { name: "Broadcast message" }).fill("To both");
        await dialog.getByRole("button", { exact: true, name: "Send to 2" }).tap();
        await expect.poll(broadcasts.posts).toBeGreaterThan(0);
        await page.clock.fastForward(SEND_DEADLINE_MS);
        await expectRoomOfLateLine(stopTrying, room, "Stop trying under a late broadcast");
      } finally {
        messages.release();
        broadcasts.release();
      }
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): its own signed-in context and the Inbox's first draw take about 1.8 s before the dialog opens.
test("while New message is open a screen reader reaches only it, and Escape or a press outside asks before it drops a typed message", async ({
  browser,
}) => {
  await setLiveSessions([builder]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/");
    const opener = newMessage(page);
    await expect(opener).toBeVisible();
    await blurFocus(page);
    await page.keyboard.press("n");
    const dialog = composeDialog(page);
    await expect(dialog).toBeVisible();
    await expect(opener, "the Inbox's New message behind the dialog").toHaveCount(0);

    await pickRecipients(page, [builder.title]);
    const box = dialog.getByRole("textbox", { name: "Comment" });
    await box.fill("Status, please.");
    const ask = dialog.getByRole("alert");
    await page.keyboard.press("Escape");
    await expect(ask).toContainText("Discard draft?");
    await ask.getByRole("button", { name: "Keep" }).click();
    await expect(box).toHaveValue("Status, please.");
    await page.mouse.click(8, 8);
    await expect(ask).toContainText("Discard draft?");
    await ask.getByRole("button", { name: "Keep" }).click();
    await expect(box).toHaveValue("Status, please.");

    await dialog.getByRole("button", { name: "Cancel" }).click();
    await ask.getByRole("button", { name: "Discard" }).click();
    await expect(dialog).toHaveCount(0);
    await expect(opener).toHaveCount(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the Inbox is drawn, and a message is written, asked about six times and kept.
test("after Escape in a message to one agent and Cancel, Keep answers Discard draft?, and the next Escape or Cancel asks once and keeps the message @webkit @firefox", async ({
  browser,
}) => {
  await setLiveSessions([builder]);
  const alice = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await newMessage(page).click();
    await pickRecipients(page, [builder.title]);
    const dialog = composeDialog(page);
    const box = dialog.getByRole("textbox", { name: "Comment" });
    const cancel = dialog.getByRole("button", { name: "Cancel" });
    const keep = dialog.getByRole("button", { exact: true, name: "Keep" });
    const ask = dialog.getByText("Discard draft?");
    await box.click();
    await page.keyboard.type("Status, please.");

    for (const next of ["Escape", "Cancel"] as const) {
      await box.click();
      await page.keyboard.press("Escape");
      await expect(ask).toHaveCount(1);
      await cancel.click();
      await keep.first().click();
      await box.click();
      if (next === "Escape") await page.keyboard.press("Escape");
      else await cancel.click();
      await expect(box, `the message after Keep and ${next}`).toHaveValue("Status, please.");
      await expect(ask).toHaveCount(1);
      await keep.click();
      await expect(ask).toHaveCount(0);
    }
  } finally {
    await alice.close();
  }
});

const PANELS = /\/assets\/panel-parts-[\w-]+\.js$/;

for (const script of ["has come", "is still to come"] as const) {
  // SLOW(>=2s): a project's page is drawn, and the drawer and New message are opened over it.
  test(`n pressed before the drawer's first frame opens New message with the focus, and Escape gives it to the drawer's Close while the panels' script ${script} @webkit @firefox`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    await createIssue({ project: "CORE", title: "A row behind the drawer" });
    const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
    try {
      const page = await context.newPage();
      const asked = page.waitForRequest(PANELS);
      const came = page.waitForResponse(PANELS);
      came.catch(() => undefined);
      if (script === "is still to come") {
        await page.route(PANELS, () => new Promise(() => undefined));
      }
      await page.goto("/projects/CORE/issues", { waitUntil: "commit" });
      await expect(page.getByText("A row behind the drawer").first()).toBeVisible();
      await asked;
      if (script === "has come") {
        await (await came).finished();
        await frameAndTask(page);
      }
      await blurFocus(page);

      await holdFrames(page);
      await page.keyboard.press("i");
      await expect(drawer(page)).toBeFocused();
      await expect(newMessage(drawer(page))).toBeAttached();
      await page.keyboard.press("n");
      await expect(composeDialog(page)).toBeVisible();
      await releaseFrames(page);
      await frameAndTask(page);
      await expect(composeDialog(page).getByRole("button", { name: "Recipients" })).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(composeDialog(page)).toHaveCount(0);
      await expect(drawer(page).getByRole("button", { exact: true, name: "Close" })).toBeFocused();
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): the Inbox is drawn with a held script, and a message is written, asked about twice and dropped.
test("a press beside New message before the panels' script has come asks once and leaves the focus in the message, and one Escape then drops it @webkit @firefox", async ({
  browser,
}) => {
  const named = session("planner", "nibs jokes");
  await setLiveSessions([named]);
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    const asked = page.waitForRequest(PANELS);
    await page.route(PANELS, () => new Promise(() => undefined));
    await page.goto("/", { waitUntil: "commit" });
    await expect(newMessage(page)).toBeVisible();
    await asked;
    await blurFocus(page);
    await page.keyboard.press("n");
    const dialog = composeDialog(page);
    await expect(dialog).toBeVisible();
    await pickRecipients(page, [named.title]);
    const box = dialog.getByRole("textbox", { name: "Comment" });
    await box.click();
    await page.keyboard.type("Status");

    const ask = dialog.getByText("Discard draft?");
    await page.mouse.click(8, 8);
    await expect(ask).toHaveCount(1);
    await expect(box).toBeFocused();
    await dialog.getByRole("button", { exact: true, name: "Keep" }).click();
    await expect(ask).toHaveCount(0);
    await expect(box).toBeFocused();
    await page.keyboard.type(", please.");
    await expect(box).toHaveValue("Status, please.");

    await page.mouse.click(8, 8);
    await expect(ask).toHaveCount(1);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
  } finally {
    await context.close();
  }
});

for (const script of [
  "has come",
  "has been refused",
  "is still to come",
  "is refused between two letters",
] as const) {
  // SLOW(>=2s): the Inbox is drawn, and a name typed while no frame is drawn picks a recipient.
  test(`a name typed straight after n, before any frame is drawn, stands whole in the search of Recipients while the panels' script ${script}, and no letter reaches the Inbox @webkit @firefox`, async ({
    browser,
  }) => {
    const named = session("planner", "nibs jokes");
    await setLiveSessions([named]);
    const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
    try {
      const page = await context.newPage();
      const panels = Promise.withResolvers<void>();
      const ended = script === "has come" || script === "has been refused";
      const refused = script === "has been refused" || script === "is refused between two letters";
      const asked = page.waitForRequest(PANELS);
      if (ended) panels.resolve();
      await page.route(PANELS, async (route) => {
        await panels.promise;
        await (refused ? route.fulfill({ status: 404 }) : route.continue());
      });
      await page.goto("/", { waitUntil: "commit" });
      await expect(newMessage(page)).toBeVisible();
      const url = (await asked).url();
      const untilEnded = async () => {
        const came = await page.evaluate(
          (from) =>
            import(from).then(
              () => true,
              () => false
            ),
          url
        );
        expect(came, "whether the panels' script came").toBe(!refused);
      };
      if (ended) {
        await untilEnded();
        await frameAndTask(page);
      }
      await blurFocus(page);
      const address = page.url();
      const search = page.getByRole("combobox", { name: "Search agents" });

      await holdFrames(page);
      await page.keyboard.type(`n${named.title.slice(0, 5)}`);
      if (script === "is refused between two letters") {
        panels.resolve();
        await untilEnded();
      }
      await page.keyboard.type(named.title.slice(5));
      await expect(search).toHaveValue(named.title);
      await expect(search).toBeFocused();
      expect(await heldFrameCount(page), "no frame was held").toBeGreaterThan(0);
      await releaseFrames(page);
      await frameAndTask(page);
      await expect(search, "the first frame took the focus").toBeFocused();
      await expect(search).toHaveValue(named.title);
      expect(page.url(), "a letter moved the Inbox").toBe(address);
      await expect(page.getByRole("dialog")).toHaveCount(1);

      await expect(
        recipientsList(page).getByRole("option", { exact: true, name: named.title })
      ).toBeVisible({ timeout: REGISTRY_MS });
      await page.keyboard.press("Enter");
      await closeRecipients(page);
      await expect(stateOf(page, named.session_id)).toBeVisible();
      await expect(composeDialog(page).getByRole("button", { name: "Recipients" })).toBeFocused();
    } finally {
      await context.close();
    }
  });
}

for (const end of ["comes", "is refused"] as const) {
  // SLOW(>=2s): the Inbox is drawn with a held script, and a message is written and dropped.
  test(`New message opened with n before the panels' script has come keeps its recipient, its text and the focus when the script ${end} @webkit @firefox`, async ({
    browser,
  }) => {
    const named = session("planner", "nibs jokes");
    await setLiveSessions([named]);
    const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
    try {
      const page = await context.newPage();
      const asked = Promise.withResolvers<string>();
      const ended = Promise.withResolvers<void>();
      await page.route(PANELS, async (route) => {
        asked.resolve(route.request().url());
        await ended.promise;
        await (end === "comes" ? route.continue() : route.fulfill({ status: 404 }));
      });
      await page.goto("/", { waitUntil: "commit" });
      await expect(newMessage(page)).toBeVisible();
      const panels = await asked.promise;

      await blurFocus(page);
      await page.keyboard.press("n");
      const dialog = composeDialog(page);
      await expect(dialog.getByRole("button", { name: "Recipients" })).toBeFocused();
      await page.keyboard.type(named.title);
      const search = page.getByRole("combobox", { name: "Search agents" });
      await expect(search).toHaveValue(named.title);
      await expect(
        recipientsList(page).getByRole("option", { exact: true, name: named.title })
      ).toBeVisible({ timeout: REGISTRY_MS });
      await page.keyboard.press("Enter");
      await closeRecipients(page);
      await expect(stateOf(page, named.session_id)).toBeVisible();

      const box = dialog.getByRole("textbox", { name: "Comment" });
      await box.click();
      await page.keyboard.type("Status, @nibs");
      const references = refPicker(page);
      await expect(references).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(references).toHaveCount(0);
      const ask = dialog.getByRole("alert");
      await expect(ask).toHaveCount(0);
      await page.keyboard.press("Escape");
      await expect(ask).toContainText("Discard draft?");

      const drawn = await dialog.elementHandle();
      const before = { focus: await describeFocus(page), place: await dialog.boundingBox() };
      ended.resolve();
      await page.evaluate(
        (url) =>
          import(url).then(
            () => undefined,
            () => undefined
          ),
        panels
      );
      await frameAndTask(page);
      expect(await drawn?.evaluate((node) => node.isConnected), "the dialog was drawn anew").toBe(
        true
      );
      expect({ focus: await describeFocus(page), place: await dialog.boundingBox() }).toEqual(
        before
      );
      await expect(stateOf(page, named.session_id)).toBeVisible();
      await expect(ask).toContainText("Discard draft?");
      await ask.getByRole("button", { name: "Keep" }).click();
      await expect(box).toBeFocused();
      await page.keyboard.type("!");
      await expect(box).toHaveValue("Status, @nibs!");
    } finally {
      await context.close();
    }
  });
}
