import { createAsk, createIssue, createProject } from "./api";
import { expect, test } from "./test";
import { asUser } from "./users";

test("probe: the room of the Threads bar's chip", async ({ browser }) => {
  test.setTimeout(240_000);
  await createProject({ key: "CHIP", name: "Chip" });
  const issue = await createIssue({ project: "CHIP", title: "A bar with room for one chip" });
  await createAsk(issue.key, { question: "Which window does the mirror replay?" });
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  await page.setViewportSize({ height: 900, width: 1280 });
  await page.goto(`/issues/${issue.key}/threads?threads=1&type=question`);
  await expect(page.getByRole("button", { exact: true, name: "New thread" })).toBeVisible();
  for (let width = 1200; width <= 1360; width += 4) {
    await page.setViewportSize({ height: 900, width });
    await page.waitForTimeout(250);
    const r = await page.evaluate(() => {
      const button = [...document.querySelectorAll("button")].find(
        (b) => (b.getAttribute("aria-label") ?? b.textContent ?? "").includes("New thread")
      );
      if (button === undefined) return "no button";
      let bar: HTMLElement | null = button.parentElement;
      while (bar !== null && bar.querySelector("input") === null) bar = bar.parentElement;
      const box = bar?.getBoundingClientRect();
      const sign = button.querySelector("svg, span")?.getBoundingClientRect();
      const ends = [...(bar?.querySelectorAll("button, input") ?? [])]
        .map((e) => [e.getAttribute("aria-label") ?? e.textContent ?? e.tagName, e.getBoundingClientRect()] as const)
        .filter(([, b]) => b.width > 0)
        .map(([n, b]) => `${n.trim().slice(0, 22)}@${b.left.toFixed(1)}-${b.right.toFixed(1)}`);
      return `bar ${box?.left.toFixed(1)}-${box?.right.toFixed(1)} over ${(bar?.scrollWidth ?? 0) - (bar?.clientWidth ?? 0)} button ${button.getBoundingClientRect().width.toFixed(2)} sign ${sign?.width.toFixed(2)} | ${ends.join(" ; ")}`;
    });
    console.log(`PROBE ${width} ${r}`);
  }
  await alice.close();
});
