/** @stack real the reader nobody signed in, while the stubbed smoke row's `whoami` builder
 *  answers `/auth/whoami` with a signed-in person */
import { expect, test } from "./test";

/**
 * The reader nobody signed in. The stubbed smoke row serves `smoke-whoami`, whose `whoami`
 * builder (`e2e/stub/answers/builders/whoami.ts`) answers `/auth/whoami` with the state's person.
 * The signed-in reader's empty Inbox is `smoke.stub.e2e.ts`.
 */

// Nobody is signed in here, Playwright's own context included. The row below opens a context of
// its own and so would never reach the default one, but the option is what says that this file's
// subject is the anonymous reader: a row added here must not inherit alice (e2e/test.ts).
test.use({ signedIn: false });

// @pr: Sign-in and tokens: the first thing an anonymous person meets, and the row the whole lane rests on.
test("an anonymous user is sent to Google sign-in @pr", async ({ browser }) => {
  const context = await browser.newContext();
  const page = await context.newPage();

  await page.goto("/");

  await expect(page.getByRole("link", { name: "Sign in with Google" })).toHaveAttribute(
    "href",
    "/auth/start"
  );

  await context.close();
});
