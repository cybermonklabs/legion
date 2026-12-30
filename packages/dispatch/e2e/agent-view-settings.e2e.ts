/** @stack real live session settings frames, switch round trips through fake Envoy, `page.reload()`
 *  after writes */
import { dragPointer, pane, paneDivider } from "./agent-workspace";
import {
  type FakeSession,
  getSentMessages,
  setLiveSessions,
  setSessionSendStatus,
  setSessionStopped,
} from "./agents";
import {
  baseUrl,
  e2eAgentToken,
  listAgentMessages,
  mintAgentToken,
  publishAgentStreamFrame,
  replyToMessageDelivery,
  setAgentStreamResponder,
} from "./api";
import { listOf, pickFromList } from "./filters";
import { settledState } from "./settled";
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { centerOf } from "./touch";
import { asUser } from "./users";

const PHONE_PROJECTS = ["iphone", "webkit-iphone"];

const MODELS = ["anthropic/model-a", "anthropic/model-b", "openai/model-c"];
const LEVELS = ["auto", "low", "medium", "high"];

const NO_ANSWER =
  "No answer came from the session within 30 seconds. The header shows the model and thinking level the session last reported.";
const RESTART_NOTICE =
  "This session does not report its model and thinking level. Restart it on a newer pi-envoy to show and switch them here.";
const UNREPORTED_NOTICE =
  "This session's Oh My Pi does not tell Dispatch its model and thinking level.";
const TERMINAL_ONLY_NOTICE =
  "This session switches its model and thinking level only at its own terminal.";
const PENDING_HINT = "Waiting for the session to answer the switch…";

const PROBE = { intervals: [50, 50, 100, 100, 250] };

function liveSession(row: number): FakeSession {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: "/workspaces/settings",
    machine_id: "settings-host",
    roles: [],
    session_id: `01a0e0c1-0195-7000-8000-${String(row).padStart(12, "0")}`,
    title: `Settings ${row}`,
  };
}

function settingsFrame(
  seq: number,
  model: string,
  thinking: { level: string | null; levels: string[] } | null,
  models: string[] = MODELS
): Record<string, unknown> {
  return { kind: "settings", model, models, reported: true, seq, thinking, v: 1 };
}

function reported(seq: number, model: string, level: string | null): Record<string, unknown> {
  return settingsFrame(seq, model, { level, levels: LEVELS });
}

function commandsFrame(seq: number): Record<string, unknown> {
  return {
    commands: [
      { description: "Switch the session's model", name: "model", source: "builtin" },
      { description: "Set the thinking level", name: "effort", source: "builtin" },
      { description: "Compact the session's context", name: "compact", source: "builtin" },
    ],
    kind: "commands",
    seq,
    v: 1,
  };
}

function assistantTurn(seq: number, model: string): Record<string, unknown> {
  return {
    kind: "message",
    message: {
      at: 2_000,
      id: "a2000",
      model,
      parts: [{ text: "Done on this model.", type: "text" }],
      role: "assistant",
      streaming: false,
    },
    seq,
    v: 1,
  };
}

function replayOf(sessionID: string, frames: Record<string, unknown>[]): Record<string, unknown> {
  return { frames, session_id: sessionID, v: 1 };
}

function freshReplay(sessionID: string): Record<string, unknown> {
  return replayOf(sessionID, [reported(1, "anthropic/model-a", "auto"), commandsFrame(2)]);
}

async function viewer(
  browser: Browser,
  project: string,
  login: string
): Promise<{ context: BrowserContext; page: Page }> {
  const context = await asUser(browser, login);
  const page = await context.newPage();
  await page.setViewportSize(
    PHONE_PROJECTS.includes(project) ? { height: 844, width: 390 } : { height: 800, width: 1280 }
  );
  return { context, page };
}

function livePath(sessionID: string): string {
  return `/agents/${sessionID}/live`;
}

const SETTINGS_FORMS: Readonly<Record<string, readonly string[]>> = {
  "the session's model": [
    '[data-testid="agent-model-picker"]',
    'span[data-testid="agent-session-model"]',
  ],
  "the session's thinking level": [
    '[data-testid="agent-thinking-picker"]',
    'span[data-testid="agent-session-thinking"]',
  ],
};

async function expectNoSidewaysScroll(
  page: Page,
  project: string,
  status?: Locator
): Promise<void> {
  if (!PHONE_PROJECTS.includes(project)) return;
  const pageWidths = async () =>
    page.evaluate(() => ({
      clientWidth: document.documentElement.clientWidth,
      scrollWidth: document.documentElement.scrollWidth,
    }));
  const widths = await pageWidths();
  expect(widths.clientWidth).toBe(390);
  expect(widths.scrollWidth).toBe(widths.clientWidth);
  const pieces: (readonly [string, Locator])[] = [];
  for (const [piece, forms] of Object.entries(SETTINGS_FORMS)) {
    const form = await settledState(
      piece,
      forms.map((selector) => [selector, page.locator(selector)] as const)
    );
    pieces.push([form, page.locator(form)]);
  }
  if (status !== undefined) pieces.push(["the switch's status line", status]);
  for (const [name, element] of pieces) {
    await expect(element, name).toBeVisible();
    await element.scrollIntoViewIfNeeded();
    const box = await element.boundingBox();
    expect(box, name).not.toBeNull();
    expect(box?.x ?? -1, name).toBeGreaterThanOrEqual(0);
    expect((box?.x ?? 0) + (box?.width ?? 0), name).toBeLessThanOrEqual(widths.clientWidth);
  }
  expect(await pageWidths()).toEqual(widths);
}

function header(page: Page) {
  return {
    model: page.getByRole("combobox", { name: "Model" }),
    notice: page.getByTestId("agent-settings-notice"),
    shownModel: page.getByTestId("agent-session-model"),
    shownThinking: page.getByTestId("agent-session-thinking"),
    status: page.getByRole("status").and(page.getByTestId("agent-switch-status")),
    thinking: page.getByRole("combobox", { name: "Thinking level" }),
  };
}

async function expectPicked(page: Page, model: string, level: string): Promise<void> {
  const { model: modelPicker, shownModel, shownThinking, thinking } = header(page);
  await expect(modelPicker).toBeVisible();
  await expect(shownModel).toHaveText(model);
  await expect(thinking).toBeVisible();
  await expect(shownThinking).toHaveText(level);
}

async function storedSwitch(
  sessionID: string,
  body: string
): Promise<{ id: string; attempt: number; author: { kind: string; id: string } }> {
  let found: { id: string; attempt: number; author: { kind: string; id: string } } | undefined;
  await expect
    .poll(async () => {
      const frame = (await getSentMessages()).find((sent) => sent.message === body);
      const read = (await listAgentMessages(sessionID)).find((row) => row.message.body === body);
      if (frame === undefined || read === undefined) return false;
      const { delivery } = JSON.parse(String(frame.payload)) as { delivery: { attempt: number } };
      found = { attempt: delivery.attempt, author: read.message.author, id: read.message.id };
      return true;
    }, PROBE)
    .toBe(true);
  if (found === undefined) throw new Error(`no sent ${body}`);
  return found;
}

async function sentSwitches(): Promise<
  {
    message: unknown;
    target: unknown;
    mode: unknown;
    actor: unknown;
  }[]
> {
  return (await getSentMessages()).map((sent) => {
    const payload = JSON.parse(String(sent.payload)) as {
      delivery: { mode: string };
      event: { actor: { kind: string; id: string } };
    };
    return {
      actor: payload.event.actor,
      message: sent.message,
      mode: payload.delivery.mode,
      target: sent.target_session,
    };
  });
}

function answer(
  sessionID: string,
  delivery: { id: string; attempt: number },
  body: string
): Promise<unknown> {
  return replyToMessageDelivery(
    delivery.id,
    { attempt: delivery.attempt, body },
    { id: sessionID, kind: "session" }
  );
}

test("the header shows the session's reported model and thinking level before any turn, and follows its next settings frame @phone", async ({
  browser,
}, testInfo) => {
  const session = liveSession(1);
  await setLiveSessions([session]);
  await publishAgentStreamFrame(session.session_id, freshReplay(session.session_id), "replay");
  const { context, page } = await viewer(browser, testInfo.project.name, "alice");
  try {
    await page.goto(livePath(session.session_id));
    await expectPicked(page, "anthropic/model-a", "auto");
    const { model, notice, thinking } = header(page);
    await model.click();
    const models = listOf(model);
    await expect(models.getByRole("group")).toHaveCount(2);
    await expect(models.getByRole("group").first()).toHaveAccessibleName("anthropic");
    await expect(models.getByRole("group").last()).toHaveAccessibleName("openai");
    await expect(models.getByRole("option")).toHaveText(MODELS);
    await expect(models.getByRole("group", { name: "anthropic" }).getByRole("option")).toHaveText(
      MODELS.slice(0, 2)
    );
    await expect(models.getByRole("group", { name: "openai" }).getByRole("option")).toHaveText(
      MODELS.slice(2)
    );
    await expect(models.getByRole("option", { selected: true })).toHaveText("anthropic/model-a");
    await page.keyboard.press("Escape");
    await expect(page.getByRole("listbox")).toHaveCount(0);
    await thinking.click();
    await expect(listOf(thinking).getByRole("option")).toHaveText(LEVELS);
    await page.keyboard.press("Escape");
    await expect(page.getByRole("listbox")).toHaveCount(0);
    await expect(page.getByTestId("agent-thread-empty")).toBeVisible();
    await expect(page.getByTestId("agent-message-assistant")).toHaveCount(0);
    await expect(notice).toHaveCount(0);
    await expectNoSidewaysScroll(page, testInfo.project.name);

    await publishAgentStreamFrame(session.session_id, reported(3, "anthropic/model-b", "high"));
    await expectPicked(page, "anthropic/model-b", "high");
    await expect(page.getByTestId("agent-message-assistant")).toHaveCount(0);
    await expectNoSidewaysScroll(page, testInfo.project.name);
  } finally {
    await context.close();
  }
});

test("an older session's header shows its last turn's model with no picker and asks for a restart, and a session not answering the live view shows no such notice", async ({
  browser,
}) => {
  const session = liveSession(2);
  await setLiveSessions([session]);
  await publishAgentStreamFrame(
    session.session_id,
    replayOf(session.session_id, [assistantTurn(1, "anthropic/old-model")]),
    "replay"
  );
  const { context, page } = await viewer(browser, "chromium", "alice");
  try {
    await page.goto(livePath(session.session_id));
    const { model, notice, shownModel, thinking } = header(page);
    await expect(notice).toBeVisible();
    await expect(notice).toHaveText(RESTART_NOTICE);
    await expect(shownModel).toBeVisible();
    await expect(shownModel).toHaveText("anthropic/old-model");
    await expect(model).toHaveCount(0);
    await expect(thinking).toHaveCount(0);
    await expect(page.getByTestId("agent-session-thinking")).toHaveCount(0);

    await setAgentStreamResponder(session.session_id, false);
    await page.reload();
    await expect(page.getByTestId("agent-thread-empty")).toHaveText(/not answering the live view/);
    await expect(notice).toHaveCount(0);
    await expect(model).toHaveCount(0);
    await expect(thinking).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("the header says why a session shows less: an Oh My Pi that does not report, no switch from Dispatch, no adjustable thinking, and a model-default level", async ({
  browser,
}) => {
  const session = liveSession(3);
  const id = session.session_id;
  await setLiveSessions([session]);
  await publishAgentStreamFrame(
    id,
    replayOf(id, [
      assistantTurn(1, "anthropic/old-model"),
      { kind: "settings", reported: false, seq: 2, v: 1 },
    ]),
    "replay"
  );
  const { context, page } = await viewer(browser, "chromium", "alice");
  try {
    const { model, notice, shownModel, shownThinking, thinking } = header(page);

    await page.goto(livePath(id));
    await expect(notice).toBeVisible();
    await expect(notice).toHaveText(UNREPORTED_NOTICE);
    await expect(shownModel).toBeVisible();
    await expect(shownModel).toHaveText("anthropic/old-model");
    await expect(model).toHaveCount(0);
    await expect(thinking).toHaveCount(0);

    await publishAgentStreamFrame(
      id,
      replayOf(id, [reported(1, "anthropic/model-a", "auto")]),
      "replay"
    );
    await page.reload();
    await expect(notice).toBeVisible();
    await expect(notice).toHaveText(TERMINAL_ONLY_NOTICE);
    await expect(shownModel).toBeVisible();
    await expect(shownModel).toHaveText("anthropic/model-a");
    await expect(shownThinking).toBeVisible();
    await expect(shownThinking).toHaveText("auto");
    await expect(model).toHaveCount(0);
    await expect(thinking).toHaveCount(0);

    await publishAgentStreamFrame(
      id,
      replayOf(id, [settingsFrame(1, "anthropic/model-a", null), commandsFrame(2)]),
      "replay"
    );
    await page.reload();
    await expect(model).toBeVisible();
    await expect(model).toHaveText("anthropic/model-a");
    await expect(shownThinking).toBeVisible();
    await expect(shownThinking).toHaveText("no adjustable thinking");
    await expect(thinking).toHaveCount(0);
    await expect(notice).toHaveCount(0);

    await publishAgentStreamFrame(
      id,
      replayOf(id, [reported(1, "anthropic/model-a", null), commandsFrame(2)]),
      "replay"
    );
    await page.reload();
    await expect(thinking).toBeVisible();
    await expect(shownThinking).toHaveText("model default");
    await thinking.click();
    await expect(listOf(thinking).getByRole("option")).toHaveText(LEVELS);
    await expect(listOf(thinking).getByRole("option", { selected: true })).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(shownModel).toHaveText("anthropic/model-a");
    await expect(notice).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("a model picked in the header is the viewer's own Send of /model, holds Send until the session answers, and goes as a steer whatever Send as says", async ({
  browser,
}) => {
  const session = liveSession(4);
  const id = session.session_id;
  await setLiveSessions([session]);
  await publishAgentStreamFrame(id, freshReplay(id), "replay");
  const { context, page } = await viewer(browser, "chromium", "alice");
  try {
    await page.goto(livePath(id));
    await expectPicked(page, "anthropic/model-a", "auto");
    const { model, status, thinking } = header(page);
    const input = page.getByTestId("agent-composer").locator("textarea");
    const send = page.getByRole("button", { name: "Send" });
    await input.fill("now review the diff");
    await expect(send).toBeEnabled();

    await pickFromList(model, "anthropic/model-b");
    await expect(status).toBeVisible();
    await expect(status).toHaveText("Switching model to anthropic/model-b…");
    await expect(send).toBeDisabled();
    await expect(input).toHaveAccessibleName(PENDING_HINT);
    await expect(model).toBeDisabled();
    await expect(thinking).toBeDisabled();
    await expect(model).toHaveText("anthropic/model-a");

    await expect.poll(async () => (await sentSwitches()).length, PROBE).toBe(1);
    expect(await sentSwitches()).toEqual([
      {
        actor: { id: "alice", kind: "user", proven: true },
        message: "/model anthropic/model-b",
        mode: "steer",
        target: id,
      },
    ]);
    const stored = await storedSwitch(id, "/model anthropic/model-b");
    expect(stored.author).toEqual(expect.objectContaining({ id: "alice", kind: "user" }));
    const own = page
      .getByTestId("agent-message-user")
      .filter({ hasText: "/model anthropic/model-b" });
    await expect(own).toBeVisible();

    await answer(id, stored, "Model set to anthropic/model-b.");
    await publishAgentStreamFrame(id, reported(3, "anthropic/model-b", "auto"));
    await expect(status).toHaveText("The session answered: Model set to anthropic/model-b.");
    await expectPicked(page, "anthropic/model-b", "auto");
    await expect(
      page
        .getByTestId("agent-dispatch-reply")
        .filter({ hasText: "Model set to anthropic/model-b." })
    ).toBeVisible();
    await expect(send).toBeEnabled();
    await expect(model).toBeEnabled();

    const mode = page.getByRole("combobox", { name: "Delivery mode" });
    await mode.selectOption("btw");
    await pickFromList(model, "anthropic/model-a");
    await expect(status).toHaveText("Switching model to anthropic/model-a…");
    await expect.poll(async () => (await sentSwitches()).length, PROBE).toBe(2);
    expect((await sentSwitches())[1]).toEqual({
      actor: { id: "alice", kind: "user", proven: true },
      message: "/model anthropic/model-a",
      mode: "steer",
      target: id,
    });
    await expect(mode).toHaveValue("btw");
  } finally {
    await context.close();
  }
});

test("a thinking level picked in the header sends /effort, and the session's answer and next frame update the header", async ({
  browser,
}) => {
  const session = liveSession(5);
  const id = session.session_id;
  await setLiveSessions([session]);
  await publishAgentStreamFrame(id, freshReplay(id), "replay");
  const { context, page } = await viewer(browser, "chromium", "alice");
  try {
    await page.goto(livePath(id));
    await expectPicked(page, "anthropic/model-a", "auto");
    const { status, thinking } = header(page);

    await pickFromList(thinking, "high");
    await expect(status).toBeVisible();
    await expect(status).toHaveText("Switching thinking level to high…");
    await expect(thinking).toHaveText("auto");
    await expect.poll(async () => (await sentSwitches()).length, PROBE).toBe(1);
    expect(await sentSwitches()).toEqual([
      {
        actor: { id: "alice", kind: "user", proven: true },
        message: "/effort high",
        mode: "steer",
        target: id,
      },
    ]);
    const stored = await storedSwitch(id, "/effort high");
    await expect(
      page.getByTestId("agent-message-user").filter({ hasText: "/effort high" })
    ).toBeVisible();

    await answer(id, stored, "Thinking set to high.");
    await publishAgentStreamFrame(id, reported(3, "anthropic/model-a", "high"));
    await expect(status).toHaveText("The session answered: Thinking set to high.");
    await expectPicked(page, "anthropic/model-a", "high");
    await expect(thinking).toBeEnabled();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the session's own reason is the claim, so the row pays a whole round trip for it -
test("a switch the session refuses shows its reason and leaves the header on the values it last reported", async ({
  browser,
}) => {
  const session = liveSession(6);
  const id = session.session_id;
  await setLiveSessions([session]);
  await publishAgentStreamFrame(id, freshReplay(id), "replay");
  const { context, page } = await viewer(browser, "chromium", "alice");
  try {
    await page.goto(livePath(id));
    await expectPicked(page, "anthropic/model-a", "auto");
    const { model, status } = header(page);

    await pickFromList(model, "openai/model-c");
    await expect(status).toHaveText("Switching model to openai/model-c…");
    const stored = await storedSwitch(id, "/model openai/model-c");
    await answer(id, stored, "Failed to set model: No API key for openai/model-c");
    await expect(status).toBeVisible();
    await expect(status).toHaveText(
      "The session answered: Failed to set model: No API key for openai/model-c"
    );
    await expectPicked(page, "anthropic/model-a", "auto");
    await expect(model).toBeEnabled();
    await expect(page.getByRole("button", { name: "Send" })).toBeVisible();
  } finally {
    await context.close();
  }
});

test("a switch from the header is stored under the person who made it and names them to everyone else", async ({
  browser,
}) => {
  const session = liveSession(7);
  const id = session.session_id;
  await setLiveSessions([session]);
  await publishAgentStreamFrame(id, freshReplay(id), "replay");
  const alice = await viewer(browser, "chromium", "alice");
  const bob = await viewer(browser, "chromium", "bob");
  try {
    await alice.page.goto(livePath(id));
    await expectPicked(alice.page, "anthropic/model-a", "auto");
    await bob.page.goto(livePath(id));
    await expectPicked(bob.page, "anthropic/model-a", "auto");

    await pickFromList(header(bob.page).model, "anthropic/model-b");
    await expect(header(bob.page).status).toHaveText("Switching model to anthropic/model-b…");
    const stored = await storedSwitch(id, "/model anthropic/model-b");
    expect(stored.author).toEqual(expect.objectContaining({ id: "bob", kind: "user" }));
    await expect.poll(async () => (await sentSwitches()).length, PROBE).toBe(1);
    expect((await sentSwitches())[0]).toEqual(
      expect.objectContaining({ actor: { id: "bob", kind: "user", proven: true }, mode: "steer" })
    );
    await expect(
      bob.page.getByTestId("agent-message-user").filter({ hasText: "/model anthropic/model-b" })
    ).toBeVisible();
    const seenByAlice = alice.page
      .getByTestId("agent-message-other")
      .filter({ hasText: "/model anthropic/model-b" });
    await expect(seenByAlice).toBeVisible();
    await expect(seenByAlice).toContainText("bob");
  } finally {
    await alice.context.close();
    await bob.context.close();
  }
});

test("a person's own token sends a switch recorded as them with the agent beside it, the shared token holds no person scope, and the accept refuses to take an agent's message as the session's turn", async ({
  browser,
}) => {
  const session = liveSession(8);
  const id = session.session_id;
  await setLiveSessions([session]);
  await publishAgentStreamFrame(id, freshReplay(id), "replay");
  const personal = await mintAgentToken("switcher", "alice");
  const agentSession = "e2e-switch-agent";
  expect(await getSentMessages()).toEqual([]);

  const messagesPath = `/api/v1/agents/${encodeURIComponent(id)}/messages`;
  const switchBody = { body: "/model anthropic/model-b", delivery: "steer" };
  const shared = await fetch(new URL(messagesPath, baseUrl), {
    body: JSON.stringify({ ...switchBody, actor: { id, kind: "session" } }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(shared.status).toBe(403);
  expect(await shared.json()).toEqual(expect.objectContaining({ code: "OAUTH_SCOPE_REQUIRED" }));
  expect(shared.headers.get("WWW-Authenticate")).toBe(
    'Bearer error="insufficient_scope", scope="person"'
  );
  expect(await getSentMessages()).toEqual([]);
  expect(await listAgentMessages(id)).toEqual([]);

  const sent = await fetch(new URL(`${messagesPath}?session=${agentSession}`, baseUrl), {
    body: JSON.stringify(switchBody),
    headers: { Authorization: `Bearer ${personal}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(sent.status, await sent.text()).toBe(201);
  const stored = await storedSwitch(id, "/model anthropic/model-b");
  const read = await listAgentMessages(id);
  expect(read).toHaveLength(1);
  expect(read[0]?.message.author).toMatchObject({
    act: { session: agentSession },
    id: "alice",
    kind: "user",
  });
  const sends = await sentSwitches();
  expect(sends).toHaveLength(1);
  expect(sends[0]).toMatchObject({ message: "/model anthropic/model-b", mode: "steer" });

  const accept = await fetch(
    new URL(`/api/v1/messages/${stored.id}/deliveries/${stored.attempt}/accept`, baseUrl),
    {
      body: JSON.stringify({ actor: { id, kind: "session" } }),
      headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
      method: "POST",
    }
  );
  expect(accept.status).toBe(409);
  expect(await accept.json()).toEqual(expect.objectContaining({ code: "ACCEPT_WRITTEN_BY_AGENT" }));

  const alice = await viewer(browser, "chromium", "alice");
  const bob = await viewer(browser, "chromium", "bob");
  try {
    await alice.page.goto(livePath(id));
    await expect(
      alice.page.getByTestId("agent-message-user").filter({ hasText: "/model anthropic/model-b" })
    ).toBeVisible();
    await bob.page.goto(livePath(id));
    const card = bob.page
      .getByTestId("agent-message-other")
      .filter({ hasText: "/model anthropic/model-b" });
    await expect(card).toBeVisible();
    await expect(card).toContainText(`alice, acting through session ${agentSession}`);
  } finally {
    await alice.context.close();
    await bob.context.close();
  }
});

// SLOW(>=2s): two switches, each a round trip of its own: the answered one waits out the page's
test("a switch the session never answers says so after 30 seconds and keeps the header, a late answer replaces that, and a send that failed says so without waiting for the deadline @phone", async ({
  browser,
}, testInfo) => {
  const session = liveSession(9);
  const id = session.session_id;
  await setLiveSessions([session]);
  await publishAgentStreamFrame(id, freshReplay(id), "replay");
  const { context, page } = await viewer(browser, testInfo.project.name, "alice");
  try {
    await page.clock.install();
    await page.goto(livePath(id));
    await expectPicked(page, "anthropic/model-a", "auto");
    const { model, status, thinking } = header(page);
    const send = page.getByRole("button", { name: "Send" });
    await page.getByTestId("agent-composer").locator("textarea").fill("carry on");

    await pickFromList(model, "anthropic/model-b");
    await expect(status).toHaveText("Switching model to anthropic/model-b…");
    const stored = await storedSwitch(id, "/model anthropic/model-b");
    await expect(
      page.getByTestId("agent-message-user").filter({ hasText: "/model anthropic/model-b" })
    ).toBeVisible();
    await page.clock.fastForward(25_000);
    await expect(status).toHaveText("Switching model to anthropic/model-b…");
    await expect(model).toBeDisabled();
    await page.clock.fastForward(5_000);
    await expect(status).toBeVisible();
    await expect(status).toHaveText(NO_ANSWER);
    await expectPicked(page, "anthropic/model-a", "auto");
    await expect(model).toBeEnabled();
    await expect(thinking).toBeEnabled();
    await expect(send).toBeEnabled();
    await expectNoSidewaysScroll(page, testInfo.project.name, status);

    await answer(id, stored, "Model set to anthropic/model-b.");
    await expect(status).toHaveText("The session answered: Model set to anthropic/model-b.");

    await setSessionSendStatus(id, 404);
    await pickFromList(model, "openai/model-c");
    await expect(status).toHaveText(/^No answer came from the session: \S/);
    await expect(status).not.toHaveText(NO_ANSWER);
    await expect(model).toBeEnabled();
    await expect(send).toBeEnabled();
    await expectPicked(page, "anthropic/model-a", "auto");
    await expectNoSidewaysScroll(page, testInfo.project.name, status);
  } finally {
    await context.close();
  }
});

test("a switch to a session that is not running is refused rather than stored for it", async ({
  browser,
}, testInfo) => {
  const session = liveSession(20);
  const id = session.session_id;
  await setLiveSessions([session]);
  await publishAgentStreamFrame(id, freshReplay(id), "replay");
  const { context, page } = await viewer(browser, testInfo.project.name, "alice");
  try {
    await page.goto(livePath(id));
    await expectPicked(page, "anthropic/model-a", "auto");
    const { model, status, thinking } = header(page);

    await setSessionStopped(id, true);
    await pickFromList(model, "anthropic/model-b");
    await expect(status).toHaveText("No answer came from the session: the session is stopped");
    await expect(model).toBeEnabled();
    await expect(thinking).toBeEnabled();
    await expectPicked(page, "anthropic/model-a", "auto");

    const sends = await getSentMessages();
    expect(sends.map((send) => [send.target_session, send.connected_only])).toEqual([[id, true]]);
    await expectNoSidewaysScroll(page, testInfo.project.name, status);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): four switch round trips (page, Dispatch, fake Envoy, reply) and five live frames.
test("a switch's answer and the session's frame land in either order, and an earlier switch's late answer never changes a newer one's status", async ({
  browser,
}) => {
  const session = liveSession(10);
  const id = session.session_id;
  await setLiveSessions([session]);
  await publishAgentStreamFrame(id, freshReplay(id), "replay");
  const { context, page } = await viewer(browser, "chromium", "alice");
  try {
    await page.clock.install();
    await page.goto(livePath(id));
    await expectPicked(page, "anthropic/model-a", "auto");
    const { model, status, thinking } = header(page);

    await pickFromList(model, "anthropic/model-b");
    await expect(status).toHaveText("Switching model to anthropic/model-b…");
    const toModelB = await storedSwitch(id, "/model anthropic/model-b");
    await answer(id, toModelB, "Model set to anthropic/model-b.");
    await expect(status).toHaveText("The session answered: Model set to anthropic/model-b.");
    await expect(model).toBeEnabled();
    await expectPicked(page, "anthropic/model-a", "auto");
    await publishAgentStreamFrame(id, reported(3, "anthropic/model-b", "auto"));
    await expectPicked(page, "anthropic/model-b", "auto");
    await expect(status).toHaveText("The session answered: Model set to anthropic/model-b.");

    await pickFromList(thinking, "high");
    await expect(status).toHaveText("Switching thinking level to high…");
    const toHigh = await storedSwitch(id, "/effort high");
    await publishAgentStreamFrame(id, reported(4, "anthropic/model-b", "high"));
    await expectPicked(page, "anthropic/model-b", "high");
    await expect(status).toHaveText("Switching thinking level to high…");
    await expect(thinking).toBeDisabled();
    await answer(id, toHigh, "Thinking set to high.");
    await expect(status).toHaveText("The session answered: Thinking set to high.");
    await expect(thinking).toBeEnabled();

    await pickFromList(model, "anthropic/model-a");
    await expect(status).toHaveText("Switching model to anthropic/model-a…");
    const toModelA = await storedSwitch(id, "/model anthropic/model-a");
    await expect(
      page.getByTestId("agent-message-user").filter({ hasText: "/model anthropic/model-a" })
    ).toBeVisible();
    await page.clock.fastForward(30_000);
    await expect(status).toHaveText(NO_ANSWER);
    await pickFromList(thinking, "low");
    await expect(status).toHaveText("Switching thinking level to low…");
    const toLow = await storedSwitch(id, "/effort low");
    await answer(id, toModelA, "Model set to anthropic/model-a.");
    await expect(
      page
        .getByTestId("agent-dispatch-reply")
        .filter({ hasText: "Model set to anthropic/model-a." })
    ).toBeVisible();
    await expect(status).toHaveText("Switching thinking level to low…");
    await expect(thinking).toBeDisabled();

    await publishAgentStreamFrame(id, reported(5, "anthropic/model-a", "low"));
    await answer(id, toLow, "Thinking set to low.");
    await expect(status).toHaveText("The session answered: Thinking set to low.");
    await expectPicked(page, "anthropic/model-a", "low");
    await expect(model).toBeEnabled();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): open two live conversations on a wide touch screen, then tap beside each wrapped picker.
test("on a wide touch screen, the wrapped lines of a narrow pane leave each picker its own 44 px", async ({
  browser,
}) => {
  const [left, right] = [liveSession(22), liveSession(23)];
  const model = "anthropic/a-model-with-a-name-as-wide-as-the-picker-allows";
  const level = "a-level-with-a-name-as-wide-as-the-picker-allows";
  await setLiveSessions([left, right]);
  for (const { session_id: id } of [left, right]) {
    const settings = settingsFrame(1, model, { level, levels: [level] }, [model]);
    await publishAgentStreamFrame(id, replayOf(id, [settings, commandsFrame(2)]), "replay");
  }
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1366 },
  });
  const page = await context.newPage();
  try {
    await page.goto(livePath(left.session_id));
    await page.getByRole("button", { name: "Hide sidebar" }).click();
    await page.goto(`${livePath(left.session_id)}?beside=${right.session_id}`);
    const view = pane(page, "left");
    const divider = paneDivider(page);
    const { x: from, y: across } = await centerOf(divider);
    await dragPointer(page, divider, { x: from - 200, y: across });
    await expect.poll(async () => (await view.boundingBox())?.width).toBe(390);
    const delivery = view.getByRole("combobox", { name: "Delivery mode" });
    const pickers = [
      view.getByRole("combobox", { name: "Model" }),
      view.getByRole("combobox", { name: "Thinking level" }),
    ];
    const middle = async (control: Locator) => {
      const box = await control.boundingBox();
      if (box === null) throw new Error("the control has no box");
      return { half: box.height / 2, x: box.x + box.width / 2, y: box.y + box.height / 2 };
    };
    for (const picker of pickers) await expect(picker).toBeVisible();
    const [send, first, second] = await Promise.all([delivery, ...pickers].map(middle));
    expect(first.y, "Model stands on a line under Delivery mode").toBeGreaterThan(send.y);
    expect(second.y, "Thinking level stands on a line under Model").toBeGreaterThan(first.y);

    for (const picker of pickers) {
      for (const beside of [-20, 20]) {
        const { x, y } = await middle(picker);
        await page.touchscreen.tap(x, y + beside);
        await expect(picker, `a tap ${beside} px from its middle`).toHaveAttribute(
          "aria-expanded",
          "true"
        );
        await page.keyboard.press("Escape");
        await expect(page.getByRole("listbox")).toHaveCount(0);
      }
    }
    expect(
      await delivery.evaluate(
        (node, point) => node.contains(document.elementFromPoint(point.x, point.y)),
        { x: send.x, y: send.y + send.half - 1 }
      ),
      "the foot of Delivery mode is its own"
    ).toBe(true);
  } finally {
    await context.close();
  }
});

test("on a phone the live view opens a long model list with 44 px rows, and the list scrolls inside itself @phone @phone-only", async ({
  browser,
}, testInfo) => {
  const session = liveSession(21);
  const id = session.session_id;
  const models = Array.from({ length: 40 }, (_, at) => `openai/model-${at + 1}`);
  await setLiveSessions([session]);
  await publishAgentStreamFrame(
    id,
    replayOf(id, [
      settingsFrame(1, "openai/model-1", { level: "auto", levels: LEVELS }, models),
      commandsFrame(2),
    ]),
    "replay"
  );
  const { context, page } = await viewer(browser, testInfo.project.name, "alice");
  try {
    await page.setViewportSize({ height: 664, width: 390 });
    await page.goto(livePath(id));
    await expectPicked(page, "openai/model-1", "auto");
    expect(
      await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches),
      "this browser reports no touch screen, so its heights say nothing about one"
    ).toBe(true);
    const { model, status, thinking } = header(page);
    for (const [name, trigger] of [
      ["Model", model],
      ["Thinking level", thinking],
    ] as const) {
      const box = await trigger.boundingBox();
      expect(box?.height, `the height of ${name}`).toBeGreaterThanOrEqual(44);
    }

    await model.tap();
    const list = listOf(model);
    const rows = list.getByRole("option");
    await expect(rows).toHaveText(models);
    const read = () =>
      list.evaluate((node) => {
        const { bottom, left, right, top } = node.getBoundingClientRect();
        const heights = [...node.querySelectorAll('[role="option"]')].map(
          (row) => row.getBoundingClientRect().height
        );
        return {
          inWindow: left >= 0 && right <= innerWidth && top >= 0 && bottom <= innerHeight,
          pageScroll: scrollY,
          pageWidth: document.documentElement.scrollWidth,
          scrolls: node.scrollHeight > node.clientHeight,
          shortest: Math.min(...heights),
        };
      });
    const opened = await read();
    expect(opened.shortest, "the height of the shortest row").toBeGreaterThanOrEqual(44);
    expect(opened).toMatchObject({ inWindow: true, pageWidth: 390, scrolls: true });

    const last = rows.last();
    await expect(last).not.toBeInViewport();
    await last.scrollIntoViewIfNeeded();
    await expect(last).toBeInViewport({ ratio: 1 });
    expect(await read(), "the page moved as the list scrolled").toEqual(opened);
    await last.tap();
    await expect(status).toHaveText("Switching model to openai/model-40…");
    await expect(list).toHaveCount(0);
    await expect
      .poll(async () => (await sentSwitches()).map((sent) => sent.message), PROBE)
      .toEqual(["/model openai/model-40"]);
  } finally {
    await context.close();
  }
});
