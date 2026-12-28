/** @stack real the claim's lapse is the server's judgement against the agent list */
import {
  holdPageClockWhen,
  setListsState,
  setLiveSessions,
  setSessionRecord,
  spendPageTimeUntil,
} from "./agents";
import { claimIssue, createIssue, createProject, mintAgentToken } from "./api";
import { pickFilterOption } from "./filters";
import { expect, test } from "./test";
import { asUser } from "./users";

const holder = { session_id: "claim-refill-session", title: "Claim refill holder" };
const REFILLING = "The agent list is refilling. Try again in a moment.";
const ROW_RETRY_AFTER_SECONDS = 1;

async function seedSessionClaim(): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Claimed while the list refills" });
  const token = await mintAgentToken("claim-refill", "alice");
  await setLiveSessions([holder]);
  await claimIssue(issue.key, {
    actor: { id: holder.session_id, kind: "session", origin: { session_title: holder.title } },
    as: "agent",
    token,
  });
  return issue.key;
}

// SLOW(>=2s): it seeds an issue a session claims through a minted token, signs in and makes three
test("a refilling agent list never lapses a session's claim on the chip or in the Claimed by filter", async ({
  browser,
}) => {
  const key = await seedSessionClaim();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    await page.goto(`/issues/${key}`);
    const chip = page.getByTestId("issue-claim");
    await expect(chip).toHaveAttribute("title", /Claimed /);
    await expect(chip).not.toHaveAttribute("title", /no longer running/);

    await setListsState("refilling", { retryAfterSeconds: ROW_RETRY_AFTER_SECONDS });
    await page.reload();
    const notice = page.getByTestId("issue-header").getByTestId("agent-list-refilling");
    await spendPageTimeUntil(page, () => notice.isVisible(), "the header's refilling notice shows");
    await expect(notice).toHaveText(REFILLING);
    await holdPageClockWhen(
      page,
      async () => ((await chip.getAttribute("title")) ?? "").includes(REFILLING),
      "the chip's title names the refilling list"
    );
    await expect(chip).toHaveAttribute(
      "title",
      /Couldn't check whether that session is still running: The agent list is refilling\. Try again in a moment\.$/
    );
    await expect(chip).not.toHaveAttribute("title", /no longer running/);

    await page.clock.resume();
    await page.goto("/projects/CORE/issues?unclaimed=1");
    const unchecked = page.getByTestId("unclaimed-unchecked");
    await holdPageClockWhen(page, () => unchecked.isVisible(), "the filter's note shows");
    await expect(unchecked).toHaveText(
      `Couldn't check which claims have lapsed, so every claim counts as held: ${REFILLING}`
    );
    await expect(
      page.getByRole("table", { name: "Project issues table" }).locator(`[data-issue-row="${key}"]`)
    ).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("the issue read and the table confirm a stopped holder", async ({ browser }) => {
  const key = await seedSessionClaim();
  const unclaimed = await createIssue({ project: "CORE", title: "Nobody holds this" });
  await setSessionRecord(holder.session_id, "absent");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${key}`);
    await expect(page.getByTestId("issue-claim")).toHaveAttribute("title", /no longer running/);
    await page.goto("/projects/CORE/issues");
    const table = page.getByRole("table", { name: "Project issues table" });
    const claimed = table.locator(`[data-issue-row="${key}"]`);
    await expect(claimed.getByTestId("issue-claim")).toHaveAttribute("title", /no longer running/);
    await pickFilterOption(page, "Claimed by", "Nobody or lapsed");
    await expect(page).toHaveURL(/unclaimed=1/);
    await expect(table.locator(`[data-issue-row="${unclaimed.key}"]`)).toBeVisible();
    await expect(claimed).toBeVisible();
    await expect(page.getByTestId("unclaimed-unchecked")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});
