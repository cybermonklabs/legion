/**
 * These rows check what the Shell announces on its real sign-in, write, and deployment paths.
 * Chromium supplies the live-region DOM, keyboard events, tab storage, and live socket.
 */
import { readFileSync } from "node:fs";

import { RETRY_TEXT, suppliedMessage } from "../web/src/components/component-words";
import { DRAFT_KEPT_UNITS, STORE_KEPT_UNITS } from "../web/src/features/inbox/draft-store";
import {
  CHORD_PENDING_SUFFIX,
  CONNECTION_ERROR_HEADING,
  DISMISS_UPDATE_LABEL,
  DRAFT_NOT_KEPT_REFUSED,
  draftNotKeptTooLong,
  draftsNotKeptStoreFull,
  ERROR_BOUNDARY_HELP,
  ERROR_BOUNDARY_RELOAD,
  errorBoundaryText,
  LOADING_DISPATCH_LABEL,
  LOADING_NAV_LABEL,
  NEW_VERSION_LABEL,
  NEW_VERSION_TEXT,
  RELOAD_TEXT,
  SIGN_OUT_FAILED_TEXT,
  SIGN_OUT_STOPPED_NEXT,
} from "../web/src/features/shell/shell-words";
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { notConfirmedText, STOP_TRYING_LABEL } from "../web/src/features/writes/write-words";
import { openAgents } from "./agents";
import { createAsk, createIssue, createProject, rotateLiveSockets } from "./api";
import { askCard } from "./inbox-pane";
import { asSession } from "./inbox-threads";
import { pendingWrites } from "./keyed-writes";
import { watchLiveSockets } from "./live-socket-watch";
import { restoreRetiredBuilds, retireTheServedBuild } from "./seed";
import { answeredPost, navigateInApp, refusePosts, WRITE_REFUSED } from "./sends";
import { expect, type Page, test } from "./test";

const WHOAMI = "**/auth/whoami";
const LOGOUT = "/auth/logout";
const CONNECTION_ERROR = "sr-shell-connection-error";
const LOADING_NAVIGATION = "sr-shell-loading-navigation";
const LOADING_DISPATCH = "sr-shell-loading-dispatch";
const SIGN_OUT_ERROR = "sr-shell-sign-out-error";
const DRAFTS_NOT_KEPT = "sr-shell-drafts-not-kept";
const CHORD = "sr-shell-chord";
const UPDATE = "sr-shell-update";
const RENDER_ERROR = "sr-shell-render-error";
const CONNECTION = "sr-shell-connection";

type Inspect = (state: string, ids: readonly string[], includeRoute?: boolean) => Promise<void>;

const region = (page: Page, id: string) => page.locator(`[data-sr="${id}"]`);

async function expectRegion(page: Page, id: string, role: "status" | "alert") {
  const live = region(page, id);
  await expect(live).toBeVisible();
  await expect(live).toHaveAttribute("role", role);
  return live;
}

async function seedIssue() {
  await createProject({ key: "SHELL", name: "Shell" });
  return createIssue({ project: "SHELL", title: "Shell contract" });
}

async function connectionStates(page: Page, inspect?: Inspect) {
  const gate = Promise.withResolvers<void>();
  const requested = Promise.withResolvers<void>();
  await page.route(WHOAMI, async (route) => {
    requested.resolve();
    await gate.promise;
    await route.fulfill({
      json: { code: "EVENT_HEAD_READ_FAILED", error: "The event log is unavailable." },
      status: 503,
    });
  });

  try {
    await page.goto("/agents");
    await requested.promise;
    for (const [id, label] of [
      [LOADING_NAVIGATION, LOADING_NAV_LABEL],
      [LOADING_DISPATCH, LOADING_DISPATCH_LABEL],
    ]) {
      await expect(await expectRegion(page, id, "status")).toHaveAttribute("aria-label", label);
    }
    await inspect?.("sign-in read held", [LOADING_NAVIGATION, LOADING_DISPATCH]);
  } finally {
    gate.resolve();
  }

  const failed = await expectRegion(page, CONNECTION_ERROR, "alert");
  await expect(failed).toHaveAccessibleName(CONNECTION_ERROR_HEADING);
  await inspect?.("sign-in read failed", [CONNECTION_ERROR]);

  await page.unroute(WHOAMI);
  await failed.getByRole("button", { exact: true, name: RETRY_TEXT }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Agents" })).toBeVisible();
  await expect(failed).toHaveCount(0);
  await inspect?.("sign-in read recovered", [CONNECTION]);
}

async function signOutStates(page: Page, inspect?: Inspect) {
  await page.clock.install();
  await openAgents(page);
  const allowRefusal = await refusePosts(page, `**${LOGOUT}`);
  allowRefusal();
  const refused = answeredPost(page, LOGOUT, WRITE_REFUSED.status);
  await page.getByRole("button", { exact: true, name: "Sign out" }).click();
  await refused;
  const alert = await expectRegion(page, SIGN_OUT_ERROR, "alert");
  const retry = alert.getByRole("button", { exact: true, name: RETRY_TEXT });
  await expect(retry).toBeVisible();
  await expect(alert).toHaveText(`${SIGN_OUT_FAILED_TEXT} ${RETRY_TEXT}`);
  await inspect?.("sign-out refused", [SIGN_OUT_ERROR]);

  await page.unroute(`**${LOGOUT}`);
  await page.route(`**${LOGOUT}`, (route) => route.abort());
  const lost = page.waitForEvent(
    "requestfailed",
    (request) => request.method() === "POST" && new URL(request.url()).pathname === LOGOUT
  );
  await retry.click();
  await lost;
  await page.clock.fastForward(SEND_DEADLINE_MS + 1_000);
  const stop = pendingWrites(page).getByRole("button", { exact: true, name: STOP_TRYING_LABEL });
  await expect(stop).toBeVisible();
  await inspect?.("sign-out unconfirmed and still trying", ["sr-shell-pending-writes"]);
  await stop.click();
  await expect(alert).toHaveText(
    `${notConfirmedText("the sign-out", "made")} ${SIGN_OUT_STOPPED_NEXT} ${RETRY_TEXT}`
  );
  await expect(alert).toHaveAttribute("role", "alert");
  await expect(alert).toBeVisible();
  await inspect?.("sign-out unconfirmed and stopped", [SIGN_OUT_ERROR]);
  await page.unroute(`**${LOGOUT}`);
}

async function draftStates(page: Page, inspect?: Inspect) {
  const issue = await seedIssue();
  const olderCount = Math.ceil(STORE_KEPT_UNITS / DRAFT_KEPT_UNITS);
  const [newer, ...older] = await Promise.all(
    Array.from({ length: olderCount + 1 }, (_, i) =>
      createAsk(issue.key, { question: `What should draft ${i + 1} say?` }, asSession())
    )
  );
  if (newer === undefined) throw new Error("No ask seeded for the new draft");

  const refusedDraft = "The browser refuses this answer draft.";
  await page.addInitScript((refused) => {
    const save = Storage.prototype.setItem;
    Storage.prototype.setItem = function (this: Storage, key: string, value: string) {
      if (
        this === sessionStorage &&
        key.startsWith("dispatch.draft:answer:") &&
        value.includes(refused)
      ) {
        throw new DOMException("Storage refused the draft", "QuotaExceededError");
      }
      save.call(this, key, value);
    };
  }, refusedDraft);
  await page.goto("/");
  const answer = async (id: string) => (await askCard(page, id)).getByLabel("Your answer");
  const notice = region(page, DRAFTS_NOT_KEPT);
  const says = async (state: string, words: string) => {
    await expect(await expectRegion(page, DRAFTS_NOT_KEPT, "status")).toHaveText(words);
    await inspect?.(state, [DRAFTS_NOT_KEPT]);
  };

  let field = await answer(newer.id);
  await expect(notice).toHaveCount(0);
  await field.fill(refusedDraft);
  await says("draft storage refused", DRAFT_NOT_KEPT_REFUSED);
  await field.fill("");
  await expect(notice).toHaveCount(0);

  for (const [index, ask] of older.entries()) {
    const length = Math.min(DRAFT_KEPT_UNITS, STORE_KEPT_UNITS - index * DRAFT_KEPT_UNITS);
    await (await answer(ask.id)).fill("a".repeat(length));
  }
  field = await answer(newer.id);
  await expect(notice).toHaveCount(0);
  await field.fill("A new answer draft.");
  await says("draft store full", draftsNotKeptStoreFull(STORE_KEPT_UNITS));

  await field.fill("a".repeat(DRAFT_KEPT_UNITS + 1));
  await says("draft too long", draftNotKeptTooLong(DRAFT_KEPT_UNITS));
  await field.fill("");
  await expect(notice).toHaveCount(0);
  return issue.key;
}

async function chordState(page: Page, inspect?: Inspect) {
  await openAgents(page);
  const output = region(page, CHORD).and(page.locator("output"));
  await expect(output).toHaveCount(0);
  await page.keyboard.press("g");
  await expect(output).toBeVisible();
  await expect(output.locator("kbd")).toHaveText(suppliedMessage("g"));
  await expect(output.locator("span:not([aria-hidden])")).toHaveText(CHORD_PENDING_SUFFIX);
  await inspect?.("first chord key pressed", [CHORD]);
  await page.keyboard.press("a");
  await expect(output).toHaveCount(0);
}

async function updateState(page: Page, inspect?: Inspect) {
  const sockets = watchLiveSockets(page);
  await openAgents(page);
  await expect.poll(() => sockets.open.size).toBe(1);
  await expect.poll(() => sockets.received).toContain("events_start");
  await expect(region(page, UPDATE)).toHaveCount(0);
  try {
    expect(await retireTheServedBuild(), "the builds this stack serves").toBe(1);
    await rotateLiveSockets();
    const banner = await expectRegion(page, UPDATE, "status");
    await expect(banner).toHaveAttribute("aria-label", NEW_VERSION_LABEL);
    await expect(banner.locator("p")).toHaveText(NEW_VERSION_TEXT);
    await expect(banner.getByRole("button", { exact: true, name: RELOAD_TEXT })).toBeVisible();
    const dismiss = banner.getByRole("button", { exact: true, name: DISMISS_UPDATE_LABEL });
    await expect(dismiss).toHaveAttribute("aria-label", DISMISS_UPDATE_LABEL);
    await inspect?.("retired build notice", [UPDATE]);
    await dismiss.click();
    await expect(banner).toHaveCount(0);
  } finally {
    await restoreRetiredBuilds();
  }
}

async function renderErrorState(page: Page, key: string, inspect?: Inspect) {
  await openAgents(page);
  const reason = "The issue page module could not start.";
  const issueChunk = /\/assets\/IssuePage-[^/]+\.js$/u;
  // Reject the real lazy import with a known error, without triggering the missing-chunk reloads.
  await page.route(issueChunk, (route) =>
    route.fulfill({
      body: `throw new Error(${JSON.stringify(reason)});`,
      contentType: "text/javascript",
    })
  );
  await navigateInApp(page, `/issues/${key}`);
  const alert = await expectRegion(page, RENDER_ERROR, "alert");
  await expect(alert.getByRole("heading", { level: 2 })).toHaveText(errorBoundaryText("this page"));
  await expect(alert.locator("p")).toHaveText([ERROR_BOUNDARY_HELP, suppliedMessage(reason)]);
  await expect(
    alert.getByRole("button", { exact: true, name: ERROR_BOUNDARY_RELOAD })
  ).toBeVisible();
  await inspect?.("issue page render error", [RENDER_ERROR], true);
  await page.unroute(issueChunk);
}

// SLOW(>=2s): Two sign-in read retries run before the connection error appears.
test("a held and failed sign-in read [sr-shell-loading-navigation] [sr-shell-loading-dispatch] [sr-shell-connection-error]", async ({
  page,
}) => {
  await connectionStates(page);
});

test("a refused or stopped sign-out [sr-shell-sign-out-error]", async ({ page }) => {
  await signOutStates(page);
});

// SLOW(>=2s): Five real Inbox cards supply the answer drafts that fill the store.
test("a draft the tab cannot keep [sr-shell-drafts-not-kept]", async ({ page }) => {
  await draftStates(page);
});

test("the first key of a shortcut chord [sr-shell-chord]", async ({ page }) => {
  await chordState(page);
});

test("a page on a retired build [sr-shell-update]", async ({ page }) => {
  await updateState(page);
});

// SLOW(>=2s): The signed-in Shell loads, then the issue route requests its lazy module.
test("a route that cannot render [sr-shell-render-error]", async ({ page }) => {
  const issue = await seedIssue();
  await renderErrorState(page, issue.key);
});

// SLOW(>=2s): Replays the Shell states, including sign-in retries, five draft cards, and rotation.
test("Shell runtime DOM sweep", async ({ page }) => {
  const doc = readFileSync(new URL("../docs/accessibility.md", import.meta.url), "utf8");
  const known = new Set(Array.from(doc.matchAll(/^- \[(sr-shell-[\w-]+)\]/gm), ([, id]) => id));
  expect(known.size, "documented Shell live regions").toBeGreaterThan(0);

  const inspect: Inspect = async (state, ids, includeRoute = false) => {
    const regions = await page
      .locator('#root :is([role="status"], [role="alert"], [aria-live], output)')
      .evaluateAll(
        (elements, includeRoute) =>
          elements
            // Routed page content is not Shell. On a render error it is replaced by the boundary.
            .filter((element) => includeRoute || element.closest("#main-content") === null)
            .map((element) => ({ id: element.getAttribute("data-sr"), tag: element.tagName })),
        includeRoute
      );
    expect(
      regions.map(({ id }) => id),
      state
    ).toEqual(expect.arrayContaining(ids));
    expect(
      regions.filter(({ id }) => id === null || !known.has(id)),
      `${state}: live regions missing a documented Shell id`
    ).toEqual([]);
  };

  await connectionStates(page, inspect);
  await signOutStates(page, inspect);
  const key = await draftStates(page, inspect);
  await chordState(page, inspect);
  await renderErrorState(page, key, inspect);
  await updateState(page, inspect);
});
