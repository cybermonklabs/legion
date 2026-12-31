/** @stack real the bar files an issue through a run of the server's planner, and the notice it
 *  leaves names the issue and undoes it */
import { getSentMessages, plannerSession, resetFakeEnvoy, setLiveSessions } from "./agents";
import {
  createIssue,
  createProject,
  getIssue,
  listIssueMessages,
  listIssues,
  setNewIssueSettings,
} from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { setModelRules } from "./fake-model-helpers";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const words = "the sextant rota is nowhere written down";

const title = "Write down the sextant rota";

const written = JSON.stringify({ spec: "The rota lives in nobody's head.", title });

async function configure(settings: { label: string; session: string }): Promise<void> {
  try {
    await setNewIssueSettings(settings);
  } catch (error) {
    if (!(error instanceof Error) || !/failed: (404|410)/.test(error.message)) {
      throw error;
    }
  }
}

const label = "from-the-bar";
const session = sessionIds.planner;

function bar(page: Page): Locator {
  return page.getByRole("dialog", { name: "Search" });
}

function offer(page: Page): Locator {
  return bar(page).getByRole("option", { name: `File as a new issue in CORE: ${words}` });
}

async function typeWords(page: Page): Promise<void> {
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Hull plating/ })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press("/");
  await expect(bar(page)).toBeVisible();
  await page.getByRole("combobox", { name: "Search" }).fill(words);
  await expect(bar(page).getByText(`No results for "${words}"`)).toBeVisible();
}

async function filedIssue(): Promise<string> {
  const made = (await listIssues("CORE")).filter((issue) => issue.title !== "Hull plating survey");
  expect(made).toHaveLength(1);
  return made[0]?.key ?? "";
}

test.beforeEach(async () => {
  await resetFakeEnvoy();
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Hull plating survey" });
});

// SLOW(>=2s): the run writes the title and the spec, files the issue, labels and routes it
test("the bar offers unmatched words as a new issue, and one Enter files it with the words the agent wrote @phone", async ({
  browser,
}) => {
  test.skip(
    process.env.DISPATCH_E2E_MODELS !== "fake",
    "the agent writes the title and the spec of a new issue: DISPATCH_E2E_MODELS=fake"
  );
  await setLiveSessions([plannerSession]);
  await configure({ label, session });
  await setDecisions({ picks: { "parent:$0": "none" }, yes: [] });
  await setModelRules([{ reply: { text: written } }]);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await typeWords(page);

    await expect(offer(page)).toBeVisible();
    expect(await listIssues("CORE")).toHaveLength(1);

    await offer(page).click();
    const notice = page.getByTestId("going-filing");
    await expect(bar(page), "the bar once the issue is filed").toBeHidden();
    await expect(notice, "the page's notice of the filed issue").toContainText("Filed");

    const key = await filedIssue();
    await expect(notice).toContainText(key);
    const issue = await getIssue(key);
    expect(issue.title).toBe(title);
    expect(issue.parent).toBeNull();
    expect(issue.labels).toEqual([label]);
    expect(issue.route).toBe(`session:${session}`);
    expect((issue.artifacts ?? []).map((artifact) => artifact.name)).not.toContain(
      "verification.md"
    );
    expect(
      await listIssueMessages(key),
      "the first message a new issue no longer writes"
    ).toHaveLength(0);
    expect(await getSentMessages(), "the messages sent to any session").toHaveLength(0);

    await notice.getByRole("button", { name: "Undo" }).click();
    await expect(notice).toContainText("closed it again");
    await expect.poll(async () => (await getIssue(key)).status).toBe("done");
  } finally {
    await context.close();
  }
});

test("a filing that names no session still files the issue, and sends no first message @phone", async ({
  browser,
}) => {
  test.skip(
    process.env.DISPATCH_E2E_MODELS !== "fake",
    "the agent writes the title and the spec of a new issue: DISPATCH_E2E_MODELS=fake"
  );
  await setLiveSessions([plannerSession]);
  await configure({ label, session: "" });
  await setDecisions({ picks: { "parent:$0": "none" }, yes: [] });
  await setModelRules([{ reply: { text: written } }]);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await typeWords(page);
    await offer(page).click();
    await expect(page.getByTestId("going-filing")).toContainText("Filed");

    const key = await filedIssue();
    expect((await getIssue(key)).route).toBeNull();
    expect(await getSentMessages()).toHaveLength(0);
  } finally {
    await context.close();
  }
});
