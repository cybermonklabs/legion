/** @stack real the issue, its decisions and questions are the server's; the case fails one later read of the Decisions view. */
import { answerAsk, createAsk, createIssue, createProject } from "./api";
import { gotoIssue } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expect, type Page, test } from "./test";
import { withAlice } from "./users";

const SIZE = { viewport: { height: 900, width: 1440 } };
const ANSWERED = "Which transport do the services speak?";
const OPEN = "Where do the lanterns hang?";
const AGENT = { actor: { id: "e2e-view-asker", kind: "session" as const }, as: "agent" as const };
const OLD = "Could not refresh the decisions. Showing what was last loaded.";

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement;
    if (own === null || own === document.body) return "BODY";
    const row = own.matches("[data-node-row]") ? "ROW" : own.tagName;
    return `${row} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 60)}`;
  });

async function open(page: Page) {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The services speak to each other.\n\n" + "They speak by letters.\n",
    title: "One transport",
  });
  const first = await createAsk(issue.key, { question: ANSWERED }, AGENT);
  await answerAsk(first.id, { expected_edited_at: null, selected: [], text: "Plain HTTP." });
  await createAsk(issue.key, { question: OPEN }, AGENT);
  const spare = await createAsk(issue.key, { question: "Is the gate painted?" }, AGENT);
  await withIssuePage(page.context(), "alice");
  await gotoIssue(page, `/issues/${issue.key}/decisions`);
  const view = page.locator("[data-decisions-body]");
  const row = (words: string) => view.locator("[data-node-row]").filter({ hasText: words }).first();
  await expect(row(ANSWERED), "STEP the decision is drawn").toBeVisible({ timeout: 15_000 });
  await expect(row(OPEN), "STEP the question is drawn").toBeVisible();
  const state = { failing: 0, hold: undefined as Promise<void> | undefined, reads: 0 };
  const fail = async (which: "decisions" | "asks") => {
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${issue.key}/${which}`,
      async (route) => {
        if (route.request().method() !== "GET") return route.fallback();
        state.reads += 1;
        if (state.failing !== 0)
          return route.fulfill({
            json: { code: state.failing === 403 ? "FORBIDDEN" : "UNAVAILABLE", error: "Not now." },
            status: state.failing,
          });
        await state.hold;
        return route.fallback();
      }
    );
  };
  const readAgain = async () => {
    const before = state.reads;
    await answerAsk(spare.id, { expected_edited_at: null, selected: [], text: "Yes." });
    await expect
      .poll(() => state.reads, { message: "STEP the live event starts a later read" })
      .toBeGreaterThan(before);
  };
  const drawn = async () => ({
    answered: await row(ANSWERED).count(),
    lines: (await view.getByRole("alert").allInnerTexts()).map((each) =>
      each.replace(/\s+/gu, " ")
    ),
    open: await row(OPEN).count(),
    retries: await view.getByRole("button", { name: /^Retry/u }).count(),
  });
  return { drawn, fail, readAgain, row, state, view };
}

// SLOW(>=2s): one page whose later read fails until its tries are spent.
for (const which of ["decisions", "asks"] as const)
  for (const ending of [503, 403] as const)
    for (const from of [ANSWERED, OPEN] as const)
      test(`decisions view 3: a later read of its ${which} ${ending === 403 ? "is refused" : "gets no answer"} with the focus on "${from}"`, async ({
        browser,
      }) => {
        test.setTimeout(90_000);
        await withAlice(
          browser,
          async (page) => {
            const { drawn, fail, readAgain, row, state } = await open(page);
            await fail(which);
            await row(from).focus();
            const start = await at(page);
            state.failing = ending;
            await readAgain();
            await page.waitForTimeout(ending === 403 ? 3_000 : 12_000);
            const after = await drawn();
            const end = await at(page);
            console.log(
              `SAID view ${which} ${ending} from "${from}": ${start} > ${end} | answered ${after.answered} open ${after.open} | lines ${JSON.stringify(after.lines)} retries ${after.retries} | reads ${state.reads}`
            );
            expect.soft(after.lines.length, "one line says what the read did").toBe(1);
            if (ending === 503) {
              expect.soft([after.answered, after.open], "both rows stay").toEqual([1, 1]);
              expect.soft(after.lines[0], "the line says that the view is old").toContain(OLD);
              expect.soft(end, "the focus stays on the row").toBe(start);
            } else {
              expect.soft(after.lines[0], "the line is the error").toMatch(/^Could not load/u);
              if (which === "asks")
                expect.soft(after.answered, "the answered question goes").toBe(0);
            }
            expect.soft(after.retries, "one Retry").toBe(1);
            if (ending === 503) expect(end, "the focus is off the page body").not.toBe("BODY");
          },
          SIZE
        );
      });

// SLOW(>=2s): one page whose later read fails, then is read again by hand.
for (const which of ["decisions", "asks"] as const)
  for (const ending of [503, 403] as const)
    test(`decisions view 3: Retry by key after the read of its ${which} ${ending === 403 ? "was refused" : "got no answer"} keeps the focus while it reads, and hands it on once it answers`, async ({
      browser,
    }) => {
      test.setTimeout(90_000);
      await withAlice(
        browser,
        async (page) => {
          const { drawn, fail, readAgain, state, view } = await open(page);
          await fail(which);
          state.failing = ending;
          await readAgain();
          const retry = view.getByRole("button", { name: /^Retry/u }).first();
          await expect(retry, "the view offers a Retry").toBeVisible({ timeout: 20_000 });
          await page.waitForTimeout(1_500);
          const gate = Promise.withResolvers<void>();
          state.hold = gate.promise;
          state.failing = 0;
          const before = state.reads;
          await retry.focus();
          await page.keyboard.press("Enter");
          await expect.poll(() => state.reads, { message: "STEP Retry reads" }).toBe(before + 1);
          await page.waitForTimeout(500);
          const during = await at(page);
          const busy = await retry.getAttribute("aria-disabled").catch(() => null);
          await page.keyboard.press("Enter");
          await page.waitForTimeout(300);
          const again = state.reads;
          gate.resolve();
          await page.waitForTimeout(2_000);
          const after = await drawn();
          const end = await at(page);
          console.log(
            `SAID view retry ${which} ${ending}: during ${during} held ${busy} reads ${before} > ${again} | after answered ${after.answered} open ${after.open} lines ${JSON.stringify(after.lines)} | end ${end}`
          );
          expect.soft(during, "Retry keeps the focus and says so").toMatch(/^BUTTON Retrying…/u);
          expect.soft(again, "a second press reads nothing").toBe(before + 1);
          expect.soft(after.lines, "the line goes").toEqual([]);
          expect.soft([after.answered, after.open], "both rows stand").toEqual([1, 1]);
          expect(end, "the focus is off the page body").not.toBe("BODY");
        },
        SIZE
      );
    });

// SLOW(>=2s): one page whose later read fails, and whose Retry is then refused.
for (const which of ["decisions", "asks"] as const)
  test(`decisions view 3: Retry by key whose read of the ${which} is refused lands the focus on a control that stays`, async ({
    browser,
  }) => {
    test.setTimeout(90_000);
    await withAlice(
      browser,
      async (page) => {
        const { drawn, fail, readAgain, state, view } = await open(page);
        await fail(which);
        state.failing = 503;
        await readAgain();
        const retry = view.getByRole("button", { name: /^Retry/u }).first();
        await expect(retry, "the view offers a Retry").toBeVisible({ timeout: 20_000 });
        await page.waitForTimeout(1_500);
        state.failing = 403;
        const before = state.reads;
        await retry.focus();
        await page.keyboard.press("Enter");
        await expect
          .poll(() => state.reads, { message: "STEP Retry reads" })
          .toBeGreaterThan(before);
        await page.waitForTimeout(3_000);
        const after = await drawn();
        const end = await at(page);
        console.log(
          `SAID view refused retry ${which}: answered ${after.answered} open ${after.open} lines ${JSON.stringify(after.lines)} retries ${after.retries} | end ${end}`
        );
        expect.soft(after.lines.length, "one line stands").toBe(1);
        expect.soft(after.lines[0], "it is the error").toMatch(/^Could not load/u);
        if (which === "asks") expect.soft(after.answered, "the answered question goes").toBe(0);
        expect.soft(after.retries, "one Retry").toBe(1);
        expect(end, "the focus is off the page body").not.toBe("BODY");
      },
      SIZE
    );
  });
