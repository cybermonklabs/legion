import type { Locator, Page } from "@playwright/test";

export const settingsOf = (project: string): string => `/projects/${project}/settings`;

export function settingValue(page: Page, label: string): Locator {
  return page.locator(`dt:text-is("${label}") + dd`);
}

export async function typeSetting(page: Page, label: string, typed: string): Promise<void> {
  const value = settingValue(page, label);
  const field = value.getByRole("textbox", { exact: true, name: label });
  if ((await field.count()) === 0) {
    await value.getByRole("button", { exact: true, name: `Edit ${label}` }).click();
  }
  await field.fill(typed);
  await value.getByRole("button", { exact: true, name: "Save" }).click();
}

export function repositoriesOf(page: Page): Locator {
  return page.getByRole("region", { exact: true, name: "Architecture repositories" });
}

export function repositoryRow(page: Page, repo: string): Locator {
  return repositoriesOf(page).getByRole("row", { exact: true, name: repo });
}

export async function typeRepository(page: Page, repo: string, branch = "main"): Promise<Locator> {
  const dialog = page.getByRole("dialog", { exact: true, name: "Add a repository" });
  if ((await dialog.count()) === 0) {
    await repositoriesOf(page)
      .getByRole("button", { exact: true, name: "Add a repository" })
      .click();
  }
  await dialog.getByRole("textbox", { exact: true, name: "Repository" }).fill(repo);
  await dialog.getByRole("textbox", { exact: true, name: "Branch" }).fill(branch);
  await dialog.getByRole("button", { exact: true, name: "Add" }).click();
  return dialog;
}
