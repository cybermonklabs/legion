/** @stack real the reader nobody signed in, where the stubbed layer's page is always signed in
 *  because its recording answers /auth/whoami */
import { expect, test } from "./test";

test.use({ signedIn: false });

test("an anonymous user is sent to Google sign-in", async ({ browser }) => {
  const context = await browser.newContext();
  const page = await context.newPage();

  await page.goto("/");

  await expect(page.getByRole("link", { name: "Sign in with Google" })).toHaveAttribute(
    "href",
    "/auth/start?next=%2F"
  );

  await context.close();
});
