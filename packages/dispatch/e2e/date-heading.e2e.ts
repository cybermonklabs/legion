/** @stack real the Decisions view reads a stored question and the browser copies its Date */
import { createAsk, createIssue, createProject } from "./api";
import { viewPanel } from "./issue-views";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): Open the Decisions view and copy the question in two signed-in browser contexts.
test("an open question heading shows the reader's time and copies the written instant", async ({
  browser,
}) => {
  const written = "2026-03-08T03:30:00-04:00";
  const question = `Can the handoff start at [${written}](dispatch-time:${written})?`;
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Handoff time" });
  const ask = await createAsk(issue.key, { question });
  expect(ask.question).toBe(question);

  const readers = [
    { timezoneId: "America/Los_Angeles", label: "3/7/2026, 11:30:00 PM PST" },
    { timezoneId: "Asia/Tokyo", label: "3/8/2026, 4:30:00 PM GMT+9" },
  ];
  for (const { label, timezoneId } of readers) {
    const context = await asUser(browser, "alice", { locale: "en-US", timezoneId });
    try {
      await context.grantPermissions(["clipboard-read", "clipboard-write"]);
      const page = await context.newPage();
      await page.goto(`/issues/${issue.key}/decisions`);
      const heading = viewPanel(page, "Decisions")
        .getByRole("region", { name: "Open questions" })
        .getByRole("link", { name: /^Can the handoff start at /u });
      await expect(heading).toBeVisible();
      await expect(heading).toHaveAttribute("href", `/issues/${issue.key}/asks/${ask.id}`);
      await expect(heading, `open question heading in ${timezoneId}`).toHaveText(
        `Can the handoff start at ${label}?`
      );
      await expect(heading).toHaveAccessibleName(`Can the handoff start at ${label}?`);
      const time = heading.locator("time");
      await expect(time).toBeVisible();
      await expect(time).toHaveText(label);
      await expect(time).toHaveAttribute("title", label);
      await expect(time).toHaveAttribute("datetime", written);

      await heading.evaluate(async (element) => {
        await navigator.clipboard.writeText("Clipboard before copying the open question");
        const selection = document.getSelection();
        if (selection === null) throw new Error("Could not select the open question.");
        const range = document.createRange();
        range.selectNodeContents(element);
        selection.removeAllRanges();
        selection.addRange(range);
      });
      await page.keyboard.press("ControlOrMeta+C");
      const copy = await page.evaluate(async () => {
        const [item] = await navigator.clipboard.read();
        const html = item?.types.includes("text/html")
          ? await (await item.getType("text/html")).text()
          : "";
        const richTime = new DOMParser().parseFromString(html, "text/html").querySelector("time");
        return { plain: await navigator.clipboard.readText(), rich: richTime?.textContent };
      });
      expect(copy.plain).toBe(`Can the handoff start at ${written}?`);
      expect(copy.rich).toBe(written);
    } finally {
      await context.close();
    }
  }
});
