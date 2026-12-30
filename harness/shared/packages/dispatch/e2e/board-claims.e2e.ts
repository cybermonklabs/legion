/** @stack real issue claims, agent tokens and the live-session list are the server's; the
 *  Unclaimed column follows its claim reads and its session list */
import { setListsState, setLiveSessions } from "./agents";
import { claimIssue, createIssue, createProject, getIssue, mintAgentToken } from "./api";
import { expect, test } from "./test";

test("Unclaimed keeps free cards during refill and follows a holder ending without an issue event", async ({
  page,
}) => {
  const project = "CLAIMS";
  const holder = { session_id: "board-claim-holder", title: "Claim holder" };
  await createProject({ key: project, name: "Unclaimed Board visibility" });
  const free = await createIssue({ project, title: "Free card" });
  const held = await createIssue({ project, title: "Held card" });
  const token = await mintAgentToken("board-claim", "alice");
  await setLiveSessions([holder]);
  await claimIssue(held.key, {
    actor: { id: holder.session_id, kind: "session" },
    as: "agent",
    token,
  });
  const previousSequence = (await getIssue(held.key)).last_seq;

  await setListsState("refilling", { retryAfterSeconds: 1 });
  await page.addInitScript(() => {
    localStorage.setItem("dispatch.project.issue-view:alice", "board");
    window.__dispatchAgentRegistryPollMs = 250;
  });
  await page.goto(`/projects/${project}/issues?unclaimed=1`);
  const board = page.getByRole("region", { name: "Project board", exact: true });
  const triage = board.getByRole("region", { name: "Triage", exact: true });
  const freeCard = triage.getByRole("article", { name: `${free.key} Free card` });
  const heldCard = triage.getByRole("article", { name: `${held.key} Held card` });
  const warning = page.getByTestId("unclaimed-unchecked");
  const count = triage.getByTestId("board-column-header");
  await expect(freeCard).toBeVisible();
  await expect(heldCard).toHaveCount(0);
  await expect(count).toHaveText(/1$/);
  await expect(warning).toContainText("The agent list is refilling");

  await setListsState("ok");
  await expect(warning).toHaveCount(0);
  await expect(heldCard).toHaveCount(0);
  await setLiveSessions([]);
  await expect(heldCard).toBeVisible();
  await expect(freeCard).toBeVisible();
  await expect(count).toHaveText(/2$/);
  expect((await getIssue(held.key)).last_seq).toBe(previousSequence);
});
