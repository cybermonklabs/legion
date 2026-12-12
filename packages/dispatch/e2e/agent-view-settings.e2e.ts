/** @stack real live session settings frames, switch round trips through fake Envoy, `page.reload()`
 *  after writes */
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
import { settledState } from "./settled";
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * The live view's header shows the model and thinking level an Oh My Pi session runs now, as its
 * `settings` frame reports them, and switches either from a picker (INFRA-195). The harness runs
 * Dispatch with NATS disabled, so the frames come from the test hook rather than from a session,
 * and the session's answer to a switch is a reply posted through Dispatch, as pi-envoy posts the
 * host's printed answer. A switch is the person's own Send of `/model <id>` or `/effort <level>`,
 * so what it sends is read back from the fake Envoy and from Dispatch's stored thread.
 *
 * The frames are spelt here as the wire carries them, never imported from the SPA or the
 * contracts, so the file runs unchanged against the commit before the change and each row fails
 * there on its own assertion.
 */

/** The phone layout runs on Chromium (the `iphone` project) and on WebKit (`webkit-iphone`). */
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
const PENDING_PLACEHOLDER = "Waiting for the session to answer the switch…";

/** A switch Dispatch has stored is there in milliseconds; Playwright's default
 *  100/250/500/1000 ladder would first see it a quarter-second late, and these rows probe for
 *  one eight times over. */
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

/** A reported `settings` frame: `thinking` is the level and the levels `/effort` offers, or null
 *  for a model with no adjustable thinking. */
function settingsFrame(
  seq: number,
  model: string,
  thinking: { level: string | null; levels: string[] } | null,
  models: string[] = MODELS
): Record<string, unknown> {
  return { kind: "settings", model, models, reported: true, seq, thinking, v: 1 };
}

/** The settings of a session at `model` on thinking `level`, offering every level. */
function reported(seq: number, model: string, level: string | null): Record<string, unknown> {
  return settingsFrame(seq, model, { level, levels: LEVELS });
}

/** The `commands` frame of a session that runs typed input, listing the built-ins a pick runs. */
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

/** One settled assistant turn on `model`. */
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

/** What a session at `model-a` on `auto` that runs `/model` and `/effort` replays before any
 *  turn: its settings and its commands, and nothing else. */
function freshReplay(sessionID: string): Record<string, unknown> {
  return replayOf(sessionID, [reported(1, "anthropic/model-a", "auto"), commandsFrame(2)]);
}

/** A browser context signed in as `login`, and a page at `project`'s width: a 390 px phone, or a
 *  1280 × 800 desktop. */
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

/** The two pieces of the row under the message box, each by the selectors of the two forms it is
 *  drawn in: a picker, or a pill where the session does not switch it from Dispatch. */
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

/** On a phone, the session's settings never push the page sideways: the document is no wider
 *  than the 390 px screen, and every piece of them is whole on that screen once the reader has
 *  it in view. The row under the message box wraps its facts as groups (INFRA-5200), so every
 *  picker sits inside the screen; what must never happen is the page scrolling, or a piece that
 *  cannot be brought onto the screen at all.
 *
 *  The model and the thinking level are each measured in the form the header settled on. The
 *  switch's status line under the row comes and goes with the session's answers and has no
 *  other form to settle on, so it is measured only where the row passes it as `status`, having
 *  just read it on the page. */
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
  // Bringing each piece into view never scrolled the page sideways.
  expect(await pageWidths()).toEqual(widths);
}

/** The header's pickers and the shown values, as a reader finds them. */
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

/** Both trigger faces show the session's report, not an unreported choice in a popup. */
async function expectPicked(page: Page, model: string, level: string): Promise<void> {
  const { model: modelPicker, shownModel, shownThinking, thinking } = header(page);
  await expect(modelPicker).toBeVisible();
  await expect(modelPicker).toHaveText(model);
  await expect(shownModel).toHaveText(model);
  await expect(thinking).toBeVisible();
  await expect(thinking).toHaveText(level);
  await expect(shownThinking).toHaveText(level);
}

/** A pointer picks an option from this trigger's own foundation popup. */
async function pickOption(page: Page, trigger: Locator, value: string): Promise<void> {
  await trigger.click();
  const popup = page.getByRole("listbox", { name: (await trigger.getAttribute("aria-label")) ?? "" });
  await expect(trigger).toHaveAttribute("aria-controls", (await popup.getAttribute("id")) ?? "");
  await popup.getByRole("option", { exact: true, name: value }).click();
}

/** The switch whose body is `body` once Dispatch has stored it and sent it: its stored id, its
 *  author, and the delivery attempt the fake Envoy's frame carries. Dispatch stores the message,
 *  then records the attempt, and sends the frame only once that attempt is committed, so a reply
 *  naming the frame's attempt finds it, as a real session's reply to the frame it received does;
 *  a reply sent as soon as the message is listed can arrive before its attempt exists. */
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

/** What the fake Envoy was asked to send, with each delivery frame decoded. */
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

/** The session answers the delivery it was sent, the way pi-envoy posts the host's printed
 *  answer. */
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

// A1: a session on this change's pi-envoy reports its settings in its replay, before any turn has
// run, and every later report replaces them, with no turn run.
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
    // Every model the session lists, grouped by provider, and every level its `/effort` offers.
    await model.click();
    const models = page.getByRole("listbox", { name: "Model" });
    await expect(models.getByRole("group")).toHaveCount(2);
    await expect(models.getByRole("group").first()).toHaveAccessibleName("anthropic");
    await expect(models.getByRole("group").last()).toHaveAccessibleName("openai");
    await expect(models.getByRole("option")).toHaveText(MODELS);
    await page.keyboard.press("Escape");
    await expect(model).toBeFocused();
    await thinking.click();
    await expect(page.getByRole("listbox", { name: "Thinking level" }).getByRole("option")).toHaveText(
      LEVELS
    );
    await page.keyboard.press("Escape");
    await expect(thinking).toBeFocused();
    // No turn ran: the values came from the session's report, not from a turn's label.
    await expect(page.getByTestId("agent-thread-empty")).toBeVisible();
    await expect(page.getByTestId("agent-message-assistant")).toHaveCount(0);
    await expect(notice).toHaveCount(0);
    await expectNoSidewaysScroll(page, testInfo.project.name);

    // The model and thinking level change at the session's terminal: the next frame carries both.
    await publishAgentStreamFrame(session.session_id, reported(3, "anthropic/model-b", "high"));
    await expectPicked(page, "anthropic/model-b", "high");
    await expect(page.getByTestId("agent-message-assistant")).toHaveCount(0);
    await expectNoSidewaysScroll(page, testInfo.project.name);
  } finally {
    await context.close();
  }
});

// A1: a session on an older pi-envoy replays turns and no settings frame. Its header is the last
// turn's model, as before, and it says what a restart would bring; a session not answering the
// live view at all says nothing of the kind, since the empty transcript already says why.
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

// A1, decision 7's other rows: what the header shows when the session reports less than a model
// and a level it can switch from Dispatch, and why.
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

    // A current pi-envoy on an Oh My Pi that cannot tell it: the last turn's model, no picker.
    await page.goto(livePath(id));
    await expect(notice).toBeVisible();
    await expect(notice).toHaveText(UNREPORTED_NOTICE);
    await expect(shownModel).toBeVisible();
    await expect(shownModel).toHaveText("anthropic/old-model");
    await expect(model).toHaveCount(0);
    await expect(thinking).toHaveCount(0);

    // Reported settings from a session whose host cannot run typed input (no `commands` frame):
    // both values, as text, and no picker.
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

    // A model with no adjustable thinking: the model picker, and words in place of a level.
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

    // No level configured: the thinking picker shows the model's default, which is no pick.
    await publishAgentStreamFrame(
      id,
      replayOf(id, [reported(1, "anthropic/model-a", null), commandsFrame(2)]),
      "replay"
    );
    await page.reload();
    await expect(thinking).toBeVisible();
    await expect(thinking).toHaveText("model default");
    await expect(shownThinking).toHaveText("model default");
    await thinking.click();
    await expect(
      page
        .getByRole("listbox", { name: "Thinking level" })
        .getByRole("option", { exact: true, name: "model default" })
    ).toBeDisabled();
    await page.keyboard.press("Escape");
    await expect(thinking).toBeFocused();
    await expect(model).toHaveText("anthropic/model-a");
    await expect(notice).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// A2: a pick is the person's own Send of `/model <id>`, which Dispatch stores under their name and
// the thread shows as theirs; Send waits for the session's answer, and the header moves only when
// the session reports the switch. A pick is a steer whatever the composer's mode, since a BTW is a
// side question the session answers rather than input it runs.
// @pr: A write the server settles: the header's model pick goes out as the viewer's own Send and holds until the session answers.
test("a model picked in the header is the viewer's own Send of /model, holds Send until the session answers, and goes as a steer whatever Send as says @pr", async ({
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

    await pickOption(page, model, "anthropic/model-b");
    await expect(status).toBeVisible();
    await expect(status).toHaveText("Switching model to anthropic/model-b…");
    await expect(send).toBeDisabled();
    await expect(input).toHaveAttribute("placeholder", PENDING_PLACEHOLDER);
    await expect(model).toBeDisabled();
    await expect(thinking).toBeDisabled();
    // Nothing the session has not reported: the picker stays on the model it runs.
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

    // The composer set to BTW: the pick still goes as a steer, and the composer keeps its mode.
    const mode = page.getByRole("combobox", { name: "Delivery mode" });
    await mode.click();
    await page
      .getByRole("listbox", { name: "Delivery mode" })
      .getByRole("option", { exact: true, name: "BTW" })
      .click();
    await pickOption(page, model, "anthropic/model-a");
    await expect(status).toHaveText("Switching model to anthropic/model-a…");
    await expect.poll(async () => (await sentSwitches()).length, PROBE).toBe(2);
    expect((await sentSwitches())[1]).toEqual({
      actor: { id: "alice", kind: "user", proven: true },
      message: "/model anthropic/model-a",
      mode: "steer",
      target: id,
    });
    await expect(mode).toHaveText("BTW");
  } finally {
    await context.close();
  }
});

// A2: a thinking level picked from the levels the session's `/effort` offers.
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

    await pickOption(page, thinking, "high");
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

// A2: a switch the session refuses (here, a model whose key it cannot read) changes nothing, and
// the page shows the session's own reason, quoted.
// SLOW(>=2s): the session's own reason is the claim, so the row pays a whole round trip for it -
// the pick's send through the fake listener, Dispatch's store, the session's reply - over the
// live view's first load. The header reads that reply on the page's next fetch of the thread,
// which the app holds to one a second (MIN_REFETCH_INTERVAL_MS, web/src/api/query-refresh.ts).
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

    await pickOption(page, model, "openai/model-c");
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

// A2 and R2: a switch is stored under the person who made it. Bob switches from his own browser;
// Alice, reading the same session, sees his name on the switch in the thread.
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

    await pickOption(bob.page, header(bob.page).model, "anthropic/model-b");
    await expect(header(bob.page).status).toHaveText("Switching model to anthropic/model-b…");
    const stored = await storedSwitch(id, "/model anthropic/model-b");
    expect(stored.author).toEqual(expect.objectContaining({ id: "bob", kind: "user" }));
    await expect.poll(async () => (await sentSwitches()).length, PROBE).toBe(1);
    expect((await sentSwitches())[0]).toEqual(
      expect.objectContaining({ actor: { id: "bob", kind: "user", proven: true }, mode: "steer" })
    );
    // Bob's own switch reads as his; to Alice it names him.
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

// A3, rewritten for INFRA-1017, which opened this route to a person's own credential. Three
// things hold now. A credential that holds no `person` scope - the deployment's shared agent
// token - is refused the route, 403 OAUTH_SCOPE_REQUIRED under the challenge RFC 6750 gives that
// refusal, and nothing is sent. A person's own token sends for them, and what it sends is
// recorded as the person with the agent beside them, which is how every reader names it. And the
// mechanism that still keeps an agent from switching a session's model is the accept: a message
// carrying an act is never taken as the session's own user turn (409 ACCEPT_WRITTEN_BY_AGENT),
// so the text an agent wrote reaches the session as a card it reads rather than as typed input
// it runs. No test exercised that refusal in a browser before this one.
test("a person's own token sends a switch recorded as them with the agent beside it, the shared token holds no person scope, and the accept refuses to take an agent's message as the session's turn", async ({
  browser,
}) => {
  const session = liveSession(8);
  const id = session.session_id;
  await setLiveSessions([session]);
  await publishAgentStreamFrame(id, freshReplay(id), "replay");
  const personal = await mintAgentToken("switcher", "alice");
  /** The agent the person's token acts through, which `session=` names on the send. */
  const agentSession = "e2e-switch-agent";
  expect(await getSentMessages()).toEqual([]);

  const messagesPath = `/api/v1/agents/${encodeURIComponent(id)}/messages`;
  const switchBody = { body: "/model anthropic/model-b", delivery: "steer" };
  // The shared token holds no scope, so the gate refuses it before the body is read: the actor
  // it names changes nothing.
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

  // The session may not take it as its own turn: the act is what refuses it, and the person
  // typed nothing.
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
    // The switch is alice's own, so her page draws it on her side of the thread; to everyone
    // else it is a card, and the card names her and the agent that sent it for her.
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

// A4: a session that stopped running never answers. Thirty seconds after Dispatch took the
// switch the page says no answer came, keeps the values the session last reported, and gives the
// pickers back; an answer that still comes replaces the line. A switch whose send already failed
// (no live session took it) says so as soon as Dispatch answers with the failed attempt, without
// waiting for that deadline.
// SLOW(>=2s): two switches, each a round trip of its own: the answered one waits out the page's
// once-a-second read of the thread (MIN_REFETCH_INTERVAL_MS, web/src/api/query-refresh.ts), and
// the failed one waits out the listener take-over window Dispatch answers after, as the comment
// on it below says. The deadline itself costs nothing - it is spent on the page's own clock.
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

    await pickOption(page, model, "anthropic/model-b");
    await expect(status).toHaveText("Switching model to anthropic/model-b…");
    const stored = await storedSwitch(id, "/model anthropic/model-b");
    // The page refetches its thread once Dispatch has answered the send, which is when the
    // deadline starts.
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

    // The send itself fails: Dispatch answers with a failed attempt, and the page says so with no
    // wait for the deadline. Dispatch answers only once the listener take-over window has passed:
    // half a second under the harness's DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW
    // (e2e/run-server.sh), of the twelve seconds a deployment runs, in real time the page's
    // installed clock does not hold back.
    await setSessionSendStatus(id, 404);
    await pickOption(page, model, "openai/model-c");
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

// INFRA-626. Every other message to a session Envoy knows and that is not running is stored for
// it and handed over when it runs again. A switch is the one send that must not be: `/model` and
// `/effort` apply to the session that reads them, so one stored would change a model at an
// unknown later time. The switch asks for a session that is running now (`connected_only`), the
// listener refuses a stopped one, and the header says so at once rather than queueing silently.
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
    await pickOption(page, model, "anthropic/model-b");
    await expect(status).toHaveText("No answer came from the session: the session is stopped");
    // The pickers come straight back and the header still reads what the session last
    // reported: nothing was changed, and nothing will be.
    await expect(model).toBeEnabled();
    await expect(thinking).toBeEnabled();
    await expectPicked(page, "anthropic/model-a", "auto");

    // The refusal is the listener's, and it is the switch's own request that asked for it: every
    // other send leaves `connected_only` out and is queued for a stopped session.
    const sends = await getSentMessages();
    expect(sends.map((send) => [send.target_session, send.connected_only])).toEqual([[id, true]]);
    await expectNoSidewaysScroll(page, testInfo.project.name, status);
  } finally {
    await context.close();
  }
});

// Decision 8: the header's values come from the session's reports alone and the line from the
// latest switch's answer alone, so neither depends on which arrives first, and an earlier switch's
// late answer never speaks for a newer switch.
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

    // The answer before the frame: the line answers, and the header waits for the report.
    await pickOption(page, model, "anthropic/model-b");
    await expect(status).toHaveText("Switching model to anthropic/model-b…");
    const toModelB = await storedSwitch(id, "/model anthropic/model-b");
    await answer(id, toModelB, "Model set to anthropic/model-b.");
    await expect(status).toHaveText("The session answered: Model set to anthropic/model-b.");
    await expect(model).toBeEnabled();
    await expectPicked(page, "anthropic/model-a", "auto");
    await publishAgentStreamFrame(id, reported(3, "anthropic/model-b", "auto"));
    await expectPicked(page, "anthropic/model-b", "auto");
    await expect(status).toHaveText("The session answered: Model set to anthropic/model-b.");

    // The frame before the answer: the header moves, and the switch still waits for its answer.
    await pickOption(page, thinking, "high");
    await expect(status).toHaveText("Switching thinking level to high…");
    const toHigh = await storedSwitch(id, "/effort high");
    await publishAgentStreamFrame(id, reported(4, "anthropic/model-b", "high"));
    await expectPicked(page, "anthropic/model-b", "high");
    await expect(status).toHaveText("Switching thinking level to high…");
    await expect(thinking).toBeDisabled();
    await answer(id, toHigh, "Thinking set to high.");
    await expect(status).toHaveText("The session answered: Thinking set to high.");
    await expect(thinking).toBeEnabled();

    // An earlier switch goes unanswered past its deadline, a newer one starts, and only then does
    // the earlier one's answer come: it shows in the thread and leaves the newer line alone.
    await pickOption(page, model, "anthropic/model-a");
    await expect(status).toHaveText("Switching model to anthropic/model-a…");
    const toModelA = await storedSwitch(id, "/model anthropic/model-a");
    await expect(
      page.getByTestId("agent-message-user").filter({ hasText: "/model anthropic/model-a" })
    ).toBeVisible();
    await page.clock.fastForward(30_000);
    await expect(status).toHaveText(NO_ANSWER);
    await pickOption(page, thinking, "low");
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
