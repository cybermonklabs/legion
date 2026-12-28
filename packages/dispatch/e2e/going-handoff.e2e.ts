/** @stack real the hand-off row is offered only while a live session holds the issue's claim, and
 *  approving it is a message the fake Envoy records */
import { getSentMessages, plannerSession, resetFakeEnvoy, setLiveSessions } from "./agents";
import { claimIssue, createIssue, createProject, mintAgentToken } from "./api";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const words = "write up the rota and say who is on call";

const session = plannerSession.session_id;
const holder = plannerSession.title;

function bar(page: Page): Locator {
  return page.getByRole("dialog", { name: "Search" });
}

function offer(page: Page, key: string): Locator {
  return bar(page).getByRole("option", { name: `Send this to the agent on ${key}` });
}

async function typeWords(page: Page, key: string): Promise<void> {
  await page.goto(`/issues/${key}`);
  await expect(page.getByRole("heading", { name: "The watch rota" })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press("/");
  await expect(bar(page)).toBeVisible();
  await page.getByRole("combobox", { name: "Search" }).fill(words);
  await expect(bar(page).getByRole("option").first()).toBeVisible();
}

async function seedIssue(claimed: boolean): Promise<string> {
  const issue = await createIssue({ project: "CORE", title: "The watch rota" });
  await setLiveSessions([plannerSession]);
  if (claimed) {
    const token = await mintAgentToken("going-handoff", "alice");
    await claimIssue(issue.key, {
      actor: { id: session, kind: "session", origin: { session_title: holder } },
      as: "agent",
      token,
    });
  }
  return issue.key;
}

test.beforeEach(async () => {
  await resetFakeEnvoy();
  await createProject({ key: "CORE", name: "Core" });
});

test("the bar offers the words to the agent on the issue, and only approving sends them @phone", async ({
  browser,
}) => {
  const key = await seedIssue(true);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await typeWords(page, key);

    await expect(offer(page, key)).toBeVisible();
    expect(await getSentMessages()).toHaveLength(0);

    await offer(page, key).click();

    await expect
      .poll(async () =>
        (await getSentMessages()).map((sent) => ({
          message: sent.message,
          target: sent.target_session,
        }))
      )
      .toEqual([{ message: `${key}: ${words}`, target: session }]);
    await expect(bar(page).getByTestId("search-send-to-agent-said")).toHaveText(
      `Sent to ${holder}, the agent on ${key}.`
    );
    await expect(offer(page, key)).toBeHidden();
  } finally {
    await context.close();
  }
});

test("on an issue no live session holds the action is absent @phone", async ({ browser }) => {
  const key = await seedIssue(false);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await typeWords(page, key);

    await expect(offer(page, key)).toBeHidden();
    expect(await getSentMessages()).toHaveLength(0);
  } finally {
    await context.close();
  }
});
