import { expect, type Page } from "./test";

export async function settingsDrawn(page: Page): Promise<void> {
  const main = page.getByRole("main");
  await expect(
    main.getByRole("heading", { exact: true, name: "Sign-ins" }),
    "Settings did not draw the sign-ins"
  ).toBeVisible();
  await expect(
    main.getByRole("link", { exact: true, name: "Sign in again" }),
    "Settings did not draw the GitHub account"
  ).toBeVisible();
  await expect(main.getByText(/^Loading /), "a section of Settings still loads").toHaveCount(0);
}
