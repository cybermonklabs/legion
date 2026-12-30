/** @stack real the page groups on what the server answers: the asks it holds open for the reader,
 *  the event it stamps a session's activity with, and last_seen against the wall clock, which a
 *  recording freezes; a row's pin is written and read back in the rail */
import {
  agentFilter,
  agentGroupToggle,
  agentRow,
  type FakeSession,
  openAgentFilter,
  openAgentFilters,
  pickAgentFilter,
  setLiveSessions,
  setSessionLive,
  shownAgentRows,
  toggleAgentGroup,
} from "./agents";
import {
  createAgentMessage,
  createAsk,
  createComment,
  createIssue,
  createProject,
  getIssueEvents,
  patchIssue,
  replyToMessageDelivery,
} from "./api";
import { designFindings, NOTHING_READ } from "./design-audits";
import { expectFootClear } from "./foot-probe";
import { pendingWrites } from "./keyed-writes";
import { expectRailAgents } from "./rail";
import { setEventCreatedAt } from "./seed";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const ASKER = "01a0e812-0c07-7000-8000-000000000001";
const TALKER = "01a0e812-0c07-7000-8000-000000000002";
const SILENT = "01a0e812-0c07-7000-8000-000000000003";
const DOZING = "01a0e812-0c07-7000-8000-000000000004";
const SLEEPER = "01a0e812-0c07-7000-8000-000000000005";
const ENDED = "01a0e812-0c07-7000-8000-000000000006";

const QUIET_AFTER_MS = 10 * 60_000;

const ROW_HEIGHT_PX = { laptop: 46, phone: 126 };

async function boxOf(locator: Locator): Promise<{ bottom: number; height: number; top: number }> {
  await expect(locator).toBeVisible();
  const box = await locator.boundingBox();
  if (box === null) throw new Error("the element is not laid out");
  return {
    bottom: Math.round(box.y + box.height),
    height: Math.round(box.height),
    top: Math.round(box.y),
  };
}

function session(sessionID: string, title: string, silentFor = 5_000): FakeSession {
  return {
    capabilities: ["aside", "btw"],
    dir: `/workspaces/${title.toLowerCase()}`,
    last_seen: Date.now() - silentFor,
    machine_id: `${title.toLowerCase()}-host`,
    roles: [title.toLowerCase()],
    session_id: sessionID,
    title,
  };
}

async function seedOpenAsk(sessionID: string, issue: string, question: string): Promise<void> {
  await createAsk(issue, { question }, { actor: { id: sessionID, kind: "session" }, as: "agent" });
}

async function seedActivity(sessionID: string, issue: string, agoMs: number): Promise<void> {
  const body = `${sessionID} checking in.`;
  await createComment(issue, { body }, { actor: { id: sessionID, kind: "session" }, as: "agent" });
  const events = await getIssueEvents(issue, { limit: 100 });
  const written = events.find(
    (event) => event.type === "comment.created" && event.payload.body === body
  );
  if (written === undefined) throw new Error("the session's comment wrote no event");
  await setEventCreatedAt(written.id, new Date(Date.now() - agoMs).toISOString());
}

async function seedUnreadReply(sessionID: string): Promise<void> {
  const asked = await createAgentMessage(sessionID, {
    body: "How far along?",
    delivery: "aside",
  });
  await replyToMessageDelivery(
    asked.id,
    { attempt: 1, body: "Done and gone." },
    { id: sessionID, kind: "session" }
  );
}

function drawnSections(page: Page): Promise<string[]> {
  return shownAgentRows(page).evaluateAll((rows) =>
    rows.map((row) => row.getAttribute("data-agent-section") ?? "")
  );
}

function filterOptions(page: Page): Locator {
  return page.getByRole("option");
}

async function openFilter(page: Page, filter: "group" | "machine" | "role"): Promise<void> {
  await openAgentFilter(page, filter);
  await expect(page.getByRole("listbox")).toHaveCount(1);
}

// SLOW(>=2s): five sessions seeded with an ask, a dated comment and their own ages, then one
test("the Agents page lists its sessions in four collapsible counted groups", async ({
  browser,
}) => {
  await setLiveSessions([
    session(ASKER, "Asker"),
    session(TALKER, "Talker"),
    session(SILENT, "Silent"),
    session(DOZING, "Dozing", 5 * 60_000),
    session(SLEEPER, "Sleeper", 60 * 60_000),
  ]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Grouping" });
  await seedOpenAsk(ASKER, issue.key, "Which release do we cut?");
  await seedActivity(TALKER, issue.key, 60_000);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/agents");
    await expect(agentRow(page, ASKER)).toBeVisible();

    for (const [group, name] of [
      ["needs-you", "Needs you"],
      ["active", "Active"],
      ["idle", "Idle"],
      ["quiet", "Quiet"],
    ] as const) {
      await expect(page.getByTestId(`agents-group-name-${group}`)).toHaveText(name);
    }
    await expect(agentGroupToggle(page, "needs-you")).toHaveAccessibleName("Needs you (1)");
    await expect(agentGroupToggle(page, "active")).toHaveAccessibleName("Active (1)");
    await expect(agentGroupToggle(page, "idle")).toHaveAccessibleName("Idle (2)");
    await expect(agentGroupToggle(page, "quiet")).toHaveAccessibleName("Quiet (1)");

    await expect(agentRow(page, ASKER)).toHaveAttribute("data-agent-section", "needs-you");
    await expect(agentRow(page, TALKER)).toHaveAttribute("data-agent-section", "active");
    await expect(agentRow(page, SILENT)).toHaveAttribute("data-agent-section", "idle");
    await expect(agentRow(page, DOZING)).toHaveAttribute("data-agent-section", "idle");
    await expect(agentRow(page, SLEEPER)).toHaveAttribute("data-agent-section", "quiet");
    await expect(shownAgentRows(page).locator("h2")).toHaveText([
      "Asker",
      "Talker",
      "Dozing",
      "Silent",
      "Sleeper",
    ]);
    expect(await drawnSections(page)).toEqual(["needs-you", "active", "idle", "idle", "quiet"]);

    await toggleAgentGroup(page, "idle");
    await expect(agentRow(page, SILENT)).toHaveCount(0);
    await expect(agentRow(page, DOZING)).toHaveCount(0);
    await expect(agentGroupToggle(page, "idle")).toHaveAccessibleName("Idle (2)");
    await expect(shownAgentRows(page).locator("h2")).toHaveText(["Asker", "Talker", "Sleeper"]);
    await toggleAgentGroup(page, "idle");
    await expect(shownAgentRows(page).locator("h2")).toHaveText([
      "Asker",
      "Talker",
      "Dozing",
      "Silent",
      "Sleeper",
    ]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a session seeded with an open ask and a two-hour silence, then one page load.
test("a session with an open ask is in Needs you however long the registry has been silent", async ({
  browser,
}) => {
  await setLiveSessions([session(ASKER, "Asker", 2 * 60 * 60_000)]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Precedence" });
  await seedOpenAsk(ASKER, issue.key, "Which of the two do we keep?");

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/agents");
    const row = agentRow(page, ASKER);
    await expect(row).toBeVisible();

    expect(2 * 60 * 60_000).toBeGreaterThan(QUIET_AFTER_MS);
    await expect(row).toHaveAttribute("data-agent-section", "needs-you");
    await expect(agentGroupToggle(page, "needs-you")).toHaveAccessibleName("Needs you (1)");
    await expect(agentGroupToggle(page, "active")).toHaveAccessibleName("Active (0)");
    await expect(agentGroupToggle(page, "idle")).toHaveAccessibleName("Idle (0)");
    await expect(agentGroupToggle(page, "quiet")).toHaveAccessibleName("Quiet (0)");
    await expect(row).toHaveCount(1);
    await expect(shownAgentRows(page)).toHaveCount(1);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a reply seeded through Dispatch, the session then taken out of the registry, and
test("an ended session that replied is under Replied, no longer connected and in no group", async ({
  browser,
}) => {
  await setLiveSessions([session(ENDED, "Ended"), session(SILENT, "Silent")]);
  await seedUnreadReply(ENDED);
  await setSessionLive(ENDED, false);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/agents");
    await expect(agentRow(page, SILENT)).toBeVisible();

    await expect(agentRow(page, ENDED)).toHaveCount(0);
    await expect(agentGroupToggle(page, "needs-you")).toHaveAccessibleName("Needs you (0)");
    await expect(agentGroupToggle(page, "active")).toHaveAccessibleName("Active (0)");
    await expect(agentGroupToggle(page, "idle")).toHaveAccessibleName("Idle (1)");
    await expect(agentGroupToggle(page, "quiet")).toHaveAccessibleName("Quiet (0)");

    const ended = page.getByRole("region", { name: "Replied, no longer connected" });
    await expect(ended).toBeVisible();
    await expect(ended.locator(`[data-agent-name="${ENDED}"]`)).toHaveCount(1);
    await expect(ended).toContainText("New reply 1");
    const quiet = page.getByTestId("agents-group-quiet");
    await expect(quiet).toBeVisible();
    const groups = await quiet.boundingBox();
    const below = await ended.boundingBox();
    if (groups === null || below === null) throw new Error("the page is not laid out");
    expect(below.y).toBeGreaterThanOrEqual(groups.y + groups.height);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): four sessions seeded, one page load, then three panels opened, typed in, ticked
test("each filter on the Agents page is a multi-select with a text box, a count and a clear", async ({
  browser,
}) => {
  await setLiveSessions([
    session(SILENT, "Silent"),
    session(DOZING, "Dozing", 5 * 60_000),
    session(SLEEPER, "Sleeper", 60 * 60_000),
    session(TALKER, "Talker", 60 * 60_000),
  ]);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/agents");
    await expect(agentRow(page, SILENT)).toBeVisible();

    await openFilter(page, "group");
    await expect(filterOptions(page)).toHaveText(["Needs you", "Active", "Idle", "Quiet"]);
    const groupSearch = page.getByRole("combobox", { name: "Search groups" });
    await groupSearch.fill("qui");
    await expect(filterOptions(page)).toHaveText(["Quiet"]);
    await groupSearch.fill("");

    await page.getByRole("option", { exact: true, name: "Idle" }).click();
    await page.getByRole("option", { exact: true, name: "Quiet" }).click();
    await expect(agentFilter(page, "group")).toHaveText("Group · 2");
    await page.keyboard.press("Escape");
    await expect(shownAgentRows(page).locator("h2")).toHaveText([
      "Dozing",
      "Silent",
      "Sleeper",
      "Talker",
    ]);

    await pickAgentFilter(page, "group", "Quiet");
    await openAgentFilters(page);
    await expect(agentFilter(page, "group")).toHaveText("Group · 1");
    await expect(shownAgentRows(page).locator("h2")).toHaveText(["Dozing", "Silent"]);

    await openFilter(page, "group");
    await page.getByRole("button", { exact: true, name: "Clear group" }).click();
    await expect(agentFilter(page, "group")).toHaveText("Group");
    await page.keyboard.press("Escape");
    await expect(shownAgentRows(page)).toHaveCount(4);

    await openFilter(page, "role");
    const roleSearch = page.getByRole("combobox", { name: "Search roles" });
    await roleSearch.fill("doz");
    await expect(filterOptions(page)).toHaveText(["dozing"]);
    await page.getByRole("option", { exact: true, name: "dozing" }).click();
    await expect(agentFilter(page, "role")).toHaveText("Role · 1");
    await page.keyboard.press("Escape");
    await expect(shownAgentRows(page).locator("h2")).toHaveText(["Dozing"]);
    await openFilter(page, "role");
    await page.getByRole("button", { exact: true, name: "Clear role" }).click();
    await page.keyboard.press("Escape");
    await expect(shownAgentRows(page)).toHaveCount(4);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): forty sessions, each on a machine of its own, then one page load and two picks
test("the machine filter narrows forty machines to the ones typed, and two picks list the rows of either", async ({
  browser,
}) => {
  const machines = Array.from({ length: 40 }, (_, index) =>
    index % 10 === 0 ? `relay-${index}` : `build-${index}`
  );
  await setLiveSessions(
    machines.map((machine, index) => ({
      capabilities: ["aside"],
      dir: `/workspaces/host-${index}`,
      last_seen: Date.now() - 5_000,
      machine_id: machine,
      roles: [],
      session_id: `01a0e812-0c07-7000-8000-1${String(index).padStart(11, "0")}`,
      title: `Worker ${index}`,
    }))
  );

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/agents");
    await expect(agentGroupToggle(page, "idle")).toHaveAccessibleName("Idle (40)");

    await openFilter(page, "machine");
    await expect(filterOptions(page)).toHaveCount(40);
    await page.getByRole("combobox", { name: "Search machines" }).fill("relay");
    await expect(filterOptions(page)).toHaveText(["relay-0", "relay-10", "relay-20", "relay-30"]);

    await page.getByRole("option", { exact: true, name: "relay-10" }).click();
    await page.getByRole("option", { exact: true, name: "relay-30" }).click();
    await expect(agentFilter(page, "machine")).toHaveText("Machine · 2");
    await page.keyboard.press("Escape");
    await expect(shownAgentRows(page).locator("h2")).toHaveText(["Worker 10", "Worker 30"]);
    await expect(agentGroupToggle(page, "idle")).toHaveAccessibleName("Idle (2)");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a session seeded with Dispatch activity, one page load, then a pin waited on
test("an agent row carries its state, its name, its age, its directory and its pin, which reaches the rail", async ({
  browser,
}) => {
  await setLiveSessions([session(TALKER, "Talker")]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Row shape" });
  await seedActivity(TALKER, issue.key, 60_000);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/agents");
    const row = agentRow(page, TALKER);
    await expect(row).toBeVisible();

    await expect(row.getByRole("img", { exact: true, name: "Running" })).toBeVisible();
    await expect(row.getByRole("button", { exact: true, name: "Talker" })).toBeVisible();
    const age = row.locator("time");
    await expect(age).toHaveText(/minutes? ago$/);
    const directory = row.locator("[data-agent-dir]");
    await expect(directory).toHaveAttribute("title", "talker-host · /workspaces/talker");
    await expect(directory).toContainText("talker-host");
    const pin = row.getByRole("button", { exact: true, name: "Pin Talker" });
    await expect(pin).toBeVisible();

    const boxes = await Promise.all(
      [age, directory, pin].map(async (part) => {
        await expect(part).toBeVisible();
        const box = await part.boundingBox();
        if (box === null) throw new Error("the row is not laid out");
        return box;
      })
    );
    const top = Math.max(...boxes.map((box) => box.y));
    const bottom = Math.min(...boxes.map((box) => box.y + box.height));
    expect(bottom, `the row wrapped: ${JSON.stringify(boxes)}`).toBeGreaterThan(top);

    await pin.click();
    await expect(row.getByRole("button", { exact: true, name: "Unpin Talker" })).toBeVisible();
    await expectRailAgents(page, [TALKER]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): three sessions seeded, one page load, then two ticks and a pill read off the
test("ticking two rows reads two selected, the composer names them, and a pill removes one", async ({
  browser,
}) => {
  await setLiveSessions([
    session(SILENT, "Silent"),
    session(DOZING, "Dozing", 5 * 60_000),
    session(SLEEPER, "Sleeper", 60 * 60_000),
  ]);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/agents");
    await expect(agentRow(page, SILENT)).toBeVisible();

    await agentRow(page, SILENT).getByRole("checkbox", { name: "Select Silent" }).check();
    await agentRow(page, DOZING).getByRole("checkbox", { name: "Select Dozing" }).check();
    await expect(page.getByText("2 of 3 matching selected")).toBeVisible();
    await expect(agentGroupToggle(page, "idle")).toHaveAccessibleName("Idle (2, 2 selected)");

    const composer = page.getByRole("region", { name: "Broadcast" });
    await expect(composer.getByRole("heading")).toHaveText("Broadcast to 2 of 2 selected");
    const chips = composer.getByRole("list", { name: "Selected agents" }).getByRole("listitem");
    await expect(chips).toHaveCount(2);
    await expect(chips.nth(0)).toContainText("Silent");
    await expect(chips.nth(1)).toContainText("Dozing");

    await composer.getByTitle("Remove Dozing from this broadcast").click();
    await expect(chips).toHaveCount(1);
    await expect(composer.getByRole("heading")).toHaveText("Broadcast to 1 of 1 selected");
    await expect(page.getByText("1 of 3 matching selected")).toBeVisible();
    await expect(
      agentRow(page, DOZING).getByRole("checkbox", { name: "Select Dozing" })
    ).not.toBeChecked();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): one session seeded, one page load, then the row and two of its parts measured.
test("an agent row stands at the height recorded for its width @phone", async ({
  browser,
}, testInfo) => {
  const isPhone = testInfo.project.name === "iphone";
  await setLiveSessions([session(TALKER, "Talker")]);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    if (!isPhone) await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/agents");
    const row = agentRow(page, TALKER);
    await expect(row).toBeVisible();

    const rowBox = await boxOf(row);
    const name = await boxOf(row.locator("[data-agent-toggle]"));
    const directory = await boxOf(row.locator("[data-agent-dir]"));
    const recorded = isPhone ? ROW_HEIGHT_PX.phone : ROW_HEIGHT_PX.laptop;
    expect(
      rowBox.height,
      `the row is ${rowBox.height}px tall at ${isPhone ? 390 : 1440}px, against the ${recorded}px ` +
        "recorded for that width"
    ).toBeLessThanOrEqual(recorded);
    expect(rowBox.height).toBeGreaterThan(24);

    if (isPhone) {
      expect(directory.top, "the directory is on a line under the name").toBeGreaterThanOrEqual(
        name.bottom
      );
    } else {
      expect(directory.top, "the directory is on the name's line").toBeLessThan(name.bottom);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): three sessions seeded and one page load on a phone.
test("on a phone the copy buttons of an agent row stand beside a short name, and no press area covers another control @phone @phone-only", async ({
  browser,
}) => {
  const named = [
    [TALKER, "Talker"],
    [SILENT, "Planner"],
    [DOZING, "Reviewer"],
  ] as const;
  await setLiveSessions(named.map(([id, title]) => session(id, title)));
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/agents");
    for (const [id, title] of named) {
      const row = agentRow(page, id);
      await row.evaluate((element) => element.scrollIntoView({ block: "center" }));
      const name = await boxOf(row.locator("[data-agent-toggle]"));
      for (const copy of [`Copy session ID ${id}`, `Copy session title ${title}`]) {
        const button = await boxOf(row.getByRole("button", { exact: true, name: copy }));
        expect.soft(button.top, `"${copy}" is on a line under the name`).toBeLessThan(name.bottom);
        expect.soft(button.height, `"${copy}" is lower than a finger`).toBeGreaterThanOrEqual(44);
      }
      const covered = (await designFindings(page, `[data-agent-row="${id}"]`, "presses")).filter(
        (finding) => finding.startsWith(NOTHING_READ) || finding.endsWith("'s press square")
      );
      expect.soft(covered, `the row of ${title}`).toEqual([]);
    }
  } finally {
    await context.close();
  }
});

test("scrolled to its end in a short window, the Agents page's broadcast composer and Pending changes do not meet @foot", async ({
  browser,
}) => {
  const titles = Array.from(
    { length: 14 },
    (_, index) => `Agent ${String(index + 1).padStart(2, "0")}`
  );
  await setLiveSessions([
    ...titles.map((title, index) =>
      session(`01a0e812-0c07-7000-8000-0000000001${String(index).padStart(2, "0")}`, title)
    ),
    session(ENDED, "Ended"),
  ]);
  await seedUnreadReply(ENDED);
  await setSessionLive(ENDED, false);
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Parser rollout" });
  await patchIssue(epic.key, { labels: ["epic"] });
  const refused = await createIssue({ project: "CORE", parent: epic.key, title: "Refused move" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.route(`**/api/v1/issues/${refused.key}`, async (route) => {
      if (route.request().method() === "PATCH")
        await route.fulfill({ status: 403, json: { error: "Move refused" } });
      else await route.continue();
    });
    await page.goto("/projects/CORE/issues");
    await page.getByRole("checkbox", { name: `Select ${refused.key}`, exact: true }).check();
    await page.getByRole("toolbar").getByRole("button", { name: "Take out of epic" }).click();
    const pending = pendingWrites(page);
    await expect(pending).toContainText(refused.key);
    await page.goto("/agents");
    await expect(pending).toContainText(refused.key);
    for (const title of titles.slice(0, 3)) {
      await page.getByRole("checkbox", { name: `Select ${title} for broadcast` }).check();
    }
    const ended = page.getByRole("region", { name: "Replied, no longer connected" });
    const broadcast = page.getByRole("region", { name: "Broadcast" });
    for (const size of [
      { width: 800, height: 600 },
      { width: 1024, height: 500 },
      { width: 640, height: 480 },
      { width: 360, height: 640 },
    ]) {
      await page.setViewportSize(size);
      await expectFootClear(page, `agents ${size.width}x${size.height} pending`);
      await expect(ended).toBeInViewport();
      await expect(broadcast).toBeVisible();
      await expect(pending).toBeVisible();
    }
  } finally {
    await context.close();
  }
});

test("LOOK the widths of an agent row @phone @phone-only", async ({ browser }) => {
  const names = ["Talker", "Planner", "Reviewer", "Architect", "Implementer", "Release coordinator"];
  const idOf = (index: number) =>
    `01a0e812-0c07-7000-8000-0000000004${String(index).padStart(2, "0")}`;
  await setLiveSessions(names.map((name, index) => session(idOf(index), name)));
  const context = await asUser(browser, "alice");
  const lines: string[] = [];
  try {
    const page = await context.newPage();
    await page.goto("/agents");
    for (const width of [390, 375, 360, 412, 430]) {
      await page.setViewportSize({ height: 900, width });
      for (const [index, name] of names.entries()) {
        const row = agentRow(page, idOf(index));
        await row.waitFor();
        await row.evaluate((element) => element.scrollIntoView({ block: "center" }));
        lines.push(
          await row.evaluate((element, said) => {
            const outer = element.firstElementChild;
            const who = outer?.firstElementChild;
            if (!outer || !who) throw new Error("no row");
            const round = (value: number) => Math.round(value * 10) / 10;
            const style = getComputedStyle(outer);
            const inner =
              outer.getBoundingClientRect().width -
              Number.parseFloat(style.paddingLeft) -
              Number.parseFloat(style.paddingRight);
            const wide = who.cloneNode(true) as HTMLElement;
            wide.style.cssText = "position:absolute;flex-wrap:nowrap;width:max-content;max-width:none";
            outer.append(wide);
            const needs = wide.getBoundingClientRect().width;
            wide.remove();
            const copies = [...who.querySelectorAll('button[aria-label^="Copy session"]')].map(
              (node) => {
                const box = node.getBoundingClientRect();
                return `${node.textContent}=${round(box.width)}x${round(box.height)}`;
              }
            );
            const heading = who.querySelector("h2")?.getBoundingClientRect();
            return `${innerWidth} ${said}: row=${round(element.getBoundingClientRect().height)} inner=${round(inner)} needs=${round(needs)} spare=${round(inner - needs)} name=${round(heading?.width ?? 0)} ${copies.join(" ")}`;
          }, name)
        );
      }
    }
    await page.setViewportSize({ height: 900, width: 390 });
    lines.push(
      await page.evaluate(() => {
        const context2d = document.createElement("canvas").getContext("2d");
        if (!context2d) throw new Error("no canvas");
        const family = getComputedStyle(document.body).fontFamily;
        const widths = [family, '"DejaVu Sans"', '"Liberation Sans"'].map((face) => {
          context2d.font = `600 14px ${face}`;
          return `${face} ${context2d.measureText("Reviewer title ID").width.toFixed(2)}`;
        });
        return `fonts: ${widths.join(" | ")}`;
      })
    );
    const row = agentRow(page, idOf(1));
    for (const corners of ["as drawn", "square corners"]) {
      if (corners === "square corners") {
        await page.addStyleTag({
          content:
            "[data-agent-row] button, [data-agent-row] button::before, [data-agent-row] button::after { border-radius: 0 !important }",
        });
      }
      await row.evaluate((element) => element.scrollIntoView({ block: "center" }));
      const read = await row.evaluate((element) =>
        [...element.querySelectorAll('button[aria-label^="Copy session"]')].map((button) => {
          const box = button.getBoundingClientRect();
          const across = Math.max(box.width, 44);
          const down = Math.max(box.height, 44);
          const left = box.left + box.width / 2 - across / 2;
          const top = box.top + box.height / 2 - down / 2;
          const points: Record<string, [number, number]> = {
            topLeft: [left + 1, top + 1],
            top: [left + across / 2, top + 1],
            topRight: [left + across - 1, top + 1],
            left: [left + 1, top + down / 2],
            right: [left + across - 1, top + down / 2],
            bottomLeft: [left + 1, top + down - 1],
            bottom: [left + across / 2, top + down - 1],
            bottomRight: [left + across - 1, top + down - 1],
          };
          const hits = Object.entries(points).flatMap(([where, [x, y]]) => {
            const hit = document.elementFromPoint(x, y);
            if (hit !== null && button.contains(hit)) return [];
            const owner = hit?.closest("button, a, input, select, label");
            return [
              `${where} -> ${hit?.tagName.toLowerCase()} control=${owner ? (owner.getAttribute("aria-label") ?? owner.textContent) : "none"}`,
            ];
          });
          return `${button.textContent} at ${box.x.toFixed(2)},${box.y.toFixed(2)} ${box.width.toFixed(2)}x${box.height.toFixed(2)}: ${hits.join("; ") || "every point hits"}`;
        })
      );
      lines.push(`${corners}: ${read.join(" || ")}`);
    }
  } finally {
    await context.close();
    await setLiveSessions([]);
  }
  throw new Error(`the reading\n${lines.map((line) => `LOOK ${line}`).join("\n")}`);
});
