/** @stack real the floats are a write Dispatch refuses and the builds every live process serves,
 *  and each dialog opens from a question, an approval or a version that the server holds */
import { openCardRecipients } from "./ask-card";
import { listTrigger } from "./filters";
import {
  type DialogSeed,
  declineDialogSeed,
  LAST_REVIEW,
  newMessageDialogSeed,
  RECIPIENT,
  requestChangesDialogSeed,
  reviewsDialogSeed,
  SEARCH_WORDS,
  searchDialogSeed,
  unsubscribeDialogSeed,
  versionDialogSeed,
} from "./foot-dialogs.seeds";
import { openWithRefusedMoves, serveNextBuild, updateBanner } from "./foot-floats";
import { inboxPane } from "./inbox-pane";
import { inboxAt } from "./inbox-pane-scroll";
import { pendingWrites } from "./keyed-writes";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

test.use({ seededByBlock: true });

type Size = { readonly width: number; readonly height: number };

const PHONE: Size = { width: 390, height: 664 };
const SIDEWAYS_PHONE: Size = { width: 740, height: 320 };
const DESKTOP: Size = { width: 1280, height: 720 };
const DIALOG_SIZES: readonly Size[] = [PHONE, DESKTOP];
const SIDEWAYS_SIZES: readonly Size[] = [SIDEWAYS_PHONE, { width: 667, height: 375 }];

const FLOATS = { "Pending changes": pendingWrites, "the update banner": updateBanner } as const;

type Float = keyof typeof FLOATS;

interface OpenDialog {
  readonly buttons: readonly Locator[];
  readonly dialog: Locator;
  readonly field?: Locator;
  readonly inFront: readonly Float[];
  readonly text?: Locator;
  readonly words: readonly Locator[];
}

interface PartInDialog {
  readonly height: number;
  readonly inDialog: boolean;
  readonly line: number;
  readonly seen: number;
}

async function readPart(
  page: Page,
  { dialog }: OpenDialog,
  part: Locator,
  covers: readonly Float[]
): Promise<PartInDialog> {
  await part.scrollIntoViewIfNeeded();
  const frame = await dialog.elementHandle();
  const floats = await Promise.all(covers.map((name) => FLOATS[name](page).elementHandle()));
  return part.evaluate(
    (element, { floats, frame }) => {
      const box = element.getBoundingClientRect();
      const { lineHeight, paddingBottom, paddingTop } = getComputedStyle(element);
      let top = box.top;
      let bottom = box.bottom;
      if (element instanceof HTMLTextAreaElement) {
        top += element.clientTop + Number.parseFloat(paddingTop);
        bottom -= element.clientTop + Number.parseFloat(paddingBottom);
      }
      for (let held = element.parentElement; held !== null; held = held.parentElement) {
        if (getComputedStyle(held).overflowY !== "visible") {
          const clip = held.getBoundingClientRect().top + held.clientTop;
          top = Math.max(top, clip);
          bottom = Math.min(bottom, clip + held.clientHeight);
        }
        if (held === frame) break;
      }
      for (const float of floats) {
        const over = float?.getBoundingClientRect();
        if (over === undefined || over.left >= box.right || over.right <= box.left) continue;
        if (over.top < bottom && over.bottom > top) bottom = Math.max(top, over.top);
      }
      const edge = frame?.getBoundingClientRect();
      return {
        height: box.height,
        inDialog:
          edge !== undefined && box.top >= edge.top - 0.5 && box.bottom <= edge.bottom + 0.5,
        line: Number.parseFloat(lineHeight),
        seen: Math.max(0, Math.min(bottom, window.innerHeight) - Math.max(top, 0)),
      };
    },
    { floats, frame }
  );
}

async function outOfReach(
  page: Page,
  open: OpenDialog,
  covers: readonly Float[]
): Promise<string[]> {
  const problems: string[] = [];
  const { buttons, field, text, words } = open;
  for (const [name, part] of Object.entries({ field, text })) {
    if (part === undefined) continue;
    const { line, seen } = await readPart(page, open, part, covers);
    if (!(seen >= line)) {
      problems.push(`the ${name} shows ${Math.round(seen)} px, and a line of it takes ${line}`);
    }
  }
  for (const part of [...words, ...buttons]) {
    const { height, inDialog, seen } = await readPart(page, open, part, covers);
    const name = await part.innerText();
    if (!inDialog) problems.push(`${name} stands out of the dialog`);
    if (seen < height - 1) {
      problems.push(`${name} shows ${Math.round(seen)} of its ${Math.round(height)} px`);
    }
  }
  return problems;
}

async function expectDialogInReach(
  page: Page,
  name: string,
  size: Size,
  open: OpenDialog,
  covers: readonly Float[] = open.inFront
): Promise<void> {
  const cell = `${name} ${size.width}x${size.height} under ${covers.join(" and ") || "no box"}`;
  await expect.poll(() => outOfReach(page, open, covers), { message: cell }).toEqual([]);
  if (open.field !== undefined) {
    await open.field.click({ timeout: 5_000 });
    await expect(open.field).toBeFocused();
  }
  for (const button of open.buttons) await button.click({ timeout: 5_000, trial: true });
  if (!covers.includes("the update banner")) return;
  const reload = updateBanner(page).getByRole("button", { name: "Reload" });
  await reload.click({ timeout: 5_000, trial: true });
}

async function showUpdateBanner(page: Page): Promise<void> {
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expect(updateBanner(page)).toBeVisible();
}

async function openRefusedDecline(page: Page, path: string): Promise<OpenDialog> {
  await page.route(/\/api\/v\d\/asks\/[^/]+\/(?:decline|state)$/u, (route) =>
    route.fulfill({ status: 410, json: { code: "GONE", error: "This route is gone." } })
  );
  await page.goto(path);
  await expect(page.locator("[data-held-foot]")).toBeVisible();
  await inboxPane(page).getByRole("button", { name: "More actions" }).first().click();
  await page.getByRole("menuitem", { name: "Decline to answer" }).click();
  const dialog = page.getByRole("dialog", { name: "Decline to answer" });
  const field = dialog.getByRole("textbox");
  await field.fill("The release owner decides this. Ask in the release room.");
  await dialog.getByRole("button", { name: "Decline to answer" }).click();
  const refusal = dialog.getByRole("alert");
  await expect(refusal).toBeVisible();
  return {
    buttons: [
      dialog.getByRole("button", { name: "Cancel" }),
      dialog.getByRole("button", { name: "Decline to answer" }),
    ],
    dialog,
    field,
    inFront: ["Pending changes", "the update banner"],
    words: [refusal],
  };
}

async function openRequestChanges(
  page: Page,
  path: string,
  reason = "Name the owner of the mirror.\n".repeat(8)
): Promise<OpenDialog> {
  await page.goto(path);
  await expect(pendingWrites(page)).toBeVisible();
  await page.getByRole("button", { exact: true, name: "Request changes" }).click();
  const dialog = page.getByRole("dialog", { name: "Request changes" });
  const field = dialog.getByLabel("Reason");
  await field.fill(reason);
  return {
    buttons: [
      dialog.getByRole("button", { name: "Cancel" }),
      dialog.getByRole("button", { name: "Request changes" }),
    ],
    dialog,
    field,
    inFront: ["the update banner"],
    words: [dialog.getByRole("heading")],
  };
}

async function openReviews(page: Page, path: string): Promise<OpenDialog> {
  await page.goto(path);
  await expect(pendingWrites(page)).toBeVisible();
  await page.getByRole("button", { name: "Changes requested" }).first().click();
  const dialog = page.getByRole("dialog", { name: "Reviews" });
  const text = dialog.getByText(LAST_REVIEW);
  await expect(text).toBeVisible();
  return {
    buttons: [dialog.getByRole("button", { name: "Close" })],
    dialog,
    inFront: ["the update banner"],
    text,
    words: [dialog.getByRole("heading", { name: "Reviews" })],
  };
}

for (const refusedMoves of [1, 3]) {
  test(`the update banner and Pending changes with ${refusedMoves} refused writes leave the open decline dialog and the banner's Reload in reach on a phone and a desktop @foot`, async ({
    blockState,
    browser,
  }) => {
    const { moves, path } = await blockState(declineDialogSeed(refusedMoves));
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openWithRefusedMoves(page, moves, path);
      await serveNextBuild(page);
      for (const size of DIALOG_SIZES) {
        await page.setViewportSize(size);
        const open = await openRefusedDecline(page, path);
        await showUpdateBanner(page);
        await expectDialogInReach(page, `decline-dialog:${refusedMoves}`, size, open);
      }
    } finally {
      await context.close();
    }
  });
}

const OVER_PENDING: readonly {
  readonly from: Size;
  readonly name: string;
  readonly open: (page: Page, path: string) => Promise<OpenDialog>;
  readonly seed: (refusedMoves: number) => DialogSeed;
  readonly touch?: true;
}[] = [
  { from: PHONE, name: "decline", open: openRefusedDecline, seed: declineDialogSeed },
  {
    from: DESKTOP,
    name: "Request changes",
    open: openRequestChanges,
    seed: requestChangesDialogSeed,
  },
  {
    from: DESKTOP,
    name: "Request changes",
    open: (page, path) => openRequestChanges(page, path, "Name the owner of the mirror."),
    seed: requestChangesDialogSeed,
    touch: true,
  },
  { from: DESKTOP, name: "Reviews", open: openReviews, seed: reviewsDialogSeed },
];

for (const { from, name, open, seed, touch } of OVER_PENDING) {
  for (const refusedMoves of [1, 3]) {
    test(`Pending changes with ${refusedMoves} refused writes, alone and under the update banner, leaves the open ${name} dialog in reach on a phone held sideways${touch ? ", by touch with one line typed" : ""} @foot`, async ({
      blockState,
      browser,
    }) => {
      const { moves, path } = await blockState(seed(refusedMoves));
      const context = await asUser(
        browser,
        "alice",
        touch ? { hasTouch: true, isMobile: true } : {}
      );
      try {
        const page = await context.newPage();
        await openWithRefusedMoves(page, moves, path);
        await page.setViewportSize(from);
        const opened = await open(page, path);
        const cell = `${name}:${refusedMoves}`;
        for (const size of SIDEWAYS_SIZES) {
          await page.setViewportSize(size);
          await expectDialogInReach(
            page,
            cell,
            size,
            opened,
            opened.inFront.filter((float) => float !== "the update banner")
          );
        }
        await serveNextBuild(page);
        await showUpdateBanner(page);
        for (const size of SIDEWAYS_SIZES) {
          await page.setViewportSize(size);
          await expectDialogInReach(page, cell, size, opened);
        }
      } finally {
        await context.close();
      }
    });
  }
}

test("the update banner and Pending changes with 3 refused writes leave the open Request changes dialog and the banner's Reload in reach on a phone @foot", async ({
  blockState,
  browser,
}) => {
  const { moves, path } = await blockState(requestChangesDialogSeed(3));
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openWithRefusedMoves(page, moves, path);
    await serveNextBuild(page);
    const open = await openRequestChanges(page, path);
    await page.setViewportSize(PHONE);
    await showUpdateBanner(page);
    await expectDialogInReach(page, "request-changes-dialog", PHONE, open);
  } finally {
    await context.close();
  }
});

test("the update banner and Pending changes leave the open Name this version dialog and the banner's Reload in reach on a phone, upright and sideways, and a desktop @foot", async ({
  blockState,
  browser,
}) => {
  const { issue, refused } = await blockState(versionDialogSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const spec = `/issues/${issue}/spec`;
    await openWithRefusedMoves(page, [refused], spec);
    await page.route(/\/api\/v\d\/artifacts\/[^/]+\/versions$/u, (route) =>
      route.request().method() === "POST"
        ? route.fulfill({ status: 410, json: { code: "GONE", error: "This route is gone." } })
        : route.fallback()
    );
    await serveNextBuild(page);
    for (const size of [...DIALOG_SIZES, SIDEWAYS_PHONE]) {
      await page.setViewportSize(size);
      await page.goto(spec);
      await expect(pendingWrites(page)).toBeVisible();
      await page.getByRole("button", { name: "Name version" }).press("Enter");
      const dialog = page.getByRole("dialog", { name: "Name this version" });
      const field = dialog.getByRole("textbox", { name: "What changed?" });
      await field.fill("One hour is the window");
      await field.press("Enter");
      const refusal = dialog.getByRole("alert");
      await expect(refusal).toBeVisible();
      await showUpdateBanner(page);
      await expect(page.getByTestId("pending-writes")).toBeVisible();
      const open: OpenDialog = {
        buttons: [
          dialog.getByRole("button", { name: "Cancel" }),
          dialog.getByRole("button", { name: "Save" }),
        ],
        dialog,
        field,
        inFront: ["the update banner"],
        words: [dialog.getByRole("heading"), refusal],
      };
      await expectDialogInReach(page, "version-dialog", size, open);
    }
  } finally {
    await context.close();
  }
});

test("the update banner leaves the open New message dialog and the banner's Reload in reach on a phone, upright and sideways @foot", async ({
  blockState,
  browser,
}) => {
  const { moves, path } = await blockState(newMessageDialogSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openWithRefusedMoves(page, moves, path);
    await serveNextBuild(page);
    await page.keyboard.press("n");
    const dialog = page.getByRole("dialog", { name: "New message" });
    await listTrigger(dialog, "Recipients").click();
    const recipients = page.getByRole("listbox", { name: "Recipients options" });
    await recipients.getByRole("option", { exact: true, name: RECIPIENT }).click();
    await page.keyboard.press("Escape");
    await expect(recipients).toHaveCount(0);
    const field = dialog.getByRole("textbox", { name: "Comment" });
    await field.fill("Name the owner of the mirror.\n".repeat(8));
    const open: OpenDialog = {
      buttons: [
        dialog.getByRole("button", { exact: true, name: "Send" }),
        dialog.getByRole("button", { name: "Cancel" }),
      ],
      dialog,
      field,
      inFront: ["the update banner"],
      words: [dialog.getByRole("heading", { name: "New message" })],
    };
    await showUpdateBanner(page);
    for (const size of [PHONE, ...SIDEWAYS_SIZES]) {
      await page.setViewportSize(size);
      await expectDialogInReach(page, "new-message-dialog", size, open);
    }
  } finally {
    await context.close();
  }
});

test("the update banner leaves Search and the banner's Reload in reach on a phone held sideways, and its field in place while the rest scrolls @foot", async ({
  blockState,
  browser,
}) => {
  const { moves, path } = await blockState(searchDialogSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openWithRefusedMoves(page, moves, path);
    await serveNextBuild(page);
    await page.keyboard.press("Control+k");
    const dialog = page.getByRole("dialog", { name: "Search" });
    const field = dialog.getByRole("combobox", { name: "Search" });
    await field.fill("zzqx");
    const none = dialog.getByText('No results for "zzqx"');
    await expect(none).toBeVisible();
    const keys = dialog.getByTestId("search-keyboard-hints");
    await showUpdateBanner(page);
    const open: OpenDialog = {
      buttons: [],
      dialog,
      field,
      inFront: ["the update banner"],
      words: [none, keys],
    };
    for (const size of SIDEWAYS_SIZES) {
      await page.setViewportSize(size);
      await expectDialogInReach(page, "search:none", size, open);
      await keys.scrollIntoViewIfNeeded();
      await expect(field).toBeInViewport({ ratio: 1 });
      await field.press("End");
      await field.pressSequentially("z");
      await expect(field).toBeInViewport({ ratio: 1 });
      await field.fill("zzqx");
      await expect(none).toBeVisible();
    }
  } finally {
    await context.close();
  }
});

test("the update banner leaves the last of many results of Search, its line of keys and the banner's Reload in reach on a phone and a desktop @foot", async ({
  blockState,
  browser,
}) => {
  const { moves, path } = await blockState(searchDialogSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openWithRefusedMoves(page, moves, path);
    await serveNextBuild(page);
    await page.keyboard.press("Control+k");
    const dialog = page.getByRole("dialog", { name: "Search" });
    const field = dialog.getByRole("combobox", { name: "Search" });
    await field.fill(SEARCH_WORDS);
    const results = dialog.getByRole("option");
    await expect.poll(() => results.count()).toBeGreaterThan(10);
    await showUpdateBanner(page);
    const open: OpenDialog = {
      buttons: [],
      dialog,
      field,
      inFront: ["the update banner"],
      words: [results.last(), dialog.getByTestId("search-keyboard-hints")],
    };
    for (const size of DIALOG_SIZES) {
      await page.setViewportSize(size);
      await expectDialogInReach(page, "search:many", size, open);
    }
  } finally {
    await context.close();
  }
});

test("the update banner leaves the open Unsubscribe dialog and the banner's Reload in reach on a phone, upright and sideways @foot", async ({
  blockState,
  browser,
}) => {
  const { ask } = await blockState(unsubscribeDialogSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await serveNextBuild(page);
    for (const size of [PHONE, SIDEWAYS_PHONE]) {
      await page.setViewportSize(size);
      await page.goto(inboxAt(ask));
      const recipients = await openCardRecipients(page.getByTestId(`ask-${ask}`));
      await recipients.getByRole("button", { name: "Unsubscribe" }).click();
      const dialog = page.getByRole("dialog", { name: "Unsubscribe" });
      await expect(dialog).toBeVisible();
      await showUpdateBanner(page);
      const open: OpenDialog = {
        buttons: [
          dialog.getByRole("button", { name: "Cancel" }),
          dialog.getByRole("button", { name: "Confirm" }),
        ],
        dialog,
        inFront: ["the update banner"],
        words: [dialog.getByText("You cannot take a request back.")],
      };
      await expectDialogInReach(page, "unsubscribe-dialog", size, open);
    }
  } finally {
    await context.close();
  }
});
