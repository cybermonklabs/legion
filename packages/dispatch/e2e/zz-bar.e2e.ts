/** @stack real A probe of the bar of a phone with the button that opens the open agents. */
import { setLiveSessions } from "./agents";
import { setDefaultFont } from "./default-font";
import { sessionIds } from "./session-ids";
import { expect, test } from "./test";
import { asUser } from "./users";
import { workspaceSessions } from "./workspace";

test("probe: the bar of a phone with Open agents", async ({ browser }) => {
  test.setTimeout(240_000);
  await setLiveSessions(
    workspaceSessions.filter((agent) => agent.session_id === sessionIds.planner)
  );
  for (const font of [16, 32]) {
    const context = await asUser(browser, "alice", { hasTouch: true });
    const page = await context.newPage();
    await page.setViewportSize({ height: 844, width: 1024 });
    await page.goto(`/agents/${sessionIds.planner}/live`);
    const opener = page.getByRole("button", { exact: true, name: "Open agents" });
    await expect(opener).toBeVisible();
    if (font !== 16) await setDefaultFont(page, font);
    for (const width of [280, 320, 390, 768, 1024]) {
      await page.setViewportSize({ height: 844, width });
      await page.waitForTimeout(800);
      const seen = await opener.evaluate((at) => {
        const bar = at.closest("header");
        if (bar === null) return null;
        const box = (element: Element) => {
          const { height, left, right, top } = element.getBoundingClientRect();
          return [left, top, right, height].map((value) => Math.round(value * 10) / 10);
        };
        return {
          bar: box(bar),
          controls: [...bar.querySelectorAll("a, button")].map((control) => [
            (control.getAttribute("aria-label") ?? control.textContent ?? "").slice(0, 16),
            ...box(control),
          ]),
          overflow: bar.scrollWidth - bar.clientWidth,
          page: document.documentElement.scrollWidth - document.documentElement.clientWidth,
        };
      });
      console.log("BAR", JSON.stringify({ font, width, ...seen }));
      const picture = await page.locator("header").first().screenshot();
      console.log("BARPNG", font, width, picture.toString("base64"));
    }
    await context.close();
  }
});
