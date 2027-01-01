/** @stack real completion reads the session's commands from the replay the live relay carries, and
 *  what Send hands over is read back from the fake Envoy */
import { type FakeSession, getSentMessages, seedCommands } from "./agents";
import { setDefaultFont } from "./default-font";
import { frontLiveView } from "./live-views";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const COMPLETION_ID = "01a0e812-0005-7000-8000-000000000001";

const SKILL = "skill:asd-ste100";

const LONG_DESCRIPTION =
  "Use when English text must be parsed without a human to resolve ambiguity: a tool description, a specification, a prompt, or any other instruction that another agent or a program has to read.";

const COMMANDS = [
  { description: "Compact the session's context", name: "compact", source: "builtin" },
  { description: "Switch the session's model", name: "model", source: "builtin" },
  { description: "Set the thinking level", name: "effort", source: "builtin" },
  { description: LONG_DESCRIPTION, name: SKILL, source: "skill" },
  { description: "Write to Dispatch as this session", name: "skill:dispatch", source: "skill" },
  { description: "Say it in plain words", name: "skill:plain-words", source: "skill" },
  { description: "Write the day's report", name: "daily-report", source: "prompt" },
  { description: "Review the open pull request", name: "review", source: "prompt" },
  { description: "List what this session can run", name: "help", source: "builtin" },
  { description: "Show the session's token usage", name: "usage", source: "builtin" },
  { description: "Start a new session", name: "new", source: "builtin", terminalOnly: true },
  { description: "Resume an older session", name: "resume", source: "builtin", terminalOnly: true },
];

const MODES = ["Send", "Aside", "BTW"];

const MENU_ROWS = [
  ...MODES.map((label) => new RegExp(`^${label}\\s*delivery mode`)),
  ...COMMANDS.map((command) => new RegExp(`^/${command.name}`)),
];

function completionSession(): FakeSession {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: "/workspaces/completion",
    last_seen: Date.now() - 5_000,
    machine_id: "completion-host",
    roles: [],
    session_id: COMPLETION_ID,
    title: "Completer",
  };
}

function composer(page: Page): Locator {
  return frontLiveView(page).getByTestId("agent-composer").locator("textarea");
}

function commandMenu(page: Page): Locator {
  return frontLiveView(page).getByRole("listbox", { name: "Slash commands" });
}

async function openComposer(page: Page): Promise<Locator> {
  await page.goto(`/agents/${COMPLETION_ID}/live`);
  const input = composer(page);
  await input.click();
  await input.fill("/");
  await expect(commandMenu(page).getByRole("option")).toHaveText(MENU_ROWS);
  await input.fill("");
  await expect(commandMenu(page)).toHaveCount(0);
  return input;
}

// SLOW(>=2s): a live view opened on the session's replay, then the menu driven from the
test("Tab inside a sentence completes the skill as its bare name", async ({ browser }) => {
  await seedCommands(completionSession(), COMMANDS);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    const input = await openComposer(page);
    await input.fill("please read /asd");
    await expect(commandMenu(page).getByRole("option")).toHaveText([new RegExp(`^/${SKILL}`)]);

    await input.press("Tab");
    await expect(input).toHaveValue("please read asd-ste100 ");
    await expect(commandMenu(page)).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on the session's replay, then the menu driven from the
test("Tab completes a skill named after a line break", async ({ browser }) => {
  await seedCommands(completionSession(), COMMANDS);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    const input = await openComposer(page);
    await input.fill("Before you start:\n/asd");
    await expect(commandMenu(page).getByRole("option")).toHaveText([new RegExp(`^/${SKILL}`)]);

    await input.press("Tab");
    await expect(input).toHaveValue("Before you start:\nasd-ste100 ");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on the session's replay, then the box rewritten twice and the
test("a slash inside a word opens no menu", async ({ browser }) => {
  await seedCommands(completionSession(), COMMANDS);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    const input = await openComposer(page);
    await input.fill("see docs/asd");
    await expect(commandMenu(page)).toHaveCount(0);

    await input.fill("see docs /asd");
    await expect(commandMenu(page).getByRole("option")).toHaveText([new RegExp(`^/${SKILL}`)]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on the session's replay, two picks made from the keyboard, and
test("Tab at the start of a message completes the command, and Send runs it as one", async ({
  browser,
}) => {
  await seedCommands(completionSession(), COMMANDS);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    const input = await openComposer(page);
    await input.fill("/skil");
    await expect(commandMenu(page).getByRole("option").first()).toHaveText(
      new RegExp(`^/${SKILL}`)
    );

    await input.press("Tab");
    await expect(input).toHaveValue(`/${SKILL} `);

    await input.press("Enter");
    await expect
      .poll(async () => (await getSentMessages()).map((sent) => sent.message))
      .toContain(`/${SKILL}`);

    await expect(input).toHaveValue("");
    await input.fill("please read /skil");
    await input.press("Tab");
    await expect(input).toHaveValue("please read asd-ste100 ");

    await input.press("Enter");
    await expect
      .poll(async () => (await getSentMessages()).map((sent) => sent.message))
      .toEqual([`/${SKILL}`, "please read asd-ste100 "]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on the session's replay, then the whole list read twice, once
test("the menu offers the same list at the start of a message and inside a sentence", async ({
  browser,
}) => {
  await seedCommands(completionSession(), COMMANDS);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    const input = await openComposer(page);
    await input.fill("/");
    await expect(commandMenu(page).getByRole("option")).toHaveText(MENU_ROWS);
    const atStart = await commandMenu(page).getByRole("option").allInnerTexts();

    await input.fill("please read /");
    await expect(commandMenu(page).getByRole("option")).toHaveText(MENU_ROWS);
    await expect.poll(() => commandMenu(page).getByRole("option").allInnerTexts()).toEqual(atStart);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on the session's replay, then the menu's longest row measured
test("a description longer than its row is shown whole, on more than one line @phone", async ({
  browser,
}) => {
  await seedCommands(completionSession(), COMMANDS);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    const input = await openComposer(page);
    await input.fill("/");
    const options = commandMenu(page).getByRole("option");
    await expect(options).toHaveCount(MENU_ROWS.length);

    const row = options.filter({ hasText: `/${SKILL}` });
    await expect(row).toHaveCount(1);
    const description = row.getByText(LONG_DESCRIPTION, { exact: true });
    await expect(description).toHaveText(LONG_DESCRIPTION);

    const shown = await description.evaluate((span) => {
      const style = getComputedStyle(span);
      const range = document.createRange();
      range.selectNodeContents(span);
      return {
        clientWidth: span.clientWidth,
        lines: range.getClientRects().length,
        scrollWidth: span.scrollWidth,
        textOverflow: style.textOverflow,
        whiteSpace: style.whiteSpace,
      };
    });
    expect(shown.lines).toBeGreaterThan(1);
    expect(shown.textOverflow).not.toBe("ellipsis");
    expect(shown.whiteSpace).not.toBe("nowrap");
    expect(shown.scrollWidth).toBeLessThanOrEqual(shown.clientWidth);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on the session's replay, then the menu walked with large letters.
test("with large letters the arrow keys show the name of a command that is higher than the list", async ({
  browser,
}) => {
  await seedCommands(completionSession(), COMMANDS);
  const context = await asUser(browser, "alice", { viewport: { height: 560, width: 390 } });
  const page = await context.newPage();
  try {
    const input = await openComposer(page);
    await setDefaultFont(page, 32);
    await input.fill("/");
    const menu = commandMenu(page);
    const row = menu.getByRole("option").filter({ hasText: `/${SKILL}` });
    const name = row.getByText(`/${SKILL}`, { exact: true });
    for (const _ of [...MODES, "compact", "model", "effort"]) await input.press("ArrowDown");
    await expect(row).toHaveAttribute("aria-selected", "true");
    const room = await menu.evaluate((list) => list.clientHeight);
    expect((await row.boundingBox())?.height, "the height of the row").toBeGreaterThan(room);
    await expect(name, "the name, reached from the row above").toBeInViewport({ ratio: 0.99 });

    await input.press("ArrowDown");
    await expect(row).toHaveAttribute("aria-selected", "false");
    await expect(name).not.toBeInViewport();
    await input.press("ArrowUp");
    await expect(row).toHaveAttribute("aria-selected", "true");
    await expect(name, "the name, reached from the row below").toBeInViewport({ ratio: 0.99 });
  } finally {
    await context.close();
  }
});
