/** @stack real unresponsive, takeable and a second agent's refusal are server decisions */
import { ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS } from "@legion/contracts";

import { agentRow, setLiveSessions, setSessionLastSeen, setSessionState } from "./agents";
import {
  claimIssue,
  createIssue,
  createProject,
  getIssue,
  mintAgentToken,
  patchIssue,
} from "./api";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

const ROLE = "claim-stalled-role";
const holder = {
  session_id: "claim-stalled-session",
  title: "Stalled holder",
  roles: [ROLE],
  machine_id: "box-1",
  dir: "/srv/stalled",
};
const taker = { session_id: "claim-taker-session", title: "Second agent" };
const freedHolder = {
  session_id: "claim-freed-session",
  title: "Holder whose claim came free",
  machine_id: "box-1",
  dir: "/srv/freed",
};

async function seedClaim(title: string): Promise<{ issueKey: string; token: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title });
  const token = await mintAgentToken("claim-unresponsive", "alice");
  await setLiveSessions([holder, taker]);
  await claimIssue(issue.key, {
    actor: { id: holder.session_id, kind: "session", origin: { session_title: holder.title } },
    as: "agent",
    token,
  });
  return { issueKey: issue.key, token };
}

async function stall(msAgo: number): Promise<number> {
  const lastSeen = Math.floor((Date.now() - msAgo) / 10) * 10;
  await setSessionLastSeen(holder.session_id, lastSeen);
  await setSessionState(holder.session_id, "unresponsive");
  return lastSeen;
}

async function expectInstant(locator: Locator, want: number, what: string) {
  await expect(locator).toBeVisible();
  await expect
    .poll(async () => Date.parse((await locator.getAttribute("datetime")) ?? ""), {
      message: `${what} names the moment ${new Date(want).toISOString()}`,
    })
    .toBe(want);
}

test("an unresponsive holder keeps its claim: the issue page says unresponsive since its last heartbeat and names when it becomes takeable, and a second agent is refused", async ({
  browser,
}) => {
  const { issueKey, token } = await seedClaim("Worked by a stalled session");
  const freed = await createIssue({
    project: "CORE",
    title: "Claimed by a holder long gone quiet",
  });
  await setLiveSessions([holder, taker, freedHolder]);
  await claimIssue(freed.key, {
    actor: {
      id: freedHolder.session_id,
      kind: "session",
      origin: { session_title: freedHolder.title },
    },
    as: "agent",
    token,
  });
  await setSessionLastSeen(
    freedHolder.session_id,
    Date.now() - (ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS + 60_000)
  );
  await setSessionState(freedHolder.session_id, "unresponsive");
  const lastSeen = await stall(6 * 60_000);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issueKey}`);
    const chip = page.getByTestId("issue-claim");
    const stalled = page.getByTestId("issue-claim-unresponsive");
    await expect(stalled).toBeVisible();
    await expect(page.getByTestId("issue-claim-lapsed")).toHaveCount(0);
    await expect(chip).toHaveAttribute("title", /missed its heartbeats without ending/);
    await expect(stalled).toContainText("unresponsive since");
    await expectInstant(
      stalled.getByTestId("issue-claim-unresponsive-since").locator("time"),
      lastSeen,
      "the issue page's unresponsive-since time"
    );
    await expectInstant(
      stalled.getByTestId("issue-claim-takeable").locator("time"),
      lastSeen + ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS,
      "the issue page's takeable-at time"
    );
    await expect(chip.locator(`[data-agent-name="${holder.session_id}"]`)).toHaveAttribute(
      "data-agent-state",
      "unresponsive"
    );

    const pickable = await createIssue({ project: "CORE", title: "Nobody's to pick up" });
    await page.goto("/projects/CORE/issues?unclaimed=1");
    await expect(
      page
        .getByRole("table", { name: "Project issues table" })
        .locator(`[data-issue-row="${pickable.key}"]`)
    ).toHaveCount(1);
    await expect(page.locator("[data-issue-row]").filter({ hasText: freed.key })).toHaveCount(1);
    await expect(page.getByTestId("unclaimed-unchecked")).toHaveCount(0);
    await expect(page.locator("[data-issue-row]").filter({ hasText: issueKey })).toHaveCount(0);

    await expect(
      claimIssue(issueKey, {
        actor: { id: taker.session_id, kind: "session", origin: { session_title: taker.title } },
        as: "agent",
        token,
      })
    ).rejects.toThrow(/409 .*unresponsive since/s);
  } finally {
    await alice.close();
  }
});

test("an unresponsive holder past its takeable moment reads takeable now, is listed as unclaimed, and a second agent's claim is granted", async ({
  browser,
}) => {
  const { issueKey, token } = await seedClaim("Stalled past the claim's grace");
  await stall(ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS + 60_000);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issueKey}`);
    const chip = page.getByTestId("issue-claim");
    const stalled = page.getByTestId("issue-claim-unresponsive");
    await expect(stalled).toContainText("unresponsive since");
    await expect(stalled.getByTestId("issue-claim-takeable")).toHaveText(", takeable now");
    await expect(page.getByTestId("issue-claim-lapsed")).toHaveCount(0);
    await expect(chip).toHaveAttribute("title", /another agent may take it now/);
    await expect(chip.locator(`[data-agent-name="${holder.session_id}"]`)).toHaveAttribute(
      "data-agent-state",
      "unresponsive"
    );

    await page.goto("/projects/CORE/issues?unclaimed=1");
    await expect(page.getByTestId("unclaimed-unchecked")).toHaveCount(0);
    await expect(page.locator("[data-issue-row]").filter({ hasText: issueKey })).toHaveCount(1);

    const taken = await claimIssue(issueKey, {
      actor: { id: taker.session_id, kind: "session", origin: { session_title: taker.title } },
      as: "agent",
      token,
    });
    expect(taken.claim?.actor.id).toBe(taker.session_id);
  } finally {
    await alice.close();
  }
});

test("the Agents page lists an unresponsive claim holder as unresponsive since its last heartbeat", async ({
  browser,
}) => {
  await seedClaim("Worked by a session the Agents page lists");
  const lastSeen = await stall(6 * 60_000);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    await expect(page.getByRole("heading", { level: 1, name: "Agents" })).toBeVisible();
    const row = agentRow(page, holder.session_id);
    await expect(row).toBeVisible();
    const note = row.getByTestId("agent-unresponsive");
    await expect(note).toBeVisible();
    await expect(note).toContainText("Unresponsive");
    await expectInstant(
      note.locator("time"),
      lastSeen,
      "the agents page's unresponsive-since time"
    );
    await expect(note).toHaveAttribute("title", /It has not ended/);
    await expect(row.getByRole("img", { name: "Unresponsive" })).toHaveCount(1);
    await expect(row.getByRole("img", { name: "Not running" })).toHaveCount(0);
    await expect(agentRow(page, taker.session_id).getByTestId("agent-unresponsive")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("a route to an unresponsive session, and to a role it holds, reads holder_unresponsive and still reached", async ({
  browser,
}) => {
  await seedClaim("Worked by a session two routes point at");
  const direct = await createIssue({ project: "CORE", title: "Addressed to the stalled session" });
  const byRole = await createIssue({ project: "CORE", title: "Waiting on whoever holds the role" });
  await patchIssue(direct.key, { route: `session:${holder.session_id}` });
  await patchIssue(byRole.key, { route: `role:${ROLE}` });
  await stall(6 * 60_000);

  const alice = await asUser(browser, "alice");
  try {
    for (const key of [direct.key, byRole.key]) {
      await expect.poll(async () => (await getIssue(key)).route_status).toBe("holder_unresponsive");
      expect((await getIssue(key)).route_holder).toBe(holder.session_id);

      const page = await alice.newPage();
      await page.goto(`/issues/${key}`);
      const marker = page.getByTestId("issue-route-unresponsive");
      await expect(marker).toBeVisible();
      await expect(marker).toContainText("Unresponsive, still reached");
      await expect(marker).toHaveAttribute("title", /waits until it answers/);
      await expect(page.getByTestId("issue-details-route-unreachable")).toHaveCount(0);
      await expect(page.getByTestId("issue-route-unknown")).toHaveCount(0);
      await page.close();
    }
  } finally {
    await alice.close();
  }
});
