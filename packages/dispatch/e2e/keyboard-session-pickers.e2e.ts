/** @stack real the switch is sent to the live session and its answer read */
import { type FakeSession, getSentMessages, setLiveSessions } from "./agents";
import { listAgentMessages, publishAgentStreamFrame, replyToMessageDelivery } from "./api";
import { type Browser, type BrowserContext, expect, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * The live view's header pickers switch an Oh My Pi session's model and thinking level (INFRA-195).
 * Base UI's first ArrowDown opens at the reported option; subsequent arrows move the highlight
 * without sending, and Enter picks it. Closed typeahead opens at the library's own match.
 * Leaving without picking restores the report. While a switch is pending the pickers are held
 * (`aria-disabled`, not `disabled`): choosing still works, but Enter sends nothing until release.
 * An unrelated report leaves that held choice available to Enter.
 *
 * Every row carries the browser projects' `@webkit @firefox` tags. The frames are spelt as the
 * wire carries them, and the exact switches are read back from the fake Envoy.
 */

const MODELS = ["anthropic/model-a", "anthropic/model-b", "openai/model-c"];
const LEVELS = ["auto", "low", "medium", "high"];

/** The numbers follow `agent-view-settings.e2e.ts`'s rows, which use 1 to 10. */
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

/** The settings of a session at `model` on thinking `level`, offering every model and level. */
function reported(seq: number, model: string, level: string): Record<string, unknown> {
  return {
    kind: "settings",
    model,
    models: MODELS,
    reported: true,
    seq,
    thinking: { level, levels: LEVELS },
    v: 1,
  };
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

/** What a session at `model-a` on `auto` that runs `/model` and `/effort` replays before any
 *  turn: its settings and its commands, and nothing else. */
function freshReplay(sessionID: string): Record<string, unknown> {
  return {
    frames: [reported(1, "anthropic/model-a", "auto"), commandsFrame(2)],
    session_id: sessionID,
    v: 1,
  };
}

/** Every fact this file polls for lands in milliseconds: Playwright's default 100/250/500/1000
 *  ladder would first see it a quarter-second late. */
const PROBE = { intervals: [50, 50, 100, 200, 500] };

/** A browser context signed in as `login`, and a page at a 1280 × 800 desktop. */
async function viewer(
  browser: Browser,
  login: string
): Promise<{ context: BrowserContext; page: Page }> {
  const context = await asUser(browser, login);
  const page = await context.newPage();
  await page.setViewportSize({ height: 800, width: 1280 });
  return { context, page };
}

function livePath(sessionID: string): string {
  return `/agents/${sessionID}/live`;
}

/** The header's pickers and the shown values, as a reader finds them. */
function header(page: Page) {
  return {
    model: page.getByRole("combobox", { name: "Model" }),
    shownModel: page.getByTestId("agent-session-model"),
    shownThinking: page.getByTestId("agent-session-thinking"),
    status: page.getByRole("status").and(page.getByTestId("agent-switch-status")),
    thinking: page.getByRole("combobox", { name: "Thinking level" }),
  };
}

/** Both trigger faces keep the report while a popup's focused option shows the choice. */
async function expectPicked(page: Page, model: string, level: string): Promise<void> {
  const { model: modelPicker, shownModel, shownThinking, thinking } = header(page);
  await expect(modelPicker).toBeVisible();
  await expect(modelPicker).toHaveText(model);
  await expect(shownModel).toHaveText(model);
  await expect(thinking).toBeVisible();
  await expect(thinking).toHaveText(level);
  await expect(shownThinking).toHaveText(level);
}

/** The highlighted option belongs to the named picker's popup, never another open list. */
function highlighted(page: Page, name: "Model" | "Thinking level") {
  return page.getByRole("listbox", { name }).locator('[role="option"][data-highlighted]');
}

/** The stored id of the switch whose body is `body`, once Dispatch has stored it and opened its
 *  first delivery, with its author. A session only ever answers a delivery it received, and
 *  Dispatch opens the delivery after the message commits, so a listed message can have none yet. */
async function storedSwitch(
  sessionID: string,
  body: string
): Promise<{ id: string; author: { kind: string; id: string } }> {
  let found: { id: string; author: { kind: string; id: string } } | undefined;
  await expect
    .poll(async () => {
      const read = (await listAgentMessages(sessionID)).find((row) => row.message.body === body);
      found =
        read === undefined || (read.message.deliveries ?? []).length === 0
          ? undefined
          : read.message;
      return found !== undefined;
    }, PROBE)
    .toBe(true);
  if (found === undefined) throw new Error(`no stored ${body}`);
  return { author: found.author, id: found.id };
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

/** The session answers a switch the way pi-envoy posts the host's printed answer. */
function answer(sessionID: string, messageID: string, body: string): Promise<unknown> {
  return replyToMessageDelivery(
    messageID,
    { attempt: 1, body },
    { id: sessionID, kind: "session" }
  );
}

// A2: opening and moving the library's highlight sends nothing; Enter commits, so a keyboard
// reader can pass the next model to reach the one after it without sending intermediate switches.
// SLOW(>=2s): two switches through the fake Envoy and back, each read from the server, in every
// engine the rule has to hold in.
// @webkit @firefox: the library's opening, highlight and commit must work in each engine.
// @pr: A write a person makes: the header picker must step without switching the session, and Enter must switch it once.
test("the arrows move a header picker's choice without switching the session, and Enter switches it once @webkit @firefox @pr", async ({
  browser,
}) => {
  const session = liveSession(11);
  const id = session.session_id;
  await setLiveSessions([session]);
  await publishAgentStreamFrame(id, freshReplay(id), "replay");
  const { context, page } = await viewer(browser, "alice");
  try {
    await page.goto(livePath(id));
    await expectPicked(page, "anthropic/model-a", "auto");
    const { model, status, thinking } = header(page);

    await model.focus();
    // Opening is separate from the original two choice steps.
    await page.keyboard.press("ArrowDown");
    await expect(highlighted(page, "Model")).toHaveText("anthropic/model-a");
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("ArrowDown");
    // Two steps past model-a reach openai/model-c; neither is a switch.
    await expect(model).toBeEnabled();
    await expect(highlighted(page, "Model")).toHaveText("openai/model-c");
    await expect(highlighted(page, "Model")).toBeFocused();
    await expect(model).toHaveText("anthropic/model-a");
    await expect(status).toHaveCount(0);
    expect(await sentSwitches()).toEqual([]);
    await page.keyboard.press("Enter");
    await expect(status).toHaveText("Switching model to openai/model-c…");
    await expect
      .poll(async () => (await sentSwitches()).map((sent) => sent.message), PROBE)
      .toEqual(["/model openai/model-c"]);

    const stored = await storedSwitch(id, "/model openai/model-c");
    await answer(id, stored.id, "Model set to openai/model-c.");
    await publishAgentStreamFrame(id, reported(3, "openai/model-c", "auto"));
    await expectPicked(page, "openai/model-c", "auto");

    await thinking.focus();
    await page.keyboard.press("ArrowDown");
    await expect(highlighted(page, "Thinking level")).toHaveText("auto");
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("ArrowDown");
    await expect(thinking).toBeEnabled();
    await expect(highlighted(page, "Thinking level")).toHaveText("medium");
    await expect(highlighted(page, "Thinking level")).toBeFocused();
    await expect(thinking).toHaveText("auto");
    expect((await sentSwitches()).map((sent) => sent.message)).toEqual(["/model openai/model-c"]);
    await page.keyboard.press("Enter");
    await expect(status).toHaveText("Switching thinking level to medium…");
    await expect
      .poll(async () => (await sentSwitches()).map((sent) => sent.message), PROBE)
      .toEqual(["/model openai/model-c", "/effort medium"]);
  } finally {
    await context.close();
  }
});

// Decision 6a: leaving a picker without Enter drops its step, whichever way focus leaves it, and
// the picker shows the reported value again. The next switch, made with Enter, is then the only
// one the session was sent, so the dropped step never went out.
for (const [row, way, leave] of [
  [12, "Tab", (page: Page) => page.keyboard.press("Tab")],
  [
    13,
    "a click elsewhere on the page",
    (page: Page) => page.getByTestId("agent-thread-empty").click(),
  ],
] as const) {
  // @webkit @firefox: leaving the open popup must preserve this engine's focus destination.
  test(`a header picker's step left by ${way} sends nothing and puts the picker back on the reported model @webkit @firefox`, async ({
    browser,
  }) => {
    const session = liveSession(row);
    const id = session.session_id;
    await setLiveSessions([session]);
    await publishAgentStreamFrame(id, freshReplay(id), "replay");
    const { context, page } = await viewer(browser, "alice");
    try {
      await page.goto(livePath(id));
      await expectPicked(page, "anthropic/model-a", "auto");
      const { model, shownModel, status } = header(page);

      await model.focus();
      await page.keyboard.press("ArrowDown");
      await expect(highlighted(page, "Model")).toHaveText("anthropic/model-a");
      await page.keyboard.press("ArrowDown");
      await expect(highlighted(page, "Model")).toHaveText("anthropic/model-b");
      await expect(highlighted(page, "Model")).toBeFocused();
      await expect(model).toHaveText("anthropic/model-a");
      await leave(page);
      await expect(model).not.toBeFocused();
      await expect(model).toHaveText("anthropic/model-a");
      await expect(shownModel).toHaveText("anthropic/model-a");
      await expect(status).toHaveCount(0);
      expect(await sentSwitches()).toEqual([]);

      await model.focus();
      await page.keyboard.press("ArrowDown");
      await expect(highlighted(page, "Model")).toHaveText("anthropic/model-a");
      await page.keyboard.press("ArrowDown");
      await page.keyboard.press("ArrowDown");
      await page.keyboard.press("Enter");
      await expect(status).toHaveText("Switching model to openai/model-c…");
      await expect.poll(sentSwitches, PROBE).toEqual([
        {
          actor: { id: "alice", kind: "user", proven: true },
          message: "/model openai/model-c",
          mode: "steer",
          target: id,
        },
      ]);
    } finally {
      await context.close();
    }
  });
}

// Decision 6a: type-ahead is a step as the arrows are. A letter moves the choice to the next
// option it starts, here `o` to openai/model-c past both anthropic models, and sends nothing;
// Enter switches to it.
// @webkit @firefox: the library's closed-typeahead match must be visible before Enter.
test("type-ahead on a header picker moves its choice without switching the session, and Enter switches it once @webkit @firefox", async ({
  browser,
}) => {
  const session = liveSession(14);
  const id = session.session_id;
  await setLiveSessions([session]);
  await publishAgentStreamFrame(id, freshReplay(id), "replay");
  const { context, page } = await viewer(browser, "alice");
  try {
    await page.goto(livePath(id));
    await expectPicked(page, "anthropic/model-a", "auto");
    const { model, status } = header(page);

    await model.focus();
    await page.keyboard.press("o");
    await expect(highlighted(page, "Model")).toHaveText("openai/model-c");
    await expect(highlighted(page, "Model")).toBeFocused();
    await expect(model).toHaveText("anthropic/model-a");
    await expect(status).toHaveCount(0);
    expect(await sentSwitches()).toEqual([]);

    await page.keyboard.press("Enter");
    await expect(status).toHaveText("Switching model to openai/model-c…");
    await expect.poll(sentSwitches, PROBE).toEqual([
      {
        actor: { id: "alice", kind: "user", proven: true },
        message: "/model openai/model-c",
        mode: "steer",
        target: id,
      },
    ]);
  } finally {
    await context.close();
  }
});

// Decision 8: while a switch is pending the pickers are held with `aria-disabled`, not `disabled`,
// so a held picker keeps focus and its keys still step its choice, but Enter sends nothing. The
// step survives the switch's end, since the session reported no new thinking level meanwhile, so
// Enter afterwards switches to it.
// SLOW(>=2s): a replay seed and two switch round trips through the fake listener, in Firefox and
// WebKit, each of which lays out the live view's header afresh.
// @webkit @firefox: the library's highlighted choice must survive a refused held commit.
test("a held header picker keeps focus and steps its choice but Enter sends nothing until the switch ends, and Enter then switches to that step @webkit @firefox", async ({
  browser,
}) => {
  const session = liveSession(15);
  const id = session.session_id;
  await setLiveSessions([session]);
  await publishAgentStreamFrame(id, freshReplay(id), "replay");
  const { context, page } = await viewer(browser, "alice");
  try {
    await page.goto(livePath(id));
    await expectPicked(page, "anthropic/model-a", "auto");
    const { model, shownModel, status, thinking } = header(page);

    await model.click();
    await page
      .getByRole("listbox", { name: "Model" })
      .getByRole("option", { exact: true, name: "anthropic/model-b" })
      .click();
    await expect(status).toHaveText("Switching model to anthropic/model-b…");
    await expect.poll(async () => (await sentSwitches()).length, PROBE).toBe(1);
    const stored = await storedSwitch(id, "/model anthropic/model-b");

    await thinking.focus();
    await expect(thinking).toHaveAttribute("aria-disabled", "true");
    await page.keyboard.press("ArrowDown");
    await expect(highlighted(page, "Thinking level")).toHaveText("auto");
    await page.keyboard.press("ArrowDown");
    await expect(highlighted(page, "Thinking level")).toHaveText("low");
    await expect(thinking).toHaveText("auto");
    await page.keyboard.press("Enter");
    await expect(highlighted(page, "Thinking level")).toBeFocused();
    await expect(thinking).toHaveAttribute("aria-disabled", "true");
    await expect(highlighted(page, "Thinking level")).toHaveText("low");
    await expect(status).toHaveText("Switching model to anthropic/model-b…");
    expect((await sentSwitches()).map((sent) => sent.message)).toEqual([
      "/model anthropic/model-b",
    ]);

    await answer(id, stored.id, "Model set to anthropic/model-b.");
    await publishAgentStreamFrame(id, reported(3, "anthropic/model-b", "auto"));
    await expect(status).toHaveText("The session answered: Model set to anthropic/model-b.");
    await expect(model).toHaveText("anthropic/model-b");
    await expect(shownModel).toHaveText("anthropic/model-b");
    await expect(thinking).not.toHaveAttribute("aria-disabled", "true");
    await expect(highlighted(page, "Thinking level")).toBeFocused();
    await expect(highlighted(page, "Thinking level")).toHaveText("low");
    await expect(thinking).toHaveText("auto");

    await page.keyboard.press("Enter");
    await expect(status).toHaveText("Switching thinking level to low…");
    await expect.poll(sentSwitches, PROBE).toEqual([
      {
        actor: { id: "alice", kind: "user", proven: true },
        message: "/model anthropic/model-b",
        mode: "steer",
        target: id,
      },
      {
        actor: { id: "alice", kind: "user", proven: true },
        message: "/effort low",
        mode: "steer",
        target: id,
      },
    ]);
  } finally {
    await context.close();
  }
});
