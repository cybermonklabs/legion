/** @stack real a failed read and a refused one draw the same line, only the first has a Retry, and it is one button on every page */
import { ANSWER_LINES } from "../web/src/features/issue-page/page-words";
import { createIssue, createProject, createProjectDocument, patchIssue } from "./api";
import { withIssuePage } from "./issue-page-option";
import { expectClearPresses } from "./press-areas";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): the page sends a failed read three times, half a second apart, before it says so.
test("a document that failed to load offers Retry, and one that Dispatch refuses does not", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const { artifact } = await createProjectDocument("CORE", {
    content: "# Runbook\n\nRestart it.\n",
    name: "Runbook",
  });
  let status = 503;
  await page.route(
    ({ pathname, searchParams }) =>
      pathname === "/api/v2/artifacts" &&
      searchParams.get("project") === "CORE" &&
      searchParams.get("slug") === artifact.slug,
    (route) => route.fulfill({ json: { error: "no" }, status })
  );
  await page.goto(`/projects/CORE/documents/${artifact.slug}`);
  const line = page.getByRole("alert").filter({ hasText: "Could not load this document." });
  const retry = line.getByRole("button", { name: "Retry" });
  await expect(retry).toBeVisible();

  status = 403;
  const refused = page.waitForResponse((response) => response.status() === 403);
  await retry.press("Enter");
  await refused;
  await expect(line).toBeVisible();
  await expect(retry).toHaveCount(0);
  await expect(page.locator("body")).not.toBeFocused();

  status = 503;
  await page.reload();
  await expect(retry).toBeVisible();
  await page.unrouteAll();
  await retry.click();
  await expect(page.getByRole("heading", { name: "Runbook" }).first()).toBeVisible();
});

// SLOW(>=2s): two pages at four sizes each send a failed read again before they say so.
test("Retry is the same text button on a page of the app and on an issue's page, with a clear 44 px press by touch", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const { artifact } = await createProjectDocument("CORE", {
    content: "# Runbook\n\nRestart it.\n",
    name: "Runbook",
  });
  const issue = await createIssue({ project: "CORE", title: "Rotate the certificate" });
  const places = [
    [`/projects/CORE/documents/${artifact.slug}`, "Could not load this document."],
    [`/issues/${issue.key}/activity`, ANSWER_LINES.history_unreadable],
  ] as const;
  for (const hasTouch of [false, true]) {
    for (const width of [390, 1440]) {
      const context = await asUser(browser, "alice", {
        hasTouch,
        viewport: { height: 900, width },
      });
      try {
        await withIssuePage(context, "alice");
        const page = await context.newPage();
        for (const read of [
          `**/api/v2/artifacts?project=CORE&*slug=${artifact.slug}*`,
          `**/api/v1/issues/${issue.key}/events?*`,
        ]) {
          await page.route(read, (route) => route.fulfill({ json: { error: "no" }, status: 503 }));
        }
        for (const [address, words] of places) {
          const where = `${address} at ${width} px${hasTouch ? " by touch" : ""}`;
          await page.goto(address);
          const line = page.getByText(words, { exact: true }).locator("..");
          const retry = line.getByRole("button", { name: "Retry" });
          await expect(retry, where).toBeVisible();
          await expect(retry, where).toHaveCSS("border-top-width", "0px");
          await expect(retry, where).toHaveCSS("text-decoration-line", "none");
          await expect(retry, where).toHaveCSS("font-size", "14px");
          if (hasTouch) await expectClearPresses(retry, where);
          else {
            expect((await retry.boundingBox())?.height, where).toBeCloseTo(20);
            await retry.hover();
            await expect(retry, where).toHaveCSS("text-decoration-line", "underline");
          }
        }
      } finally {
        await context.close();
      }
    }
  }
});

for (const drawn of ["the new", "today's"]) {
  // SLOW(>=2s): each failed read is sent three times, half a second apart, before the page says so.
  test(`an issue that Dispatch refuses after Retry puts the focus on Back to inbox, and comes back by itself after a live event and on the return to the tab, on ${drawn} issue page`, async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const { key } = await createIssue({ project: "CORE", spec: "The plan.", title: "Lanterns" });
    if (drawn === "the new") await withIssuePage(page.context(), "alice");
    let status = 503;
    const fail = () =>
      page.route(
        ({ pathname }) => pathname === `/api/v1/issues/${key}`,
        (route) => route.fulfill({ json: { error: "no" }, status })
      );
    await fail();
    await page.goto(`/issues/${key}`);
    const line = page.getByRole("alert").filter({ hasText: "Couldn't load this issue." });
    const retry = line.getByRole("button", { name: "Retry" });
    await expect(retry).toBeVisible();

    status = 403;
    await retry.press("Enter");
    await expect(retry).toHaveCount(0);
    await expect(line).toBeVisible();
    await expect(page.getByRole("link", { exact: true, name: "Back to inbox" })).toBeFocused();

    await page.unrouteAll();
    await patchIssue(key, { title: "More lanterns" });
    const title = `${key} · More lanterns · Dispatch`;
    await expect(page, "a live event reads the refused issue again").toHaveTitle(title);

    await fail();
    await page.reload();
    await expect(line).toBeVisible();
    await expect(retry).toHaveCount(0);
    await page.unrouteAll();
    await page.evaluate(() => window.dispatchEvent(new Event("visibilitychange")));
    await expect(page, "the return to the tab reads the refused issue again").toHaveTitle(title);
  });
}
