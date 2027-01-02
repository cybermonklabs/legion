/** @stack real The command bar on an issue whose claim a live session of the fake Envoy holds: the
 *  fast tier offers no line that sends the words to that session at once. */
import { getSentMessages, plannerSession, resetFakeEnvoy, setLiveSessions } from "./agents";
import { claimIssue, createIssue, createProject, mintAgentToken } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { bar, box, openBar } from "./going-plan-helpers";
import { expect, test } from "./test";

const WORDS = "write up the rota and say who is on call";

test("on an issue a live session holds, the bar offers no line that sends the words to it, and nothing is sent", async ({
  page,
}) => {
  await resetFakeEnvoy();
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", title: "The watch rota" });
  await setLiveSessions([plannerSession]);
  const token = await mintAgentToken("going-fast-tier", "alice");
  await claimIssue(key, {
    actor: {
      id: plannerSession.session_id,
      kind: "session",
      origin: { session_title: plannerSession.title },
    },
    as: "agent",
    token,
  });
  await setDecisions({ picks: {}, yes: [] });
  await page.goto(`/issues/${key}`);
  await expect(page.getByRole("heading", { name: "The watch rota" })).toBeVisible();

  await openBar(page);
  const line = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === "/api/v2/going-lines"
  );
  await box(page).fill(WORDS);
  expect((await line).ok(), "the server's line for the words").toBe(true);
  await expect(bar(page).getByRole("option").first(), "the bar's first row").toBeVisible();
  await page.waitForTimeout(1_000);
  await expect(
    bar(page).getByRole("option", { name: /agent on/u }),
    "a line that sends the words to the issue's agent"
  ).toHaveCount(0);
  expect(await getSentMessages(), "the messages the fake Envoy got").toEqual([]);
});
