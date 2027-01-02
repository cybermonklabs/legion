/** @stack real the floats are a write Dispatch refuses and the builds every live process serves,
 *  and each dialog opens from a question, an approval or a version that the server holds */
import { openCardRecipients } from "./ask-card";
import { listTrigger } from "./filters";
import {
  createIssueDialogSeed,
  type DialogSeed,
  declineDialogSeed,
  newMessageDialogSeed,
  RECIPIENT,
  requestChangesDialogSeed,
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
const SIDEWAYS_SIZES: readonly Size[] = [SIDEWAYS_PHONE, { width: 667, height: 375 }];
const SMALL_PHONE: Size = { width: 320, height: 568 };
const PHONE_SIZES: readonly Size[] = [...SIDEWAYS_SIZES, SMALL_PHONE];

interface OpenDialog {
  readonly buttons: readonly Locator[];
  readonly dialog: Locator;
  readonly field?: Locator;
  readonly words: readonly Locator[];
}

interface PartInDialog {
  readonly height: number;
  readonly inDialog: boolean;
  readonly line: number;
  readonly seen: number;
}

async function partInSight(dialog: Locator, part: Locator): Promise<PartInDialog> {
  const frame = await dialog.elementHandle();
  return part.evaluate((element, frame) => {
    const box = element.getBoundingClientRect();
    const { lineHeight, paddingBottom, paddingTop } = getComputedStyle(element);
    let { bottom, top } = box;
    if (element instanceof HTMLTextAreaElement) {
      top += element.clientTop + Number.parseFloat(paddingTop);
      bottom -= element.clientTop + Number.parseFloat(paddingBottom);
    }
    const across = [0.1, 0.5, 0.9].map((share) => box.left + box.width * share);
    let seen = 0;
    for (let y = top + 0.5; y < bottom; y += 1) {
      if (across.every((x) => element.contains(document.elementFromPoint(x, y)))) seen += 1;
    }
    const edge = frame?.getBoundingClientRect();
    return {
      height: box.height,
      inDialog: edge !== undefined && box.top >= edge.top - 0.5 && box.bottom <= edge.bottom + 0.5,
      line: Number.parseFloat(lineHeight),
      seen,
    };
  }, frame);
}

async function readPart({ dialog }: OpenDialog, part: Locator): Promise<PartInDialog> {
  await part.scrollIntoViewIfNeeded();
  return partInSight(dialog, part);
}

async function outOfReach(open: OpenDialog): Promise<string[]> {
  const problems: string[] = [];
  const { buttons, field, words } = open;
  if (field !== undefined) {
    const { line, seen } = await readPart(open, field);
    if (!(seen >= line)) problems.push(`the field shows ${seen} px, and a line takes ${line}`);
  }
  for (const part of [...words, ...buttons]) {
    const { height, inDialog, seen } = await readPart(open, part);
    const name = await part.innerText();
    if (!inDialog) problems.push(`${name} stands out of the dialog`);
    if (seen < height - 2) problems.push(`${name} shows ${seen} of its ${Math.round(height)} px`);
  }
  return problems;
}

async function expectDialogInReach(
  name: string,
  { height, width }: Size,
  open: OpenDialog
): Promise<void> {
  await expect.poll(() => outOfReach(open), { message: `${name} ${width}x${height}` }).toEqual([]);
  if (open.field !== undefined) {
    await open.field.click({ timeout: 5_000 });
    await expect(open.field).toBeFocused();
  }
  for (const button of open.buttons) await button.click({ timeout: 5_000, trial: true });
}

async function expectBothInReach(
  page: Page,
  name: string,
  size: Size,
  open: OpenDialog
): Promise<void> {
  await expectDialogInReach(name, size, open);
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
    words: [refusal],
  };
}

async function openRequestChanges(page: Page, path: string): Promise<OpenDialog> {
  await page.goto(path);
  await expect(pendingWrites(page)).toBeVisible();
  await page.getByRole("button", { exact: true, name: "Request changes" }).click();
  const dialog = page.getByRole("dialog", { name: "Request changes" });
  const field = dialog.getByLabel("Reason");
  await field.fill("Name the owner of the mirror.");
  return {
    buttons: [
      dialog.getByRole("button", { name: "Cancel" }),
      dialog.getByRole("button", { name: "Request changes" }),
    ],
    dialog,
    field,
    words: [dialog.getByRole("heading")],
  };
}

const OVER_PENDING: readonly {
  readonly from: Size;
  readonly name: string;
  readonly open: (page: Page, path: string) => Promise<OpenDialog>;
  readonly seed: DialogSeed;
  readonly touch?: true;
}[] = [
  { from: PHONE, name: "decline", open: openRefusedDecline, seed: declineDialogSeed },
  {
    from: DESKTOP,
    name: "Request changes",
    open: openRequestChanges,
    seed: requestChangesDialogSeed,
    touch: true,
  },
];

for (const { from, name, open, seed, touch } of OVER_PENDING) {
  // SLOW(>=2s): three refused writes made, and the dialog read at three sizes without and with the banner.
  test(`Pending changes, alone and under the update banner, leaves the open ${name} dialog in reach on a phone, upright and sideways${touch ? ", by touch" : ""} @foot`, async ({
    blockState,
    browser,
  }) => {
    const { moves, path } = await blockState(seed);
    const context = await asUser(browser, "alice", touch ? { hasTouch: true, isMobile: true } : {});
    try {
      const page = await context.newPage();
      await openWithRefusedMoves(page, moves, path);
      await page.setViewportSize(from);
      const opened = await open(page, path);
      for (const size of PHONE_SIZES) {
        await page.setViewportSize(size);
        await expectDialogInReach(name, size, opened);
      }
      await serveNextBuild(page);
      await showUpdateBanner(page);
      for (const size of PHONE_SIZES) {
        await page.setViewportSize(size);
        await expectBothInReach(page, name, size, opened);
      }
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): a refused write made, and the dialog read at two sizes without the banner and at three with it.
test("Create issue stands in front of Pending changes at the full height of a phone held sideways, and the update banner leaves it and the banner's Reload in reach, also on a small phone @foot", async ({
  blockState,
  browser,
}) => {
  const { moves, path } = await blockState(createIssueDialogSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openWithRefusedMoves(page, moves, path);
    await page.keyboard.press("c");
    const dialog = page.getByRole("dialog", { name: "Create issue" });
    const field = dialog.getByRole("textbox", { name: "Title" });
    await field.fill("Name the owner of the mirror");
    const open: OpenDialog = {
      buttons: [
        dialog.getByRole("button", { name: "Cancel" }),
        dialog.getByRole("button", { exact: true, name: "Create" }),
      ],
      dialog,
      field,
      words: [dialog.getByRole("heading", { name: "Create issue" })],
    };
    for (const size of SIDEWAYS_SIZES) {
      await page.setViewportSize(size);
      await expect.poll(async () => (await dialog.boundingBox())?.height).toBe(size.height);
      await expectDialogInReach("create-issue", size, open);
    }
    await serveNextBuild(page);
    await showUpdateBanner(page);
    for (const size of PHONE_SIZES) {
      await page.setViewportSize(size);
      await expectBothInReach(page, "create-issue", size, open);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a refused write made, and the dialog opened and refused at three sizes.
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
    for (const size of [PHONE, DESKTOP, SIDEWAYS_PHONE]) {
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
        words: [dialog.getByRole("heading"), refusal],
      };
      await expectBothInReach(page, "version-dialog", size, open);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a refused write made, and the dialog read at three sizes.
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
      words: [dialog.getByRole("heading", { name: "New message" })],
    };
    await showUpdateBanner(page);
    for (const size of [PHONE, ...SIDEWAYS_SIZES]) {
      await page.setViewportSize(size);
      await expectBothInReach(page, "new-message-dialog", size, open);
    }
  } finally {
    await context.close();
  }
});

test("PLAIN 1: the update banner leaves the open New message dialog and the banner's Reload in reach on a phone, upright and sideways @foot", async ({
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
      words: [dialog.getByRole("heading", { name: "New message" })],
    };
    await showUpdateBanner(page);
    for (const size of [PHONE, ...SIDEWAYS_SIZES]) {
      await page.setViewportSize(size);
      await expectBothInReach(page, "new-message-dialog", size, open);
    }
  } finally {
    await context.close();
  }
});

test("PLAIN 2: the update banner leaves the open New message dialog and the banner's Reload in reach on a phone, upright and sideways @foot", async ({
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
      words: [dialog.getByRole("heading", { name: "New message" })],
    };
    await showUpdateBanner(page);
    for (const size of [PHONE, ...SIDEWAYS_SIZES]) {
      await page.setViewportSize(size);
      await expectBothInReach(page, "new-message-dialog", size, open);
    }
  } finally {
    await context.close();
  }
});

test("PLAIN 3: the update banner leaves the open New message dialog and the banner's Reload in reach on a phone, upright and sideways @foot", async ({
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
      words: [dialog.getByRole("heading", { name: "New message" })],
    };
    await showUpdateBanner(page);
    for (const size of [PHONE, ...SIDEWAYS_SIZES]) {
      await page.setViewportSize(size);
      await expectBothInReach(page, "new-message-dialog", size, open);
    }
  } finally {
    await context.close();
  }
});

test("PLAIN 4: the update banner leaves the open New message dialog and the banner's Reload in reach on a phone, upright and sideways @foot", async ({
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
      words: [dialog.getByRole("heading", { name: "New message" })],
    };
    await showUpdateBanner(page);
    for (const size of [PHONE, ...SIDEWAYS_SIZES]) {
      await page.setViewportSize(size);
      await expectBothInReach(page, "new-message-dialog", size, open);
    }
  } finally {
    await context.close();
  }
});

test("PLAIN 5: the update banner leaves the open New message dialog and the banner's Reload in reach on a phone, upright and sideways @foot", async ({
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
      words: [dialog.getByRole("heading", { name: "New message" })],
    };
    await showUpdateBanner(page);
    for (const size of [PHONE, ...SIDEWAYS_SIZES]) {
      await page.setViewportSize(size);
      await expectBothInReach(page, "new-message-dialog", size, open);
    }
  } finally {
    await context.close();
  }
});

test("LATE 1: the update banner leaves the open New message dialog and the banner's Reload in reach on a phone, upright and sideways @foot", async ({
  blockState,
  browser,
}) => {
  const { moves, path } = await blockState(newMessageDialogSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.route(/\/assets\/Inbox-[^/]*\.js/, async (route) => {
      await new Promise((done) => setTimeout(done, 3_000));
      await route.continue();
    });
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
      words: [dialog.getByRole("heading", { name: "New message" })],
    };
    await showUpdateBanner(page);
    for (const size of [PHONE, ...SIDEWAYS_SIZES]) {
      await page.setViewportSize(size);
      await expectBothInReach(page, "new-message-dialog", size, open);
    }
  } finally {
    await context.close();
  }
});

test("LATE 2: the update banner leaves the open New message dialog and the banner's Reload in reach on a phone, upright and sideways @foot", async ({
  blockState,
  browser,
}) => {
  const { moves, path } = await blockState(newMessageDialogSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.route(/\/assets\/Inbox-[^/]*\.js/, async (route) => {
      await new Promise((done) => setTimeout(done, 3_000));
      await route.continue();
    });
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
      words: [dialog.getByRole("heading", { name: "New message" })],
    };
    await showUpdateBanner(page);
    for (const size of [PHONE, ...SIDEWAYS_SIZES]) {
      await page.setViewportSize(size);
      await expectBothInReach(page, "new-message-dialog", size, open);
    }
  } finally {
    await context.close();
  }
});

test("LATE WITH THE WAIT 1: the update banner leaves the open New message dialog and the banner's Reload in reach on a phone, upright and sideways @foot", async ({
  blockState,
  browser,
}) => {
  const { moves, path } = await blockState(newMessageDialogSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.route(/\/assets\/Inbox-[^/]*\.js/, async (route) => {
      await new Promise((done) => setTimeout(done, 3_000));
      await route.continue();
    });
    await openWithRefusedMoves(page, moves, path);
    await serveNextBuild(page);
    await expect(page.getByRole("button", { exact: true, name: "New message" })).toBeVisible();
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
      words: [dialog.getByRole("heading", { name: "New message" })],
    };
    await showUpdateBanner(page);
    for (const size of [PHONE, ...SIDEWAYS_SIZES]) {
      await page.setViewportSize(size);
      await expectBothInReach(page, "new-message-dialog", size, open);
    }
  } finally {
    await context.close();
  }
});

test("LATE WITH THE WAIT 2: the update banner leaves the open New message dialog and the banner's Reload in reach on a phone, upright and sideways @foot", async ({
  blockState,
  browser,
}) => {
  const { moves, path } = await blockState(newMessageDialogSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.route(/\/assets\/Inbox-[^/]*\.js/, async (route) => {
      await new Promise((done) => setTimeout(done, 3_000));
      await route.continue();
    });
    await openWithRefusedMoves(page, moves, path);
    await serveNextBuild(page);
    await expect(page.getByRole("button", { exact: true, name: "New message" })).toBeVisible();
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
      words: [dialog.getByRole("heading", { name: "New message" })],
    };
    await showUpdateBanner(page);
    for (const size of [PHONE, ...SIDEWAYS_SIZES]) {
      await page.setViewportSize(size);
      await expectBothInReach(page, "new-message-dialog", size, open);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): three refused writes made, and a search read and scrolled at two sizes.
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
      words: [none, keys],
    };
    for (const size of SIDEWAYS_SIZES) {
      await page.setViewportSize(size);
      await expectBothInReach(page, "search:none", size, open);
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

async function openManyResults(
  page: Page,
  moves: readonly string[],
  path: string
): Promise<{ readonly dialog: Locator; readonly field: Locator; readonly results: Locator }> {
  await openWithRefusedMoves(page, moves, path);
  await serveNextBuild(page);
  await page.keyboard.press("Control+k");
  const dialog = page.getByRole("dialog", { name: "Search" });
  const field = dialog.getByRole("combobox", { name: "Search" });
  await field.fill(SEARCH_WORDS);
  const results = dialog.getByRole("option");
  await expect.poll(() => results.count()).toBeGreaterThan(10);
  await showUpdateBanner(page);
  return { dialog, field, results };
}

// SLOW(>=2s): sixteen issues seeded, three refused writes made, and the results read at two sizes.
test("the update banner leaves the last of many results of Search, its line of keys and the banner's Reload in reach on a phone and a desktop @foot", async ({
  blockState,
  browser,
}) => {
  const { moves, path } = await blockState(searchDialogSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { dialog, field, results } = await openManyResults(page, moves, path);
    const open: OpenDialog = {
      buttons: [],
      dialog,
      field,
      words: [results.last(), dialog.getByTestId("search-keyboard-hints")],
    };
    for (const size of [PHONE, DESKTOP]) {
      await page.setViewportSize(size);
      await expectBothInReach(page, "search:many", size, open);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): sixteen issues seeded, three refused writes made, and each result chosen at two sizes.
test("under the update banner on a phone held sideways, each result of Search that the arrow keys choose stands whole below the field, also once the dialog is scrolled to its end @foot", async ({
  blockState,
  browser,
}) => {
  const { moves, path } = await blockState(searchDialogSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { dialog, field, results } = await openManyResults(page, moves, path);
    const chosen = dialog.getByRole("option", { selected: true });
    const hiddenOfChosen = async () => {
      const { height, seen } = await partInSight(dialog, chosen);
      return height - seen;
    };
    const presses = await results.count();
    for (const { height, width } of [SIDEWAYS_PHONE, { width: 568, height: 320 }]) {
      await page.setViewportSize({ height, width });
      for (let press = 1; press <= presses; press += 1) {
        const before = await field.getAttribute("aria-activedescendant");
        await dialog.evaluate((frame) => frame.scrollTo(0, frame.scrollHeight));
        await field.press("ArrowUp");
        await expect(field).not.toHaveAttribute("aria-activedescendant", before ?? "");
        await expect
          .poll(hiddenOfChosen, { message: `press ${press} at ${width}x${height}` })
          .toBeLessThanOrEqual(2);
      }
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the dialog opened from a fresh load at two sizes.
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
        words: [dialog.getByText("You cannot take a request back.")],
      };
      await expectBothInReach(page, "unsubscribe-dialog", size, open);
    }
  } finally {
    await context.close();
  }
});
