/** @stack real every row reads the Agents list, which folds a session unseen for ten minutes
 *  against the clock, and a recording freezes last_seen */
import {
  agentFilter,
  agentGroupToggle,
  agentRow,
  type FakeSession,
  openAgentFilters,
  openAgents,
  pickAgentFilter,
  setLiveSessions,
  shownAgentRows,
  toggleAgentGroup,
} from "./agents";
import { createAsk, createComment, createIssue, createProject } from "./api";
import { modKey } from "./keyboard-palette";
import { expect, test } from "./test";
import { asUser } from "./users";

const scrum: FakeSession = {
  capabilities: ["aside"],
  dir: "/workspaces/scrum-bot",
  machine_id: "build-host",
  roles: ["planner"],
  session_id: "019a1c11-6d4b-7e8a-bf39-4a1b5c8d9e11",
  title: "Scrum planning",
};
const release: FakeSession = {
  capabilities: ["aside"],
  dir: "/workspaces/release-writer",
  machine_id: "release-host",
  roles: ["writer"],
  session_id: "019a1c12-7e5c-7f9b-8a4a-5b2c6d9e0f12",
  title: "Release notes",
};
const archivist: FakeSession = {
  capabilities: ["aside"],
  dir: "/workspaces/archive",
  machine_id: "archive-host",
  roles: [],
  session_id: "019a1c13-8f6d-7a0c-9b5b-6c3d7e0f1a13",
  title: "Archivist",
};

async function seed(): Promise<string> {
  await setLiveSessions([scrum, release, archivist]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Sprint planning" });
  await createAsk(
    issue.key,
    { question: "Which sprint?" },
    { actor: { id: scrum.session_id, kind: "session" }, as: "agent" }
  );
  for (const session of [archivist, release]) {
    await createComment(
      issue.key,
      { body: `${session.title} checking in.` },
      { actor: { id: session.session_id, kind: "session" }, as: "agent" }
    );
  }
  return issue.key;
}

test("the search box narrows by a word in the title, directory, machine, session id or issue key, every typed word required wherever it appears, and clears back to every session", async ({
  browser,
}, testInfo) => {
  const issueKey = await seed();

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openAgents(page);
    const search = page.getByRole("searchbox", { name: "Search agents" });
    const titles = () => shownAgentRows(page).locator("h2");
    await expect(titles()).toHaveText(["Scrum planning", "Release notes", "Archivist"]);

    await search.fill("SCRUM");
    await expect(titles()).toHaveText(["Scrum planning"]);

    await search.fill("archive");
    await expect(titles()).toHaveText(["Archivist"]);

    await search.fill("release-host");
    await expect(titles()).toHaveText(["Release notes"]);

    await search.fill(archivist.session_id);
    await expect(titles()).toHaveText(["Archivist"]);

    await search.fill(issueKey);
    await expect(titles()).toHaveText(["Scrum planning"]);

    await search.fill(`scrum ${issueKey}`);
    await expect(titles()).toHaveText(["Scrum planning"]);
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath("agents-search-filtered-1280.png"),
    });
    await search.fill(`release ${issueKey}`);
    await expect(titles()).toHaveText([]);
    await expect(page.getByText("No agent matches these filters.")).toBeVisible();

    await search.fill("");
    await expect(titles()).toHaveText(["Scrum planning", "Release notes", "Archivist"]);
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath("agents-search-cleared-1280.png"),
    });
  } finally {
    await alice.close();
  }
});

test("the query survives a reload through the page's address, / focuses the box instead of opening the Dispatch-wide search dialog, and Control+K still opens that dialog", async ({
  browser,
}) => {
  await seed();

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openAgents(page);
    const search = page.getByRole("searchbox", { name: "Search agents" });
    await search.fill("scrum");
    await expect(shownAgentRows(page).locator("h2")).toHaveText(["Scrum planning"]);
    expect(new URL(page.url()).searchParams.get("q")).toBe("scrum");

    await page.reload();
    await expect(page.getByRole("searchbox", { name: "Search agents" })).toHaveValue("scrum");
    await expect(shownAgentRows(page).locator("h2")).toHaveText(["Scrum planning"]);

    await page.locator("body").focus();
    await page.keyboard.press("/");
    await expect(page.getByRole("searchbox", { name: "Search agents" })).toBeFocused();
    await expect(page.getByRole("searchbox", { name: "Search agents" })).toHaveValue("scrum");
    await expect(page.getByRole("dialog", { name: "Search" })).toHaveCount(0);
    await page.keyboard.press(`${await modKey(page)}+k`);
    await expect(page.getByRole("dialog", { name: "Search" })).toBeVisible();
  } finally {
    await alice.close();
  }
});

const stale: FakeSession = {
  capabilities: ["aside"],
  dir: "/workspaces/ledger",
  last_seen: Date.now() - 45 * 60_000,
  machine_id: "ledger-host",
  roles: [],
  session_id: "ledger-session",
  title: "Ledger reconciler",
};
const silent: FakeSession = {
  capabilities: ["aside"],
  dir: "/workspaces/quiet",
  machine_id: "quiet-host",
  roles: [],
  session_id: "quiet-session",
  title: "Quiet watcher",
};

test("a search shows a matching session a group the reader closed holds, and clearing it hands the groups back as they were", async ({
  browser,
}) => {
  await seed();
  await setLiveSessions([scrum, release, archivist, stale, silent]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openAgents(page);
    const titles = shownAgentRows(page).locator("h2");
    const idle = agentGroupToggle(page, "idle");
    const quiet = agentGroupToggle(page, "quiet");
    await expect(titles).toHaveText([
      "Scrum planning",
      "Release notes",
      "Archivist",
      "Quiet watcher",
      "Ledger reconciler",
    ]);
    await toggleAgentGroup(page, "idle");
    await toggleAgentGroup(page, "quiet");
    await expect(agentRow(page, stale.session_id)).toHaveCount(0);
    await expect(titles).toHaveText(["Scrum planning", "Release notes", "Archivist"]);

    const search = page.getByRole("searchbox", { name: "Search agents" });
    await search.fill("ledger");
    await expect(titles).toHaveText(["Ledger reconciler"]);
    await expect(quiet).toHaveAttribute("aria-expanded", "true");
    await search.fill("quiet-host");
    await expect(titles).toHaveText(["Quiet watcher"]);

    await search.fill("");
    await expect(titles).toHaveText(["Scrum planning", "Release notes", "Archivist"]);
    await expect(idle).toHaveAttribute("aria-expanded", "false");
    await expect(quiet).toHaveAttribute("aria-expanded", "false");
    await expect(agentRow(page, stale.session_id)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("a ?machine= no live session reports hides every row honestly, and the Machine control it is shown in clears it", async ({
  browser,
}) => {
  await seed();

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents?machine=ended-host");
    await expect(page.getByRole("heading", { name: "Agents", level: 1 })).toBeVisible();
    await openAgentFilters(page);
    const machine = agentFilter(page, "machine");
    const titles = shownAgentRows(page).locator("h2");

    await expect(machine).toHaveText("Machineended-host");
    await expect(titles).toHaveText([]);
    await expect(page.getByText("No agent matches these filters.")).toBeVisible();

    await pickAgentFilter(page, "machine", "ended-host");
    await expect(titles).toHaveText(["Scrum planning", "Release notes", "Archivist"]);
    expect(new URL(page.url()).searchParams.get("machine")).toBeNull();
  } finally {
    await alice.close();
  }
});
