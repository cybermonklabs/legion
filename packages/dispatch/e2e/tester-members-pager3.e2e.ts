/** @stack real Dispatch serves the page; the case serves the members, since a pager needs more than a hundred. */
import { expect, type Page, test } from "./test";

test.use({ viewport: { height: 900, width: 1280 } });

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().slice(0, 50)}`;
  });
const onPressed = (page: Page) =>
  page.evaluate(
    () => document.activeElement === (window as unknown as { pressed: Element }).pressed
  );

for (const way of ["key", "mouse"] as const)
  for (const name of ["Next members", "Previous members"].slice(0, 1) as readonly (
    | "Next members"
    | "Previous members"
  )[])
    for (const [ends, seconds] of [
      ["answers", 1],
      ["fails", 1],
      [403, 1],
      ["answers", 90],
      [403, 90],
    ] as const) {
      if (way === "mouse" && seconds === 90) continue;
      // SLOW(>=2s): a page load, and a page of the members held, then answered or failed.
      test(`own members pager 3: ${name} by ${way}, its page ${ends === 403 ? "refused with 403" : ends} after ${seconds} s, keeps the focus on the page`, async ({
        page,
      }) => {
        test.setTimeout(240_000);
        const state = {
          hold: undefined as Promise<void> | undefined,
          read: "answers" as "answers" | "fails" | 403,
          reads: 0,
        };
        await page.route(/\/api\/v\d\/me(\?.*)?$/u, async (route) => {
          const response = await route.fetch();
          return route.fulfill({ json: { ...(await response.json()), admin: true }, response });
        });
        await page.route(/\/api\/v2\/members\?/u, async (route) => {
          state.reads += 1;
          const { hold, read } = state;
          await hold;
          if (read === "fails")
            return route.fulfill({ json: { error: "unavailable" }, status: 503 });
          if (read === 403)
            return route.fulfill({
              json: { code: "FORBIDDEN", error: "You cannot read this" },
              status: 403,
            });
          const offset = Number(new URL(route.request().url()).searchParams.get("offset") ?? 0);
          return route.fulfill({
            json: {
              items: [{ email: `member-${offset}@example.com`, member_kind: "full" }],
              limit: 100,
              offset,
              total: 350,
            },
          });
        });
        await page.goto("/settings");
        await expect(page.getByText("member-0@example.com")).toBeVisible();
        let from = 0;
        if (name === "Previous members") {
          for (const next of [100, 200]) {
            await page.getByRole("button", { exact: true, name: "Next members" }).click();
            await expect(page.getByText(`member-${next}@example.com`)).toBeVisible();
            await page.waitForTimeout(1300);
          }
          from = 200;
        }
        const to = name === "Next members" ? from + 100 : from - 100;
        const go = Promise.withResolvers<void>();
        state.hold = go.promise;
        state.read = ends;
        const before = state.reads;
        const button = page.getByRole("button", { exact: true, name });
        await button.scrollIntoViewIfNeeded();
        await button.focus();
        await button.evaluate((element) => Object.assign(window, { pressed: element }));
        const box = await button.boundingBox();
        if (box === null) throw new Error("the button is not drawn");
        const press = async () => {
          if (way === "key") return page.keyboard.press("Enter");
          await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
          await page.mouse.down();
          await page.mouse.up();
        };
        await press();
        await expect.poll(() => state.reads).toBeGreaterThan(before);
        const seen: string[] = [];
        for (let second = 0; second < seconds; second += seconds === 90 ? 10 : 1) {
          await page.waitForTimeout(seconds === 90 ? 10_000 : 700);
          const busy = await page.evaluate(
            () => document.activeElement?.getAttribute("aria-disabled") ?? null
          );
          const now = `${await onPressed(page)} ${await at(page)} held ${busy}`;
          if (seen.at(-1) !== now) seen.push(now);
        }
        const sent = state.reads;
        await press();
        await page.waitForTimeout(300);
        const twice = state.reads - sent;
        const drawn = await page.getByText(`member-${from}@example.com`).count();
        go.resolve();
        if (ends === "answers")
          await expect(page.getByText(`member-${to}@example.com`)).toBeVisible({ timeout: 40_000 });
        else {
          const line = page.getByRole("alert").first();
          await expect(line, "STEP the failed read is told").toBeVisible({ timeout: 60_000 });
          const retries = await page.getByRole("button", { name: /^Retry/u }).count();
          console.log(`MEMBERS told ${JSON.stringify(await line.innerText())} Retry ${retries}`);
          expect.soft(retries > 0, "Retry stands only where it can help").toBe(ends !== 403);
        }
        await page.waitForTimeout(1500);
        const end = await at(page);
        console.log(
          `MEMBERS ${name}/${way}/${ends}/${seconds}: while out ${seen.join(" ; ")} | members drawn ${drawn} | second press reads ${twice} | end ${end} pressed ${await onPressed(page)}`
        );
        expect
          .soft(seen, "the pressed button keeps the focus, held, and says that it loads")
          .toEqual(["true BUTTON Loading members… held true"]);
        expect.soft(drawn, "the last page stays").toBe(1);
        expect.soft(twice, "a second press reads nothing").toBe(0);
        if (ends === "answers")
          expect(await onPressed(page), "the button keeps the focus").toBe(true);
        else expect(end, "the focus once the read has failed").not.toBe("BODY");
      });
    }
