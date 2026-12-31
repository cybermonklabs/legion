/** @stack real the floats are a write Dispatch refuses and the builds every live process serves,
 *  and each page's scrollers reach the foot only with what the server holds: the review corpus, a
 *  margin of asks, a transcript the relay replays and a long Inbox document */
import { openCardRecipients } from "./ask-card";
import {
  discardPending,
  dismissBanner,
  openWithFloats,
  openWithRefusedMoves,
  refuseChanges,
  refuseStartNext,
  reloadWithBanner,
  routeFloats,
  serveNextBuild,
  updateBanner,
} from "./foot-floats";
import {
  expectFootClear,
  expectNoEndRoom,
  FOOT_NAMES,
  footCellLine,
  navigationProblems,
  readFootElements,
  readFootEnds,
  readSidewaysBox,
  type SidewaysReading,
  sampleFootRest,
} from "./foot-probe";
import {
  AFTER_CODE,
  AGENT_TITLES,
  agentsSeed,
  CODE_LINES,
  CONVERSATION_MESSAGES,
  declineDialogSeed,
  heldFootSeed,
  inboxSeed,
  LIVE_SESSION,
  listsSeed,
  liveSeed,
  MARGIN_WORDS,
  marginSeed,
  requestChangesDialogSeed,
  reviewCorpus,
  stickySeed,
  unsubscribeDialogSeed,
  versionDialogSeed,
} from "./foot-sweep.seeds";
import { inboxPane, selectedRow } from "./inbox-pane";
import { APPROVAL_FOOT, inboxAt } from "./inbox-pane-scroll";
import { withIssuePage } from "./issue-page-option";
import { pendingWrites } from "./keyed-writes";
import { expectConversationInFront } from "./live-view-cost";
import {
  issueFileVideoRoute,
  listedRequests,
  routeRows,
  waitForRouteSettled,
} from "./review-routes";
import { settledValue } from "./settled";
import { type Browser, expect, type Locator, NO_SERVER_STATE, type Page, test } from "./test";
import { asUser } from "./users";

test.use({ seededByBlock: true });

type Size = { readonly width: number; readonly height: number };

const ROUTE_SIZES: readonly Size[] = [
  { width: 1280, height: 800 },
  { width: 1920, height: 1080 },
];

const SURFACE_SIZES: readonly Size[] = [
  { width: 360, height: 640 },
  { width: 1920, height: 1080 },
];

const STICKY_SIZES: readonly Size[] = [
  { width: 1280, height: 720 },
  { width: 1600, height: 1000 },
  { width: 1920, height: 1080 },
];

const SIDEWAYS_SIZE: Size = { width: 1600, height: 1000 };

const MOMENT_SIZES: readonly Size[] = [
  { width: 1280, height: 720 },
  { width: 1600, height: 1000 },
];

type Shown = "pending" | "banner" | "bar";

function cellName(page: string, size: Size, shown: readonly Shown[]): string {
  return `${page} ${size.width}x${size.height} ${shown.join("+") || "none"}`;
}

async function expectStuckInPlace(page: Page, cell: string): Promise<void> {
  let problems: readonly string[] = ["the page was never read"];
  try {
    await expect
      .poll(
        async () => {
          await page.evaluate(readFootEnds, FOOT_NAMES);
          problems = await page.evaluate(() => {
            const stuck = [
              ...(document.getElementById("main-content")?.querySelectorAll("*") ?? []),
            ].filter((element) => {
              const { position, top } = getComputedStyle(element);
              return position === "sticky" && top !== "auto";
            });
            const rail = document.querySelector('nav[data-testid="icon-rail"]');
            return [...stuck, ...(rail === null ? [] : [rail])].flatMap((element) => {
              const box = element.getBoundingClientRect();
              if (box.height === 0 || box.bottom <= 0) return [];
              const place = Number.parseFloat(getComputedStyle(element).top) || 0;
              if (box.top >= place - 1) return [];
              const testid = element.getAttribute("data-testid");
              const label = element.getAttribute("aria-label");
              const called = testid ?? label ?? element.tagName.toLowerCase();
              return [
                `${called}'s top is at y ${Math.round(box.top)}, above its place at ${place}`,
              ];
            });
          });
          return problems;
        },
        { message: `${cell}: every stuck element keeps its place at the end of the scroll` }
      )
      .toEqual([]);
  } finally {
    console.log(footCellLine(cell, problems));
  }
}

async function readEverySize(
  page: Page,
  name: string,
  shown: readonly Shown[],
  { stuck = false, sizes = SURFACE_SIZES }: { stuck?: boolean; sizes?: readonly Size[] } = {}
): Promise<void> {
  if (shown.includes("pending")) await expect(pendingWrites(page)).toBeVisible();
  if (shown.includes("banner")) await expect(updateBanner(page)).toBeVisible();
  if (shown.includes("bar")) await expect(page.getByRole("toolbar")).toBeVisible();
  const floatShown = shown.includes("pending") || shown.includes("banner");
  for (const size of sizes) {
    await page.setViewportSize(size);
    const cell = cellName(name, size, shown);
    if (floatShown) await expectFootClear(page, cell);
    else await expectNoEndRoom(page, cell);
    if (floatShown && stuck) await expectStuckInPlace(page, cellName(`${name}:stuck`, size, shown));
  }
}

const ROUTES_PER_ROW = 2;

for (const routes of routeRows(ROUTES_PER_ROW)) {
  const names = routes.map((route) => route.name).join(", ");
  // If this test fails because it is brittle, delete it.
  test(`both floats leave the foot clear on ${names} at desktop endpoints, and no end room once closed @foot`, async ({
    blockState,
    browser,
  }) => {
    const includeVideo = routes.includes(issueFileVideoRoute);
    const { refused, review } = await blockState(reviewCorpus(includeVideo));
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await routeFloats(page, refused);
      for (const route of routes) {
        await page.setViewportSize(ROUTE_SIZES[0]);
        await openWithFloats(page, refused, route.path(review));
        for (const size of ROUTE_SIZES) {
          await page.setViewportSize(size);
          await waitForRouteSettled(page, route, listedRequests(page));
          await expectFootClear(page, cellName(route.name, size, ["pending", "banner"]));
        }
        await dismissBanner(page);
        await discardPending(page);
        await expectNoEndRoom(page, cellName(route.name, ROUTE_SIZES[1], []));
      }
    } finally {
      await context.close();
    }
  });
}

interface Surface {
  readonly name: string;
  readonly path: string;
  readonly ready: (page: Page) => Promise<void>;
  readonly first?: (page: Page) => Promise<void>;
  readonly stuck?: true;
  readonly sizes?: readonly Size[];
}

async function sweepSurface(page: Page, refusedKey: string, surface: Surface): Promise<void> {
  await routeFloats(page, refusedKey);
  await openWithFloats(page, refusedKey, surface.path);
  await surface.first?.(page);
  await surface.ready(page);
  const stuck = surface.stuck === true;
  const sizes = surface.sizes ?? SURFACE_SIZES;
  await readEverySize(page, surface.name, ["pending", "banner"], { stuck, sizes });
  await discardPending(page);
  await dismissBanner(page);
  await readEverySize(page, surface.name, [], { sizes });
}

function tableControls(page: Page) {
  return {
    select: (key: string) => page.getByRole("checkbox", { name: `Select ${key}`, exact: true }),
    toolbar: page.getByRole("toolbar"),
    toStart: () =>
      page.evaluate(() => {
        window.scrollTo(0, 0);
        const box = document.querySelector<HTMLElement>('[data-testid="issues-table-scroll"]');
        if (box !== null) box.scrollTop = 0;
      }),
  };
}

async function withTable(
  browser: Browser,
  { refused, other }: { readonly refused: string; readonly other: string },
  read: (page: Page, refused: string, other: string) => Promise<void>
): Promise<void> {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await routeFloats(page, refused);
    await page.goto("/projects/CORE/issues");
    await page.evaluate(() => window.dispatchEvent(new Event("focus")));
    await read(page, refused, other);
  } finally {
    await context.close();
  }
}

// SLOW(>=2s): the foot settled at two sizes in each of four sets of floats.
test("the floats leave the foot of the issues table clear with the selection bar hidden @foot", async ({
  blockState,
  browser,
}) => {
  await withTable(browser, await blockState(listsSeed), async (page, refused) => {
    const { toolbar, toStart } = tableControls(page);
    await readEverySize(page, "issues-table", ["banner"]);
    await toStart();
    await refuseStartNext(page, refused);
    await toolbar.getByRole("button", { name: "Clear selection" }).click({ timeout: 5_000 });
    await expect(toolbar).toHaveCount(0);
    await readEverySize(page, "issues-table", ["pending", "banner"]);
    await dismissBanner(page);
    await readEverySize(page, "issues-table", ["pending"]);
    await discardPending(page);
    await readEverySize(page, "issues-table", []);
  });
});

// SLOW(>=2s): the foot settled at two sizes before and after a refused write.
test("the floats leave the foot of the issues table clear with the selection bar and the update banner shown @foot", async ({
  blockState,
  browser,
}) => {
  await withTable(browser, await blockState(listsSeed), async (page, refused, other) => {
    const { select, toStart } = tableControls(page);
    await select(refused).check();
    await readEverySize(page, "issues-table", ["banner", "bar"]);
    await toStart();
    await refuseStartNext(page, refused);
    await select(refused).setChecked(false);
    await select(other).check();
    await readEverySize(page, "issues-table", ["pending", "banner", "bar"]);
  });
});

// SLOW(>=2s): the foot settled at two sizes before and after a refused write is discarded.
test("the floats leave the foot of the issues table clear with the selection bar shown and the update banner dismissed @foot", async ({
  blockState,
  browser,
}) => {
  await withTable(browser, await blockState(listsSeed), async (page, refused, other) => {
    const { select } = tableControls(page);
    await dismissBanner(page);
    await refuseStartNext(page, refused);
    await select(refused).setChecked(false);
    await select(other).check();
    await readEverySize(page, "issues-table", ["pending", "bar"]);
    await discardPending(page);
    await readEverySize(page, "issues-table", ["bar"]);
  });
});

test("both floats leave the foot of the Board clear on a phone and wide desktop @foot", async ({
  blockState,
  browser,
}) => {
  const { refused } = await blockState(listsSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const board = page.getByRole("region", { exact: true, name: "Project board" });
    await sweepSurface(page, refused, {
      name: "board",
      path: "/projects/CORE/issues",
      ready: async () => {
        await expect(
          board.getByRole("article").filter({ hasText: "Filler issue number" }).first()
        ).toBeVisible();
      },
      first: async () => {
        await page.getByRole("button", { name: "Board" }).click();
        await expect(page.getByRole("button", { name: "Board" })).toHaveAttribute(
          "aria-pressed",
          "true"
        );
      },
    });
  } finally {
    await context.close();
  }
});

test("both floats leave the foot of the Agents page clear on a phone and wide desktop @foot", async ({
  blockState,
  browser,
}) => {
  const { refused } = await blockState(agentsSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const broadcast = page.getByRole("region", { name: "Broadcast" });
    await sweepSurface(page, refused, {
      name: "agents",
      path: "/agents",
      ready: async () => {
        await expect(
          page.getByRole("region", { name: "Replied, no longer connected" })
        ).toBeVisible();
        for (const title of AGENT_TITLES.slice(0, 3)) {
          await page.getByRole("checkbox", { name: `Select ${title} for broadcast` }).check();
        }
        await expect(
          broadcast.getByRole("list", { name: "Selected agents" }).getByRole("listitem")
        ).toHaveCount(3);
      },
    });
  } finally {
    await context.close();
  }
});

test("both floats leave the foot of the issue page clear on a phone and wide desktop @foot", async ({
  blockState,
  browser,
}) => {
  const { refused, reviewed } = await blockState(marginSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await sweepSurface(page, refused, {
      name: "issue-page",
      path: `/issues/${reviewed}/spec`,
      ready: async () => {
        await expect(page.locator("[data-margin-item]")).toHaveCount(MARGIN_WORDS.length);
      },
    });
  } finally {
    await context.close();
  }
});

test("both floats leave the foot of the new issue page's frame clear on a phone and wide desktop @foot", async ({
  blockState,
  browser,
}) => {
  const { refused, reviewed } = await blockState(marginSeed);
  const context = await asUser(browser, "alice");
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await sweepSurface(page, refused, {
      name: "issue-frame",
      path: `/issues/${reviewed}/conversation`,
      ready: async () => {
        await expect(page.locator("[data-issue-page]")).toHaveCount(1);
        await expect(page.locator("[data-issue-page]")).toContainText(MARGIN_WORDS.at(-1) ?? "");
      },
      stuck: true,
    });
  } finally {
    await context.close();
  }
});

test("both floats leave the foot of the Inbox clear on a phone and wide desktop @foot", async ({
  blockState,
  browser,
}) => {
  const { approvalAskId, refused } = await blockState(inboxSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await sweepSurface(page, refused, {
      name: "inbox",
      path: inboxAt(approvalAskId),
      ready: async () => {
        await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", approvalAskId);
        await expect(inboxPane(page)).toContainText(APPROVAL_FOOT);
      },
    });
  } finally {
    await context.close();
  }
});

const HELD_FOOT_SIZES: readonly Size[] = [
  { width: 390, height: 844 },
  { width: 1024, height: 768 },
  { width: 1280, height: 800 },
];

test("Pending changes with three refused writes, then one, stands clear of the Inbox card's held foot on a phone, at 1024 and at 1280 px @foot", async ({
  blockState,
  browser,
}) => {
  const { approvalAskId, moves } = await blockState(heldFootSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const rows = await openWithRefusedMoves(page, moves, inboxAt(approvalAskId));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", approvalAskId);
    await expect(inboxPane(page)).toContainText(APPROVAL_FOOT);
    for (const left of [3, 1]) {
      while ((await rows.count()) > left) {
        const count = await rows.count();
        await rows.first().getByRole("button", { name: "Discard", exact: true }).click();
        await expect(rows).toHaveCount(count - 1);
      }
      for (const size of HELD_FOOT_SIZES) {
        await page.setViewportSize(size);
        await expect(page.locator("[data-held-foot]")).toBeVisible();
        await expectFootClear(page, cellName(`inbox:${left} pending`, size, ["pending"]));
      }
    }
  } finally {
    await context.close();
  }
});

const PHONE: Size = { width: 390, height: 664 };
const DIALOG_SIZES: readonly Size[] = [PHONE, { width: 1280, height: 720 }];

async function coveredByAFloat(
  covers: Readonly<Record<string, Locator>>,
  parts: readonly Locator[]
): Promise<string[]> {
  const boxOf = async (part: Locator) => {
    const box = await part.boundingBox();
    if (box === null) throw new Error("a part of the dialog or a float is not drawn");
    return box;
  };
  const floats = await Promise.all(
    Object.entries(covers).map(async ([name, cover]) => ({ ...(await boxOf(cover)), name }))
  );
  const covered: string[] = [];
  for (const part of parts) {
    await part.scrollIntoViewIfNeeded();
    const box = await boxOf(part);
    for (const float of floats) {
      if (
        box.x < float.x + float.width &&
        box.x + box.width > float.x &&
        box.y < float.y + float.height &&
        box.y + box.height > float.y
      ) {
        covered.push(
          `${await part.innerText()} at ${Math.round(box.y)} under ${float.name} at ${Math.round(float.y)}`
        );
      }
    }
  }
  return covered;
}

async function expectDialogInReach(
  page: Page,
  cell: string,
  covers: Readonly<Record<string, Locator>>,
  words: readonly Locator[],
  buttons: readonly Locator[],
  field?: Locator
): Promise<void> {
  await expect
    .poll(() => coveredByAFloat(covers, [...words, ...buttons]), { message: cell })
    .toEqual([]);
  if (field !== undefined) {
    await field.click({ timeout: 5_000 });
    await expect(field).toBeFocused();
  }
  const reload = updateBanner(page).getByRole("button", { name: "Reload" });
  for (const button of [...buttons, reload]) {
    await button.click({ timeout: 5_000, trial: true });
  }
}

for (const refusedMoves of [1, 3]) {
  test(`the update banner and Pending changes with ${refusedMoves} refused writes leave the open decline dialog and the banner's Reload in reach on a phone and a desktop @foot`, async ({
    blockState,
    browser,
  }) => {
    const { ask, moves } = await blockState(declineDialogSeed(refusedMoves));
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openWithRefusedMoves(page, moves, inboxAt(ask));
      await page.route(/\/api\/v\d\/asks\/[^/]+\/(?:decline|state)$/u, (route) =>
        route.fulfill({ status: 410, json: { code: "GONE", error: "This route is gone." } })
      );
      await serveNextBuild(page);
      for (const size of DIALOG_SIZES) {
        await page.setViewportSize(size);
        await page.goto(inboxAt(ask));
        await expect(page.locator("[data-held-foot]")).toBeVisible();
        await inboxPane(page).getByRole("button", { name: "More actions" }).first().click();
        await page.getByRole("menuitem", { name: "Decline to answer" }).click();
        const dialog = page.getByRole("dialog", { name: "Decline to answer" });
        const reason = dialog.getByRole("textbox");
        await reason.fill("The release owner decides this. Ask in the release room.");
        await dialog.getByRole("button", { name: "Decline to answer" }).click();
        const refusal = dialog.getByRole("alert");
        await expect(refusal).toBeVisible();
        await page.evaluate(() => window.dispatchEvent(new Event("focus")));
        await expect(updateBanner(page)).toBeVisible();
        await expectDialogInReach(
          page,
          cellName(`decline-dialog:${refusedMoves}`, size, ["banner", "pending"]),
          { "Pending changes": pendingWrites(page), "the update banner": updateBanner(page) },
          [refusal],
          [
            dialog.getByRole("button", { name: "Cancel" }),
            dialog.getByRole("button", { name: "Decline to answer" }),
          ],
          reason
        );
      }
    } finally {
      await context.close();
    }
  });
}

test("the update banner and Pending changes with 3 refused writes leave the open Request changes dialog and the banner's Reload in reach on a phone @foot", async ({
  blockState,
  browser,
}) => {
  const { issue, moves } = await blockState(requestChangesDialogSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openWithRefusedMoves(page, moves, `/issues/${issue}`);
    await serveNextBuild(page);
    await page.goto(`/issues/${issue}`);
    await expect(pendingWrites(page)).toBeVisible();
    await page.getByRole("button", { exact: true, name: "Request changes" }).click();
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    const reason = dialog.getByLabel("Reason");
    await reason.fill("Name the owner of the mirror.\n".repeat(8));
    await page.setViewportSize(PHONE);
    await page.evaluate(() => window.dispatchEvent(new Event("focus")));
    await expect(updateBanner(page)).toBeVisible();
    await expectDialogInReach(
      page,
      cellName("request-changes-dialog", PHONE, ["banner", "pending"]),
      { "Pending changes": pendingWrites(page), "the update banner": updateBanner(page) },
      [dialog.getByRole("heading")],
      [
        dialog.getByRole("button", { name: "Cancel" }),
        dialog.getByRole("button", { name: "Request changes" }),
      ],
      reason
    );
  } finally {
    await context.close();
  }
});

const SIDEWAYS_PHONE: Size = { width: 740, height: 320 };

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
      const summary = dialog.getByRole("textbox", { name: "What changed?" });
      await summary.fill("One hour is the window");
      await summary.press("Enter");
      const refusal = dialog.getByRole("alert");
      await expect(refusal).toBeVisible();
      await page.evaluate(() => window.dispatchEvent(new Event("focus")));
      await expect(updateBanner(page)).toBeVisible();
      await expect(page.getByTestId("pending-writes")).toBeVisible();
      await expectDialogInReach(
        page,
        cellName("version-dialog", size, ["banner", "pending"]),
        { "the update banner": updateBanner(page) },
        [dialog.getByRole("heading"), refusal],
        [
          dialog.getByRole("button", { name: "Cancel" }),
          dialog.getByRole("button", { name: "Save" }),
        ],
        summary
      );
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
      await page.evaluate(() => window.dispatchEvent(new Event("focus")));
      await expect(updateBanner(page)).toBeVisible();
      await expectDialogInReach(
        page,
        cellName("unsubscribe-dialog", size, ["banner"]),
        { "the update banner": updateBanner(page) },
        [dialog.getByText("You cannot take a request back.")],
        [
          dialog.getByRole("button", { name: "Cancel" }),
          dialog.getByRole("button", { name: "Confirm" }),
        ]
      );
    }
  } finally {
    await context.close();
  }
});

async function sweepLiveView(
  browser: Browser,
  refused: string,
  sizes: readonly Size[]
): Promise<void> {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await sweepSurface(page, refused, {
      name: "live-view",
      path: `/agents/${LIVE_SESSION}/live`,
      ready: () => expectConversationInFront(page, LIVE_SESSION),
      sizes,
    });
  } finally {
    await context.close();
  }
}

test("both floats leave the foot of an agent's live view clear on a phone and wide desktop @foot", async ({
  blockState,
  browser,
}) => {
  const { refused } = await blockState(liveSeed);
  await sweepLiveView(browser, refused, SURFACE_SIZES);
});

test("both floats leave the foot of an issue's Conversation clear on a phone and wide desktop @foot", async ({
  blockState,
  browser,
}) => {
  const { conversation, refused } = await blockState(listsSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await sweepSurface(page, refused, {
      name: "conversation",
      path: `/issues/${conversation}/conversation`,
      ready: async () => {
        await expect(page.getByRole("list", { name: "Conversation turns" })).toContainText(
          `Conversation message ${CONVERSATION_MESSAGES}`
        );
      },
    });
  } finally {
    await context.close();
  }
});

const BANNER_OVER_MARGIN_PX = 48;

async function widenMarginUnderBanner(page: Page): Promise<void> {
  const handle = page.getByRole("separator", { name: "Resize margin" });
  const over = () =>
    page.evaluate(() => {
      const margin = document.querySelector('aside[aria-label="Review margin"]');
      const banner = document.querySelector(
        '[role="status"][aria-label="A new version is available"]'
      );
      if (margin === null || banner === null) return 0;
      return banner.getBoundingClientRect().right - margin.getBoundingClientRect().left;
    });
  await handle.focus();
  let reach = await settledValue("the banner's reach over the margin", over);
  for (let press = 0; press < 40 && reach < BANNER_OVER_MARGIN_PX; press += 1) {
    await handle.press("ArrowLeft");
    const before = reach;
    reach = await settledValue(`the banner's reach after press ${press + 1}`, over);
    expect(reach, "the margin's handle widened nothing").toBeGreaterThan(before);
  }
  expect(
    reach,
    "the update banner never lay over the widened Review margin"
  ).toBeGreaterThanOrEqual(BANNER_OVER_MARGIN_PX);
}

async function expectStickyClear(page: Page, cell: string): Promise<void> {
  let problems: readonly string[] = ["the page was never read"];
  let main = "";
  try {
    await expect
      .poll(
        async () => {
          const ends = await page.evaluate(readFootEnds, FOOT_NAMES);
          const read = await page.evaluate(async ({ clearance, mark }) => {
            const once = () => {
              const column = document.querySelector<HTMLElement>(
                'aside[aria-label="Review margin"]'
              );
              const banner = document.querySelector(
                '[role="status"][aria-label="A new version is available"]'
              );
              const shell = document.getElementById("main-content");
              const mainRoom = shell?.hasAttribute(mark)
                ? `main holds ${shell.style.paddingBottom} of end room`
                : "main holds no end room";
              if (column === null) {
                return { main: mainRoom, boxes: [], problems: ["no Review margin shows"] };
              }
              if (banner === null) {
                return { main: mainRoom, boxes: [], problems: ["no update banner shows"] };
              }
              const a = column.getBoundingClientRect();
              const b = banner.getBoundingClientRect();
              const over =
                Math.min(a.right, b.right) - Math.max(a.left, b.left) > 1 &&
                Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 1;
              const room = Number.parseFloat(column.style.getPropertyValue(clearance)) || 0;
              return {
                main: mainRoom,
                boxes: [
                  `the Review margin at y ${Math.round(a.top)}-${Math.round(a.bottom)} ` +
                    `x ${Math.round(a.left)}-${Math.round(a.right)}`,
                  `the update banner at y ${Math.round(b.top)}-${Math.round(b.bottom)} ` +
                    `x ${Math.round(b.left)}-${Math.round(b.right)}`,
                ],
                problems: [
                  ...(over ? [] : ["the update banner does not lie over the Review margin"]),
                  ...(column.scrollHeight - room > column.clientHeight + 1
                    ? ["the Review margin's content does not fit it"]
                    : []),
                  ...(column.hasAttribute(mark) ? [] : [`the Review margin carries no ${mark}`]),
                  ...(document.body.hasAttribute(mark)
                    ? [`body carries ${mark} (${document.body.style.paddingBottom})`]
                    : []),
                ],
              };
            };
            const first = once();
            const frames = Promise.withResolvers<void>();
            requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
            await frames.promise;
            const second = once();
            const before = [...first.boxes, ...first.problems];
            const after = [...second.boxes, ...second.problems];
            const went = before.filter((piece) => !after.includes(piece));
            const came = after.filter((piece) => !before.includes(piece));
            if (went.length === 0 && came.length === 0) return second;
            return {
              ...second,
              problems: [
                ...second.problems,
                `the Review margin and the update banner were not settled: of two readings two ` +
                  `animation frames apart, the first read ` +
                  `${went.slice(0, 3).join("; ") || "nothing more"} and the second ` +
                  `${came.slice(0, 3).join("; ") || "nothing more"}`,
              ],
            };
          }, FOOT_NAMES);
          main = read.main;
          problems = [...read.problems, ...navigationProblems(ends)];
          return problems;
        },
        { message: cell }
      )
      .toEqual([]);
  } finally {
    console.log(`${footCellLine(cell, problems)} (${main})`);
  }
}

function readSideways(page: Page, toBanner: boolean): Promise<SidewaysReading> {
  return page.evaluate(readSidewaysBox, { after: AFTER_CODE, code: CODE_LINES[0], toBanner });
}

// SLOW(>=2s): an issue page read at three sizes at the end of every scroll, and a code block read
// at rest under the banner and after it closed.
// If this test fails because it is brittle, delete it.
test("a float over a sticky column leaves body without end room and the Navigation on the screen, and a box that scrolls only sideways keeps its height under a float @foot", async ({
  blockState,
  browser,
}) => {
  const { coded, plain, refused } = await blockState(stickySeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await routeFloats(page, refused);

    await page.setViewportSize(STICKY_SIZES[0]);
    await openWithFloats(page, refused, `/issues/${plain}`);
    await expect(page.getByRole("heading", { name: "Ship the parser" })).toBeVisible();
    for (const size of STICKY_SIZES) {
      await page.setViewportSize(size);
      await widenMarginUnderBanner(page);
      await expectStickyClear(page, `sticky-step ${size.width}x${size.height} banner`);
    }
    await page.getByRole("separator", { name: "Resize margin" }).dblclick();

    await reloadWithBanner(page, refused, `/issues/${coded}/spec`);
    await discardPending(page);
    await page.setViewportSize(SIDEWAYS_SIZE);
    const at = `${SIDEWAYS_SIZE.width}x${SIDEWAYS_SIZE.height}`;
    let shown: SidewaysReading | undefined;
    let rest = 0;
    try {
      await expect
        .poll(
          async () => {
            await readSideways(page, true);
            rest = (await page.evaluate(sampleFootRest, { ms: 500, names: FOOT_NAMES })).length;
            shown = await readSideways(page, false);
            return { ...shown, rest };
          },
          { message: `the code block under the banner, at rest, at ${at}` }
        )
        .toMatchObject({ overflow: "auto/auto", rest: 1, settled: true, under: true });
    } finally {
      console.log(
        footCellLine(
          `sideways-step ${at} banner`,
          shown?.under === true && shown.overflow === "auto/auto" && shown.settled && rest === 1
            ? []
            : [`the code block was read as ${JSON.stringify({ ...shown, rest })}`]
        )
      );
    }
    await dismissBanner(page);
    let closed: SidewaysReading | undefined;
    try {
      await expect
        .poll(
          async () => {
            closed = await readSideways(page, false);
            return { after: closed.after, height: closed.height, settled: closed.settled };
          },
          { message: `the code block's height and the paragraph after it, banner closed, at ${at}` }
        )
        .toEqual({ after: shown?.after, height: shown?.height, settled: true });
    } finally {
      console.log(
        footCellLine(
          `sideways-step ${at} none`,
          closed?.height === shown?.height && closed?.after === shown?.after && closed?.settled
            ? []
            : [
                `the code block is ${shown?.height}px under the banner and ${closed?.height}px ` +
                  `without it, and the paragraph after it at y ${shown?.after} and ${closed?.after}`,
              ]
        )
      );
    }
  } finally {
    await context.close();
  }
});

const AFTER_IT_GOES_MS = 500;

interface MomentEnd {
  readonly box: string | null;
  readonly last: string;
}

const TABLE_END: MomentEnd = {
  box: '[data-testid="issues-table-scroll"]',
  last: '[data-testid="issues-table-scroll"] [data-issue-row]',
};

const CONVERSATION_END: MomentEnd = { box: null, last: '[data-turn^="message:"]' };

const CHORD_INDICATOR = '[data-testid="chord-indicator"]';

const PENDING_CHANGES = '[aria-label="Pending changes"]';

const CHORD_ENDS = [
  { name: "chord-ended", end: (page: Page) => page.keyboard.press("F2") },
  { name: "chord-timed-out", end: () => Promise.resolve() },
] as const;

interface EndFrame {
  readonly at: number;
  readonly shown: boolean;
  readonly top: number;
  readonly marks: string;
}

declare global {
  interface Window {
    __footMoment?: {
      readonly frames: EndFrame[];
      readonly read: () => boolean;
      readonly stop: () => void;
    };
  }
}

async function standAtTheEnd(page: Page, end: MomentEnd, cell: string): Promise<void> {
  await expect
    .poll(
      () =>
        page.evaluate(async (box) => {
          const scrollers = [
            document.documentElement,
            ...(box === null ? [] : [document.querySelector(box)]),
          ];
          for (const scroller of scrollers) {
            if (scroller !== null) scroller.scrollTop = scroller.scrollHeight;
          }
          const frames = Promise.withResolvers<void>();
          requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
          await frames.promise;
          return scrollers.flatMap((scroller) => {
            if (scroller === null) return [`${box} is not in the page`];
            const gap = scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight;
            return gap > 1 ? [`${scroller.tagName} stands ${gap}px short of its end`] : [];
          });
        }, end.box),
      { message: `${cell}: every scroll at its real end` }
    )
    .toEqual([]);
}

async function theEndHasSettled(page: Page, end: MomentEnd, cell: string): Promise<void> {
  await standAtTheEnd(page, end, cell);
  await settledValue(`${cell}: the end of the scroll`, () =>
    page.evaluate(
      ({ box, last, names }) => {
        const scrollers = [
          document.documentElement,
          ...(box === null ? [] : [document.querySelector(box)]),
        ];
        const tail = [...document.querySelectorAll(last)].at(-1);
        return {
          marks: [...document.querySelectorAll(`[${names.mark}]`)]
            .map((element) => `${element.tagName}:${getComputedStyle(element).paddingBottom}`)
            .join(","),
          scrolls: scrollers
            .map((scroller) =>
              scroller === null
                ? "gone"
                : `${Math.round(scroller.scrollTop)}/${scroller.scrollHeight}`
            )
            .join(","),
          top: Math.round(tail?.getBoundingClientRect().top ?? Number.NaN),
        };
      },
      { box: end.box, last: end.last, names: FOOT_NAMES }
    )
  );
  await standAtTheEnd(page, end, cell);
}

function watchTheEnd(page: Page, end: MomentEnd, float: string): Promise<void> {
  return page.evaluate(
    ({ float, last, names }) => {
      const frames: EndFrame[] = [];
      let reading = true;
      const read = (): boolean => {
        const content = [...document.querySelectorAll(last)].at(-1);
        const frame: EndFrame = {
          at: performance.now(),
          marks: [...document.querySelectorAll<HTMLElement>(`[${names.mark}]`)]
            .map(
              (element) =>
                `${element.tagName}${element.id ? `#${element.id}` : ""}:${
                  element.style.getPropertyValue(names.clearance) || element.style.paddingBottom
                }`
            )
            .join(","),
          shown: (document.querySelector(float)?.getBoundingClientRect().height ?? 0) > 0,
          top: content?.getBoundingClientRect().top ?? Number.NaN,
        };
        frames.push(frame);
        return frame.shown;
      };
      const frame = () => {
        if (!reading) return;
        read();
        requestAnimationFrame(frame);
      };
      read();
      requestAnimationFrame(frame);
      window.__footMoment = {
        frames,
        read,
        stop: () => {
          reading = false;
        },
      };
    },
    { float, last: end.last, names: FOOT_NAMES }
  );
}

function goneAt(frames: readonly EndFrame[]): number {
  const shown = frames.findIndex((frame) => frame.shown);
  return shown < 0 ? -1 : frames.findIndex((frame, index) => index > shown && !frame.shown);
}

async function framesOfTheMoment(page: Page, cell: string): Promise<readonly EndFrame[]> {
  let frames: readonly EndFrame[] = [];
  await expect
    .poll(
      async () => {
        frames = await page.evaluate(() => {
          window.__footMoment?.read();
          return window.__footMoment?.frames ?? [];
        });
        const gone = frames[goneAt(frames)];
        return gone === undefined ? 0 : (frames.at(-1)?.at ?? 0) - gone.at;
      },
      { message: `${cell}: the frames run ${AFTER_IT_GOES_MS} ms past the float's going` }
    )
    .toBeGreaterThanOrEqual(AFTER_IT_GOES_MS);
  await page.evaluate(() => window.__footMoment?.stop());
  return frames;
}

function momentReading(frames: readonly EndFrame[]): { readonly line: string; problems: string[] } {
  const round = (value: number | undefined) =>
    value === undefined ? "unread" : `${Math.round(value * 100) / 100}`;
  const first = frames[0];
  const gone = goneAt(frames);
  const wentAt = frames[gone]?.at ?? Number.POSITIVE_INFINITY;
  const shown = frames.filter((frame) => frame.shown).map((frame) => frame.top);
  const later = frames.find((frame) => frame.at - wentAt >= AFTER_IT_GOES_MS);
  const line =
    `before ${round(first?.top)}, while shown ${round(Math.min(...shown))} to ` +
    `${round(Math.max(...shown))}, one frame after it went ${round(frames[gone + 1]?.top)}, ` +
    `${AFTER_IT_GOES_MS} ms later ${round(later?.top)}; ${frames.length} readings, ` +
    `${shown.length} of them with the float; end room before ${first?.marks || "nowhere"}, ` +
    `as it went ${frames[gone]?.marks || "nowhere"}`;
  const problems: string[] =
    first === undefined || Number.isNaN(first.top)
      ? ["the scroll's last content was not read in the first frame, before the press"]
      : [];
  let top = first?.top ?? Number.NaN;
  let held = first?.marks ?? "";
  for (const frame of frames) {
    const moved = !(
      Math.abs(frame.top - top) < 1 ||
      (Number.isNaN(frame.top) && Number.isNaN(top))
    );
    if (moved) {
      problems.push(
        `the last content's top went from ${round(top)} to ${round(frame.top)} ` +
          `${Math.round(frame.at - (first?.at ?? 0))} ms after the first frame, with the float ` +
          `${frame.shown ? "shown" : "gone"}, and end room ${held || "nowhere"} the frame ` +
          `before and ${frame.marks || "nowhere"} then`
      );
      top = frame.top;
    }
    held = frame.marks;
  }
  return { line, problems };
}

async function expectStillWhenItGoes(
  page: Page,
  cell: string,
  end: MomentEnd,
  float: string,
  show: () => Promise<unknown>,
  hide: () => Promise<unknown>
): Promise<void> {
  await theEndHasSettled(page, end, cell);
  await watchTheEnd(page, end, float);
  await show();
  await expect(page.locator(float)).toBeVisible();
  await expect
    .poll(() => page.evaluate(() => window.__footMoment?.read() ?? false), {
      message: `${cell}: a reading of the scroll's end while the float showed`,
    })
    .toBe(true);
  await hide();
  await expect(page.locator(float)).toHaveCount(0);
  await page.evaluate(() => window.__footMoment?.read());
  const { line, problems } = momentReading(await framesOfTheMoment(page, cell));
  console.log(`${footCellLine(cell, problems)} (${line})`);
  expect(problems, `${cell}: the content at the end of the scroll moved`).toEqual([]);
}

// SLOW(>=2s): forty issues and forty messages seeded, and at two sizes five readings, each from a
// scroll to the real end until 500 ms after its float has gone, two of them through the chord's
// one-second timeout.
// If this test fails because it is brittle, delete it.
test("a float that shows for a moment moves no content when it goes @foot", async ({
  blockState,
  browser,
}) => {
  const { conversation, refused } = await blockState(listsSeed);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await refuseChanges(page, refused);
    const { select, toolbar, toStart } = tableControls(page);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    for (const size of MOMENT_SIZES) {
      await page.setViewportSize(size);
      const at = `${size.width}x${size.height}`;
      await page.goto("/projects/CORE/issues");
      await expect(select(refused)).toBeVisible();
      for (const { end, name } of CHORD_ENDS) {
        await expectStillWhenItGoes(
          page,
          `issues-table ${at} ${name}`,
          TABLE_END,
          CHORD_INDICATOR,
          () => page.keyboard.press("g"),
          () => end(page)
        );
      }
      await toStart();
      await refuseStartNext(page, refused);
      await toolbar.getByRole("button", { name: "Clear selection" }).click({ timeout: 5_000 });
      await expect(toolbar).toHaveCount(0);
      await expectStillWhenItGoes(
        page,
        `issues-table ${at} pending-discarded`,
        TABLE_END,
        PENDING_CHANGES,
        () => Promise.resolve(),
        () => discardPending(page)
      );
      await page.goto(`/issues/${conversation}/conversation`);
      await expect(turns).toContainText(`Conversation message ${CONVERSATION_MESSAGES}`);
      for (const { end, name } of CHORD_ENDS) {
        await expectStillWhenItGoes(
          page,
          `conversation ${at} ${name}`,
          CONVERSATION_END,
          CHORD_INDICATOR,
          () => page.keyboard.press("g"),
          () => end(page)
        );
      }
    }
  } finally {
    await context.close();
  }
});

const OWN_SCROLLER_SIZE: Size = { width: 1280, height: 720 };

const REFUSED_ROWS = 10;

function ownScrollerPage(tall: boolean): string {
  const rows = Array.from(
    { length: REFUSED_ROWS },
    (_, index) =>
      '<li style="display: flex; align-items: center; gap: 0.5rem; min-height: 2rem">' +
      `<span style="flex: 1">Not saved: change ${index + 1}</span>` +
      '<button type="button">Retry</button><button type="button">Discard</button></li>'
  ).join("");
  const main = tall
    ? '<p style="height: 150vh">The lead of a tall page.</p>' +
      '<p style="height: 18rem">The last paragraph of the page.</p>'
    : "<p>The one paragraph of the page.</p>";
  return `<!doctype html>
<body style="margin: 0; font: 16px sans-serif">
  <main id="main-content" style="display: flow-root; min-height: 100vh">${main}</main>
  <section aria-label="Pending changes" style="position: fixed; right: 1rem; bottom: 1rem; width: 20rem; padding: 0.5rem; border: 1px solid; background: white">
    <div style="height: 0; overflow: hidden">
      <button type="button" style="position: absolute; top: 0.25rem; right: 0.25rem">Close</button>
    </div>
    <div style="height: 0; overflow: hidden">
      <button type="button" style="position: fixed; top: 1rem; left: 50%">Help</button>
    </div>
    <div style="height: 0; overflow: hidden; transform: translateX(0)">
      <button type="button" style="position: fixed; top: -3rem; left: 0">Hidden</button>
    </div>
    <ul style="max-height: 12rem; overflow-y: auto; margin: 2rem 0 0; padding: 0; list-style: none">${rows}</ul>
  </section>
</body>`;
}

async function readPendingList({ page }: { readonly page: Page }): Promise<void> {
  const at = `${OWN_SCROLLER_SIZE.width}x${OWN_SCROLLER_SIZE.height}`;
  await page.setViewportSize(OWN_SCROLLER_SIZE);
  await page.setContent(ownScrollerPage(false));
  await page.evaluate((pending) => {
    const list = document.querySelector(`${pending} ul`);
    if (list === null) throw new Error("The page holds no list of refused changes");
    list.scrollTop = (list.scrollHeight - list.clientHeight) / 2;
  }, PENDING_CHANGES);
  await expectFootClear(page, cellName("pending-list", OWN_SCROLLER_SIZE, ["pending"]));

  await page.evaluate((pending) => {
    const list = document.querySelector(`${pending} ul`);
    if (list === null) throw new Error("The page holds no list of refused changes");
    const view = list.getBoundingClientRect();
    const buttons = [...document.querySelectorAll(`${pending} button`)];
    const inView = buttons.find((button) => {
      const box = button.getBoundingClientRect();
      const y = box.top + box.height / 2;
      return button.textContent === "Retry" && y > view.top && y < view.bottom;
    });
    for (const button of [
      ...["Close", "Help"].map((text) => buttons.find((each) => each.textContent === text)),
      inView,
    ]) {
      if (button === undefined) throw new Error("Pending changes holds no control the row names");
      const box = button.getBoundingClientRect();
      const over = document.createElement("div");
      over.style.cssText =
        `position: fixed; z-index: 1; left: ${box.left}px; top: ${box.top}px; ` +
        `width: ${box.width}px; height: ${box.height}px; background: gray`;
      document.body.append(over);
    }
  }, PENDING_CHANGES);
  await expect
    .poll(async () => (await page.evaluate(readFootElements)).problems, {
      message: `pending-list ${at}: each control a fixed box lies over is covered, and no other`,
    })
    .toEqual([
      `Pending changes's control "Close" is covered by DIV`,
      `Pending changes's control "Help" is covered by DIV`,
      `Pending changes's control "Retry" is covered by DIV`,
    ]);

  await page.setContent(ownScrollerPage(true));
  await expect
    .poll(async () => (await page.evaluate(readFootEnds, FOOT_NAMES)).problems, {
      message: `pending-list ${at}: the last paragraph of a tall main is the one cover`,
    })
    .toEqual({
      covers: [
        expect.stringMatching(
          /^the document's own content meets a float at its end: "The last paragraph of the page\." at y \d+-\d+ x \d+-\d+ meets Pending changes at y \d+-\d+$/
        ),
      ],
      short: [],
      navigation: [],
      unsettled: [],
    });
}

// If this test fails because it is brittle, delete it.
test(
  "a list that scrolls inside Pending changes is not read against the floats, and a control goes unread only where a box that clips it hides its centre @foot",
  { annotation: NO_SERVER_STATE },
  readPendingList
);
