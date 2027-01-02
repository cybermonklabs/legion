/** @stack real The server records the answers; the case lets the later reads of a request's documents get no answer, then lets them through. */
import { createIssue, createIssueArtifact, createProject, getArtifact, requestApproval, withOpenedAsk } from "./api";
import { afterPress, expectFocus } from "./held-press";
import { askControls } from "./inbox-pane";
import { expect, type Page, type Route, test } from "./test";
import { asUser } from "./users";

const STALE_MS = 31_000;
const session = { actor: { id: "e2e-session", kind: "session" }, as: "agent" } as const;
const OLD = "Could not refresh this document, so it may have a newer version. You can review it once it refreshes.";

for (const which of ["the document shown", "another document of the request"] as const) {
  for (const written of [false, true]) {
    // SLOW(>=2s): a loaded read goes stale after 30 s, and its next read fails in all its tries.
    test(`own Inbox hold, ${which}: a later read that gets no answer holds ${written ? "the send of a reason already written" : "Request changes"}, says why in sight, sends nothing, and lets Approve go; a read that succeeds lets it go`, async ({ browser }) => {
      test.setTimeout(150_000);
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Hang the lanterns" });
      const checks = await createIssueArtifact(issue.key, { content: "# Verification\n\nOne check.\n", name: "verification.md" });
      const { ask } = withOpenedAsk(await requestApproval(issue.primary_artifact_id, { include_verification: true }, session));
      const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1280 } });
      try {
        const page: Page = await context.newPage();
        const id = which === "the document shown" ? issue.primary_artifact_id : checks.artifact.id;
        const state = { failed: 0, out: false };
        await page.route(
          (url) => url.pathname === `/api/v1/artifacts/${id}`,
          async (route: Route) => {
            if (!state.out || route.request().method() !== "GET") return route.fallback();
            state.failed += 1;
            return route.abort("connectionrefused");
          }
        );
        const sent: string[] = [];
        page.on("request", (request) => {
          const { pathname } = new URL(request.url());
          if (request.method() !== "GET" && (pathname.includes(ask.id) || pathname.includes("/reviews"))) sent.push(`${request.method()} ${pathname}`);
        });
        await page.goto("/");
        const card = await askControls(page, ask.id);
        const changes = card.getByRole("button", { exact: true, name: "Request changes" });
        const approve = card.getByRole("button", { exact: true, name: "Approve" });
        const reason = card.getByRole("textbox", { exact: true, name: "Reason (required)" });
        const send = card.getByRole("button", { exact: true, name: "Send request for changes" });
        await expect(changes).toBeVisible();
        await expect(changes).not.toHaveAttribute("aria-disabled", "true");
        if (written) {
          await changes.press("Enter");
          await expect(reason).toBeFocused();
          await page.keyboard.type("Name the rollback step.");
        } else await changes.focus();
        await page.waitForTimeout(STALE_MS);
        state.out = true;
        await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange", { bubbles: true })));
        await expect.poll(() => state.failed, { message: "the later read failed in all its tries", timeout: 20_000 }).toBeGreaterThanOrEqual(3);

        const held = written ? send : changes;
        await expect(held, "STEP it is held").toHaveAttribute("aria-disabled", "true");
        await expect(held, "STEP it is not disabled natively").not.toHaveAttribute("disabled", "");
        const why = card.getByText(OLD, { exact: true }).filter({ visible: true });
        await expect(why.first(), "STEP the reason stands on the screen").toBeInViewport();
        await expectFocus(written ? reason : changes, { message: "STEP the failed read leaves the focus where it was", timeout: 2000 });
        if (written) await page.keyboard.press("Control+Enter");
        else await page.keyboard.press("Enter");
        await afterPress(page);
        await held.click({ force: true });
        await page.waitForTimeout(1500);
        expect(sent, "STEP nothing is sent").toEqual([]);
        if (written) await expect(reason, "STEP the reason stays").toHaveValue("Name the rollback step.");
        else {
          await expect(reason, "STEP no reason is asked for").toHaveCount(0);
          await expect(approve, "STEP Approve is not held").not.toHaveAttribute("aria-disabled", "true");
        }

        state.out = false;
        await card.page().getByRole("button", { exact: true, name: "Retry" }).filter({ visible: true }).first().press("Enter");
        await expect(held, "STEP a read that succeeds lets it go").not.toHaveAttribute("aria-disabled", "true");
        await expect(why).toHaveCount(0);
        if (!written) {
          await changes.press("Enter");
          await expect(reason).toBeFocused();
          await page.keyboard.type("Name the rollback step.");
        } else await reason.focus();
        await page.keyboard.press("Control+Enter");
        await expect.poll(async () => (await getArtifact(issue.primary_artifact_id, { login: "alice" })).approval?.state, { message: "STEP the request for changes is recorded" }).toBe("changes_requested");
        expect(sent, "STEP it is sent once").toHaveLength(1);
      } finally {
        await context.close();
      }
    });
  }
}
