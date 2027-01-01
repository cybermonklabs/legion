/** @stack real the switch is sent to the live session and its answer read */
import { type FakeSession, getSentMessages, setLiveSessions } from "./agents";
import { listAgentMessages, publishAgentStreamFrame, replyToMessageDelivery } from "./api";
import { listOf, pickFromList } from "./filters";
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const MODELS = ["anthropic/model-a", "anthropic/model-b", "openai/model-c"];
const LEVELS = ["auto", "low", "medium", "high"];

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

function freshReplay(sessionID: string): Record<string, unknown> {
  return {
    frames: [reported(1, "anthropic/model-a", "auto"), commandsFrame(2)],
    session_id: sessionID,
    v: 1,
  };
}

const PROBE = { intervals: [50, 50, 100, 200, 500] };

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

function header(page: Page) {
  return {
    model: page.getByRole("combobox", { name: "Model" }),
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

async function expectStep(trigger: Locator, row: string): Promise<void> {
  await expect(listOf(trigger).getByRole("option", { exact: true, name: row })).toBeFocused();
}

async function openWithArrow(page: Page, trigger: Locator, from: string): Promise<void> {
  await trigger.focus();
  await page.keyboard.press("ArrowDown");
  await expectStep(trigger, from);
}

async function step(page: Page, trigger: Locator, to: string): Promise<void> {
  await page.keyboard.press("ArrowDown");
  await expectStep(trigger, to);
}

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

function answer(sessionID: string, messageID: string, body: string): Promise<unknown> {
  return replyToMessageDelivery(
    messageID,
    { attempt: 1, body },
    { id: sessionID, kind: "session" }
  );
}

// SLOW(>=2s): two switches through the fake Envoy and back, each read from the server, in every
test("the arrows move a header picker's choice without switching the session, and Enter switches it once @webkit @firefox", async ({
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

    await openWithArrow(page, model, "anthropic/model-a");
    await step(page, model, "anthropic/model-b");
    await step(page, model, "openai/model-c");
    await expect(model).toBeEnabled();
    await expect(status).toHaveCount(0);
    expect(await sentSwitches()).toEqual([]);
    await page.keyboard.press("Enter");
    await expect(model).toBeFocused();
    await expect(status).toHaveText("Switching model to openai/model-c…");
    await expect
      .poll(async () => (await sentSwitches()).map((sent) => sent.message), PROBE)
      .toEqual(["/model openai/model-c"]);

    const stored = await storedSwitch(id, "/model openai/model-c");
    await answer(id, stored.id, "Model set to openai/model-c.");
    await publishAgentStreamFrame(id, reported(3, "openai/model-c", "auto"));
    await expectPicked(page, "openai/model-c", "auto");

    await openWithArrow(page, thinking, "auto");
    await step(page, thinking, "low");
    await step(page, thinking, "medium");
    await expect(thinking).toBeEnabled();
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

for (const [row, way, focused, leave] of [
  [12, "Tab", "Thinking level", (page: Page) => page.keyboard.press("Tab")],
  [
    13,
    "a click elsewhere on the page",
    "Model",
    async (page: Page) => {
      const elsewhere = await page.getByTestId("agent-thread-empty").boundingBox();
      if (elsewhere === null) throw new Error("the page draws no empty thread to click");
      await page.mouse.click(elsewhere.x + 5, elsewhere.y + 5);
    },
  ],
] as const) {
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

      await openWithArrow(page, model, "anthropic/model-a");
      await step(page, model, "anthropic/model-b");
      await leave(page);
      await expect(page.getByRole("listbox")).toHaveCount(0);
      await expect(page.getByRole("combobox", { name: focused })).toBeFocused();
      await expect(shownModel).toHaveText("anthropic/model-a");
      await expect(status).toHaveCount(0);
      expect(await sentSwitches()).toEqual([]);

      await openWithArrow(page, model, "anthropic/model-a");
      await step(page, model, "anthropic/model-b");
      await step(page, model, "openai/model-c");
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
    await page.keyboard.type("openai");
    await expectStep(model, "openai/model-c");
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

// SLOW(>=2s): a replay seed and two switch round trips through the fake listener, in Firefox and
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

    await pickFromList(model, "anthropic/model-b");
    await expect(status).toHaveText("Switching model to anthropic/model-b…");
    await expect.poll(async () => (await sentSwitches()).length, PROBE).toBe(1);
    const stored = await storedSwitch(id, "/model anthropic/model-b");

    await expect(thinking).toHaveAttribute("aria-disabled", "true");
    await openWithArrow(page, thinking, "auto");
    await step(page, thinking, "low");
    await page.keyboard.press("Enter");
    await expect(thinking).toHaveAttribute("aria-disabled", "true");
    await expectStep(thinking, "low");
    await expect(status).toHaveText("Switching model to anthropic/model-b…");
    expect((await sentSwitches()).map((sent) => sent.message)).toEqual([
      "/model anthropic/model-b",
    ]);

    await answer(id, stored.id, "Model set to anthropic/model-b.");
    await publishAgentStreamFrame(id, reported(3, "anthropic/model-b", "auto"));
    await expect(status).toHaveText("The session answered: Model set to anthropic/model-b.");
    await expect(shownModel).toHaveText("anthropic/model-b");
    await expect(thinking).not.toHaveAttribute("aria-disabled", "true");
    await expectStep(thinking, "low");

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
