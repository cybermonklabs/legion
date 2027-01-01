/** @stack real a probe of the dialogs under the floats */
import { listTrigger } from "./filters";
import {
  createIssueDialogSeed,
  declineDialogSeed,
  newMessageDialogSeed,
  RECIPIENT,
  requestChangesDialogSeed,
  reviewsDialogSeed,
  searchDialogSeed,
  versionDialogSeed,
} from "./foot-dialogs.seeds";
import { dismissBanner, openWithRefusedMoves, serveNextBuild, updateBanner } from "./foot-floats";
import { inboxPane } from "./inbox-pane";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

test.use({ seededByBlock: true });

const SIZES = [
  { width: 390, height: 664 },
  { width: 320, height: 568 },
  { width: 740, height: 320 },
  { width: 667, height: 375 },
  { width: 844, height: 390 },
];

async function probe(page: Page, label: string, state: string, lines: string[]): Promise<void> {
  for (const size of SIZES) {
    await page.setViewportSize(size);
    await page.evaluate(() => window.dispatchEvent(new Event("resize")));
    await page.waitForTimeout(400);
    const read = await page.evaluate((name) => {
      const box = document.querySelector(`[role="dialog"][aria-label="${name}"]`);
      if (!(box instanceof HTMLElement)) return { gone: true };
      const frame = box.getBoundingClientRect();
      const pending = document.querySelector('[data-testid="pending-writes"]');
      const notice = document.querySelector('[role="status"][aria-label="A new version is available"]');
      const onTop = (other: Element | null) => {
        if (other === null) return "absent";
        const o = other.getBoundingClientRect();
        const left = Math.max(o.left, frame.left);
        const right = Math.min(o.right, frame.right);
        const top = Math.max(o.top, frame.top, 0);
        const bottom = Math.min(o.bottom, frame.bottom, innerHeight);
        if (right - left < 4 || bottom - top < 4) return "apart";
        const hits = new Set<string>();
        for (const x of [0.1, 0.5, 0.9])
          for (const y of [0.1, 0.5, 0.9]) {
            const hit = document.elementFromPoint(left + (right - left) * x, top + (bottom - top) * y);
            hits.add(box.contains(hit) ? "dialog" : other.contains(hit) ? "box" : "other");
          }
        return [...hits].sort().join("+");
      };
      const span = (part: Element | null) => {
        if (part === null) return null;
        const r = part.getBoundingClientRect();
        return [Math.round(r.top), Math.round(r.bottom)];
      };
      const over = { notice: onTop(notice), pending: onTop(pending) };
      const reach = (part: Element | null) => {
        if (part === null) return null;
        part.scrollIntoView({ block: "nearest" });
        const r = part.getBoundingClientRect();
        const { paddingBottom, paddingTop } = getComputedStyle(part);
        const area = part instanceof HTMLTextAreaElement;
        const top = r.top + (area ? part.clientTop + Number.parseFloat(paddingTop) : 0);
        const bottom = r.bottom - (area ? part.clientTop + Number.parseFloat(paddingBottom) : 0);
        let free = 0;
        for (let y = top + 0.5; y < bottom; y += 1) {
          if ([0.1, 0.5, 0.9].every((x) => part.contains(document.elementFromPoint(r.left + r.width * x, y)))) free += 1;
        }
        return {
          at: [Math.round(r.top), Math.round(r.bottom)],
          free,
          inside: r.top >= frame.top - 0.5 && r.bottom <= frame.bottom + 0.5,
          whole: Math.round(r.height),
        };
      };
      const shown = (part: Element) => part.getBoundingClientRect().height > 0;
      const buttons = [...box.querySelectorAll("button")].filter(shown);
      const words = [...box.querySelectorAll("p")];
      const parts: Record<string, readonly [Element | null, readonly Element[]]> = {
        Search: [
          box.querySelector("input"),
          [...words.filter((p) => p.textContent?.startsWith("No results for")), ...box.querySelectorAll('[data-testid="search-keyboard-hints"]')].filter(shown),
        ],
        Reviews: [words.at(-1) ?? null, buttons.filter((b) => b.textContent?.trim() === "Close")],
        "Create issue": [box.querySelector('input[type="text"]'), buttons.slice(-2)],
        "Name this version": [box.querySelector("textarea, input"), buttons.slice(-2)],
      };
      const [field, rest] = parts[name] ?? [
        box.querySelector("textarea"),
        name === "New message" ? buttons.filter((b) => ["Send", "Cancel"].includes(b.textContent?.trim() ?? "")) : buttons.slice(-2),
      ];
      const read = {
        alert: reach(box.querySelector('[role="alert"]')),
        buttons: rest.map(reach),
        field: reach(field),
        foot: document.documentElement.style.getPropertyValue("--dialog-foot"),
        frame: [Math.round(frame.top), Math.round(frame.bottom)],
        heading: reach(box.querySelector("h2")),
        notice: span(notice),
        over,
        pending: span(pending),
        scroll: [box.clientHeight, box.scrollHeight],
      };
      for (const part of [box, ...box.querySelectorAll("*")]) part.scrollTop = 0;
      return read;
    }, label);
    lines.push(`PROBE ${JSON.stringify({ state, size: `${size.width}x${size.height}`, ...read })}`);
  }
}

const gone = { status: 410, json: { code: "GONE", error: "This route is gone." } };

const DIALOGS: readonly {
  readonly label: string;
  readonly open: (page: Page, dialog: Locator, path: string) => Promise<void>;
  readonly seed: Parameters<Parameters<Parameters<typeof test>[2]>[0]["blockState"]>[0];
}[] = [
  {
    label: "Decline to answer",
    open: async (page, dialog, path) => {
      await page.route(/\/api\/v\d\/asks\/[^/]+\/(?:decline|state)$/u, (route) => route.fulfill(gone));
      await page.setViewportSize(SIZES[0]);
      await page.goto(path);
      await expect(page.locator("[data-held-foot]")).toBeVisible();
      await inboxPane(page).getByRole("button", { name: "More actions" }).first().click();
      await page.getByRole("menuitem", { name: "Decline to answer" }).click();
      await dialog.getByRole("textbox").fill("The release owner decides this. Ask in the release room.");
      await dialog.getByRole("button", { name: "Decline to answer" }).press("Enter");
      await expect(dialog.getByRole("alert")).toBeVisible();
    },
    seed: declineDialogSeed,
  },
  {
    label: "Name this version",
    open: async (page, dialog, path) => {
      await page.route(/\/api\/v\d\/artifacts\/[^/]+\/versions$/u, (route) =>
        route.request().method() === "POST" ? route.fulfill(gone) : route.fallback()
      );
      await page.goto(path);
      await page.getByRole("button", { name: "Name version" }).press("Enter");
      const field = dialog.getByRole("textbox", { name: "What changed?" });
      await field.fill("One hour is the window");
      await field.press("Enter");
      await expect(dialog.getByRole("alert")).toBeVisible();
    },
    seed: versionDialogSeed,
  },
  {
    label: "Request changes",
    open: async (page, dialog, path) => {
      await page.goto(path);
      await page.getByRole("button", { exact: true, name: "Request changes" }).press("Enter");
      await dialog.getByLabel("Reason").fill("Name the owner of the mirror.");
    },
    seed: requestChangesDialogSeed,
  },
  {
    label: "Reviews",
    open: async (page, dialog, path) => {
      await page.goto(path);
      await page.getByRole("button", { name: "Changes requested" }).first().press("Enter");
      await expect(dialog.getByText("Round 5:")).toBeVisible();
    },
    seed: reviewsDialogSeed,
  },
  {
    label: "New message",
    open: async (page, dialog) => {
      await page.keyboard.press("n");
      await listTrigger(dialog, "Recipients").click();
      const recipients = page.getByRole("listbox", { name: "Recipients options" });
      await recipients.getByRole("option", { exact: true, name: RECIPIENT }).click();
      await page.keyboard.press("Escape");
      await expect(recipients).toHaveCount(0);
      await dialog.getByRole("textbox", { name: "Comment" }).fill("Name the owner of the mirror.\n".repeat(8));
    },
    seed: newMessageDialogSeed,
  },
  {
    label: "Create issue",
    open: async (page, dialog) => {
      await page.keyboard.press("c");
      await dialog.getByRole("textbox", { name: "Title" }).fill("Name the owner of the mirror");
    },
    seed: createIssueDialogSeed,
  },
  {
    label: "Search",
    open: async (page, dialog) => {
      await page.keyboard.press("Control+k");
      await dialog.getByRole("combobox", { name: "Search" }).fill("zzqx");
      await expect(dialog.getByText('No results for "zzqx"')).toBeVisible();
    },
    seed: searchDialogSeed,
  },
] as never;

for (const by of ["mouse", "touch"]) {
  for (const { label, open, seed } of DIALOGS) {
    test(`probe ${label} ${by}`, async ({ blockState, browser }) => {
      test.setTimeout(240_000);
      const state = (await blockState(seed)) as { issue?: string; moves?: string[]; path?: string; refused?: string };
      const moves = state.moves ?? [state.refused ?? ""];
      const path = state.path ?? `/issues/${state.issue}/spec`;
      const context = await asUser(browser, "alice", by === "touch" ? { hasTouch: true, isMobile: true } : {});
      const lines: string[] = [];
      try {
        const page = await context.newPage();
        await page.setViewportSize({ width: 1280, height: 720 });
        await openWithRefusedMoves(page, moves, path);
        await serveNextBuild(page);
        const dialog = page.getByRole("dialog", { name: label });
        await open(page, dialog, path);
        await page.evaluate(() => window.dispatchEvent(new Event("focus")));
        await expect(updateBanner(page)).toBeVisible();
        await probe(page, label, `${label}|${by}|both`, lines);
        await page.setViewportSize(SIZES[0]);
        await dismissBanner(page);
        await probe(page, label, `${label}|${by}|pending`, lines);
      } catch (error) {
        lines.push(`PROBE STOPPED ${label} ${by}: ${String(error).slice(0, 600)}`);
      } finally {
        await context.close();
      }
      throw new Error(`\n${lines.join("\n")}\nPROBE END`);
    });
  }
}
