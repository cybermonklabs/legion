/** @stack real The Issues page sends no request on a timer while its reader leaves it idle, also with a claim held by a live session. */
import { setLiveSessions } from "./agents";
import { claimIssue, createIssue, createProject, mintAgentToken, patchIssue } from "./api";
import { untilQuiet } from "./issues-list-page";
import { expect, test } from "./test";

test.use({ signedIn: "bob" });

const shellInboxPoll = "GET /api/v1/credential-requests";
const notShellInboxPoll = (line: string) => line.split("?")[0] !== shellInboxPoll;

// SLOW(>=2s): it leaves the page idle for 40 seconds, more than two rounds of a 15-second poll.
test("an Issues page left idle for 40 seconds with a claim held by a live session sends no request but the shell's credential-request poll, and a live event still reads the list", async ({
  page,
}) => {
  test.setTimeout(120_000);
  const holder = { session_id: "issues-idle-holder", title: "Idle holder" };
  await createProject({ key: "AA", name: "Alpha" });
  const free = await createIssue({ project: "AA", title: "Nobody works on this one" });
  const held = await createIssue({ project: "AA", title: "A session holds this claim" });
  const token = await mintAgentToken("issues-idle", "alice");
  await setLiveSessions([holder]);
  try {
    await claimIssue(held.key, {
      actor: { id: holder.session_id, kind: "session" },
      as: "agent",
      token,
    });
    const sent: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      sent.push(`${request.method()} ${url.pathname}${url.search}`);
    });
    page.on("websocket", (socket) => sent.push(`WEBSOCKET ${new URL(socket.url()).pathname}`));
    await page.goto("/issues");
    const heldRow = page.locator(`tr[data-issue-row="${held.key}"]`);
    await expect(heldRow.getByTestId("issue-claim")).toBeVisible();
    await expect(page.locator(`tr[data-issue-row="${free.key}"]`)).toBeVisible();
    await untilQuiet(() => sent.length, 2_000);

    const idleFrom = sent.length;
    await page.waitForTimeout(40_000);
    expect(
      sent.slice(idleFrom).filter(notShellInboxPoll),
      "the requests of 40 idle seconds"
    ).toEqual([]);

    await patchIssue(free.key, { title: "Renamed after the quiet" });
    await expect(page.locator(`tr[data-issue-row="${free.key}"]`)).toContainText(
      "Renamed after the quiet"
    );
    expect(
      sent.slice(idleFrom).some((line) => line.startsWith("GET /api/v2/issues")),
      "the list read a live event sends"
    ).toBe(true);
  } finally {
    await setLiveSessions([]);
  }
});
