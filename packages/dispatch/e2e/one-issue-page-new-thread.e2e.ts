/** @stack real the issue and twelve live agents are written through the API */

import type { Locator } from "@playwright/test";

import { MESSAGE_WORDS } from "../web/src/features/issue-threads/message-words";
import { listedSession, setLiveSessions } from "./agents";
import { createIssue, createProject } from "./api";
import { expect, test } from "./test";
import { asUser } from "./users";

function cutOutline(option: Locator): Promise<string[]> {
  return option.evaluate((element) => {
    const list = element.closest('[role="listbox"]');
    if (list === null) throw new Error("the option stands in no list");
    const style = getComputedStyle(element);
    if (style.outlineStyle === "none") return ["nothing read: the option draws no outline"];
    const reach = Number.parseFloat(style.outlineWidth) + Number.parseFloat(style.outlineOffset);
    const box = element.getBoundingClientRect();
    const edge = list.getBoundingClientRect();
    const left = edge.left + list.clientLeft;
    const top = edge.top + list.clientTop;
    const cuts = {
      bottom: box.bottom + reach - (top + list.clientHeight),
      left: left - (box.left - reach),
      right: box.right + reach - (left + list.clientWidth),
      top: top - (box.top - reach),
    };
    return Object.entries(cuts).flatMap(([side, cut]) =>
      cut > 0.5 ? [`${element.textContent}: ${cut.toFixed(1)} px cut off at the ${side}`] : []
    );
  });
}

// SLOW(>=2s): a sign-in and a load of Threads, on which the keyboard goes through twelve agents.
test("New thread's list of agents scrolls, presses none of its two-line rows together, and shows the whole outline of the agent that has the keyboard", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", title: "Twelve agents to choose from" });
  const sessions = Array.from({ length: 12 }, (_, at) => ({
    ...listedSession(`session-${at}`, `Agent ${at}`),
    roles: [],
  }));
  await setLiveSessions(sessions);
  const alice = await asUser(browser, "alice", { viewport: { height: 900, width: 1280 } });
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${key}/threads?conversation=tree&issue_page=new`);
    await page.getByRole("button", { exact: true, name: "New thread" }).click();
    const pane = page.locator("[data-issue-threads-new]");
    await pane.getByRole("button", { exact: true, name: MESSAGE_WORDS.message }).click();
    const list = pane.locator("[data-new-thread]").getByRole("listbox");
    await expect
      .poll(() => list.getByRole("option").count(), { message: "New thread's agents" })
      .toBeGreaterThanOrEqual(sessions.length);
    const { read, scrolls, squeezed } = await list.evaluate((element) => {
      const squeezed: string[] = [];
      let read = 0;
      for (const option of element.querySelectorAll('[role="option"]')) {
        const row = option.getBoundingClientRect();
        for (const line of option.querySelectorAll("[data-author-text]")) {
          read += 1;
          const words = line.getBoundingClientRect();
          if (words.top < row.top || words.bottom > row.bottom) {
            squeezed.push(
              `${line.textContent}: ${words.top - row.top} to ${words.bottom - row.top} px of a row of ${row.height} px`
            );
          }
        }
      }
      return { read, scrolls: element.scrollHeight > element.clientHeight, squeezed };
    });
    expect(read, "UNKNOWN: no row of the list draws a line of words").toBeGreaterThan(0);
    expect(squeezed).toEqual([]);
    expect(scrolls, "UNKNOWN: the list has room for every agent").toBe(true);

    const options = list.getByRole("option");
    const filter = pane.getByRole("combobox", {
      exact: true,
      name: MESSAGE_WORDS.agent_filter,
    });
    const cuts: string[] = [];
    await filter.focus();
    for (const option of await options.all()) {
      await page.keyboard.press("Tab");
      await expect(option, "Tab left the order of the agents").toBeFocused();
      cuts.push(...(await cutOutline(option)));
    }
    await filter.fill("Agent 7");
    await expect(options, "the filter leaves other agents than Agent 7").toHaveCount(1);
    await filter.press("Tab");
    await expect(options, "Tab from the filter missed the one agent left").toBeFocused();
    cuts.push(...(await cutOutline(options)).map((cut) => `alone, ${cut}`));
    expect(cuts).toEqual([]);
  } finally {
    await alice.close();
  }
});
