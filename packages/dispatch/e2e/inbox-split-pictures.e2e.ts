/** @stack real
 *  The rows the Inbox lists are the server's open questions for the reader. */

import { writeFile } from "node:fs/promises";

import { createAsk, createIssue, createProject, patchIssue } from "./api";
import { nextFrames } from "./frames";
import { inboxList } from "./inbox-pane";
import { asSession } from "./inbox-threads";
import { showSidebar } from "./issue-threads-pages";
import { expect, test } from "./test";
import { asUser } from "./users";

const CASES = [
  { text: 16, width: 1024 },
  { text: 16, width: 1280 },
  { text: 16, width: 1440 },
  { text: 32, width: 1280 },
] as const;

// SLOW(>=2s): it seeds three questions and draws the Inbox at four window and text sizes.
test("with the sidebar open, the Inbox draws the list beside the reading pane where the window and its box hold both, and one column where they do not", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mirror catch-up after a restart" });
  await patchIssue(issue.key, { assignee: "alice" });
  for (const question of [
    "Which window does the mirror replay after a restart?",
    "Should each mirror keep a clock of its own?",
    "Is the ledger copy for the restart test rebuilt?",
  ]) {
    await createAsk(issue.key, { question }, asSession());
  }
  const alice = await asUser(browser, "alice");
  try {
    await showSidebar(alice, "alice");
    const page = await alice.newPage();
    for (const { text, width } of CASES) {
      const at = `${width} px of window at ${text} px text`;
      await page.setViewportSize({ height: 900, width });
      await page.goto("/");
      if (text !== 16) await page.addStyleTag({ content: `html { font-size: ${text}px }` });
      await expect(inboxList(page), `the Inbox at ${at}`).toBeVisible();
      await page.evaluate(() => document.fonts.ready);
      await nextFrames(page);
      const name = `inbox-${width}-${text}`;
      await page.screenshot({ path: testInfo.outputPath(`${name}.png`) });
      const seen = await page.evaluate(() => {
        const region = document.querySelector<HTMLElement>("section[aria-label='Inbox']");
        const root = document.scrollingElement ?? document.documentElement;
        return {
          box: Math.round(region?.parentElement?.getBoundingClientRect().width ?? 0),
          divider: document.querySelector("[data-testid='inbox-pane-divider']") !== null,
          pane: Math.round(
            document.querySelector("[data-testid='inbox-pane']")?.getBoundingClientRect().width ?? 0
          ),
          pageScrolls: root.scrollHeight > root.clientHeight + 1,
          past: [...(region?.querySelectorAll<HTMLElement>("*") ?? [])]
            .filter((each) => each.getBoundingClientRect().right > window.innerWidth + 1)
            .slice(0, 5)
            .map((each) => `${each.tagName} ${each.className}`.slice(0, 160)),
          phoneBar: document.querySelector("[data-inbox-phone-bar]") !== null,
          sideways: root.scrollWidth > root.clientWidth + 1,
          window: window.innerWidth,
        };
      });
      await writeFile(testInfo.outputPath(`${name}.json`), JSON.stringify(seen));
      expect.soft(seen.sideways, `the page does not scroll sideways at ${at}`).toBe(false);
      expect.soft(seen.past, `nothing of the Inbox passes the window's edge at ${at}`).toEqual([]);
      expect
        .soft(seen.divider, `the list beside the reading pane at ${at}`)
        .toBe(seen.box >= 832);
      expect.soft(seen.phoneBar, `one column at ${at}`).toBe(seen.box < 832);
    }
  } finally {
    await alice.close();
  }
});
