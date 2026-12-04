// From the repo root, start the local stack:
//   GOMAXPROCS=2 GOFLAGS=-p=1 GOGC=40 GOMEMLIMIT=1300MiB NODE_OPTIONS=--max-old-space-size=1800 \
//     bash scripts/e2e/envoy-session-delivery.sh --serve
// Set SEND_ROW_ORIGIN to the printed Dispatch URL and SEND_ROW_OMP and SEND_ROW_CLAUDE to the
// printed Oh My Pi and Claude Code session IDs. Set PLAYWRIGHT_BROWSERS_PATH to $TMPDIR/ms-playwright.
// From packages/dispatch, install Chromium if needed: bunx playwright install --only-shell chromium
// Run this case alone: bunx playwright test e2e/acceptance/send-row.spec.ts --workers=1

import type { AgentConversationRead, AgentStreamFrame } from "@legion/contracts";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts/dispatch-api-constants";
import { expect, type Page, type Response, test } from "@playwright/test";

import { SEND_DEADLINE_MS } from "../../web/src/features/writes/keyed-write";
import { MESSAGE_REFUSED, refusePosts } from "../sends";

function input(name: string): string {
  const value = process.env[name];
  if (!value) throw new Error(`Set ${name} from envoy-session-delivery.sh --serve`);
  return value;
}

const origin = new URL(input("SEND_ROW_ORIGIN"));
if (origin.protocol !== "http:" || origin.hostname !== "127.0.0.1") {
  throw new Error("SEND_ROW_ORIGIN must name the loopback Dispatch stack");
}
const person = { "X-Dispatch-User": "live-delivery" };

test.use({ extraHTTPHeaders: person, viewport: { height: 950, width: 1280 } });

function isPostTo(response: Response, path: string): boolean {
  return new URL(response.url()).pathname === path && response.request().method() === "POST";
}

function isReadFrom(response: Response, path: string): boolean {
  return (
    new URL(response.url()).pathname === path &&
    response.request().method() === "GET" &&
    response.ok()
  );
}

function afterPaint(page: Page): Promise<void> {
  return page.evaluate(() => {
    const { promise, resolve } = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
    return promise;
  });
}

async function observeSend(page: Page, text: string) {
  return page.evaluateHandle((body) => {
    const viewport = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
    if (viewport === null) throw new Error("No conversation viewport");
    const rows = () => [...viewport.querySelectorAll<HTMLElement>("[data-message-id]")];
    const textElements = (root: Node): HTMLElement[] =>
      root instanceof HTMLElement
        ? [root, ...root.querySelectorAll<HTMLElement>("p")].filter(
            (node) => node.tagName === "P" && node.textContent === body
          )
        : [];
    const previous = new Set(rows());
    const added = new Set<HTMLElement>();
    const removed = new Set<HTMLElement>();
    let original:
      | {
          row: HTMLElement;
          paragraph: HTMLElement;
          text: Node;
          neighbors: ReadonlyMap<HTMLElement, boolean>;
          focus: Element | null;
        }
      | undefined;
    let originalTextRemoved = false;
    let movedOffEnd = false;
    const endMarker = document.createElement("span");
    endMarker.style.cssText = "display:block;width:1px;height:0";
    const rememberEnd = (entries: IntersectionObserverEntry[]) => {
      movedOffEnd ||= entries.some((entry) => !entry.isIntersecting);
    };
    let resolveFinalEnd: ((atEnd: boolean) => void) | undefined;
    const endObserver = new IntersectionObserver(
      (entries) => {
        rememberEnd(entries);
        const first = entries[0];
        if (first !== undefined && resolveFinalEnd !== undefined) {
          resolveFinalEnd(first.isIntersecting);
          resolveFinalEnd = undefined;
        }
      },
      { root: viewport, rootMargin: "0px 0px 2px" }
    );
    const remember = (records: MutationRecord[]) => {
      for (const record of records) {
        for (const node of record.addedNodes) {
          for (const text of textElements(node)) added.add(text);
        }
        for (const node of record.removedNodes) {
          for (const text of textElements(node)) removed.add(text);
          if (original !== undefined && node.contains(original.text)) originalTextRemoved = true;
        }
      }
    };
    const observer = new MutationObserver(remember);
    observer.observe(viewport, { childList: true, subtree: true });
    return {
      capture() {
        const visible = rows();
        const row = visible.find(
          (candidate) =>
            !previous.has(candidate) &&
            candidate.dataset.testid === "agent-send-held" &&
            textElements(candidate).length === 1
        );
        const paragraph = row === undefined ? undefined : textElements(row)[0];
        const text = paragraph?.firstChild;
        if (row === undefined || paragraph === undefined || text?.nodeType !== Node.TEXT_NODE) {
          throw new Error("Did not see this Send's pending row and text");
        }
        original = {
          row,
          paragraph,
          text,
          neighbors: new Map(
            visible
              .filter((candidate) => candidate !== row)
              .map((candidate) => [
                candidate,
                Boolean(candidate.compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING),
              ])
          ),
          focus: document.activeElement,
        };
        // Keep the transcript wrapper as the first child that ResizeObserver watches.
        viewport.append(endMarker);
        endObserver.observe(endMarker);
      },
      async check(shouldBeHeld: boolean, dispatchTurn?: string) {
        remember(observer.takeRecords());
        if (original === undefined) throw new Error("Capture the pending row before measuring it");
        const { row, paragraph, text, neighbors, focus } = original;
        const current = rows();
        const matches = current.filter(
          (candidate) => !previous.has(candidate) && textElements(candidate).length === 1
        );
        const survivors = new Set(current);
        const sample = {
          attached: row.isConnected,
          duplicateRows: matches.filter((candidate) => candidate !== row).length,
          focusUnchanged: focus === document.activeElement,
          stateUnchanged:
            row.dataset.testid === (shouldBeHeld ? "agent-send-held" : "agent-message-user") &&
            (dispatchTurn === undefined || row.dataset.dispatchTurn === dispatchTurn),
          originalText: textElements(row)[0] === paragraph && paragraph.firstChild === text,
          paints: [...added].filter((node) => {
            const owner = node.closest<HTMLElement>("[data-message-id]");
            return owner === null || !previous.has(owner);
          }).length,
          removed: originalTextRemoved || removed.has(paragraph),
          placeUnchanged: [...neighbors].every(
            ([candidate, wasBefore]) =>
              !survivors.has(candidate) ||
              Boolean(candidate.compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING) ===
                wasBefore
          ),
        };
        // Force a fresh rendered sample in the second frame, after ResizeObserver has run.
        const { promise, resolve } = Promise.withResolvers<boolean>();
        requestAnimationFrame(() => {
          requestAnimationFrame(() => {
            rememberEnd(endObserver.takeRecords());
            resolveFinalEnd = resolve;
            endObserver.unobserve(endMarker);
            endObserver.observe(endMarker);
          });
        });
        const atEnd = await promise;
        return { ...sample, stillFollowing: atEnd && !movedOffEnd };
      },
      stop() {
        observer.disconnect();
        endObserver.disconnect();
        endMarker.remove();
      },
    };
  }, text);
}

async function press(page: Page, body: string) {
  const composer = page.getByTestId("agent-composer").locator("textarea");
  await composer.fill(body);
  // A new assistant row can briefly open a gap while the pending row is being captured.
  // Check the reader's starting position before the press instead.
  const viewport = page.getByTestId("agent-thread");
  await expect
    .poll(() => viewport.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop), {
      intervals: [16],
      message: "the reader starts at the live end before pressing Send",
      timeout: 500,
    })
    .toBeLessThanOrEqual(2);
  await page.getByRole("button", { exact: true, name: "Send" }).click();
}

const unchanged = {
  attached: true,
  duplicateRows: 0,
  focusUnchanged: true,
  stateUnchanged: true,
  originalText: true,
  paints: 1,
  removed: false,
  placeUnchanged: true,
  stillFollowing: true,
};

test("a live Send keeps its original row and text from the press to the stored message", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const suffix = crypto.randomUUID();
  // The host timestamps these turns. Move Date.now() ahead without replacing the browser's
  // animation frames or timers.
  await page.addInitScript(() => {
    const nativeNow = Date.now;
    Date.now = () => nativeNow() + 60 * 60_000;
  });
  const tagged = new Set<string>();
  page.on("websocket", (socket) => {
    if (new URL(socket.url()).pathname !== "/ws/live") return;
    socket.on("framereceived", ({ payload }) => {
      const frame = JSON.parse(String(payload)) as {
        type?: string;
        event?: string;
        data?: AgentStreamFrame;
      };
      if (frame.type !== "agent" || frame.event !== "frame" || frame.data?.kind !== "message")
        return;
      const id = frame.data.message.dispatchMessageId;
      if (id !== undefined) tagged.add(id);
    });
  });
  for (const [label, session] of [
    ["Oh My Pi", input("SEND_ROW_OMP")],
    ["Claude Code", input("SEND_ROW_CLAUDE")],
  ]) {
    const path = `/api/v1/agents/${encodeURIComponent(session)}/messages`;
    const history = page.waitForResponse((response) => isReadFrom(response, path), {
      timeout: 30_000,
    });
    await page.goto(new URL(`/agents/${encodeURIComponent(session)}/live`, origin).href);
    const historyRows: AgentConversationRead[] = await (await history).json();
    const viewport = page.getByTestId("agent-thread");
    await expect(viewport).toBeVisible({ timeout: 30_000 });
    const lastRoot = historyRows.at(-1)?.message;
    if (lastRoot !== undefined) {
      await expect(viewport.locator(`[data-message-id="dispatch:${lastRoot.id}"]`)).toBeAttached();
    }
    await afterPaint(page);
    const held = page.getByTestId("agent-send-held");
    const stored = page.getByTestId("agent-message-user");
    for (let n = 0; n < 10; n++) {
      const { promise: released, resolve: release } = Promise.withResolvers<void>();
      const { promise: answering, resolve: answer } = Promise.withResolvers<void>();
      const { promise: postKey, resolve: identified } = Promise.withResolvers<string | null>();
      const matcher = `**${path}`;
      const body = `Reply only OK. Send row check ${n === 9 ? 8 : n}. ${suffix}`;
      await page.route(matcher, async (route) => {
        if (route.request().method() !== "POST") return route.fallback();
        identified(await route.request().headerValue(IDEMPOTENCY_KEY_HEADER));
        await released;
        if (n !== 1) return route.continue();
        const response = await route.fetch();
        await answering;
        return route.fulfill({ response });
      });
      const probe = await observeSend(page, body);
      try {
        const before = await stored.getByText(body, { exact: true }).count();
        await press(page, body);
        await expect(held.getByText(body, { exact: true })).toBeVisible();
        await probe.evaluate((watch) => watch.capture());
        const key = await postKey;
        expect(key, "the intercepted POST names this press").toBeTruthy();
        // Oh My Pi tags its normal Send; Claude Code need not tag its host-created turn.
        const checkTag = n === 0 && label === "Oh My Pi";
        const posted = checkTag
          ? page.waitForResponse(
              async (response) =>
                isPostTo(response, path) &&
                response.ok() &&
                (await response.request().headerValue(IDEMPOTENCY_KEY_HEADER)) === key
            )
          : undefined;
        // For the second Send, keep its POST answer on the wire until the page has drawn the
        // exact GET record under the pending row, even if the stack has an earlier equal body.
        const readBeforeAnswer =
          n === 1
            ? page.waitForResponse(async (response) => {
                if (!isReadFrom(response, path)) return false;
                const reads: AgentConversationRead[] = await response.json();
                return reads.some(({ message }) => message.send_request_key === key);
              })
            : undefined;
        release();
        if (readBeforeAnswer !== undefined) {
          const reads: AgentConversationRead[] = await (await readBeforeAnswer).json();
          const id = reads.find(({ message }) => message.send_request_key === key)?.message.id;
          if (id === undefined) throw new Error("The matched conversation read has no stored ID");
          await expect(held.filter({ hasText: body })).toHaveAttribute(
            "data-dispatch-turn",
            `dispatch:${id}`
          );
          answer();
        }
        await expect(stored.getByText(body, { exact: true })).toHaveCount(before + 1);
        await expect(held.getByText(body, { exact: true })).toHaveCount(0);
        expect(
          await probe.evaluate((watch) => watch.check(false)),
          `${label} Send ${n + 1}`
        ).toEqual(unchanged);
        if (posted !== undefined) {
          const { id } = (await (await posted).json()) as { id: string };
          await expect
            .poll(() => tagged.has(id), {
              message: `the live frame names ${id}`,
              timeout: SEND_DEADLINE_MS,
            })
            .toBe(true);
          // The socket event is network evidence. Give the page's message handler and
          // assistant-ui's later DOM commit a paint before inspecting the same nodes again.
          await afterPaint(page);
          expect(
            await probe.evaluate((watch) => watch.check(false)),
            `${label} tagged turn`
          ).toEqual(unchanged);
        }
      } finally {
        release();
        answer();
        await page.unroute(matcher);
        await probe.evaluate((watch) => watch.stop());
        await probe.dispose();
      }
    }
    console.log(`${label}: 10 stored Sends kept their original row and text`);
  }

  const session = input("SEND_ROW_CLAUDE");
  const path = `/api/v1/agents/${encodeURIComponent(session)}/messages`;
  const matcher = `**${path}`;
  const held = page.getByTestId("agent-send-held");
  const refusedText = `Refused Send row check. ${suffix}`;
  const refuse = await refusePosts(page, matcher, MESSAGE_REFUSED);
  const refused = await observeSend(page, refusedText);
  await press(page, refusedText);
  await expect(held.getByText(refusedText, { exact: true })).toBeVisible();
  await refused.evaluate((watch) => watch.capture());
  refuse();
  await expect(held.getByTestId("agent-send-error")).toHaveText(
    `Could not send: ${MESSAGE_REFUSED.error}`
  );
  await expect(held.getByRole("button", { name: "Retry" })).toBeVisible();
  await expect(held.getByRole("button", { name: "Discard" })).toBeVisible();
  expect(await refused.evaluate((watch) => watch.check(true))).toEqual(unchanged);
  await refused.evaluate((watch) => watch.stop());
  await refused.dispose();
  await held.getByRole("button", { name: "Discard" }).click();
  await expect(held).toHaveCount(0);
  await page.unroute(matcher);

  const retryText = `Reply only OK. Refused Send that I retry. ${suffix}`;
  const refuseRetry = await refusePosts(page, matcher, MESSAGE_REFUSED);
  const retried = await observeSend(page, retryText);
  try {
    await press(page, retryText);
    await expect(held.getByText(retryText, { exact: true })).toBeVisible();
    const composer = page.getByTestId("agent-composer").locator("textarea");
    await composer.focus();
    await retried.evaluate((watch) => watch.capture());
    const refusal = page.waitForResponse((response) => isPostTo(response, path));
    refuseRetry();
    const refusedPost = await refusal;
    expect(refusedPost.status()).toBe(MESSAGE_REFUSED.status);
    const refusedKey = await refusedPost.request().headerValue(IDEMPOTENCY_KEY_HEADER);
    expect(refusedKey, "the refused POST has an idempotency key").toBeTruthy();
    await expect(held.getByTestId("agent-send-error")).toHaveText(
      `Could not send: ${MESSAGE_REFUSED.error}`
    );
    const retry = held.getByRole("button", { name: "Retry" });
    await expect(retry).toBeVisible();
    expect(await retried.evaluate((watch) => watch.check(true))).toEqual(unchanged);
    await page.unroute(matcher);

    // Keep focus on the composer: a mouse click would focus Retry, which is about to disappear.
    await expect(composer).toBeFocused();
    const [posted] = await Promise.all([
      page.waitForResponse((response) => isPostTo(response, path)),
      retry.evaluate((button) => (button as HTMLButtonElement).click()),
    ]);
    expect(posted.ok(), "local Dispatch accepted the Retry").toBe(true);
    const retriedKey = await posted.request().headerValue(IDEMPOTENCY_KEY_HEADER);
    expect(retriedKey, "the successful POST has an idempotency key").toBeTruthy();
    expect(retriedKey, "Retry uses a new key after an authoritative refusal").not.toBe(refusedKey);
    const { id } = (await posted.json()) as { id: string };
    expect(id, "the successful POST identifies the stored message").toBeTruthy();
    const turn = `dispatch:${id}`;
    const storedRetry = page
      .getByTestId("agent-message-user")
      .and(page.locator(`[data-dispatch-turn="${turn}"]`));
    await expect(storedRetry.getByText(retryText, { exact: true })).toBeVisible();
    expect(
      await retried.evaluate((watch, dispatchTurn) => watch.check(false, dispatchTurn), turn),
      "the original row shows the message stored by the Retry"
    ).toEqual(unchanged);
  } finally {
    refuseRetry();
    await retried.evaluate((watch) => watch.stop());
    await retried.dispose();
  }
  console.log("One refused Send kept its original row and text through Retry and storage");

  const failedText = `Failed transport Send row check. ${suffix}`;
  await page.route(matcher, (route) =>
    route.request().method() === "POST" ? route.abort("failed") : route.fallback()
  );
  const failed = await observeSend(page, failedText);
  await press(page, failedText);
  await expect(held.getByText(failedText, { exact: true })).toBeVisible();
  await failed.evaluate((watch) => watch.capture());
  await expect(held.getByRole("status")).toContainText("Still sending", {
    timeout: SEND_DEADLINE_MS + 1_000,
  });
  expect(await failed.evaluate((watch) => watch.check(true))).toEqual(unchanged);
  await failed.evaluate((watch) => watch.stop());
  await failed.dispose();
  await held.getByRole("button", { name: "Stop trying" }).click();
  await expect(held.getByRole("button", { name: "Retry" })).toBeVisible();
  await expect(held.getByRole("button", { name: "Discard" })).toBeVisible();
  console.log("One refused and one failed transport Send kept their row and controls");
});
