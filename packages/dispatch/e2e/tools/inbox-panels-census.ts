import type { Locator, Page } from "@playwright/test";
import { expect } from "@playwright/test";
import { openDisplayMenu, shutDisplayMenu } from "../filters";
import { openFilterFields, pressDone, showPhoneOptions } from "../inbox-filter";
import { openField } from "../inbox-view";
import { setExpanded, settledState } from "../settled";

function fieldNames(panel: Locator): Promise<string[]> {
  return panel
    .getByRole("button", { name: /^Filter by / })
    .evaluateAll((buttons) =>
      buttons.map((button) => (button.getAttribute("aria-label") ?? "").replace(/^Filter by /, ""))
    );
}

async function readFilter(page: Page) {
  const panel = await openFilterFields(page);
  await expect(panel.getByRole("button", { name: "Filter by priority" })).toBeVisible();
  const names = await fieldNames(panel);
  const fields: Record<string, string[]> = {};
  for (const name of names) {
    const list = await openField(page, name);
    const options = list.getByRole("option");
    if (name === "assignee") {
      await expect(options.filter({ hasText: "alice" })).toHaveCount(1);
    }
    await expect(options.first()).toBeVisible();
    fields[name] = await options.evaluateAll((rows) =>
      rows.map((row) =>
        (row.getAttribute("aria-label") ?? row.textContent ?? "")
          .replace(/, (?:you(?:, )?)?\d+ rows?$/, "")
          .replace(/, you$/, "")
          .trim()
      )
    );
    await page.keyboard.press("Escape");
    await expect(list).toHaveCount(0);
  }
  await page.keyboard.press("Escape");
  await expect(panel).toHaveCount(0);
  return fields;
}

export async function readInboxViewSections(view: Locator) {
  const compact = view.getByRole("group", { name: "List", exact: true });
  const flat = view.locator("legend").filter({ hasText: /^Sort by$/ });
  const shape = await settledState("how View presents its sections", [
    ["fields", compact],
    ["flat", flat],
  ]);
  const sections: Record<string, Array<{ label: string; value: string }>> = {};
  const headings =
    shape === "fields"
      ? await view
          .locator("[data-view-section]")
          .evaluateAll((rows) => rows.map((row) => row.getAttribute("aria-label") ?? ""))
      : await view.locator("legend").allTextContents();
  for (const heading of headings) {
    const trigger = view.getByRole("button", { exact: true, name: heading });
    if (shape === "fields") await setExpanded(heading, trigger, "open");
    const choices = view.getByRole("group", { exact: true, name: heading }).getByRole("radio");
    await expect(choices.first(), heading).toHaveCount(1);
    sections[heading] = await choices.evaluateAll((radios) =>
      radios.flatMap((radio) =>
        radio instanceof HTMLInputElement
          ? [
              {
                label: [...(radio.labels ?? [])]
                  .map((label) => label.textContent?.trim() ?? "")
                  .join(" "),
                value: radio.value,
              },
            ]
          : []
      )
    );
    if (shape === "fields") await setExpanded(heading, trigger, "shut");
  }
  return sections;
}

async function readView(page: Page) {
  await showPhoneOptions(page);
  const sections = await readInboxViewSections(await openDisplayMenu(page));
  await shutDisplayMenu(page);
  return sections;
}

export async function readInboxPanels(page: Page) {
  const filters = await readFilter(page);
  const view = await readView(page);
  await pressDone(page, "done");
  const doneFilters = await readFilter(page);
  await pressDone(page, "inbox");
  return { doneFilters, filters, view };
}
