/** @stack real a probe of the dialogs under the floats */
import { dismissBanner, openWithRefusedMoves, serveNextBuild, updateBanner } from "./foot-floats";
import { listTrigger } from "./filters";
import { declineDialogSeed, newMessageDialogSeed, RECIPIENT, requestChangesDialogSeed, reviewsDialogSeed, searchDialogSeed } from "./foot-dialogs.seeds";
import { inboxPane } from "./inbox-pane";
import { pendingWrites } from "./keyed-writes";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

test.use({ seededByBlock: true });

const SIZES = [
  { width: 390, height: 664 },
  { width: 375, height: 667 },
  { width: 320, height: 568 },
  { width: 740, height: 320 },
  { width: 667, height: 375 },
  { width: 844, height: 390 },
];
const FORMS: readonly (readonly [string, string])[] = [["new", ""]];

async function probe(page: Page, label: string, state: string, lines: string[]): Promise<void> {
  for (const size of SIZES) {
    await page.setViewportSize(size);
    for (const [form, css] of FORMS) {
      await page.evaluate((text) => {
        const held = document.getElementById("probe-form") ?? document.createElement("style");
        held.id = "probe-form";
        held.textContent = text;
        document.head.append(held);
        window.dispatchEvent(new Event("resize"));
      }, css);
      await page.waitForTimeout(350);
      const read = await page.evaluate((name) => {
        const box = document.querySelector(`[role="dialog"][aria-label="${name}"]`);
        if (!(box instanceof HTMLElement)) return { gone: true };
        const frame = box.getBoundingClientRect();
        const covers = [
          document.querySelector('[data-testid="pending-writes"]'),
          document.querySelector('[role="status"][aria-label="A new version is available"]'),
        ];
        const span = (part: Element | null) => {
          if (part === null) return null;
          const r = part.getBoundingClientRect();
          return [Math.round(r.top), Math.round(r.bottom)];
        };
        const reach = (part: Element | null, pad = 0) => {
          if (part === null) return null;
          part.scrollIntoView({ block: "nearest" });
          const r = part.getBoundingClientRect();
          let top = Math.max(0, r.top + pad);
          let bottom = Math.min(window.innerHeight, r.bottom - pad);
          for (let up = part.parentElement; up !== null; up = up.parentElement) {
            if (getComputedStyle(up).overflowY !== "visible") {
              const u = up.getBoundingClientRect();
              top = Math.max(top, u.top + up.clientTop);
              bottom = Math.min(bottom, u.top + up.clientTop + up.clientHeight);
            }
            if (up === box) break;
          }
          let free = Math.max(0, bottom - top);
          for (const cover of covers) {
            if (cover === null) continue;
            const c = cover.getBoundingClientRect();
            if (c.left < r.right && c.right > r.left && c.top < bottom && c.bottom > top) {
              if (cover === covers[0] && box.matches('[class~="z-(--layer-modal)"]')) continue;
              free = Math.min(free, Math.max(0, c.top - top));
            }
          }
          const inside = r.top >= frame.top - 0.5 && r.bottom <= frame.bottom + 0.5;
          return { at: [Math.round(r.top), Math.round(r.bottom)], free: Math.round(free), inside, whole: Math.round(r.height) };
        };
        const field = box.querySelector<HTMLElement>("textarea") ?? [...box.querySelectorAll("p")].at(-1) ?? null;
        const style = field === null ? null : getComputedStyle(field);
        const buttons = (name === "Reviews" ? [...box.querySelectorAll("button")].filter((b) => b.textContent?.trim() === "Close") : [...box.querySelectorAll("button")].slice(-2)).map((b) => reach(b));
        const pending = document.querySelector('section[aria-label="Each pending change"]');
        const read = {
          alert: reach(box.querySelector('[role="alert"]')),
          buttons,
          field: reach(field, style === null ? 0 : Number.parseFloat(style.paddingTop) + 1),
          foot: document.documentElement.style.getPropertyValue("--dialog-foot"),
          frame: [Math.round(frame.top), Math.round(frame.bottom)],
          heading: reach(box.querySelector("h2")),
          line: style?.lineHeight,
          list: pending === null ? null : [pending.clientHeight, pending.scrollHeight],
          notice: span(covers[1]),
          pending: span(covers[0]),
          rows: [...(pending?.querySelectorAll("li") ?? [])].map((li) => Math.round(li.getBoundingClientRect().height)),
          scroll: [box.clientHeight, box.scrollHeight],
        };
        for (const part of [box, ...box.querySelectorAll("*")]) part.scrollTop = 0;
        return read;
      }, label);
      lines.push(`PROBE ${JSON.stringify({ state, size: `${size.width}x${size.height}`, form, ...read })}`);
    }
  }
}

for (const touch of [false, true]) {
  const options = touch ? { hasTouch: true, isMobile: true } : {};
  const by = touch ? "touch" : "mouse";
  for (const refusedMoves of [1, 3]) {
    test(`probe decline ${refusedMoves} ${by}`, async ({ blockState, browser }) => {
      test.setTimeout(240_000);
      const { moves, path } = await blockState(declineDialogSeed(refusedMoves));
      const context = await asUser(browser, "alice", options);
      const lines: string[] = [];
      try {
        const page = await context.newPage();
        await openWithRefusedMoves(page, moves, path);
        await page.route(/\/api\/v\d\/asks\/[^/]+\/(?:decline|state)$/u, (route) =>
          route.fulfill({ status: 410, json: { code: "GONE", error: "This route is gone." } })
        );
        await serveNextBuild(page);
        await page.setViewportSize(SIZES[0]);
        await page.goto(path);
        await expect(page.locator("[data-held-foot]")).toBeVisible();
        await inboxPane(page).getByRole("button", { name: "More actions" }).first().click();
        await page.getByRole("menuitem", { name: "Decline to answer" }).click();
        const dialog = page.getByRole("dialog", { name: "Decline to answer" });
        await dialog.getByRole("textbox").fill("The release owner decides this. Ask in the release room.");
        await dialog.getByRole("button", { name: "Decline to answer" }).press("Enter");
        await expect(dialog.getByRole("alert")).toBeVisible();
        await page.evaluate(() => window.dispatchEvent(new Event("focus")));
        await expect(updateBanner(page)).toBeVisible();
        await probe(page, "Decline to answer", `decline-${refusedMoves}-${by} both`, lines);
        await page.setViewportSize(SIZES[0]);
        await updateBanner(page).evaluate((banner) => banner.scrollIntoView());
        await dismissBanner(page);
        await probe(page, "Decline to answer", `decline-${refusedMoves}-${by} pending`, lines);
      } finally {
        await context.close();
      }
      throw new Error(`\n${lines.join("\n")}\nPROBE END`);
    });

    test(`probe request changes ${refusedMoves} ${by}`, async ({ blockState, browser }) => {
      test.setTimeout(240_000);
      const { moves, path } = await blockState(requestChangesDialogSeed(refusedMoves));
      const context = await asUser(browser, "alice", options);
      const lines: string[] = [];
      try {
        const page = await context.newPage();
        await openWithRefusedMoves(page, moves, path);
        await serveNextBuild(page);
        await page.goto(path);
        await expect(pendingWrites(page)).toBeVisible();
        await page.getByRole("button", { exact: true, name: "Request changes" }).press("Enter");
        const dialog = page.getByRole("dialog", { name: "Request changes" });
        await dialog.getByLabel("Reason").fill("Name the owner of the mirror.");
        await page.setViewportSize(SIZES[0]);
        await page.evaluate(() => window.dispatchEvent(new Event("focus")));
        await expect(updateBanner(page)).toBeVisible();
        await probe(page, "Request changes", `request-${refusedMoves}-${by} both`, lines);
        await page.setViewportSize(SIZES[0]);
        await dismissBanner(page);
        await probe(page, "Request changes", `request-${refusedMoves}-${by} pending`, lines);
      } finally {
        await context.close();
      }
      throw new Error(`\n${lines.join("\n")}\nPROBE END`);
    });

    test(`probe reviews ${refusedMoves} ${by}`, async ({ blockState, browser }) => {
      test.setTimeout(240_000);
      const { moves, path } = await blockState(reviewsDialogSeed(refusedMoves));
      const context = await asUser(browser, "alice", options);
      const lines: string[] = [];
      try {
        const page = await context.newPage();
        await openWithRefusedMoves(page, moves, path);
        await serveNextBuild(page);
        await page.goto(path);
        await expect(pendingWrites(page)).toBeVisible();
        await page.getByRole("button", { name: "Changes requested" }).first().press("Enter");
        const dialog = page.getByRole("dialog", { name: "Reviews" });
        await expect(dialog.getByText("Round 5:")).toBeVisible();
        await page.setViewportSize(SIZES[0]);
        await page.evaluate(() => window.dispatchEvent(new Event("focus")));
        await expect(updateBanner(page)).toBeVisible();
        await probe(page, "Reviews", `reviews-${refusedMoves}-${by} both`, lines);
        await page.setViewportSize(SIZES[0]);
        await dismissBanner(page);
        await probe(page, "Reviews", `reviews-${refusedMoves}-${by} pending`, lines);
      } finally {
        await context.close();
      }
      throw new Error(`\n${lines.join("\n")}\nPROBE END`);
    });
  }
}

async function probeMore(page: Page, label: string, state: string, lines: string[]): Promise<void> {
  for (const size of SIZES) {
    await page.setViewportSize(size);
    for (const [form, css] of FORMS) {
      await page.evaluate((text) => {
        const held = document.getElementById("probe-form") ?? document.createElement("style");
        held.id = "probe-form";
        held.textContent = text;
        document.head.append(held);
        window.dispatchEvent(new Event("resize"));
      }, css);
      await page.waitForTimeout(350);
      const read = await page.evaluate((name) => {
        const box = document.querySelector(`[role="dialog"][aria-label="${name}"]`);
        if (!(box instanceof HTMLElement)) return { gone: true };
        const frame = box.getBoundingClientRect();
        const covers = [
          document.querySelector('[data-testid="pending-writes"]'),
          document.querySelector('[role="status"][aria-label="A new version is available"]'),
        ];
        const span = (part: Element | null) => {
          if (part === null) return null;
          const r = part.getBoundingClientRect();
          return [Math.round(r.top), Math.round(r.bottom)];
        };
        const reach = (part: Element | null, pad = 0) => {
          if (part === null) return null;
          part.scrollIntoView({ block: "nearest" });
          const r = part.getBoundingClientRect();
          let top = Math.max(0, r.top + pad);
          let bottom = Math.min(window.innerHeight, r.bottom - pad);
          for (let up = part.parentElement; up !== null; up = up.parentElement) {
            if (getComputedStyle(up).overflowY !== "visible") {
              const u = up.getBoundingClientRect();
              top = Math.max(top, u.top + up.clientTop);
              bottom = Math.min(bottom, u.top + up.clientTop + up.clientHeight);
            }
            if (up === box) break;
          }
          let free = Math.max(0, bottom - top);
          for (const cover of covers) {
            if (cover === null) continue;
            const c = cover.getBoundingClientRect();
            if (c.left < r.right && c.right > r.left && c.top < bottom && c.bottom > top) {
              if (cover === covers[0] && (name === "Search" || box.matches('[class~="z-(--layer-modal)"]'))) continue;
              free = Math.min(free, Math.max(0, c.top - top));
            }
          }
          const inside = r.top >= frame.top - 0.5 && r.bottom <= frame.bottom + 0.5;
          return { at: [Math.round(r.top), Math.round(r.bottom)], free: Math.round(free), inside, whole: Math.round(r.height) };
        };
        const field = box.querySelector<HTMLElement>(name === "Search" ? "input" : "textarea");
        const style = field === null ? null : getComputedStyle(field);
        const named = [...box.querySelectorAll("button")].filter((b) => ["Send", "Cancel"].includes(b.textContent?.trim() ?? ""));
        const words = [...box.querySelectorAll("p")].filter((p) => p.textContent?.startsWith("No results for"));
        const buttons = (name === "Search" ? [...words, ...box.querySelectorAll('[data-testid="search-keyboard-hints"]')].filter((part) => part.getBoundingClientRect().height > 0) : named).map((b) => reach(b));
        const pending = document.querySelector('section[aria-label="Each pending change"]');
        const read = {
          alert: reach(box.querySelector('[role="alert"]')),
          buttons,
          field: reach(field, style === null ? 0 : Number.parseFloat(style.paddingTop) + 1),
          foot: document.documentElement.style.getPropertyValue("--dialog-foot"),
          frame: [Math.round(frame.top), Math.round(frame.bottom)],
          heading: reach(box.querySelector("h2")),
          line: style?.lineHeight,
          list: pending === null ? null : [pending.clientHeight, pending.scrollHeight],
          notice: span(covers[1]),
          pending: span(covers[0]),
          rows: [...(pending?.querySelectorAll("li") ?? [])].map((li) => Math.round(li.getBoundingClientRect().height)),
          scroll: [box.clientHeight, box.scrollHeight],
        };
        for (const part of [box, ...box.querySelectorAll("*")]) part.scrollTop = 0;
        return read;
      }, label);
      lines.push(`PROBE ${JSON.stringify({ state, size: `${size.width}x${size.height}`, form, ...read })}`);
    }
  }
}

for (const touch of [false, true]) {
  const options = touch ? { hasTouch: true, isMobile: true } : {};
  const by = touch ? "touch" : "mouse";
  for (const what of ["message", "search"] as const) {
    test(`probe ${what} ${by}`, async ({ blockState, browser }) => {
      test.setTimeout(240_000);
      const { moves, path } = await blockState(what === "message" ? newMessageDialogSeed : searchDialogSeed);
      const context = await asUser(browser, "alice", options);
      const lines: string[] = [];
      try {
        const page = await context.newPage();
        await page.setViewportSize({ width: 1280, height: 720 });
        await openWithRefusedMoves(page, moves, path);
        await serveNextBuild(page);
        await page.keyboard.press(what === "message" ? "n" : "Control+k");
        const label = what === "message" ? "New message" : "Search";
        const dialog = page.getByRole("dialog", { name: label });
        await expect(dialog).toBeVisible();
        if (what === "message") {
          await listTrigger(dialog, "Recipients").click();
          const recipients = page.getByRole("listbox", { name: "Recipients options" });
          await recipients.getByRole("option", { exact: true, name: RECIPIENT }).click();
          await page.keyboard.press("Escape");
          await expect(recipients).toHaveCount(0);
          await dialog.getByRole("textbox", { name: "Comment" }).fill("Name the owner of the mirror.\n".repeat(8));
        } else {
          await dialog.getByRole("combobox", { name: "Search" }).fill("zzqx");
          await expect(dialog.getByText('No results for "zzqx"')).toBeVisible();
        }
        await page.evaluate(() => window.dispatchEvent(new Event("focus")));
        await expect(updateBanner(page)).toBeVisible();
        await probeMore(page, label, `${what}-${moves.length}-${by} both`, lines);
        await page.setViewportSize(SIZES[0]);
        await dismissBanner(page);
        await probeMore(page, label, `${what}-${moves.length}-${by} pending`, lines);
      } finally {
        await context.close();
      }
      throw new Error(`\n${lines.join("\n")}\nPROBE END`);
    });
  }
}
