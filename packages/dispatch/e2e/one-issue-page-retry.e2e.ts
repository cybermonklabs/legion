/** @stack real the issue and its written spec are seeded through the API; the coverage read is the
 *  one the case refuses and then holds */
import { createIssue, createProject } from "./api";
import { expect, test } from "./test";

const SPEC = [
  "## Requirements",
  "",
  ":::requirement{#r-one}",
  "The one statement.",
  ":::",
  "",
].join("\n");

// SLOW(>=2s): one load of the Spec tab with its coverage read refused, then a held Retry.
test("a refused coverage read of the written Spec offers Retry, which asks once while it is out, keeps the focus, and takes the line away once the read answers", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "RETRY", name: "Retry on the Spec" });
  const issue = await createIssue({ project: "RETRY", spec: SPEC, title: "A refused coverage" });
  const coverage = `/api/v1/issues/${issue.key}/coverage`;
  let asked = 0;
  let refuse = true;
  const held = Promise.withResolvers<void>();
  await page.route(
    (url) => url.pathname === coverage,
    async (route) => {
      asked += 1;
      if (refuse) {
        await route.fulfill({
          json: { code: "INTERNAL", error: "coverage unavailable" },
          status: 500,
        });
        return;
      }
      await held.promise;
      await route.continue();
    }
  );

  await page.goto(`/issues/${issue.key}/spec?conversation=tree&issue_page=new`);
  const panel = page.locator("#issue-spec-panel");
  const line = panel.getByText("Could not load the requirement coverage.", { exact: true });
  await expect(line, "the refused coverage read is not said on the Spec tab").toBeVisible();
  const retry = panel.getByRole("button", { exact: true, name: "Retry" });
  await expect(retry, "the refused coverage read offers no Retry").toBeVisible();

  refuse = false;
  const before = asked;
  await retry.focus();
  await page.keyboard.press("Enter");
  await expect.poll(() => asked, { message: "Retry asked nothing" }).toBe(before + 1);
  await expect(retry, "Retry does not say it is unavailable while its read is out").toHaveAttribute(
    "aria-disabled",
    "true"
  );
  await page.keyboard.press("Enter");
  await expect(retry, "Retry lost the focus while its read was out").toBeFocused();
  expect(asked, "Retry asked again while its read was out").toBe(before + 1);

  held.resolve();
  await expect(line, "the line stayed after the coverage read answered").toHaveCount(0);
});
