/** @stack real the issue the server seeded and the next build it announces, read by today's
 *  Conversation tab */
import { createIssue, createProject } from "./api";
import { serveNextBuild, updateBanner } from "./foot-floats";
import { expect, test } from "./test";
import { asUser } from "./users";

const DESKTOP = { height: 900, width: 1440 } as const;

const READER = "alice";

// SLOW(>=2s): the seeded page loads, and its viewport is resized until its foot meets the
// docked composer.
// If this test fails because it is brittle, delete it.
test("today's docked composer lifts nothing at the foot of a short wide window", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "DOCK", name: "Today's docked composer" });
  const { key } = await createIssue({
    force: true,
    project: "DOCK",
    title: "Today's page in a window whose foot meets its composer",
  });
  const context = await asUser(browser, READER);
  try {
    const page = await context.newPage();
    await serveNextBuild(page);
    await page.setViewportSize(DESKTOP);
    await page.goto(`/issues/${key}/conversation`);
    await page.evaluate(() => window.dispatchEvent(new Event("focus")));
    await expect(
      updateBanner(page),
      "today's Conversation tab shows no update banner"
    ).toBeVisible();
    const docked = page.getByRole("form", { name: "Comment composer" });
    await expect(docked, "today's Conversation tab draws no docked composer").toBeVisible();
    const bottomOf = async () => {
      const box = await docked.boundingBox();
      return box === null ? Number.NaN : Math.round(box.y + box.height);
    };
    let bottom = await bottomOf();
    for (
      let tries = 0;
      tries < 3 && Math.abs((page.viewportSize()?.height ?? 0) - bottom) > 1;
      tries++
    ) {
      expect(bottom, "the docked composer's foot is not on a desktop screen").toBeLessThan(
        DESKTOP.height
      );
      await page.setViewportSize({ height: bottom, width: DESKTOP.width });
      await expect
        .poll(bottomOf, { message: "the docked composer moved on the resize" })
        .toBeGreaterThan(0);
      bottom = await bottomOf();
    }
    expect(
      Math.abs((page.viewportSize()?.height ?? 0) - bottom),
      "the window's foot never met the docked composer's bottom edge"
    ).toBeLessThanOrEqual(1);
    const inset = () =>
      updateBanner(page).evaluate((banner) =>
        getComputedStyle(banner).getPropertyValue("--foot-layer-inset")
      );
    await page.evaluate(
      () => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)))
    );
    expect(
      await inset(),
      `today's docked composer published a foot inset at ${DESKTOP.width}x${bottom}`
    ).toBe("0px");
  } finally {
    await context.close();
  }
});
