/** @stack stub
 *  The search palette as the page draws one fixed answer: the control that opens it and the
 *  focus it hands back, the touch targets and the width a phone gives its rows, the lines it
 *  writes when it has nothing to list, and the group each owner row names.
 *
 *  Each reads what the browser does, so each runs against a recording rather than against a
 *  harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). The rows whose claim is
 *  what the index found - the grouped hits, their marks, an ask hit's answer, and the two routes
 *  a hit opens - stayed in `search.e2e.ts`, with the keyboard-hints row, which is read in the
 *  desktop and the phone configurations at once.
 */
import { expect } from "@playwright/test";

import { answerAsk, createAsk, createIssue, createProject } from "./api";
import { modKey } from "./keyboard-palette";
import {
  openSearchFromRail,
  searchable,
  searchSession,
  searchTerm,
  seedSearchFixture,
} from "./search";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    request: "GET //stub/api/v1/search?q=conversation",
    row: "each palette group is named by its owner row",
  },
  {
    project: "stub",
    request: "GET //stub/api/v1/search?q=zzqqxx",
    row: "no results and short queries are stated, not silent",
  },
  {
    project: "stub",
    request: "GET //stub/api/v1/search?q=astrolabe",
    row: "the rail Search control opens the palette and Escape returns focus to it",
  },
  {
    project: "stub-phone",
    request: "GET //stub/api/v1/search?q=astrolabe",
    row: "phone search rows are at least 44px, do not overflow, and a comment result opens Conversation @phone @phone-only",
  },
  {
    project: "stub-phone",
    request:
      "POST //stub/api/v1/search-records/39b0877a-9a1c-49d9-af22-e4ab623f4c8b/opened-hits body:d827a102ce8b5feef78c657cd57e02bd3af683acab5b5abfc7c1a5c500b84b09",
    row: "phone search rows are at least 44px, do not overflow, and a comment result opens Conversation @phone @phone-only",
  }
);

const ownerSearchTerm = "conversation";

const test = stubbed(async () => ({
  ...(await seedSearchFixture()),
  hits: 3,
  missing: "zzqqxx",
}));

test.use({ abortsUnanswered });

const phoneTest = stubbed(async () => {
  const fixture = await seedSearchFixture();
  const ask = await createAsk(
    fixture.firstIssueKey,
    {
      options: [{ label: "On the chart table" }, { label: "In the captain's cabin" }],
      question: "Where does the astrolabe live between voyages?",
    },
    searchSession
  );
  await answerAsk(ask.id, {
    expected_edited_at: null,
    selected: ["On the chart table"],
    text: "Keep the astrolabe on the chart table during every crossing, and recalibrate its rete against the meridian at local noon whenever the sky is clear enough to take a clean sighting. Log each reading beside the dead-reckoning position in the ship's book, note the observer and the instrument's serial number, and send any drift larger than half a degree to the instrument maker before the next voyage leaves port.",
  });
  return fixture;
});

const groupTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Conversation view" });
  await searchable(ownerSearchTerm, "issue", issue.key);
  return { issue: issue.key };
});

test("the rail Search control opens the palette and Escape returns focus to it", async ({
  page,
  scene,
}, testInfo) => {
  await openSearchFromRail(page, false);

  const dialog = page.getByRole("dialog", { name: "Search" });
  const search = page.getByRole("combobox", { name: "Search" });
  await expect(dialog).toBeVisible();
  await expect(search).toBeFocused();
  await search.fill(searchTerm);
  await expect(dialog.getByRole("option")).toHaveCount(scene.hits);
  await page.screenshot({
    fullPage: true,
    path: testInfo.outputPath(`search-palette-${testInfo.project.name}.png`),
  });

  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(page.getByRole("button", { name: /^search/i })).toBeFocused();
});

phoneTest(
  "phone search rows are at least 44px, do not overflow, and a comment result opens Conversation @phone @phone-only",
  async ({ page, scene }) => {
    await openSearchFromRail(page, true);
    await page.getByRole("combobox", { name: "Search" }).fill(searchTerm);

    const dialog = page.getByRole("dialog", { name: "Search" });
    const options = dialog.getByRole("option");
    const touchTargets = async (count: number, list: string) => {
      for (let index = 0; index < count; index += 1) {
        const box = await options.nth(index).boundingBox();
        expect(box, `${list} option ${index} has a layout box`).not.toBeNull();
        expect(
          box?.height ?? 0,
          `${list} option ${index} is a touch target`
        ).toBeGreaterThanOrEqual(44);
      }
      expect(
        await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)
      ).toBe(true);
    };
    const compactRows = 3;
    await expect(options).toHaveCount(compactRows);
    await expect(options.last()).toHaveAccessibleName("Show all 4 hits");
    await expect(dialog.getByRole("option", { name: /^ask / })).toHaveCount(0);
    await touchTargets(compactRows, "compact");

    await options.last().tap();
    const hits = 4;
    await expect(options).toHaveCount(hits);
    await expect(dialog.getByRole("option", { name: /^issue / })).toHaveCount(1);
    await expect(dialog.getByRole("option", { name: /^ask / })).toContainText(
      "Chose On the chart table"
    );
    await touchTargets(hits, "full");
    await dialog.getByRole("option", { name: /^comment / }).click();
    await expect(page).toHaveURL(
      new RegExp(`/issues/${scene.commentIssueKey}/comments/${scene.commentID}$`)
    );
    const conversation = page.getByRole("region", { name: "Conversation" });
    await expect(conversation).toBeVisible();
    const thread = page.getByRole("dialog", { name: "Thread" });
    await expect(thread.getByText("Move the astrolabe diagram.")).toBeVisible();
    await thread.getByRole("button", { name: "Back" }).click();
    await expect(thread).toHaveCount(0);
    await expect(
      conversation.locator(`li[data-turn="comment:${scene.commentID}"][aria-current="true"]`)
    ).toContainText("Move the astrolabe diagram.");
    await expect(page.getByTestId("margin-sheet")).not.toContainText("Move the astrolabe diagram.");
  }
);

test("no results and short queries are stated, not silent", async ({ page, scene }) => {
  await openSearchFromRail(page, false);
  const search = page.getByRole("combobox", { name: "Search" });

  await search.fill("a");
  await expect(page.getByText("Type at least 2 characters")).toBeVisible();
  await search.fill(scene.missing);
  await expect(page.getByText(`No results for "${scene.missing}"`)).toBeVisible();
});

groupTest("each palette group is named by its owner row", async ({ page, scene }) => {
  await page.goto("/");
  await expect(page.getByRole("button", { name: /^search/i })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  await page.getByRole("combobox", { name: "Search" }).fill(ownerSearchTerm);
  const group = page.getByRole("group", { name: new RegExp(`^${scene.issue}: `) });
  await expect(group).toBeVisible();
  await expect(group.getByRole("option").first()).toBeVisible();
  const row = page.locator(`[id="search-group-issue:${scene.issue}"]`);
  await expect(row).toHaveAttribute("aria-hidden", "true");
  await expect(page.getByRole("group", { name: new RegExp(`^${scene.issue}: `) })).toHaveCount(1);
});
