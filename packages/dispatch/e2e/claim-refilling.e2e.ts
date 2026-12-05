/** @stack real the claim's lapse is the server's judgement against the agent list */
import { setListsState, setLiveSessions } from "./agents";
import { claimIssue, createIssue, createProject, mintAgentToken } from "./api";
import { pickFilterOption } from "./filters";
import { expect, test } from "./test";
import { asUser } from "./users";

// A session's claim lapses when its session is no longer running, and the claim chip and the
// issues table's Claimed by filter - its "Nobody or lapsed" value, which `?unclaimed=1` also
// sets - judge that against the live agent list. A list the Envoy listener refuses as
// refilling (ENVOY_REFILLING) says nothing of whether the holder is gone, so neither view may
// call the claim lapsed from it: the chip says it could not check, and the filter keeps the
// claim as held and says why. A complete list that does not name the holder is the one answer
// that lapses the claim, which the second test shows, picking the value in the column itself.
//
// Dispatch passes the listener's `Retry-After` on with that refusal, and the shared retry policy
// leaves a read that names a wait alone for it before each of its two retries, plus a random
// share of it again (`queryRetryDelay`, `web/src/api/query-client.ts`). At the real listener's 5 s
// a view's first refilling read says so up to 20 s after the page made it; the row's refilling
// list names `ROW_RETRY_AFTER_SECONDS` instead (`setListsState`), so up to 4 s, and
// `REFILL_TIMEOUT` is an upper bound with a margin. agent-list-refilling.e2e.ts pins that Dispatch
// passes the listener's own 5 on.

const holder = { session_id: "claim-refill-session", title: "Claim refill holder" };
const REFILLING = "The agent list is refilling. Try again in a moment.";
const ROW_RETRY_AFTER_SECONDS = 1;
const REFILL_TIMEOUT = 20_000;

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

// SLOW(>=2s): the chip read before and after the agent list starts refilling, each a page load
// that waits on the list's state, then the issues table under the Claimed by filter.
// @pr: A refilling agent list must never lapse a claim: the chip and the Claimed by filter both read the live list, and both are wrong if this breaks.
test("a refilling agent list never lapses a session's claim on the chip or in the Claimed by filter @pr", async ({
  browser,
}) => {
  test.setTimeout(90_000);
  const key = await seedSessionClaim();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${key}`);
    const chip = page.getByTestId("issue-claim");
    // The chip's help is its tooltip, which the keyboard focus opens and holds open.
    const help = page.getByRole("tooltip");
    await chip.focus();
    await expect(help).toContainText(/^Claimed /);
    await expect(help).not.toContainText("no longer running");

    await setListsState("refilling", { retryAfterSeconds: ROW_RETRY_AFTER_SECONDS });
    await page.reload();
    await expect(page.getByTestId("issue-header").getByTestId("agent-list-refilling")).toHaveText(
      REFILLING,
      { timeout: REFILL_TIMEOUT }
    );
    await chip.focus();
    await expect(help).toContainText(
      /Couldn't check whether that session is still running: The agent list is refilling\. Try again in a moment\.$/,
      { timeout: REFILL_TIMEOUT }
    );
    await expect(help).not.toContainText("no longer running");

    await page.goto("/projects/CORE/issues?unclaimed=1");
    await expect(page.getByTestId("unclaimed-unchecked")).toHaveText(
      `Couldn't check which claims have lapsed, so every claim counts as held: ${REFILLING}`,
      { timeout: REFILL_TIMEOUT }
    );
    await expect(
      page.getByRole("table", { name: "Project issues table" }).locator(`[data-issue-row="${key}"]`)
    ).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("a complete agent list without the holder lapses its claim on the chip and in the Claimed by filter", async ({
  browser,
}) => {
  const key = await seedSessionClaim();
  await setLiveSessions([]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${key}`);
    await page.getByTestId("issue-claim").focus();
    await expect(page.getByRole("tooltip")).toContainText("no longer running");
    // Picked in the column, not through the link's parameter: the same rule, one place.
    await page.goto("/projects/CORE/issues");
    await pickFilterOption(page, "Claimed by", "Nobody or lapsed");
    await expect(page).toHaveURL(/unclaimed=1/);
    await expect(
      page.getByRole("table", { name: "Project issues table" }).locator(`[data-issue-row="${key}"]`)
    ).toHaveCount(1);
    await expect(page.getByTestId("unclaimed-unchecked")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});
