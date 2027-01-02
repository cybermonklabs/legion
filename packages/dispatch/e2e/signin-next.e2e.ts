/** @stack real The server signs the reader in and redirects to the ask named in the sign-in link. */
import { createAsk, createIssue, createProject, devSignInPath } from "./api";
import { keepTodaysConversation } from "./conversation-option";
import { keepTodaysIssuePage } from "./issue-page-option";
import { expect, test } from "./test";

test.use({ signedIn: false });

// SLOW(>=2s): Signs in through a full navigation before the issue and ask load.
test("sign-in returns a signed-out reader to their ask", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Deployment", assignee: "alice" });
  const question = "Can we deploy the update?";
  const ask = await createAsk(issue.key, { question });
  const address = `/issues/${issue.key}/asks/${ask.id}?source=push%26email`;

  await page.route(
    (url) => url.pathname === "/auth/start",
    async (route) => {
      const start = new URL(route.request().url());
      const dev = new URL(devSignInPath("alice"), start);
      const next = start.searchParams.get("next");
      if (next !== null) dev.searchParams.set("next", next);
      await route.fulfill({ status: 302, headers: { location: dev.href } });
    }
  );
  await keepTodaysConversation(page.context(), "alice");
  await keepTodaysIssuePage(page.context(), "alice");
  await page.goto(address);
  await Promise.all([
    page.waitForResponse((response) => new URL(response.url()).pathname === "/auth/_dev/signin"),
    page.getByRole("link", { name: "Sign in with Google" }).click(),
  ]);
  await expect(page).toHaveURL(address);
  await expect(page.getByTestId("main-content").getByTestId(`ask-${ask.id}`)).toContainText(
    question
  );
});
