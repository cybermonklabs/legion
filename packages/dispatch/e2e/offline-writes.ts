import { expect, type Locator, type Page } from "@playwright/test";

import { REQUEST_DEADLINE_MS } from "../web/src/api/client";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { runPast } from "./page-clock";

/**
 * What the rows of a write that lands while the browser is offline share: the page's network,
 * taken away and given back (`pageNetwork`); the two ways such a write is routed, the network
 * going as the write is sent (`landOffline`) or once Dispatch has answered it
 * (`offlineBeforeAnswer`); when an edit's save lands, and the wait for its answer
 * (`SAVE_LANDS_AFTER_MS`, `landSave`); and the press of Retry, still offline, in the line that
 * says why the read the landing started has not settled (`retryOffline`).
 */

/** The page's network, taken away and given back. While it is away every opening of the live
 *  socket is refused, as a real outage refuses it: Playwright's WebKit keeps a WebSocket's
 *  handshake on the network through `setOffline`, so without the refusal the page's next opening,
 *  which the backoff makes within the first attempt's spread, succeeds there while the page is
 *  offline and the shell's connection pill leaves. Routed before the page loads, so every opening
 *  goes through it. */
export async function pageNetwork(
  page: Page
): Promise<{ offline: () => Promise<void>; online: () => Promise<void> }> {
  let away = false;
  await page.routeWebSocket(/\/ws\/live$/u, async (route) => {
    if (away) {
      await route.close({ code: 1006, reason: "the network is down" });
      return;
    }
    route.connectToServer();
  });
  return {
    offline: async () => {
      away = true;
      await page.context().setOffline(true);
    },
    online: async () => {
      away = false;
      await page.context().setOffline(false);
    },
  };
}

/** A write `landOffline` or `offlineBeforeAnswer` routes: `land` lets Dispatch's answer reach the
 *  page, and `sent` counts the writes the page made. */
export interface OfflineWrite {
  readonly land: () => void;
  readonly sent: () => number;
}

/** Routes this page's `method` of `url` so that it reaches Dispatch and lands while the browser is
 *  offline: the network goes as the write is sent, before Dispatch takes it, and the answer waits
 *  for `land`, so the write is out until the row lets it land and the read its answer starts is
 *  one the browser cannot send. The live socket goes with the network, as an outage takes it: the
 *  page lets its socket go as the browser goes offline, and each opening while it is offline is
 *  refused (`pageNetwork`). Else the write's own event would read again before its answer. Routed
 *  before the page loads. `online` gives the network back. */
export async function landOffline(
  page: Page,
  url: string,
  method: string
): Promise<OfflineWrite & { readonly online: () => Promise<void> }> {
  const network = await pageNetwork(page);
  const landed = Promise.withResolvers<void>();
  let sent = 0;
  await page.route(url, async (route) => {
    if (route.request().method() !== method) return route.fallback();
    sent += 1;
    await network.offline();
    await page.waitForFunction(() => !navigator.onLine);
    const response = await route.fetch();
    await landed.promise;
    await route.fulfill({ response });
  });
  return { land: landed.resolve, online: network.online, sent: () => sent };
}

/** Routes this page's `method` of `url` so that it reaches Dispatch and lands, with the browser
 *  offline before the page has its answer: the read the answer starts is one the browser cannot
 *  send. The answer waits for `land`, so the write is out until the row lets it land; a row that
 *  lets it through as soon as it comes calls `land` before the press. The row gives the network
 *  back itself (`setOffline(false)`). */
export async function offlineBeforeAnswer(
  page: Page,
  url: string,
  method: string
): Promise<OfflineWrite> {
  const context = page.context();
  const landed = Promise.withResolvers<void>();
  let sent = 0;
  await page.route(url, async (route) => {
    if (route.request().method() !== method) return route.fallback();
    sent += 1;
    const response = await route.fetch();
    await context.setOffline(true);
    await page.waitForFunction(() => !navigator.onLine);
    await landed.promise;
    await route.fulfill({ response });
  });
  return { land: landed.resolve, sent: () => sent };
}

/** How long after the press of Save its answer reaches the page in a row of an edit's save
 *  (`landSave`): within one attempt's silence (`KEYED_SEND_ATTEMPT_MS`, 15 s), so the save is
 *  still the one attempt, and far enough from the press that the send's deadline
 *  (`SEND_DEADLINE_MS`, counted from the press) passes well before the read bound
 *  (`REQUEST_DEADLINE_MS`, counted from the landing). */
export const SAVE_LANDS_AFTER_MS = 10_000;

/** Runs the page's clock `SAVE_LANDS_AFTER_MS` on from the press of Save, then lets `save`, the
 *  `PATCH` of comment `id` that `landOffline` routes, land, and waits for its answer, a success,
 *  to reach the page. */
export async function landSave(page: Page, save: OfflineWrite, id: string): Promise<void> {
  await page.clock.fastForward(SAVE_LANDS_AFTER_MS);
  const saved = page.waitForResponse(
    (response) =>
      response.request().method() === "PATCH" && response.url().endsWith(`/api/v1/comments/${id}`)
  );
  save.land();
  expect((await saved).ok()).toBe(true);
}

/** How a line that says why a read has not settled holds its Retry while the read that Retry
 *  makes again is out, which names where the line says why: `aria-disabled` in the shared
 *  `QueryError`, which says it in a `p`; `aria-busy` in Details' `DetailsErrorLine`, which says it
 *  in its alert and names Retry in the page's words (`CONTROL_LABELS.retry`). */
export type RetryHeld = "aria-busy" | "aria-disabled";

/** Reads `line`, the line that says why the read after a write has not settled, as `reason` with
 *  its Retry pressable, then presses Retry with the browser still offline: the line stays, its
 *  Retry held as `held` says and keeping the focus, while the read it makes again is out, and the
 *  next jump past the read bound (`REQUEST_DEADLINE_MS`) lets Retry go again, the line saying
 *  `reason` still. */
export async function retryOffline(
  page: Page,
  line: Locator,
  reason: string,
  held: RetryHeld
): Promise<void> {
  const busy = held === "aria-busy";
  const words = busy ? line.getByRole("alert") : line.locator("p");
  const retry = line.getByRole("button", {
    exact: true,
    name: busy ? CONTROL_LABELS.retry : "Retry",
  });
  await expect(words).toHaveText(reason);
  await expect(retry).not.toHaveAttribute(held);
  await retry.click();
  await expect(retry).toHaveAttribute(held, "true");
  await expect(retry).toBeFocused();
  await expect(words).toHaveText(reason);
  await runPast(page, REQUEST_DEADLINE_MS);
  await expect(
    retry,
    `Retry is still ${busy ? "busy" : "held"} past the read bound`
  ).not.toHaveAttribute(held);
  await expect(words).toHaveText(reason);
}
