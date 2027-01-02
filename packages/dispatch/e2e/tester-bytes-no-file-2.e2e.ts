/** @stack real the server holds and serves the uploaded files; one read of their bytes is answered 200 with a sign-in page at the route. */
import { createIssue, createProject, uploadIssueFile } from "./api";
import { filePage } from "./file-kinds";
import { afterPress, untilRoutesSeeRequests } from "./held-press";
import { expect, type Page, test } from "./test";
import { withAlice } from "./users";
import { testTone } from "./wav-fixture";

const SVG =
  '<svg xmlns="http://www.w3.org/2000/svg" width="40" height="40"><rect width="40" height="40" fill="teal"/></svg>';
const SIGN_IN = "Please sign in to the gateway";

const KINDS = {
  picture: {
    bytes: () => new TextEncoder().encode(SVG),
    contentType: "image/svg+xml",
    drawn: (page: Page) => page.getByRole("img", { name: /^lantern\.svg/u }),
    name: "lantern.svg",
  },
  text: {
    bytes: () => new TextEncoder().encode("The lantern burns on the quay.\n"),
    contentType: "text/plain",
    drawn: (page: Page) => page.getByText("The lantern burns on the quay."),
    name: "lantern.txt",
  },
  tone: {
    bytes: () => new Uint8Array(testTone(5)),
    contentType: "audio/wav",
    drawn: (page: Page) => page.locator("audio[data-file-view-drawn]"),
    name: "lantern.wav",
  },
} as const;

const focusOf = (page: Page) =>
  page.evaluate(() => {
    const { activeElement: on } = document;
    return on === null || on === document.body
      ? "BODY"
      : `${on.tagName} ${(on.getAttribute("aria-label") ?? on.textContent ?? "").trim().slice(0, 30)}`;
  });

const comeBackLater = (page: Page) =>
  page.evaluate(() => {
    const previous = Date.now.bind(Date);
    Date.now = () => previous() + 31_000;
    window.dispatchEvent(new Event("visibilitychange"));
  });

const healthy = async (page: Page) =>
  page.evaluate(() => {
    const picture = document.querySelector<HTMLImageElement>('img[alt^="lantern.svg"]');
    const tone = document.querySelector("audio");
    return {
      picture: picture === null || (picture.complete && picture.naturalWidth > 0),
      tone: tone === null || tone.error === null,
    };
  });

for (const [kind, { bytes, contentType, drawn, name }] of Object.entries(KINDS)) {
  for (const when of ["first", "later"] as const) {
    // SLOW(>=2s): a page load, and a read of a file that is answered with no file.
    test(`bytes: the ${when} read of a ${kind} answered 200 with a sign-in page is a failed read, and Retry draws the file`, async ({
      browser,
    }) => {
      test.setTimeout(90_000);
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "Hang the lantern" });
      const file = await uploadIssueFile(issue.key, { bytes: bytes(), contentType, name });
      await withAlice(browser, async (page) => {
        const path = `/api/v2/artifacts/${encodeURIComponent(file.artifact.id)}/versions/1`;
        const state = { asked: 0, wrong: when === "first" };
        await page.route(
          (url) => url.pathname === path,
          (route) => {
            state.asked += 1;
            return state.wrong
              ? route.fulfill({
                  body: `<!doctype html><h1>${SIGN_IN}</h1>`,
                  contentType: "text/html",
                  status: 200,
                })
              : route.continue();
          }
        );
        await page.goto(filePage(issue.key, file.artifact.slug));
        await untilRoutesSeeRequests(page);
        if (when === "later") {
          await expect(drawn(page).first()).toBeVisible();
          state.wrong = true;
          const before = state.asked;
          await comeBackLater(page);
          await expect
            .poll(() => state.asked, { message: "STEP the file is read again" })
            .toBeGreaterThan(before);
        }
        await page.waitForTimeout(6000);
        const alerts = (await page.getByRole("alert").allInnerTexts()).join(" / ").slice(0, 200);
        const well = await healthy(page);
        console.log(
          `SAID bytes-${kind}-${when} asked ${state.asked} | drawn ${await drawn(page).count()} | well ${JSON.stringify(well)} | sign-in drawn ${await page.getByText(SIGN_IN).count()} | alerts ${alerts}`
        );
        await expect(page.getByText(SIGN_IN)).toHaveCount(0);
        expect(well).toEqual({ picture: true, tone: true });
        if (when === "later") await expect(drawn(page).first()).toBeVisible();
        const retry = page
          .getByRole("alert")
          .getByRole("button", { name: /^Retry/u })
          .first();
        await expect(retry).toBeVisible();
        await retry.focus();
        await page.waitForTimeout(1200);
        state.wrong = false;
        await page.keyboard.press("Enter");
        await expect(drawn(page).first()).toBeVisible();
        await expect(retry).toHaveCount(0);
        await afterPress(page);
        const after = await focusOf(page);
        console.log(`SAID bytes-${kind}-${when} after Retry ${after}`);
        expect(after).not.toBe("BODY");
      });
    });
  }
}
