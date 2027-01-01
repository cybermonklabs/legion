/**
 * @stack real each row holds a real write's answer and the read it brings, and reads where the
 * focus lands once that read takes the row away
 */
import { KEPT_SEND_RESUME_MS } from "../web/src/features/writes/write-storage";
import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createIssue,
  createProject,
  dismissInbox,
  getAsk,
  getIssue,
  mintAgentToken,
  patchIssue,
  requestApproval,
  snoozeAsk,
  withOpenedAsk,
} from "./api";
import { openBoardPages } from "./board-seed";
import { row } from "./dismissed-view";
import { listOf, listTrigger, pickFromList } from "./filters";
import { handOnPerson } from "./hand-on";
import {
  afterPress,
  captureControl,
  expectFocus,
  expectRetainedFocus,
  holdRequests,
  untilRoutesSeeRequests,
} from "./held-press";
import { drawer, peekTrigger } from "./inbox-drawer";
import {
  askCard,
  askControls,
  assignInMore,
  DONE,
  headControls,
  inboxList,
  inboxPane,
  inboxRow,
  paneScroller,
  readingView,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import {
  asSession,
  replyRowId,
  seedAskThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { withIssuePage } from "./issue-page-option";
import { answerTo, pendingWrites, runClockUntil } from "./keyed-writes";
import { inboxRead } from "./pick-writes";
import { sql } from "./psql";
import { isPhone, PHONE_LAYOUT_WIDTH, SPLIT_WIDTH } from "./reading-pane";
import { sqlLiteral } from "./seed";
import { settledState } from "./settled";
import { expect, type Locator, type Page, type Request, type Route, test } from "./test";

test.use({ viewport: { height: 900, width: 1280 } });

const INBOX_READ = /\/api\/v2\/me\/inbox(?:\?(?!.*shape=counts)|$)/;

const holdInboxRead = (page: Page) =>
  holdRequests(page, "GET", INBOX_READ, (request) => inboxRead(new URL(request.url())));

async function seedProject() {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
}

async function seedAsk(title: string, question: string, options?: { label: string }[]) {
  const issue = await createIssue({ project: "CORE", title });
  const ask = await createAsk(issue.key, { options, question }, asSession());
  return { ask, issue };
}

async function pressAndRelease(
  control: Locator,
  method: string,
  path: RegExp,
  {
    beforeRelease,
    key = "Enter",
    whileHeld,
  }: {
    beforeRelease?: () => Promise<unknown>;
    key?: string;
    whileHeld?: Locator;
  } = {}
) {
  const page = control.page();
  await expect(control, "the control is free before its press").not.toHaveAttribute(
    "aria-disabled",
    "true"
  );
  const pressed = await captureControl(control, "before the write");
  const held = await holdRequests(page, method, path);
  try {
    await pressed.focus();
    await expect(control).toBeFocused();
    await page.keyboard.press(key);
    await expect.poll(held.count, { message: `${key} sends one write` }).toBe(1);
    await afterPress(page);
    if (whileHeld === undefined) {
      await expectRetainedFocus(pressed, "while the write is held");
    } else {
      await expect(whileHeld).toHaveAttribute("aria-disabled", "true");
      await expect(whileHeld).toBeFocused();
    }
    await beforeRelease?.();
  } finally {
    await held.release();
  }
  return pressed;
}

async function expectHandoff(target: Locator, name: string) {
  await expectFocus(target, {
    message: `focus goes to ${name}, not BODY`,
    timeout: 1000,
  });
}

test("Un-snooze hands the focus on once its write lands", async ({ page }) => {
  await seedProject();
  const { ask, issue } = await seedAsk("Lease handover", "Ship the lease handover?");
  await snoozeAsk(ask.id, new Date(Date.now() + 24 * 3_600_000).toISOString());
  await page.goto("/");
  const later = page.getByRole("button", { name: /^Snoozed \(1\)/ });
  const state = await settledState("Snoozed band", [
    ["open", later.and(page.locator('[aria-expanded="true"]'))],
    ["closed", later.and(page.locator('[aria-expanded="false"]'))],
  ]);
  if (state === "closed") await later.press("Enter");
  const head = await askControls(page, ask.id);
  const unsnooze = head.getByRole("button", { name: new RegExp(`^Un-snooze ${issue.key}:`) });
  const pressed = await pressAndRelease(
    unsnooze,
    "PATCH",
    new RegExp(`/api/v2/me/marks/ask/${ask.id}$`)
  );

  const snooze = head.getByRole("button", {
    exact: true,
    name: `Snooze ${issue.key}: Ship the lease handover?`,
  });
  await expect(snooze).toBeVisible();
  expect(await pressed.evaluate((node) => node.isConnected)).toBe(false);
  await expectHandoff(snooze, `Snooze ${issue.key}`);
});

test("Assign to me in the Unassigned view hands the focus on once its write lands", async ({
  page,
}) => {
  await seedProject();
  const { ask, issue } = await seedAsk("Replay budget", "How far back?");
  const other = await seedAsk("Replay mirror", "Which mirror?");
  await sql(
    `UPDATE issues SET assignee = '' WHERE key IN (${sqlLiteral(issue.key)}, ${sqlLiteral(other.issue.key)})`,
    `UPDATE asks SET asked_of = '' WHERE id = ${sqlLiteral(ask.id)}`
  );
  await page.goto("/?assignee=unassigned");
  const otherRow = inboxRow(page, other.ask.id);
  await expect(otherRow).toBeVisible();
  const assign = await assignInMore(await askControls(page, ask.id), issue.key);
  const pressed = await pressAndRelease(
    assign,
    "PATCH",
    new RegExp(`/api/v1/issues/${issue.key}$`),
    {
      beforeRelease: () => sql(`UPDATE asks SET asked_of = NULL WHERE id = ${sqlLiteral(ask.id)}`),
    }
  );

  await expect(inboxRow(page, ask.id)).toHaveCount(0);
  expect(await pressed.evaluate((node) => node.isConnected)).toBe(false);
  await expect(otherRow).toHaveAttribute("data-inbox-selected", "true");
  await expectHandoff(paneScroller(page), "the next item's reading pane scroller");
});

test("Edit token Save returns focus to its Edit opener once saving lands", async ({ page }) => {
  const label = "Landing reader";
  await mintAgentToken(label, "alice");
  await page.goto("/settings");
  const opener = page.getByRole("button", { exact: true, name: `Edit ${label}` });
  await opener.press("Enter");
  const edit = page.getByRole("dialog", { name: `Edit ${label}` });
  await expect(edit).toBeVisible();
  const approve = edit.getByRole("checkbox", {
    exact: true,
    name: `Approve and control credentials (${label})`,
  });
  await expect(approve, "the minted token holds Approve").toBeChecked();
  await approve.uncheck();
  await pressAndRelease(
    edit.getByRole("button", { exact: true, name: "Save" }),
    "PATCH",
    /\/api\/v2\/me\/agent-tokens\/[^/]+$/
  );

  await expect(edit).toHaveCount(0);
  await expect(
    page.getByRole("list", { exact: true, name: `Scopes of ${label}` }).getByRole("listitem")
  ).toHaveText(["Act as you"]);
  await expectHandoff(opener, `Edit ${label}`);
});

// SLOW(>=2s): The issue's first read must fail three times, 500 ms apart, before Retry shows.
test("Margin issue Retry of a first failed read hands focus on when its error disappears", async ({
  page,
}) => {
  await seedProject();
  const issue = await createIssue({ project: "CORE", title: "Margin read refused" });
  const read = new RegExp(`/api/v1/issues/${issue.key}(?:\\?.*)?$`);
  const refuse = async (route: Route) => {
    if (route.request().method() !== "GET") return route.fallback();
    await route.fulfill({ json: { code: "UNAVAILABLE", error: "Dispatch is down." }, status: 503 });
  };
  await page.route(read, refuse);
  await page.goto(`/issues/${issue.key}`);
  const sheet = page.getByTestId("margin-sheet");
  await expect(
    sheet.getByText("Could not load this issue's margin."),
    "the margin's first read of the issue failed"
  ).toBeVisible();
  await page.unroute(read, refuse);
  const retry = sheet.getByRole("button", { name: /^Retry(?:ing…)?$/u });
  const pressed = await captureControl(retry, "Margin issue Retry");
  const held = await holdRequests(page, "GET", read);
  try {
    await pressed.focus();
    await expect(retry).toBeFocused();
    await page.keyboard.press("Enter");
    await expect.poll(held.count, { message: "Retry sends one read" }).toBe(1);
    await expect(retry, "Retry says that its read is out").toHaveText("Retrying…");
    await expect(retry, "Retry keeps the focus while its read is out").toBeFocused();
    await held.release();
    await expect(retry, "the read Retry starts takes the error away").toHaveCount(0);
    await afterPress(page);
    const focused = await page.evaluate(() => {
      const at = document.activeElement;
      if (at === null || at === document.body) return "BODY";
      return `${at.tagName} ${at.getAttribute("aria-label") ?? at.textContent?.trim() ?? ""}`;
    });
    expect(focused, "the focus Retry had goes to a control that stays, not BODY").not.toBe("BODY");
  } finally {
    await held.release();
  }
});

async function tabFromLastCardToLoadMore(page: Page, todo: Locator, more: Locator) {
  await more.scrollIntoViewIfNeeded();
  const last = todo.locator('[data-board-card="PAGE-50"]');
  await last.getByRole("link").first().focus();
  await page.keyboard.press("Tab");
  await expect(
    last.getByRole("button", { name: /^Priority of PAGE-50\b/ }),
    "Tab from the last card's link reaches its Priority"
  ).toBeFocused();
  await expect(more, "Load more says it is busy before the Tab reaches it").toHaveAccessibleName(
    "Loading more Todo cards…"
  );
  await page.keyboard.press("Tab");
  await afterPress(page);
  await expect(more, "the next Tab reaches Load more while its read runs").toBeFocused();
}

async function expectFocusOnACardOf(page: Page, todo: Locator) {
  await afterPress(page);
  await expect(
    todo.getByRole("article").locator(":focus"),
    "the focus Load more had goes to a card's control in its column, not BODY"
  ).toHaveCount(1);
}

test("Board Load more reached from the keyboard hands the focus on once its last page lands", async ({
  page,
}) => {
  const { holdPageAt, more, todo } = await openBoardPages(page, 52);
  const held = await holdPageAt(50);
  try {
    await tabFromLastCardToLoadMore(page, todo, more);
    expect(held.count(), "the end of the column in view reads the next page").toBe(1);
  } finally {
    await held.release();
  }
  await expect(todo.locator('[data-board-card="PAGE-52"]'), "the last page lands").toHaveCount(1);
  await expect(more, "the last page's landing takes Load more away").toHaveCount(0);
  await expectFocusOnACardOf(page, todo);
});

test("Board Load more pressed with Enter hands the focus on once its last page lands", async ({
  page,
}) => {
  const { holdPageAt, more, todo } = await openBoardPages(page, 102);
  const second = await holdPageAt(50);
  try {
    await tabFromLastCardToLoadMore(page, todo, more);
  } finally {
    await second.release();
  }
  await expect(todo.locator('[data-board-card="PAGE-51"]'), "the second page lands").toHaveCount(1);
  await expect(more, "Load more stays, idle, with the focus").toHaveAccessibleName(
    "Load more Todo cards"
  );
  await expect(more).toBeFocused();
  const last = await holdPageAt(100);
  try {
    await afterPress(page);
    expect(last.count(), "no read of the last page starts before Enter").toBe(0);
    await expect(more, "Load more is idle before Enter").toHaveAccessibleName(
      "Load more Todo cards"
    );
    await page.keyboard.press("Enter");
    await expect.poll(last.count, { message: "Enter reads the last page once" }).toBe(1);
    await afterPress(page);
    await expect(more, "Load more keeps the focus while its read runs").toBeFocused();
    await expect(more).toHaveAccessibleName("Loading more Todo cards…");
  } finally {
    await last.release();
  }
  await expect(more, "the last page's landing takes Load more away").toHaveCount(0);
  await expectFocusOnACardOf(page, todo);
});

async function pickP3OnTheBoard(page: Page, others: number) {
  const key = `PAGE-${others + 1}`;
  await createProject({ key: "PAGE", name: "Board pages" });
  await sql(`
    insert into issues (key, project_key, number, title, status, created_by, rank, priority)
    select 'PAGE-' || n, 'PAGE', n, 'Card ' || n, 'todo', '{"kind":"user","id":"alice"}',
           lpad(n::text, 7, '0'), case when n > ${others} then 0 else 3 end
      from generate_series(1, ${others + 1}) n
  `);
  await page.addInitScript(() =>
    localStorage.setItem("dispatch.project.issue-view:alice", "board")
  );
  await page.goto("/projects/PAGE/issues");
  await page.getByRole("button", { name: "Show lanes" }).click();
  const lane = (name: string) => page.getByRole("region", { exact: true, name: `${name} lane` });
  const priorityIn = (name: string) => listTrigger(lane(name), `Priority of ${key}`);
  const picked = priorityIn("P0");
  await expect(lane("P3").getByRole("article").first(), "the P3 lane is drawn").toBeVisible();
  await expect(picked, "the P0 lane draws the card").toBeVisible();
  return {
    link: lane("P3").getByRole("link", { exact: true, name: `${key} Card ${others + 1}` }),
    pick: async () => {
      await picked.focus();
      await page.keyboard.press("Enter");
      await expect(listOf(picked)).toBeVisible();
      await page.keyboard.press("3");
    },
    picked,
    priority: priorityIn("P3"),
  };
}

for (const [goes, keys, control] of [
  ["stays on the card's Priority button", [], "Priority button"],
  ["goes to the card's link", ["Shift+Tab"], "link"],
] as const) {
  test(`a reader who ${goes} after a Priority pick has the focus there once the card is drawn in its new lane`, async ({
    page,
  }) => {
    const board = await pickP3OnTheBoard(page, 5);
    const held = control === "link" ? board.link : board.priority;
    const holdLane = (priority: string) =>
      holdRequests(
        page,
        "GET",
        /\/api\/v2\/projects\/PAGE\/issues\?/,
        (request) => new URL(request.url()).searchParams.get("priority") === priority
      );
    const joined = await holdLane("3");
    const left = await holdLane("0");
    try {
      await board.pick();
      await expect
        .poll(() => Math.min(joined.count(), left.count()), { message: "both lanes are read" })
        .toBeGreaterThan(0);
      await expect(board.priority, "the pick draws the card in its new lane").toBeFocused();
      for (const key of keys) await page.keyboard.press(key);
      await left.release();
      await expect(board.picked, "the old lane draws the card no more").toHaveCount(0);
      await afterPress(page);
      await expect(board.priority, "the card stays while its new lane is read").toHaveCount(1);
      await expectHandoff(held, `the card's ${control} while its new lane is read`);
    } finally {
      await left.release();
      await joined.release();
    }
    await expect(board.priority, "the lane it joins draws the card").toHaveCount(1);
    await expectHandoff(held, `the moved card's ${control}`);
  });
}

test("a Priority pick that moves its card below the window scrolls the card's Priority button into sight", async ({
  page,
}) => {
  const board = await pickP3OnTheBoard(page, 40);
  await board.pick();
  await expect(board.priority, "the lane it joins draws the card").toHaveCount(1);
  await expectHandoff(board.priority, "the moved card's Priority button");
  await expect(board.priority).toBeInViewport();
});

test("a Priority pick that Dispatch refuses gives the focus back to the card's Priority button", async ({
  page,
}) => {
  const board = await pickP3OnTheBoard(page, 5);
  await page.route("**/api/v1/issues/PAGE-6", (route) =>
    route.request().method() === "PATCH"
      ? route.fulfill({ json: { code: "FORBIDDEN", error: "not your project" }, status: 403 })
      : route.fallback()
  );
  await untilRoutesSeeRequests(page);
  await board.pick();
  await expect(pendingWrites(page), "the refusal is said").toContainText("not your project");
  await afterPress(page);
  await expectHandoff(board.picked, "the card's Priority button in its old lane");
});

const inboxWrites = [
  ["button", "Answer pressed from the keyboard"],
  ["box", "Answer by Ctrl+Enter (Cmd+Enter on macOS) in the answer box"],
  ["decline", "Decline to answer through its confirmation"],
  ["snooze", "Snooze selected from the keyboard with Later folded"],
] as const;

async function openWrite(page: Page, askId: string, write: (typeof inboxWrites)[number][0]) {
  const card = await askCard(page, askId);
  if (write === "snooze") {
    const head = await headControls(page);
    const trigger = listTrigger(head, /^Snooze /);
    await trigger.focus();
    await page.keyboard.press("ArrowDown");
    const search = listOf(trigger).getByRole("combobox");
    await expect(search).toBeFocused();
    await search.pressSequentially("Tomorrow");
    return {
      control: search,
      key: "Enter",
      method: "PATCH",
      path: new RegExp(`/api/v2/me/marks/ask/${askId}$`),
      whileHeld: trigger,
    };
  }
  if (write === "decline") {
    await card.getByRole("button", { exact: true, name: "More actions" }).press("Enter");
    await page.getByRole("menuitem", { name: "Decline to answer" }).press("Enter");
    const dialog = page.getByRole("dialog", { name: "Decline to answer" });
    return {
      control: dialog.getByRole("button", { name: "Decline to answer" }),
      method: "POST",
      path: new RegExp(`/api/v1/asks/${askId}/decline$`),
    };
  }

  const ship = card.getByRole("radio", { exact: true, name: "Ship" });
  const field = card.getByLabel("Your answer");
  await ship.check();
  if (write === "box") await field.fill("Ship it on Friday.");
  return {
    control: write === "box" ? field : card.getByRole("button", { exact: true, name: "Answer" }),
    key: write === "box" ? "ControlOrMeta+Enter" : "Enter",
    method: "POST",
    path: new RegExp(`/api/v1/asks/${askId}/answer$`),
  };
}

async function withReadHeld<Result>(
  page: Page,
  path: RegExp,
  act: () => Promise<Result>
): Promise<Result> {
  const out = new Set<Request>();
  const ended = (request: Request) => out.delete(request);
  page.on("request", (request) => {
    if (request.method() === "GET" && path.test(request.url())) out.add(request);
  });
  page.on("requestfinished", ended);
  page.on("requestfailed", ended);
  const read = await holdRequests(page, "GET", path);
  let result: Result;
  try {
    result = await act();
    await expect
      .poll(read.count, { message: "the page sends the read that the case holds" })
      .toBeGreaterThan(0);
  } finally {
    await read.release();
  }
  await expect.poll(() => out.size, { message: "the read ends once it is released" }).toBe(0);
  return result;
}

async function readsAfterAnswer(page: Page, write: RegExp, reads: readonly RegExp[]) {
  let answered = false;
  const sentAfter = new Set<Request>();
  page.on("response", (response) => {
    if (response.request().method() === "POST" && write.test(response.url())) answered = true;
  });
  page.on("request", (request) => {
    if (answered && request.method() === "GET") sentAfter.add(request);
  });
  await Promise.all(
    reads.map((read) =>
      page.waitForEvent(
        "requestfinished",
        (request) => sentAfter.has(request) && read.test(request.url())
      )
    )
  );
}

test(`Decline to answer at ${PHONE_LAYOUT_WIDTH} px as the last item hands the focus on when the live event comes before the write's answer`, async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: PHONE_LAYOUT_WIDTH });
  await seedProject();
  const { ask } = await seedAsk("Lease handover", "Ship the lease handover?");
  await page.goto("/");
  const { control, path } = await openWrite(page, ask.id, "decline");
  const answer = Promise.withResolvers<void>();
  await page.route(path, async (route) => {
    const response = await route.fetch();
    await answer.promise;
    await route.fulfill({ response });
  });
  await untilRoutesSeeRequests(page);
  try {
    await control.press("Enter");
    await expect(page.getByRole("dialog", { name: "Decline to answer" })).toHaveCount(0);
    await expect(
      inboxRow(page, ask.id),
      "the list keeps the ask while its write is out"
    ).toHaveCount(1);
    const inbox = page.getByRole("region", { exact: true, name: "Inbox" });
    await expectHandoff(inbox, "Inbox");
    const retained = await captureControl(inbox, "Inbox before the write's answer");
    const left = await retained.evaluateHandle((node) => {
      const events: string[] = [];
      node.addEventListener("focusout", (event) => events.push(event.type));
      return events;
    });
    const followed = readsAfterAnswer(page, path, [
      INBOX_READ,
      new RegExp(`/api/v1/asks/${ask.id}(?:\\?|$)`),
    ]);
    answer.resolve();
    await followed;
    await expect(inboxRow(page, ask.id)).toHaveCount(0);
    await expect(readingView(page)).toHaveCount(0);
    await afterPress(page);
    await expectFocus(retained, {
      expected: "the same outer Inbox node",
      message: "the write's answer preserves focus that was not lost",
    });
    expect(await left.jsonValue(), "the outer Inbox never loses the focus").toEqual([]);
  } finally {
    answer.resolve();
  }
});

for (const [write, title] of inboxWrites) {
  for (const width of [SPLIT_WIDTH, PHONE_LAYOUT_WIDTH]) {
    for (const another of [true, false]) {
      const items = another ? "with another ask left" : "as the last item";
      test(`${title} at ${width} px ${items} hands the focus on once its write lands`, async ({
        page,
      }) => {
        await page.setViewportSize({ height: 900, width });
        await seedProject();
        const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
        const { ask } = await seedAsk("Lease handover", "Ship the lease handover?", [
          { label: "Ship" },
          { label: "Hold" },
        ]);
        await page.goto("/");
        const { control, key, method, path, whileHeld } = await openWrite(page, ask.id, write);
        const land = async () => {
          await pressAndRelease(control, method, path, { key, whileHeld });
          await expectInboxLanding(page, ask.id, next?.ask.id, width);
        };
        if (write === "decline" && width === PHONE_LAYOUT_WIDTH && !another) {
          const read = new RegExp(`/api/v1/asks/${ask.id}(?:\\?|$)`);
          await landBeforeRead(page, ask.id, read, land);
        } else await land();
        if (write === "snooze") {
          await expect(
            inboxList(page).getByRole("button", { includeHidden: true, name: /^Snoozed \(1\)/ })
          ).toHaveAttribute("aria-expanded", "false");
        }
      });
    }
  }
}

for (const width of [SPLIT_WIDTH, PHONE_LAYOUT_WIDTH]) {
  for (const another of [true, false]) {
    const items = another ? "with another ask left" : "as the last item";
    test(`Request changes on an approval at ${width} px ${items} hands the focus on once its review lands`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 900, width });
      await seedProject();
      const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
      const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
      const artifact = issue.primary_artifact_id;
      const { ask } = withOpenedAsk(await requestApproval(artifact, {}, asSession()));
      await page.goto("/");
      const head = await askControls(page, ask.id);
      const opener = head.getByRole("button", { exact: true, name: "Request changes" });
      await expect(opener).toBeEnabled();
      await opener.press("Enter");
      const reason = head.getByRole("textbox", { exact: true, name: "Reason (required)" });
      await expect(reason).toBeVisible();
      await reason.fill("Name the rollback step.");
      const submit = head.getByRole("button", { exact: true, name: "Send request for changes" });
      const read = width === PHONE_LAYOUT_WIDTH && !another ? await holdInboxRead(page) : undefined;
      try {
        await pressAndRelease(submit, "POST", new RegExp(`/api/v1/asks/${ask.id}/answer$`));
        if (read === undefined) {
          await expectInboxLanding(page, ask.id, next?.ask.id, width);
        } else {
          await expect.poll(read.count).toBeGreaterThan(0);
          await expect(
            page.getByRole("textbox", { exact: true, name: "Reason (required)" })
          ).toHaveCount(0);
          await expect(readingView(page)).toHaveCount(0);
          await expect(
            inboxRow(page, ask.id),
            "the held read still lists the reviewed ask"
          ).toHaveCount(1);
          const inbox = page.getByRole("region", { exact: true, name: "Inbox" });
          await expect(
            inbox,
            "focus is already on Inbox before its empty read answers"
          ).toBeFocused();
          const retainedInbox = await captureControl(inbox, "Inbox before the read answers");
          await read.release();
          await expect(inboxRow(page, ask.id)).toHaveCount(0);
          await expect(paneScroller(page)).toHaveCount(0);
          await afterPress(page);
          await expectFocus(retainedInbox, {
            expected: "the same outer Inbox node",
            message: "the empty read preserves focus that was not lost",
          });
        }
      } finally {
        await read?.release();
      }
    });
  }
}

for (const another of [true, false]) {
  const items = another ? "with another ask left" : "as the last item";
  test(`Request changes with Assignee on everyone ${items} hands the focus on once the read takes the request away`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 900, width: SPLIT_WIDTH });
    await seedProject();
    const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
    const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
    const artifact = issue.primary_artifact_id;
    const { ask } = withOpenedAsk(await requestApproval(artifact, {}, asSession()));
    await page.goto("/?assignee=everyone");
    const head = await askControls(page, ask.id);
    const opener = head.getByRole("button", { exact: true, name: "Request changes" });
    await expect(opener).toBeEnabled();
    await opener.press("Enter");
    const reason = head.getByRole("textbox", { exact: true, name: "Reason (required)" });
    await reason.fill("Name the rollback step.");
    const read = await holdInboxRead(page);
    try {
      await pressAndRelease(
        head.getByRole("button", { exact: true, name: "Send request for changes" }),
        "POST",
        new RegExp(`/api/v1/asks/${ask.id}/answer$`)
      );
      await expect.poll(read.count).toBeGreaterThan(0);
      await expect(
        inboxRow(page, ask.id),
        "the held read still lists the reviewed ask"
      ).toHaveCount(1);
      await afterPress(page);
    } finally {
      await read.release();
    }
    await expectInboxLanding(page, ask.id, next?.ask.id, SPLIT_WIDTH);
  });
}

for (const verdict of ["Approve", "Request changes"] as const) {
  // SLOW(>=2s): an approval and a question seeded, the drawer opened over the Agents page and the approval's write held then let go.
  test(`${verdict} chosen on an approval in the Inbox drawer at 1440 px and Answer pressed from the keyboard hands the focus to the next card's Select box once its write lands`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 900, width: 1440 });
    await seedProject();
    const next = await seedAsk("Replay mirror", "Which mirror?");
    const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
    const { ask } = withOpenedAsk(
      await requestApproval(issue.primary_artifact_id, {}, asSession())
    );
    await page.goto("/agents");
    await peekTrigger(page).click();
    const card = drawer(page).locator(`[data-inbox-row="${ask.id}"]`);
    await expect(card, "the approval's card in the drawer").toBeVisible();
    await card
      .getByRole("radio", { name: verdict === "Approve" ? /^Approve/ : /^Request changes/ })
      .check();
    if (verdict === "Request changes") {
      await card.getByLabel("Reason (required)").fill("Name the rollback step.");
    }
    await pressAndRelease(
      card.getByRole("button", { exact: true, name: "Answer" }),
      "POST",
      new RegExp(`/api/v1/(asks/${ask.id}/answer|artifacts/[^/]+/versions/\\d+/reviews)$`)
    );
    await expect(card, "the approval leaves the drawer").toHaveCount(0);
    await expectHandoff(
      drawer(page)
        .locator(`[data-inbox-row="${next.ask.id}"]`)
        .getByRole("checkbox", { name: `Select ${next.issue.key}: Which mirror?` }),
      "the next card's Select box"
    );
    await expect(drawer(page), "the drawer stays open").toBeVisible();
  });
}

function approvedRead(page: Page, artifactId: string): Promise<unknown> {
  const pathname = `/api/v1/artifacts/${artifactId}`;
  return page.waitForResponse(async (response) => {
    if (response.request().method() !== "GET") return false;
    if (new URL(response.url()).pathname !== pathname) return false;
    const body: { approval?: { state?: string } } | null = await response.json().catch(() => null);
    return body?.approval?.state === "approved";
  });
}

async function pressBeforeApprovedRead(
  control: Locator,
  {
    askId,
    documentId,
    held,
    stays,
  }: {
    askId: string;
    documentId: string;
    held: "list read" | "write's answer";
    stays: Locator;
  }
) {
  const page = control.page();
  const pressed = await captureControl(control, "before the write");
  const gate = Promise.withResolvers<void>();
  const handled: Promise<void>[] = [];
  const url =
    held === "list read"
      ? /\/api\/v2\/me\/inbox(?:\?|$)/
      : new RegExp(`/api/v1/asks/${askId}/answer$`);
  const hold = (route: Route) => {
    const request = route.request();
    const holds =
      held === "list read"
        ? request.method() === "GET" && inboxRead(new URL(request.url()))
        : request.method() === "POST";
    if (!holds) return route.fallback();
    const answered = held === "list read" ? undefined : route.fetch();
    const done = (async () => {
      const response = await answered;
      await gate.promise;
      await (response === undefined ? route.fallback() : route.fulfill({ response }));
    })();
    handled.push(done);
    return done;
  };
  await page.route(url, hold);
  await untilRoutesSeeRequests(page);
  const approved = approvedRead(page, documentId);
  try {
    await pressed.focus();
    await expect(control).toBeFocused();
    await page.keyboard.press("Enter");
    await approved;
    await expect.poll(() => handled.length, { message: `the ${held} is held` }).toBeGreaterThan(0);
    await afterPress(page);
    await expect(stays, `the approval stays while its ${held} is held`).toHaveCount(1);
    await expectRetainedFocus(pressed, `once its document reads approved before the ${held}`);
  } finally {
    gate.resolve();
    await Promise.all(handled);
    await page.unroute(url, hold);
  }
}

for (const held of ["list read", "write's answer"] as const) {
  // SLOW(>=2s): an approval and a question seeded, the drawer opened over the Agents page, and the approval's write answered or its list read held until a read of its document says approved.
  test(`Approve pressed from the keyboard on an approval in the Inbox drawer at 1440 px keeps the focus on Answer when a read of its document says approved before the ${held}, then hands it to the next card's Select box`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 900, width: 1440 });
    await seedProject();
    const next = await seedAsk("Replay mirror", "Which mirror?");
    const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
    const documentId = issue.primary_artifact_id;
    const { ask } = withOpenedAsk(await requestApproval(documentId, {}, asSession()));
    await page.goto("/agents");
    await peekTrigger(page).click();
    const card = drawer(page).locator(`[data-inbox-row="${ask.id}"]`);
    await expect(card, "the approval's card in the drawer").toBeVisible();
    await card.getByRole("radio", { name: /^Approve/ }).check();
    await pressBeforeApprovedRead(card.getByRole("button", { exact: true, name: "Answer" }), {
      askId: ask.id,
      documentId,
      held,
      stays: card,
    });
    await expect(card, "the approval leaves the drawer").toHaveCount(0);
    await expectHandoff(
      drawer(page)
        .locator(`[data-inbox-row="${next.ask.id}"]`)
        .getByRole("checkbox", { name: `Select ${next.issue.key}: Which mirror?` }),
      "the next card's Select box"
    );
    await expect(drawer(page), "the drawer stays open").toBeVisible();
  });
}

// SLOW(>=2s): an approval and a question seeded, and the approval's write answered but held until a read of its document says approved.
test(`Approve pressed from the keyboard in an approval's head at ${SPLIT_WIDTH} px keeps the focus on Approve when a read of its document says approved before the write's answer, then hands it to the next item's reading pane`, async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: SPLIT_WIDTH });
  await seedProject();
  const next = await seedAsk("Replay mirror", "Which mirror?");
  const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
  const documentId = issue.primary_artifact_id;
  const { ask } = withOpenedAsk(await requestApproval(documentId, {}, asSession()));
  await page.goto("/");
  const head = await askControls(page, ask.id);
  const approve = head
    .getByRole("button", { exact: true, name: "Approve" })
    .and(head.locator("[data-approval-request-approve]"));
  await expect(approve).toBeVisible();
  await expect(approve).not.toHaveAttribute("aria-disabled", "true");
  await pressBeforeApprovedRead(approve, {
    askId: ask.id,
    documentId,
    held: "write's answer",
    stays: inboxRow(page, ask.id),
  });
  await expectInboxLanding(page, ask.id, next.ask.id, SPLIT_WIDTH);
});

async function expectInboxLanding(
  page: Page,
  askId: string,
  nextId: string | undefined,
  width: number,
  closed = inboxPane(page).getByTestId(`ask-${askId}`)
) {
  await expect(inboxRow(page, askId)).toHaveCount(0);
  await expect(closed).toHaveCount(0);
  const inColumns = width === SPLIT_WIDTH;
  if (nextId !== undefined) {
    if (inColumns) {
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", nextId);
    } else {
      await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", nextId);
    }
    await expectHandoff(paneScroller(page), "the next item's reading pane scroller");
  } else {
    await expect(paneScroller(page)).toHaveCount(0);
    const name = "Inbox list";
    await expectHandoff(page.getByRole("region", { exact: true, name }), name);
  }
}

async function landBeforeRead(page: Page, askId: string, read: RegExp, land: () => Promise<void>) {
  await withReadHeld(page, read, land);
  await afterPress(page);
  await expectInboxLanding(page, askId, undefined, PHONE_LAYOUT_WIDTH);
}

for (const width of [SPLIT_WIDTH, PHONE_LAYOUT_WIDTH]) {
  for (const another of [true, false]) {
    const items = another ? "with another ask left" : "as the last item";
    test(`Assign to me at ${width} px ${items} hands the focus on once its write lands`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 900, width });
      await seedProject();
      const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
      const { ask, issue } = await seedAsk("Replay budget", "How far back?");
      const unassigned = next === undefined ? [issue.key] : [issue.key, next.issue.key];
      await sql(
        `UPDATE issues SET assignee = '' WHERE key IN (${unassigned.map(sqlLiteral).join(", ")})`,
        `UPDATE asks SET asked_of = '' WHERE id = ${sqlLiteral(ask.id)}`
      );
      await page.goto("/?assignee=unassigned");
      const head = await askControls(page, ask.id);
      const assign = await assignInMore(head, issue.key);
      await pressAndRelease(assign, "PATCH", new RegExp(`/api/v1/issues/${issue.key}$`), {
        beforeRelease: () =>
          sql(`UPDATE asks SET asked_of = NULL WHERE id = ${sqlLiteral(ask.id)}`),
      });

      await expectInboxLanding(page, ask.id, next?.ask.id, width);
    });

    test(`Hand to at ${width} px ${items} hands the focus on once its write lands`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 900, width });
      await seedProject();
      const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
      const { ask } = await seedAsk("Lease handover", "Ship the lease handover?");
      await page.goto("/");
      const card = await askCard(page, ask.id);
      const more = card.getByRole("button", { exact: true, name: "More actions" });
      await more.press("Enter");
      await page.getByRole("menuitem", { name: "Hand this question to…" }).press("Enter");
      const people = page.getByRole("dialog", { name: "Hand this question to" });
      const search = people.getByRole("combobox", { name: "Search people" });
      await expect(search).toBeFocused();
      await search.pressSequentially("bob");
      await expect(handOnPerson(people, "bob")).toHaveCount(1);
      const held = await holdRequests(page, "PUT", new RegExp(`/api/v1/asks/${ask.id}/asked-of$`));
      try {
        await page.keyboard.press("Enter");
        await expect.poll(held.count, { message: "Enter sends one hand-on" }).toBe(1);
        await afterPress(page);
        await expect(more).toBeFocused();
      } finally {
        await held.release();
      }

      await expectInboxLanding(page, ask.id, next?.ask.id, width);
    });

    test(`Approve on an approval at ${width} px ${items} hands the focus on once its review lands`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 900, width });
      await seedProject();
      const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
      const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
      const { ask } = withOpenedAsk(
        await requestApproval(issue.primary_artifact_id, {}, asSession())
      );
      await page.goto("/");
      const head = await askControls(page, ask.id);
      const approve = head
        .getByRole("button", { exact: true, name: "Approve" })
        .and(head.locator("[data-approval-request-approve]"));
      await expect(approve).toBeVisible();
      await expect(approve).not.toHaveAttribute("aria-disabled", "true");
      const land = async () => {
        await pressAndRelease(approve, "POST", new RegExp(`/api/v1/asks/${ask.id}/answer$`));
        await expectInboxLanding(page, ask.id, next?.ask.id, width);
      };
      if (width === PHONE_LAYOUT_WIDTH && !another) {
        const requestText = new RegExp(`/api/v1/artifacts/${issue.primary_artifact_id}(?:\\?|$)`);
        await landBeforeRead(page, ask.id, requestText, land);
      } else await land();
    });
  }
}

const CHANGED_WORDS = "Hold it for the mirror review.";

interface InboxScroll {
  readonly list: number;
  readonly window: number;
}

function scrollPositions(page: Page): Promise<InboxScroll> {
  return inboxList(page).evaluate((list) => ({ list: list.scrollTop, window: window.scrollY }));
}

type ChangeIn = "done" | "inbox";

function answerWrite(askId: string) {
  const pathname = `/api/v1/asks/${askId}/answer`;
  return { method: "POST", path: new RegExp(`${pathname}$`), pathname };
}

interface ThreadChange {
  readonly askId: string;
  readonly at: ChangeIn;
  readonly box: Locator;
  readonly cancel: Locator;
  readonly card: Locator;
  readonly form: Locator;
  readonly issue: string;
  readonly movesTo: string;
  readonly moveToInbox: Locator;
  readonly save: Locator;
  readonly thread: string;
}

async function dismissThreadsOf(issue: string) {
  const { dismissed } = await dismissInbox({ dismiss_through: new Date().toISOString(), issue });
  expect(dismissed, "the dismissal takes the ask's one thread out of the Inbox").toBe(1);
}

async function retype(box: Locator) {
  await box.selectText();
  await box.pressSequentially(CHANGED_WORDS);
  await expect(box).toHaveValue(CHANGED_WORDS);
}

async function openThreadChange(page: Page, at: ChangeIn): Promise<ThreadChange> {
  await seedProject();
  const next = at === "inbox" ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
  const issue = await createIssue({ project: "CORE", title: "Mirror rollout" });
  const askId = await seedAskThread(issue.key, "Ship the mirror tonight?", "Shipping it now.");
  const thread = replyRowId(askId);
  if (at === "done") await dismissThreadsOf(issue.key);
  await page.goto(at === "done" ? DONE : "/");
  await expect(row(page, thread), "the list holds the ask under its thread").toHaveCount(1);
  await expect(row(page, askId)).toHaveCount(0);
  const form = await pressThreadChange(page, at, askId);
  const box = form.getByLabel("Your answer");
  await retype(box);
  const item = isPhone(page) ? readingView(page) : inboxPane(page);
  const moveToInbox = item.getByRole("button", {
    includeHidden: isPhone(page),
    name: /^Move to Inbox/,
  });
  await expect(
    moveToInbox,
    "the column shows Done's dismissed thread with its Move to Inbox, and no Inbox row has one"
  ).toHaveCount(at === "done" ? 1 : 0);
  return {
    askId,
    at,
    box,
    cancel: form.getByRole("button", { exact: true, name: "Cancel" }),
    card: inboxPane(page).locator(`[data-inbox-thread="${askId}"]`),
    form,
    issue: issue.key,
    movesTo: next?.ask.id ?? askId,
    moveToInbox,
    save: form.getByRole("button", { exact: true, name: "Save answer" }),
    thread,
  };
}

async function pressThreadChange(page: Page, at: ChangeIn, askId: string): Promise<Locator> {
  const thread = replyRowId(askId);
  if (at === "done") {
    await row(page, thread).locator(`button[data-done-change="${askId}"]`).press("Enter");
  } else {
    await selectRow(page, thread);
    await page.mouse.move(0, 0);
    await inboxPane(page)
      .locator(`[data-inbox-thread="${askId}"] [data-ask-change-answer]`)
      .press("Enter");
  }
  const form = inboxPane(page).locator(`form[data-ask-answer-form="${askId}"]`);
  await expect(form.getByRole("button", { exact: true, name: "Save answer" })).toBeVisible();
  return form;
}

async function keepChange(page: Page, change: ThreadChange) {
  const { askId, at, box, form, issue, moveToInbox, thread } = change;
  if (at === "done") await dismissInbox({ restore: true, threads: [thread] });
  else await dismissThreadsOf(issue);
  await expect(
    row(page, askId),
    "Done lists the ask under its own id, and the Inbox lists no answered ask"
  ).toHaveCount(at === "done" ? 1 : 0);
  await expect(row(page, thread), "the thread's row leaves the list").toHaveCount(0);
  await expect(form, "the column keeps the change form of the dropped row").toBeVisible();
  await expect(box).toHaveValue(CHANGED_WORDS);
  await expect(moveToInbox, "the kept row draws no Move to Inbox").toHaveCount(0);
}

type SaveFocused = "listed" | "kept";

async function keepAskChange(
  page: Page,
  saveFocused: SaveFocused
): Promise<Pick<ThreadChange, "askId" | "form" | "movesTo" | "save">> {
  await seedProject();
  const next = await seedAsk("Replay mirror", "Which mirror?");
  const { ask } = await seedAsk("Lease handover", "Ship the lease handover?");
  await page.goto("/");
  await selectRow(page, ask.id);
  await page.mouse.move(0, 0);
  const form = inboxPane(page).locator(`form[data-ask-answer-form="${ask.id}"]`);
  const box = form.getByLabel("Your answer");
  const save = form.getByRole("button", { exact: true, name: "Save answer" });
  const read = await holdInboxRead(page);
  try {
    await answerAsk(ask.id, { expected_edited_at: null, selected: [], text: "Ship it." });
    await inboxPane(page)
      .locator(`[data-ask-record="${ask.id}"] [data-ask-change-answer]`)
      .press("Enter");
    await box.fill(CHANGED_WORDS);
    if (saveFocused === "listed") await save.focus();
    await expect(row(page, ask.id), "the held read still lists the answered ask").toHaveCount(1);
  } finally {
    await read.release();
  }
  await expect(row(page, ask.id), "the read leaves the answered ask out").toHaveCount(0);
  await expect(form, "the column keeps the change form of the dropped row").toBeVisible();
  await expect(box).toHaveValue(CHANGED_WORDS);
  await expect(
    saveFocused === "listed" ? save : box,
    "the focus stays where it was through the keep"
  ).toBeFocused();
  return { askId: ask.id, form, movesTo: next.ask.id, save };
}

const UNSENT_WORDS = "Ship it after the freeze.";

async function keepAskDraftChange(
  page: Page
): Promise<Pick<ThreadChange, "askId" | "form" | "save">> {
  await seedProject();
  await seedAsk("Replay mirror", "Which mirror?");
  const { ask } = await seedAsk("Lease handover", "Ship the lease handover?");
  await page.goto("/");
  const card = await askCard(page, ask.id);
  await page.mouse.move(0, 0);
  await card.getByLabel("Your answer").fill(UNSENT_WORDS);
  await answerAsk(ask.id, { expected_edited_at: null, selected: [], text: "Ship it." });
  await expect(row(page, ask.id), "the read leaves the answered ask out").toHaveCount(0);
  const pane = inboxPane(page);
  await expect(
    pane.getByTestId("ask-unsent-answer"),
    "the column keeps the row for the unsent words"
  ).toContainText(UNSENT_WORDS);
  await pane.locator(`[data-ask-record="${ask.id}"] [data-ask-change-answer]`).press("Enter");
  const form = pane.locator(`form[data-ask-answer-form="${ask.id}"]`);
  await form.getByLabel("Your answer").fill(CHANGED_WORDS);
  return {
    askId: ask.id,
    form,
    save: form.getByRole("button", { exact: true, name: "Save answer" }),
  };
}

interface Pressed {
  readonly before: InboxScroll;
  readonly connected: () => Promise<boolean>;
}

async function pressAndRead(
  control: Locator,
  write?: { method: string; path: RegExp; beforeRelease?: () => Promise<unknown> }
): Promise<Pressed> {
  const page = control.page();
  const pressed = await captureControl(control, "the pressed control");
  await pressed.focus();
  await expect(control).toBeFocused();
  const before = await scrollPositions(page);
  if (write === undefined) await page.keyboard.press("Enter");
  else {
    await pressAndRelease(control, write.method, write.path, {
      beforeRelease: write.beforeRelease,
    });
  }
  return { before, connected: () => pressed.evaluate((node) => node.isConnected) };
}

async function expectHandoffInPlace(
  page: Page,
  before: InboxScroll,
  target: Locator,
  name: string
) {
  await expectHandoff(target, name);
  await afterPress(page);
  const after = await scrollPositions(page);
  expect(after, "the hand-off scrolls neither the list nor the window").toEqual(before);
}

async function expectMovedOn(
  page: Page,
  change: Pick<ThreadChange, "form" | "movesTo">,
  { before, connected }: Pressed,
  to: "row" | "scroller" = "row"
) {
  await expect(change.form).toHaveCount(0);
  expect(await connected()).toBe(false);
  await expectHandoffInPlace(
    page,
    before,
    to === "row" ? row(page, change.movesTo) : paneScroller(page),
    to === "row" ? "the row the column moved to" : "the reading pane scroller of the row moved to"
  );
  await expect.poll(() => new URL(page.url()).searchParams.get("item")).toBe(change.movesTo);
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", change.movesTo);
}

async function expectViewMovedOn(page: Page, id: string, keeps: Record<string, string>) {
  await expect
    .poll(() => Object.fromEntries(new URL(page.url()).searchParams), {
      message: "the address names the next row",
    })
    .toEqual({ ...keeps, item: id });
  await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", id);
  await expectHandoff(paneScroller(page), "the next row's reading pane scroller");
  await expect(page.getByText(/^This item left /)).toHaveCount(0);
}

async function expectSaved(askId: string) {
  await expect.poll(async () => (await getAsk(askId)).ask.answer?.text).toBe(CHANGED_WORDS);
}

function pressUntilAnswered(
  { form }: ThreadChange,
  press: () => Promise<Pressed>
): Promise<Pressed> {
  return withReadHeld(form.page(), /\/api\/v1\/me\/replies(?:\?|$)/, async () => {
    const pressed = await press();
    await expect(
      form.locator(":focus"),
      "the write's answer takes the focus out of the change form"
    ).toHaveCount(0);
    return pressed;
  });
}

async function movedBackUnderThread(page: Page, change: ThreadChange): Promise<ThreadChange> {
  await expect(row(page, change.thread), "Done lists the ask under its thread again").toHaveCount(
    1
  );
  return { ...change, movesTo: change.thread };
}

for (const way of ["Ask back instead", "`b` in More actions"] as const) {
  test(`below 1280 px, ${way} in Blocked on you moves the view to the next question and hands the focus to its scroller`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 900, width: PHONE_LAYOUT_WIDTH });
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const next = await createIssue({ project: "CORE", title: "Replay mirror" });
    const mirror = await createAsk(next.key, { question: "Which mirror?" }, asSession());
    const { key } = await createIssue({ project: "CORE", title: "Lease handover" });
    const ask = await createAsk(key, { question: "Ship the lease handover?" }, asSession());
    await page.goto("/?section=needs-you");
    const card = await askCard(page, ask.id);
    await card.locator("[data-ask-answer]").fill("Which lease moves first?");
    if (way === "Ask back instead") {
      await card.locator("[data-ask-action]").focus();
      await page.keyboard.press("Enter");
      await card.getByRole("button", { exact: true, name: way }).focus();
      await page.keyboard.press("Enter");
    } else {
      await card.getByRole("button", { exact: true, name: "More actions" }).focus();
      await page.keyboard.press("Enter");
      await expect(page.locator('[data-ask-menu-item="ask-back"]')).toBeVisible();
      await page.keyboard.press("b");
    }
    await expect.poll(async () => (await getAsk(ask.id)).ask.waiting_on).toBe("agent");
    await expect(card).toHaveCount(0);
    await expect(inboxPane(page).getByTestId(`ask-${mirror.id}`)).toBeVisible();
    await expectFocus(paneScroller(page), {
      message: "focus goes to the next question's scroller",
      timeout: 1000,
    });
  });
}

test("Cancel of Change answer pressed from the keyboard in a row the column keeps after the list dropped it hands the focus on", async ({
  page,
}) => {
  const change = await openThreadChange(page, "done");
  await keepChange(page, change);
  await expectMovedOn(page, change, await pressAndRead(change.cancel));
});

test("Cancel of Change answer pressed from the keyboard in a listed Done row whose thread stays dismissed hands the focus on", async ({
  page,
}) => {
  const { cancel, card, form, moveToInbox, thread } = await openThreadChange(page, "done");
  const { before, connected } = await pressAndRead(cancel);

  await expect(form).toHaveCount(0);
  await expect(card, "the row stays in the column").toHaveCount(1);
  await expect(row(page, thread)).toHaveCount(1);
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", thread);
  await expect(moveToInbox).toHaveCount(1);
  expect(await connected()).toBe(false);
  await expectHandoffInPlace(
    page,
    before,
    card.locator("[data-ask-change-answer]"),
    "the card's Change answer"
  );
});

test("Save answer of Change answer pressed from the keyboard in a Done row the column keeps after the list dropped it hands the focus on once its write lands", async ({
  page,
}) => {
  const change = await openThreadChange(page, "done");
  await keepChange(page, change);
  const pressed = await pressUntilAnswered(change, () =>
    pressAndRead(change.save, answerWrite(change.askId))
  );
  await expectMovedOn(page, await movedBackUnderThread(page, change), pressed);
  await expectSaved(change.askId);
});

test("Save answer of Change answer pressed from the keyboard in an Inbox thread row the column keeps after the list dropped it hands the focus on once its write lands", async ({
  page,
}) => {
  const change = await openThreadChange(page, "inbox");
  await keepChange(page, change);
  await expectMovedOn(page, change, await pressAndRead(change.save, answerWrite(change.askId)));
  await expectSaved(change.askId);
});

for (const saveFocused of ["listed", "kept"] as const) {
  const when = saveFocused === "listed" ? "while its row was listed" : "once the row is kept";
  // SLOW(>=2s): seed two open asks, answer one elsewhere under a held Inbox read, open its change,
  test(`Save answer of Change answer focused ${when} and pressed from the keyboard in an Inbox ask row the column keeps after the list dropped it hands the focus on once its write lands`, async ({
    page,
  }) => {
    const change = await keepAskChange(page, saveFocused);
    const pressed = await pressAndRead(change.save, answerWrite(change.askId));
    await expectMovedOn(page, change, pressed, "scroller");
    await expectSaved(change.askId);
  });
}

// SLOW(>=2s): seed two open asks, type into one, answer it elsewhere, open its change and wait for
test("Save answer of Change answer pressed from the keyboard in an Inbox ask row the column keeps for its unsent answer after the list dropped it hands the focus to the row's scroller once its write lands", async ({
  page,
}) => {
  const { askId, form, save } = await keepAskDraftChange(page);
  const { before, connected } = await pressAndRead(save, answerWrite(askId));
  await expect(form).toHaveCount(0);
  expect(await connected()).toBe(false);
  await expectHandoffInPlace(
    page,
    before,
    paneScroller(page),
    "the kept row's reading pane scroller"
  );
  await expect(
    inboxPane(page).locator(`[data-ask-record="${askId}"]`),
    "the column still shows the kept row"
  ).toBeVisible();
  await expect.poll(() => new URL(page.url()).searchParams.get("item")).toBe(askId);
  await expect(row(page, askId)).toHaveCount(0);
  await expectSaved(askId);
});

// SLOW(>=2s): seed an answered ask, open its change in Done, move its thread back, change the
test("Save answer of Change answer pressed from the keyboard in a Done row the column keeps after the list dropped it hands the focus on once Dispatch refuses it for an answer changed elsewhere", async ({
  page,
}) => {
  const change = await openThreadChange(page, "done");
  await keepChange(page, change);
  const answer = answerWrite(change.askId);
  const refusal = answerTo(page, answer.method, answer.pathname);
  const pressed = await pressUntilAnswered(change, () =>
    pressAndRead(change.save, {
      ...answer,
      beforeRelease: async () => {
        const { ask } = await getAsk(change.askId);
        await answerAsk(change.askId, {
          expected_answer_at: ask.answer?.at,
          expected_edited_at: null,
          selected: ["Hold"],
        });
      },
    })
  );
  const refused = await refusal;
  expect(refused.status()).toBe(409);
  expect(await refused.json()).toMatchObject({ code: "ASK_ANSWER_CHANGED" });
  await expectMovedOn(page, await movedBackUnderThread(page, change), pressed);
});

// SLOW(>=2s): a Save the network loses, run past the resume window on the page's clock, a reload,
test("Retry of a kept Save answer pressed from the keyboard in a Done row the column keeps after the list dropped it hands the focus on once its write lands", async ({
  page,
}) => {
  await page.clock.install();
  const change = await openThreadChange(page, "done");
  const answer = answerWrite(change.askId);
  let tried = 0;
  const lost = (route: Route) => {
    tried += 1;
    return route.abort("failed");
  };
  await page.route(answer.path, lost);
  await untilRoutesSeeRequests(page);
  await change.save.press("Enter");
  await expect.poll(() => tried, { message: "the network lost the Save" }).toBeGreaterThan(0);
  await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1);
  await page.reload();
  await pressThreadChange(page, "done", change.askId);
  const retry = change.form.getByRole("button", { exact: true, name: "Retry" });
  await expect(change.form, "the change form opened again says the Save is kept").toContainText(
    "Dispatch has not confirmed your answer"
  );
  await expect(retry, "the change form opened again offers the kept Save's Retry").toBeVisible();
  await page.unroute(answer.path, lost);
  await retype(change.box);
  await keepChange(page, change);
  const pressed = await pressUntilAnswered(change, () => pressAndRead(retry));
  await expectMovedOn(page, await movedBackUnderThread(page, change), pressed);
  await expectSaved(change.askId);
});

for (const end of ["Cancel", "Save answer"] as const) {
  const lands = end === "Cancel" ? "" : " once its write lands";
  test(`below 1280 px ${end} of Change answer pressed from the keyboard in a Done row the reading view keeps after the list dropped it moves the view to the next row and hands the focus to its scroller${lands}`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 900, width: PHONE_LAYOUT_WIDTH });
    const change = await openThreadChange(page, "done");
    await keepChange(page, change);
    if (end === "Cancel") {
      await pressAndRead(change.cancel);
      await expectViewMovedOn(page, change.movesTo, { show: "done" });
      return;
    }
    await pressAndRead(change.save, answerWrite(change.askId));
    const { movesTo } = await movedBackUnderThread(page, change);
    await expectViewMovedOn(page, movesTo, { show: "done" });
    await expectSaved(change.askId);
  });
}

test("below 1280 px the reader's own question back from the keyboard in Blocked on you moves the view to the next row and hands the focus to its scroller", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: PHONE_LAYOUT_WIDTH });
  await seedProject();
  const options = [{ label: "Ship" }, { label: "Hold" }];
  const next = await seedAsk("Replay mirror", "Which mirror?", options);
  const { ask, issue } = await seedAsk("Lease handover", "Ship the lease handover?", options);
  await page.goto("/?section=needs-you");
  const card = await askCard(page, ask.id);
  await card.locator("[data-ask-answer]").fill("Which lease moves first?");
  const askBack = card.locator("[data-ask-action]");
  await expect(askBack, "no option is picked, so the action asks back").toHaveText("Ask back");
  await pressAndRelease(askBack, "POST", new RegExp(`/api/v1/issues/${issue.key}/comments$`));

  await expectViewMovedOn(page, next.ask.id, { section: "needs-you" });
});

test("below 1280 px the reader's own Priority pick that takes the open row out of the priority filter moves the view to the next row and hands the focus to its scroller", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: PHONE_LAYOUT_WIDTH });
  await seedProject();
  const next = await seedAsk("Replay mirror", "Which mirror?");
  const { ask, issue } = await seedAsk("Lease handover", "Ship the lease handover?");
  for (const key of [next.issue.key, issue.key]) await patchIssue(key, { priority: 1 });
  await page.goto("/?priority=P1");
  await selectRow(page, ask.id);
  const picker = listTrigger(await headControls(page), `Priority of ${issue.key}`);
  await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P1`);
  await pickFromList(picker, "P2");

  await expectViewMovedOn(page, next.ask.id, { priority: "P1" });
  await expect.poll(async () => (await getIssue(issue.key)).priority).toBe(2);
});

test("at 1280 px the reader's own Priority pick that takes the open last row out of the priority filter while the pointer rests on it hands the focus to the Inbox list once the pointer leaves after the pick landed", async ({
  page,
}) => {
  await seedProject();
  const { ask, issue } = await seedAsk("Lease handover", "Ship the lease handover?");
  await patchIssue(issue.key, { priority: 1 });
  await page.goto("/?priority=P1");
  await selectRow(page, ask.id);
  const picker = listTrigger(await headControls(page), `Priority of ${issue.key}`);
  await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P1`);
  const held = await holdRequests(page, "PATCH", new RegExp(`/api/v1/issues/${issue.key}$`));
  try {
    await picker.focus();
    await page.keyboard.press("ArrowDown");
    const search = listOf(picker).getByRole("combobox");
    await expect(search).toBeFocused();
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("Enter");
    await expect.poll(held.count, { message: "Enter sends one pick" }).toBe(1);
    await expect(pendingWrites(page).getByRole("status")).toHaveText("Saving 1 change…");
  } finally {
    await held.release();
  }
  await expect(pendingWrites(page), "the pick landed").toHaveCount(0);
  await expect.poll(async () => (await getIssue(issue.key)).priority).toBe(2);
  await expect(
    inboxRow(page, ask.id),
    "the pointer keeps the row the pick took out of the filter"
  ).toHaveCount(1);
  await expect(picker).toBeFocused();

  await page.mouse.move(0, 0);
  await expect(inboxRow(page, ask.id)).toHaveCount(0);
  await expect(paneScroller(page)).toHaveCount(0);
  const name = "Inbox list";
  await expectHandoff(page.getByRole("region", { exact: true, name }), name);
});

// SLOW(>=2s): seed a comment thread, refuse its reply on the page's clock until the send stops, and
test("Discard draft of a stopped Send pressed from the keyboard in a listed Inbox comment thread at 1280 px hands the focus to the thread box's field", async ({
  page,
}) => {
  await seedProject();
  const issue = await createIssue({ project: "CORE", title: "Mirror rollout" });
  const thread = await seedCommentThread(issue.key, "Ship the mirror tonight?", "Shipping it now.");
  await page.route(`**/api/v1/issues/${issue.key}/comments`, (route) =>
    route.request().method() === "POST"
      ? route.fulfill({
          body: JSON.stringify({ code: "UNAVAILABLE", error: "Dispatch is down." }),
          contentType: "application/json",
          status: 500,
        })
      : route.fallback()
  );
  await page.clock.install();
  await page.goto("/");
  await selectRow(page, replyRowId(thread));
  const pane = inboxPane(page);
  const field = pane.getByRole("textbox", { name: "Reply" });
  await field.fill(CHANGED_WORDS);
  await pane.getByRole("button", { exact: true, name: "Send" }).press("Enter");
  const stop = pane.getByRole("button", { exact: true, name: "Stop trying" });
  await runClockUntil(page, expect(stop).toBeVisible({ timeout: 60_000 }));
  await stop.press("Enter");
  const discard = pane.getByRole("button", { exact: true, name: "Discard draft" });
  const { before, connected } = await pressAndRead(discard);

  await expect(field).toHaveValue("");
  expect(await connected()).toBe(false);
  await expect(row(page, replyRowId(thread)), "the thread stays listed").toHaveCount(1);
  await expectHandoffInPlace(page, before, field, "the thread box's field");
});

const AFTER_THE_HOLD_MS = 1_100;

const ENDS_OF_A_QUESTION: Readonly<
  Record<string, { readonly options: boolean; readonly end: (item: Locator) => Promise<void> }>
> = {
  Answer: {
    options: true,
    end: async (item) => {
      await item.getByRole("radio", { name: "Ship" }).press("Space");
      await item.getByRole("button", { exact: true, name: "Answer" }).press("Enter");
    },
  },
  "Answer with it anyway": {
    options: false,
    end: async (item) => {
      await item.getByRole("textbox").fill("Is it the first one?");
      await item.getByRole("button", { exact: true, name: "Answer" }).press("Enter");
      await item.getByRole("button", { name: "Answer with it anyway" }).press("Enter");
    },
  },
  "Ask back": {
    options: true,
    end: async (item) => {
      await item.getByRole("textbox").fill("Which one do you mean?");
      await item.getByRole("button", { exact: true, name: "Ask back" }).press("Enter");
    },
  },
  "Decline to answer": {
    options: true,
    end: async (item) => {
      await item.getByRole("button", { exact: true, name: "More actions" }).press("Enter");
      const page = item.page();
      await page.getByRole("menuitem", { name: "Decline to answer" }).press("Enter");
      const dialog = page.getByRole("dialog", { name: "Decline to answer" });
      await withReadHeld(page, /\/api\/v1\/issues\/[^/]+\/asks\?/, async () => {
        await dialog.getByRole("button", { exact: true, name: "Decline to answer" }).press("Enter");
        await expect(dialog, "the write's answer closes the dialog").toHaveCount(0);
      });
    },
  },
};

for (const [way, { end, options }] of Object.entries(ENDS_OF_A_QUESTION)) {
  // SLOW(>=2s): Open the new issue page and end two questions, each with its write and the reads after it, the second one after the hold on a second press.
  test(`${way} on the new issue page's Dashboard hands the focus to the question beside it, and after the last one to a control of the page`, async ({
    page,
  }) => {
    await setLiveSessions([THREAD_SESSION]);
    await seedProject();
    const issue = await createIssue({
      project: "CORE",
      spec: "The plan.",
      title: "Lease handover",
    });
    for (const question of ["Which mirror?", "How far back?"]) {
      await createAsk(
        issue.key,
        { ...(options ? { options: [{ label: "Ship" }, { label: "Hold" }] } : {}), question },
        asSession()
      );
    }
    await withIssuePage(page.context(), "alice");
    await page.goto(`/issues/${issue.key}`);
    const items = page.getByRole("region", { name: "Waiting on you" }).locator("ol > li");
    const focusIn = (selector: string) =>
      page.evaluate((within) => {
        const focused = document.activeElement;
        return focused?.matches("a[href], button") === true && focused.closest(within) !== null;
      }, selector);

    await expect(items).toHaveCount(2);
    await end(items.first());
    await expect(items).toHaveCount(1);
    await expect
      .poll(() => focusIn("ol > li"), { message: "the other question has the focus" })
      .toBe(true);
    await page.waitForTimeout(AFTER_THE_HOLD_MS);
    await end(items.first());
    await expect(items).toHaveCount(0);
    await expect
      .poll(() => focusIn("main"), { message: "a control of the page has the focus" })
      .toBe(true);
  });
}
