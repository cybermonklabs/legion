/** @stack real Ask back in one press: each row's question back is a comment the server records on
 *  the ask, which stays open. */

import { getAsk, requestApproval, withOpenedAsk } from "./api";
import { asTester, seedProject, seedSurface, type Seeded, type Surface } from "./ask-card";
import { drawer, peekTrigger } from "./inbox-drawer";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * On an ask that offers options - a question with options, and an approval request - the main
 * half of the card's split button reads Ask back while no option is picked, and one press sends
 * what the answer box holds as a question back: a reply on the ask, which stays open and waits on
 * the agent. Picking an option makes it Answer, the menu holds no Ask back, and an empty box
 * refuses. On an ask with no options the main half reads Answer. The card is the same on every
 * surface that draws it, so each row runs on four of them - the Inbox's reading column, the
 * Inbox's drawer, the issue page's Conversation and a document's margin - at 1280 px and 390 px.
 *
 * At the commit before the change these rows fail: with no option picked the main half reads
 * Answer, and Ask back is an item of the menu.
 */

/** The surfaces of the check, as `ask-card.ts` names them. */
const CHECKED: readonly Surface[] = ["reading pane", "inbox row", "conversation", "margin"];

/** The widths of the check. */
const WIDTHS = [1280, 390] as const;

/** Opens `surface` at `width` and answers the card of `askId` it draws. Below 1280 px the Inbox
 *  page draws the card in its reading view, the one place it draws there. */
async function openCard(
  page: Page,
  surface: Surface,
  seeded: Pick<Seeded, "issueKey">,
  askId: string,
  width: number
): Promise<Locator> {
  await page.setViewportSize({ height: 900, width });
  const selector = `[data-ask-card="${askId}"]`;
  switch (surface) {
    case "reading pane":
      await page.goto(`/?item=${askId}`);
      break;
    case "inbox row": {
      await page.goto("/agents");
      await peekTrigger(page).click();
      const card = drawer(page).locator(selector);
      await expect(card).toBeVisible();
      return card;
    }
    case "conversation":
      await page.goto(`/issues/${seeded.issueKey}/conversation`);
      break;
    default:
      await page.goto(`/issues/${seeded.issueKey}/spec`);
  }
  const card = page.locator(`${selector} >> visible=true`).first();
  await expect(card).toBeVisible();
  return card;
}

/** One press of Ask back on `card`: its action reads Ask back with nothing picked, refuses an
 *  empty box, holds no Ask back in its menu, and sends `question` as a reply on the ask, which
 *  stays open and waits on the agent; then picking `option` makes the action Answer. */
async function askBackInOnePress(
  page: Page,
  card: Locator,
  askId: string,
  question: string,
  option: RegExp
): Promise<void> {
  const action = card.locator("[data-ask-action]");
  await expect(action).toHaveText("Ask back");
  await expect(action).toBeDisabled();
  await card.locator("[data-ask-menu-button]").click();
  await expect(page.locator("[data-ask-menu]")).toBeVisible();
  await expect(page.locator('[data-ask-menu] [data-ask-menu-item="ask-back"]')).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(page.locator("[data-ask-menu]")).toHaveCount(0);

  await card.locator("[data-ask-answer]").fill(question);
  await expect(action).toBeEnabled();
  await action.click();
  await expect
    .poll(async () => {
      const read = await getAsk(askId);
      return {
        bodies: (read.replies ?? []).map((reply) => reply.body),
        state: read.ask.state,
        waiting: read.ask.waiting_on,
      };
    })
    .toEqual({ bodies: [question], state: "open", waiting: "agent" });
  await expect(card.locator("[data-ask-answer]")).toHaveValue("");

  await card.getByRole("radio", { name: option }).check();
  await expect(action).toHaveText("Answer");
}

for (const width of WIDTHS) {
  for (const surface of CHECKED) {
    test(`on the ${surface} at ${width} px a question with options asks back in one press until an option is picked`, async ({
      browser,
    }) => {
      await seedProject();
      const seeded = await seedSurface(surface);
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        const card = await openCard(page, surface, seeded, seeded.askId, width);
        await askBackInOnePress(page, card, seeded.askId, "Which ledger moves first?", /^Run it first/);
      } finally {
        await alice.close();
      }
    });
  }

  test(`in the Inbox's reading column at ${width} px an approval request asks back in one press until Approve is picked`, async ({
    browser,
  }) => {
    await seedProject();
    const seeded = await seedSurface("conversation");
    const request = withOpenedAsk(await requestApproval(seeded.artifactId, {}, asTester));
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const card = await openCard(page, "reading pane", seeded, request.ask.id, width);
      await askBackInOnePress(page, card, request.ask.id, "Which section changed?", /^Approve/);
    } finally {
      await alice.close();
    }
  });

  test(`in the Inbox's reading column at ${width} px a question with no options keeps Answer`, async ({
    browser,
  }) => {
    await seedProject();
    const seeded = await seedSurface("reading pane", { options: [] });
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const card = await openCard(page, "reading pane", seeded, seeded.askId, width);
      await expect(card.locator("[data-ask-action]")).toHaveText("Answer");
      await card.locator("[data-ask-menu-button]").click();
      await expect(page.locator('[data-ask-menu] [data-ask-menu-item="ask-back"]')).toBeVisible();
    } finally {
      await alice.close();
    }
  });
}
