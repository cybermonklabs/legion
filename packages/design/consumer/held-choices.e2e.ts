import { expect, test } from "@playwright/test";
import { choiceLabel, openPage, seriousAxeFindings } from "./rows";

const HELD = [
  ["radio", "In a week"],
  ["radio", "In a month"],
  ["checkbox", "Read issues"],
  ["checkbox", "Write issues"],
  ["switch", "Live"],
] as const;

test("a held radio, checkbox or switch takes the focus, and no press, Space or Enter", async ({
  page,
}) => {
  await openPage(page, {
    hash: "held-choices",
    heading: "Held choices",
    scheme: "light",
    width: 1440,
  });
  const status = page.getByRole("status");
  const untouched = "Presses: 0. Changes: 0. Sent: 0.";
  for (const [role, name] of HELD) {
    const control = page.getByRole(role, { exact: true, name });
    const checked = await control.getAttribute("aria-checked");
    await choiceLabel(page, name).click({ force: true });
    await expect(status, `a press on the label of ${name}`).toHaveText(untouched);
    await control.click({ force: true });
    await expect(status, `a press on ${name}`).toHaveText(untouched);
    await control.focus();
    for (const key of ["Space", "Enter"]) {
      await expect(control, `the focus on ${name} before ${key}`).toBeFocused();
      await page.keyboard.press(key);
      await expect(status, `${key} on ${name}`).toHaveText(untouched);
    }
    await expect(control).toHaveAttribute("aria-checked", checked ?? "");
  }
  const free = page.getByRole("checkbox", { name: "Free" });
  await free.click();
  await expect(status).toHaveText("Presses: 1. Changes: 1. Sent: 0.");
  await page.keyboard.press("Enter");
  await expect(status).toHaveText("Presses: 1. Changes: 1. Sent: 1.");
  expect(await seriousAxeFindings(page)).toEqual([]);
});

test("a held or a disabled radio, checkbox or switch is pale, and a free one is not", async ({
  page,
}) => {
  await openPage(page, {
    hash: "held-choices",
    heading: "Held choices",
    scheme: "light",
    width: 1440,
  });
  for (const [role, name, opacity] of [
    ["radio", "In a week", "0.6"],
    ["checkbox", "Read issues", "0.6"],
    ["switch", "Live", "0.6"],
    ["radio", "For a year", "0.6"],
    ["checkbox", "Archive", "0.6"],
    ["switch", "Paused", "0.6"],
    ["checkbox", "Free", "1"],
  ] as const) {
    await expect(page.getByRole(role, { exact: true, name }), name).toHaveCSS("opacity", opacity);
  }
});
