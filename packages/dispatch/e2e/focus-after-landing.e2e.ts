/**
 * @stack real each row holds a real write's answer and the read it brings, and reads where the
 * focus lands once that read takes the row away
 */
import { writeFile } from "node:fs/promises";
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
import { row } from "./dismissed-view";
import { listOf, listTrigger, pickFromList } from "./filters";
import {
  afterPress,
  captureControl,
  expectFocus,
  expectRetainedFocus,
  holdRequests,
  untilRoutesSeeRequests,
} from "./held-press";
import {
  askCard,
  askControls,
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
import { answerTo, pendingWrites, runClockUntil } from "./keyed-writes";
import { sql } from "./psql";
import { READING_PANE_WIDTH } from "./reading-pane";
import { sqlLiteral } from "./seed";
import { settledState } from "./settled";
import { expect, type Locator, type Page, type Route, type TestInfo, test } from "./test";

test.use({ viewport: { height: 900, width: READING_PANE_WIDTH } });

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
    "DELETE",
    new RegExp(`/api/v1/me/asks/${ask.id}/snooze$`)
  );

  await expect(listTrigger(head, /^Snooze /)).toBeVisible();
  expect(await pressed.evaluate((node) => node.isConnected)).toBe(false);
  const copy = `Copy reference dispatch://${issue.key}/ask/${ask.id}`;
  await expectHandoff(head.getByRole("button", { exact: true, name: copy }), copy);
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
  const head = await askControls(page, ask.id);
  const assign = head.getByRole("button", { exact: true, name: `Assign ${issue.key} to me` });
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
    /\/api\/v1\/me\/agent-tokens\/[^/]+$/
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
  const retry = sheet.getByRole("button", { exact: true, name: "Retry" });
  const pressed = await captureControl(retry, "Margin issue Retry");
  const held = await holdRequests(page, "GET", read);
  try {
    await pressed.focus();
    await expect(retry).toBeFocused();
    await page.keyboard.press("Enter");
    await expect.poll(held.count, { message: "Retry sends one read" }).toBe(1);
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

async function openBoardPages(page: Page, cards: number) {
  await createProject({ key: "PAGE", name: "Board pages" });
  await sql(`
    insert into issues (key, project_key, number, title, status, created_by, rank)
    select 'PAGE-' || n, 'PAGE', n, 'Card ' || n, 'todo', '{"kind":"user","id":"alice"}',
           lpad(n::text, 7, '0')
      from generate_series(1, ${cards}) n
  `);
  await page.addInitScript(() =>
    localStorage.setItem("dispatch.project.issue-view:alice", "board")
  );
  await page.goto("/projects/PAGE/issues");
  const todo = page
    .getByRole("region", { name: "Project board", exact: true })
    .getByRole("region", { name: "Todo", exact: true });
  await expect(todo.getByRole("article"), "the Board draws its first page").toHaveCount(50);
  const more = todo.getByRole("button", { name: /Load(?:ing)? more Todo cards/ });
  const holdPageAt = (offset: number) =>
    holdRequests(
      page,
      "GET",
      /\/api\/v2\/projects\/PAGE\/issues\?/,
      (request) => new URL(request.url()).searchParams.get("offset") === String(offset)
    );
  return { holdPageAt, more, todo };
}

async function tabFromLastCardToLoadMore(page: Page, todo: Locator, more: Locator) {
  const last = todo.getByRole("article").last();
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
    expect(held.count(), "the Tab that brings Load more into view reads the next page").toBe(1);
  } finally {
    await held.release();
  }
  await expect(todo.getByRole("article"), "the last page lands").toHaveCount(52);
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
  await expect(todo.getByRole("article"), "the second page lands").toHaveCount(100);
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
  await expect(todo.getByRole("article"), "the last page lands").toHaveCount(102);
  await expect(more, "the last page's landing takes Load more away").toHaveCount(0);
  await expectFocusOnACardOf(page, todo);
});

const inboxWrites = [
  ["button", "Answer pressed from the keyboard"],
  ["box", "Answer by Ctrl+Enter (Cmd+Enter on macOS) in the answer box"],
  ["option", "Answer by Enter in an option"],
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
      method: "PUT",
      path: new RegExp(`/api/v1/me/asks/${askId}/snooze$`),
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
  const controls = {
    box: field,
    button: card.getByRole("button", { exact: true, name: "Answer" }),
    option: ship,
  };
  return {
    control: controls[write],
    key: write === "box" ? "ControlOrMeta+Enter" : "Enter",
    method: "POST",
    path: new RegExp(`/api/v1/asks/${askId}/answer$`),
  };
}

for (const [write, title] of inboxWrites) {
  for (const width of [READING_PANE_WIDTH, 1024]) {
    for (const another of [true, false]) {
      const items = another ? "with another ask left" : "as the last item";
      // SLOW(>=2s): seed the Inbox, open the ask in its pane and wait for the real write and redraw.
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
        await pressAndRelease(control, method, path, { key, whileHeld });

        await expectInboxLanding(page, ask.id, next?.ask.id, width);
        if (write === "snooze") {
          await expect(
            inboxList(page).getByRole("button", { includeHidden: true, name: /^Snoozed \(1\)/ })
          ).toHaveAttribute("aria-expanded", "false");
        }
      });
    }
  }
}

async function watchLastApprovalFocus(page: Page) {
  return page.evaluateHandle(() => {
    const listSelector = 'section[data-testid="inbox-list"]';
    const ids = new WeakMap<Element, number>();
    const seen: { element: Element; description: Record<string, unknown> }[] = [];
    const lists: Element[] = [];
    const listsFocused = new WeakSet<Element>();
    const events: Record<string, unknown>[] = [];
    const listening = new AbortController();
    let dropped = 0;
    let lastFocused = document.activeElement;
    let previous = "";
    const id = (node: EventTarget | null) => {
      if (!(node instanceof Element)) return null;
      const known = ids.get(node);
      if (known !== undefined) return known;
      if (seen.length === 64) return 0;
      seen.push({
        element: node,
        description: {
          tag: node.tagName,
          role: node.getAttribute("role"),
          label: node.getAttribute("aria-label")?.slice(0, 64) ?? null,
          testId: node.getAttribute("data-testid"),
        },
      });
      ids.set(node, seen.length);
      return seen.length;
    };
    const state = () => {
      const shown = [...document.querySelectorAll(listSelector)];
      for (const list of shown) {
        if (!lists.includes(list) && lists.length < 8) lists.push(list);
      }
      return {
        active: id(document.activeElement),
        hasFocus: document.hasFocus(),
        lastFocused: id(lastFocused),
        lastFocusedConnected: lastFocused?.isConnected ?? null,
        shownLists: shown.length,
        lists: lists.map((list) => ({
          list: id(list),
          connected: list.isConnected,
          tabindexAttribute: list.getAttribute("tabindex"),
          rows: list.querySelectorAll("[data-inbox-row]").length,
          focusedOnce: listsFocused.has(list),
        })),
        dialogs: document.querySelectorAll('[role="dialog"]').length,
        paneScroller: document.querySelector('[data-testid="inbox-pane-scroller"]') !== null,
      };
    };
    const push = (entry: Record<string, unknown>) => {
      if (events.length === 160) {
        events.shift();
        dropped += 1;
      }
      events.push({ at: Number(performance.now().toFixed(1)), ...entry });
    };
    const record = (kind: string, fields: Record<string, unknown> = {}, current = state()) => {
      previous = JSON.stringify(current);
      push({ kind, ...fields, ...current });
    };
    const onFocus = (event: FocusEvent) => {
      const { relatedTarget, target, type } = event;
      if (type === "focusin" && target instanceof Element) {
        lastFocused = target;
        if (target.matches(listSelector)) listsFocused.add(target);
      }
      record(type, { target: id(target), related: id(relatedTarget) });
    };
    const capture = { capture: true, passive: true, signal: listening.signal };
    document.addEventListener("focusin", onFocus, capture);
    document.addEventListener("focusout", onFocus, capture);
    window.addEventListener("keydown", (event) => record("keydown", { key: event.key }), capture);
    const own = { passive: true, signal: listening.signal };
    window.addEventListener("blur", () => record("blur"), own);
    window.addEventListener("focus", () => record("focus"), own);
    const mutations = new MutationObserver(() => {
      const current = state();
      if (JSON.stringify(current) !== previous) record("mutation", {}, current);
    });
    mutations.observe(document.body, {
      attributeFilter: ["aria-hidden", "hidden", "inert", "tabindex"],
      attributes: true,
      childList: true,
      subtree: true,
    });
    const timings = (entries: PerformanceEntryList) => {
      for (const entry of entries) {
        if (!(entry instanceof PerformanceResourceTiming)) continue;
        const path = new URL(entry.name).pathname;
        const review = /^\/api\/v1\/artifacts\/[^/]+\/reviews$/.test(path);
        if (path !== "/api/v1/inbox" && !review) continue;
        push({
          kind: "response",
          endpoint: review ? "review" : "inbox",
          startTime: Number(entry.startTime.toFixed(1)),
          responseEnd: Number(entry.responseEnd.toFixed(1)),
        });
      }
    };
    const responses = new PerformanceObserver((list) => timings(list.getEntries()));
    responses.observe({ type: "resource" });
    record("installed");
    return () => {
      timings(responses.takeRecords());
      record("read");
      listening.abort();
      mutations.disconnect();
      responses.disconnect();
      return {
        dropped,
        events,
        nodes: seen.map(({ element, description }, index) => ({
          node: index + 1,
          ...description,
          connected: element.isConnected,
        })),
        timeOrigin: performance.timeOrigin,
      };
    };
  });
}

async function attachJson(testInfo: TestInfo, name: string, observation: Promise<unknown>) {
  const observed = await observation.catch((error: unknown) => ({ unread: String(error) }));
  const path = testInfo.outputPath(`${name}.json`);
  await writeFile(path, `${JSON.stringify(observed, null, 2)}\n`);
  await testInfo.attach(name, { contentType: "application/json", path });
}

for (const width of [READING_PANE_WIDTH, 1024]) {
  for (const another of [true, false]) {
    const items = another ? "with another ask left" : "as the last item";
    // SLOW(>=2s): seed an approval, open it in its pane and wait for the real review and redraw.
    test(`Request changes on an approval at ${width} px ${items} hands the focus on once its review lands`, async ({
      page,
    }, testInfo) => {
      await page.setViewportSize({ height: 900, width });
      await seedProject();
      const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
      const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
      const artifact = issue.primary_artifact_id;
      const { ask } = withOpenedAsk(await requestApproval(artifact, {}, asSession()));
      await page.goto("/");
      const head = await askControls(page, ask.id);
      await head.getByRole("button", { exact: true, name: "Request changes" }).press("Enter");
      const dialog = page.getByRole("dialog", { name: "Request changes" });
      await expect(dialog).toBeVisible();
      await dialog.getByRole("textbox").fill("Name the rollback step.");
      const submit = dialog.getByRole("button", { exact: true, name: "Request changes" });
      const read =
        width === 1024 && !another
          ? await holdRequests(page, "GET", /\/api\/v1\/inbox(?:\?|$)/)
          : undefined;
      const observed =
        width === READING_PANE_WIDTH && !another ? await watchLastApprovalFocus(page) : undefined;
      try {
        await pressAndRelease(submit, "POST", new RegExp(`/api/v1/artifacts/${artifact}/reviews$`));
        if (read === undefined) {
          await expectInboxLanding(page, ask.id, next?.ask.id, width, dialog);
        } else {
          await expect.poll(read.count).toBeGreaterThan(0);
          await expect(dialog).toHaveCount(0);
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
        if (observed !== undefined) {
          await attachJson(
            testInfo,
            "last-approval-focus",
            observed.evaluate((stop) => stop())
          );
        }
      }
    });
  }
}

async function expectInboxLanding(
  page: Page,
  askId: string,
  nextId: string | undefined,
  width: number,
  closed = inboxPane(page).getByTestId(`ask-${askId}`)
) {
  await expect(inboxRow(page, askId)).toHaveCount(0);
  await expect(closed).toHaveCount(0);
  const inColumns = width === READING_PANE_WIDTH;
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

for (const width of [READING_PANE_WIDTH, 1024]) {
  for (const another of [true, false]) {
    const items = another ? "with another ask left" : "as the last item";
    // SLOW(>=2s): seed the Unassigned view, open the ask and wait for the real assignment.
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
      const assign = head.getByRole("button", { exact: true, name: `Assign ${issue.key} to me` });
      await pressAndRelease(assign, "PATCH", new RegExp(`/api/v1/issues/${issue.key}$`), {
        beforeRelease: () =>
          sql(`UPDATE asks SET asked_of = NULL WHERE id = ${sqlLiteral(ask.id)}`),
      });

      await expectInboxLanding(page, ask.id, next?.ask.id, width);
    });

    // SLOW(>=2s): open the real ask, read the picker's people and wait for the hand-on and redraw.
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
      const search = people.getByRole("textbox", { name: "Hand this question to" });
      await expect(search).toBeFocused();
      await search.pressSequentially("bob");
      await expect(people.getByRole("button", { name: /^bob(?: · assignee)?$/ })).toHaveCount(1);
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

    // SLOW(>=2s): seed an approval, open it in its pane and wait for the real review and redraw.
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
      await pressAndRelease(approve, "POST", new RegExp(`/api/v1/asks/${ask.id}/answer$`));

      await expectInboxLanding(page, ask.id, next?.ask.id, width);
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
  await box.fill(CHANGED_WORDS);
  await expect(box).toHaveValue(CHANGED_WORDS);
  const moveToInbox = inboxPane(page).getByRole("button", { name: /^Move to Inbox/ });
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
  const read = await holdRequests(page, "GET", /\/api\/v1\/inbox(?:\?|$)/);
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

async function movedBackUnderThread(page: Page, change: ThreadChange): Promise<ThreadChange> {
  await expect(row(page, change.thread), "Done lists the ask under its thread again").toHaveCount(
    1
  );
  return { ...change, movesTo: change.thread };
}

// SLOW(>=2s): seed an answered ask, open its change in Done, move its thread back and redraw.
test("Cancel of Change answer pressed from the keyboard in a row the column keeps after the list dropped it hands the focus on", async ({
  page,
}) => {
  const change = await openThreadChange(page, "done");
  await keepChange(page, change);
  await expectMovedOn(page, change, await pressAndRead(change.cancel));
});

// SLOW(>=2s): seed an answered ask, open its change in Done and wait for the redraw.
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

// SLOW(>=2s): seed an answered ask, open its change in Done, move its thread back and wait for the
test("Save answer of Change answer pressed from the keyboard in a Done row the column keeps after the list dropped it hands the focus on once its write lands", async ({
  page,
}) => {
  const change = await openThreadChange(page, "done");
  await keepChange(page, change);
  const pressed = await pressAndRead(change.save, answerWrite(change.askId));
  await expectMovedOn(page, await movedBackUnderThread(page, change), pressed);
  await expectSaved(change.askId);
});

// SLOW(>=2s): seed an answered ask's thread beside an open ask, open its change, dismiss the thread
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
  const pressed = await pressAndRead(change.save, {
    ...answer,
    beforeRelease: async () => {
      const { ask } = await getAsk(change.askId);
      await answerAsk(change.askId, {
        expected_answer_at: ask.answer?.at,
        expected_edited_at: null,
        selected: ["Hold"],
      });
    },
  });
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
  await change.box.fill(CHANGED_WORDS);
  await keepChange(page, change);
  const pressed = await pressAndRead(retry);
  await expectMovedOn(page, await movedBackUnderThread(page, change), pressed);
  await expectSaved(change.askId);
});

for (const end of ["Cancel", "Save answer"] as const) {
  const lands = end === "Cancel" ? "" : " once its write lands";
  // SLOW(>=2s): seed an answered ask, open its change in Done's reading view, move its thread back
  test(`below 1280 px ${end} of Change answer pressed from the keyboard in a Done row the reading view keeps after the list dropped it moves the view to the next row and hands the focus to its scroller${lands}`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 900, width: 1024 });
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

// SLOW(>=2s): seed two asks, open one in Blocked on you and wait for the real question back.
test("below 1280 px the reader's own question back from the keyboard in Blocked on you moves the view to the next row and hands the focus to its scroller", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1024 });
  await seedProject();
  const options = [{ label: "Ship" }, { label: "Hold" }];
  const next = await seedAsk("Replay mirror", "Which mirror?", options);
  const { ask, issue } = await seedAsk("Lease handover", "Ship the lease handover?", options);
  await page.goto("/");
  await page.getByRole("button", { name: /^Blocked on you: 2 items/ }).click();
  await expect(page).toHaveURL(/\/\?section=needs-you$/);
  const card = await askCard(page, ask.id);
  await card.locator("[data-ask-answer]").fill("Which lease moves first?");
  const askBack = card.locator("[data-ask-action]");
  await expect(askBack, "no option is picked, so the action asks back").toHaveText("Ask back");
  await pressAndRelease(askBack, "POST", new RegExp(`/api/v1/issues/${issue.key}/comments$`));

  await expectViewMovedOn(page, next.ask.id, { section: "needs-you" });
});

// SLOW(>=2s): seed two asks on P1 issues, open one under the P1 filter and wait for the real pick.
test("below 1280 px the reader's own Priority pick that takes the open row out of the priority filter moves the view to the next row and hands the focus to its scroller", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1024 });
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

// SLOW(>=2s): seed an ask on a P1 issue, open it under the P1 filter, hold and land the real pick,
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
    await search.pressSequentially("P2");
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
