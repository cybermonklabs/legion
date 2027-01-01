/** @stack real A picked option clears before sending, so words alone go as a reply and record no
 *  answer; and the person who answered takes the answer back, which opens the ask again, tells the
 *  asker's session, and marks the answer taken back in the history and the answer ledger. */

import { getSentMessages } from "./agents";
import { getAsk, listMyAnswers } from "./api";
import { type Seeded, type Surface, seedProject, seedSurface, TESTER } from "./ask-card";
import { DONE, inboxRow, openAnswered } from "./inbox-pane";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const WIDTHS = [1280, 390] as const;

const SURFACES: readonly Surface[] = ["reading pane", "conversation"];

async function openCard(
  page: Page,
  surface: Surface,
  seeded: Pick<Seeded, "askId" | "issueKey">,
  width: number
): Promise<Locator> {
  await page.setViewportSize({ height: 900, width });
  await page.goto(
    surface === "reading pane"
      ? `/?item=${seeded.askId}`
      : `/issues/${seeded.issueKey}/conversation`
  );
  const card = page.locator(`[data-ask-card="${seeded.askId}"] >> visible=true`).first();
  await expect(card).toBeVisible();
  return card;
}

const TAKE_BACK_SURFACES = ["the conversation", "Done"] as const;

type TakeBackSurface = (typeof TAKE_BACK_SURFACES)[number];

async function openAnsweredCard(
  page: Page,
  where: TakeBackSurface,
  seeded: Pick<Seeded, "askId" | "issueKey">,
  width: number
): Promise<Locator> {
  await page.setViewportSize({ height: 900, width });
  if (where === "Done") {
    await openAnswered(page, seeded.askId);
  } else {
    await page.goto(`/issues/${seeded.issueKey}/conversation`);
  }
  const card = reopenedCard(page, where, seeded.askId, "answered");
  await expect(card).toBeVisible();
  return card;
}

function reopenedCard(
  page: Page,
  where: TakeBackSurface,
  askId: string,
  state: "answered" | "open" = "open"
): Locator {
  const holder =
    where === "Done"
      ? "data-answer-card"
      : state === "answered"
        ? "data-ask-record"
        : "data-ask-card";
  return page.locator(`[${holder}="${askId}"] >> visible=true`).first();
}

interface RelayedFrame {
  readonly event?: {
    readonly payload?: { readonly id?: string; readonly withdrawn_answer?: unknown };
    readonly type?: string;
  };
}

function takesBack(payload: string, askId: string): boolean {
  let frame: RelayedFrame;
  try {
    frame = JSON.parse(payload) as RelayedFrame;
  } catch {
    return false;
  }
  const event = frame.event;
  return (
    event?.type === "ask.opened" &&
    event.payload?.id === askId &&
    event.payload.withdrawn_answer !== undefined
  );
}

async function withdrawalsTo(session: string, askId: string): Promise<number> {
  return (await getSentMessages()).filter(
    (send) =>
      send.target_session === session &&
      typeof send.payload === "string" &&
      takesBack(send.payload, askId)
  ).length;
}

for (const width of WIDTHS) {
  for (const surface of SURFACES) {
    test(`on the ${surface} at ${width} px a picked option clears, and the words then go as a reply with no answer`, async ({
      browser,
    }, testInfo) => {
      await seedProject();
      const seeded = await seedSurface(surface);
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        const card = await openCard(page, surface, seeded, width);
        const action = card.locator("[data-ask-action]");
        const option = card.getByRole("radio", { name: /^Run it first/ });
        await option.check();
        await card.locator("[data-ask-answer]").fill("I need the numbers before I choose.");
        await expect(action).toHaveText("Answer");
        await testInfo.attach(`picked-${surface}-${width}`, {
          body: await page.screenshot(),
          contentType: "image/png",
        });

        await card.getByRole("button", { name: "Clear selection" }).click();
        await expect(option).not.toBeChecked();
        await expect(option).toBeFocused();
        await expect(card.getByRole("button", { name: "Clear selection" })).toHaveCount(0);
        await expect(action).toHaveText("Ask back");
        await testInfo.attach(`cleared-${surface}-${width}`, {
          body: await page.screenshot(),
          contentType: "image/png",
        });

        await action.click();
        await expect
          .poll(async () => {
            const read = await getAsk(seeded.askId);
            return {
              answer: read.ask.answer,
              answers: (read.answers ?? []).length,
              last: (read.replies ?? []).at(-1)?.body,
              state: read.ask.state,
            };
          })
          .toEqual({
            answer: null,
            answers: 0,
            last: "I need the numbers before I choose.",
            state: "open",
          });
        await testInfo.attach(`replied-${surface}-${width}`, {
          body: await page.screenshot(),
          contentType: "image/png",
        });
      } finally {
        await alice.close();
      }
    });
  }

  for (const where of TAKE_BACK_SURFACES) {
    test(`in ${where} at ${width} px the answerer takes back an answer, which opens the ask again`, async ({
      browser,
    }, testInfo) => {
      await seedProject();
      const surface: Surface = where === "Done" ? "reading pane" : "conversation";
      const seeded = await seedSurface(surface);
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        const card = await openCard(page, surface, seeded, width);
        await card.getByRole("radio", { name: /^Run it first/ }).check();
        await card.locator("[data-ask-answer]").fill("Audit first; the mirror is stale.");
        await card.locator("[data-ask-action]").click();
        await expect.poll(async () => (await getAsk(seeded.askId)).ask.state).toBe("answered");
        const answered = await openAnsweredCard(page, where, seeded, width);
        const takeBack = answered.getByRole("button", { name: "Take back answer" });
        await expect(takeBack).toBeVisible();
        await testInfo.attach(`answered-${where}-${width}`, {
          body: await page.screenshot(),
          contentType: "image/png",
        });

        await takeBack.click();
        await expect
          .poll(async () => {
            const read = await getAsk(seeded.askId);
            return {
              answer: read.ask.answer,
              state: read.ask.state,
              takenBack: (read.answers ?? []).map((entry) => entry.withdrawn_at !== undefined),
            };
          })
          .toEqual({ answer: null, state: "open", takenBack: [true] });
        const reopened = reopenedCard(page, where, seeded.askId);
        const option = reopened.getByRole("radio", { name: /^Run it first/ });
        await expect(option).not.toBeChecked();
        await expect(option).toBeFocused();
        await expect(reopened.locator("[data-ask-answer]")).toHaveValue(
          "Audit first; the mirror is stale."
        );
        await expect(reopened.getByText("Answer taken back")).toBeVisible();
        await testInfo.attach(`taken-back-${where}-${width}`, {
          body: await page.screenshot(),
          contentType: "image/png",
        });

        const ledger = await listMyAnswers({}, { login: "alice" });
        const rows = (ledger.rows ?? []).filter(
          (row) => row.ask_id === seeded.askId && row.kind === "answer"
        );
        expect(rows.map((row) => [row.current, row.withdrawn_at !== undefined])).toEqual([
          [false, true],
        ]);
        await expect.poll(() => withdrawalsTo(TESTER.session_id, seeded.askId)).toBe(1);

        await page.goto(DONE);
        await expect(inboxRow(page, seeded.askId).locator("[data-done-unchangeable]")).toHaveText(
          "Taken back: answer it again from the Inbox"
        );
        await testInfo.attach(`done-row-${where}-${width}`, {
          body: await page.screenshot(),
          contentType: "image/png",
        });
      } finally {
        await alice.close();
      }
    });
  }
}
