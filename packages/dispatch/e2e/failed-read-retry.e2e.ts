/** @stack real a failed read and a refused one draw the same line, and only the first has a Retry */
import { createProject, createProjectDocument } from "./api";
import { expect, test } from "./test";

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
  await page.route(`**/api/v1/projects/CORE/artifacts/${artifact.slug}`, (route) =>
    route.fulfill({ json: { error: "no" }, status })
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
