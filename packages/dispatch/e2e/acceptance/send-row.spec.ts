import { expect, type Page, test } from "@playwright/test";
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
          predecessor: Element | null;
          focus: Element | null;
          bottomGap: number;
          scrollTop: number;
        }
      | undefined;
    const bottomGap = () => viewport.scrollHeight - viewport.clientHeight - viewport.scrollTop;
    const remember = (records: MutationRecord[]) => {
      for (const record of records) {
        for (const node of record.addedNodes) {
          for (const text of textElements(node)) added.add(text);
        }
        for (const node of record.removedNodes) {
          for (const text of textElements(node)) removed.add(text);
        }
      }
    };
    const observer = new MutationObserver(remember);
    observer.observe(viewport, { childList: true, subtree: true });
    return {
      capture() {
        const row = rows().find(
          (candidate) =>
            !previous.has(candidate) &&
            candidate.dataset.testid === "agent-send-held" &&
            textElements(candidate).length === 1
        );
        const paragraph = row === undefined ? undefined : textElements(row)[0];
        if (row === undefined || paragraph === undefined) {
          throw new Error("Did not see this Send's pending row and text");
        }
        original = {
          row,
          paragraph,
          predecessor: row.previousElementSibling,
          focus: document.activeElement,
          bottomGap: bottomGap(),
          scrollTop: viewport.scrollTop,
        };
      },
      finish(shouldBeHeld: boolean) {
        remember(observer.takeRecords());
        observer.disconnect();
        if (original === undefined) throw new Error("Capture the pending row before measuring it");
        const { row, paragraph, predecessor, focus, scrollTop } = original;
        const matches = rows().filter(
          (candidate) => !previous.has(candidate) && textElements(candidate).length === 1
        );
        return {
          attached: row.isConnected,
          duplicateRows: matches.filter((candidate) => candidate !== row).length,
          focusUnchanged: focus === document.activeElement,
          stateUnchanged: (row.dataset.testid === "agent-send-held") === shouldBeHeld,
          originalText: textElements(row)[0] === paragraph,
          paints: [...added].filter((node) => {
            const owner = node.closest<HTMLElement>("[data-message-id]");
            return owner === null || !previous.has(owner);
          }).length,
          removed: removed.has(paragraph),
          placeUnchanged:
            predecessor === null ||
            Boolean(predecessor.compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING),
          stillFollowing:
            original.bottomGap <= 2
              ? bottomGap() <= 2
              : Math.abs(viewport.scrollTop - scrollTop) <= 2,
        };
      },
    };
  }, text);
}

async function press(page: Page, body: string) {
  const composer = page.getByTestId("agent-composer").locator("textarea");
  await composer.fill(body);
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
  for (const [label, session] of [
    ["Oh My Pi", input("SEND_ROW_OMP")],
    ["Claude Code", input("SEND_ROW_CLAUDE")],
  ]) {
    const path = `/api/v1/agents/${encodeURIComponent(session)}/messages`;
    await page.goto(new URL(`/agents/${encodeURIComponent(session)}/live`, origin).href);
    await expect(page.getByTestId("agent-thread")).toBeVisible({ timeout: 30_000 });
    const held = page.getByTestId("agent-send-held");
    const stored = page.getByTestId("agent-message-user");
    for (let n = 0; n < 10; n++) {
      const { promise: released, resolve: release } = Promise.withResolvers<void>();
      const { promise: answering, resolve: answer } = Promise.withResolvers<void>();
      const matcher = `**${path}`;
      const body = `Reply only OK. Send row check ${n === 9 ? 8 : n}.`;
      await page.route(matcher, async (route) => {
        if (route.request().method() !== "POST") return route.fallback();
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
        // On the second Send, the browser reads the stored message before it sees the POST answer.
        const readBeforeAnswer =
          n === 1
            ? page.waitForResponse(async (response) => {
                if (
                  new URL(response.url()).pathname !== path ||
                  response.request().method() !== "GET" ||
                  !response.ok()
                )
                  return false;
                const reads: { message: { body: string } }[] = await response.json();
                return reads.some((read) => read.message.body === body);
              })
            : undefined;
        release();
        await readBeforeAnswer;
        answer();
        await expect(stored.getByText(body, { exact: true })).toHaveCount(before + 1);
        await expect(held.getByText(body, { exact: true })).toHaveCount(0);
        const observed = await probe.evaluate((watch) => watch.finish(false));
        expect(observed, `${label} Send ${n + 1}`).toEqual(unchanged);
      } finally {
        release();
        answer();
        await page.unroute(matcher);
        await probe.dispose();
      }
    }
    console.log(`${label}: 10 stored Sends kept their original row and text`);
  }

  const session = input("SEND_ROW_CLAUDE");
  const matcher = `**/api/v1/agents/${encodeURIComponent(session)}/messages`;
  const held = page.getByTestId("agent-send-held");
  const refusedText = "Refused Send row check.";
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
  expect(await refused.evaluate((watch) => watch.finish(true))).toEqual(unchanged);
  await refused.dispose();
  await held.getByRole("button", { name: "Discard" }).click();
  await expect(held).toHaveCount(0);
  await page.unroute(matcher);

  const failedText = "Failed transport Send row check.";
  await page.clock.install();
  await page.route(matcher, (route) =>
    route.request().method() === "POST" ? route.abort("failed") : route.fallback()
  );
  const failed = await observeSend(page, failedText);
  await press(page, failedText);
  await expect(held.getByText(failedText, { exact: true })).toBeVisible();
  await failed.evaluate((watch) => watch.capture());
  await page.clock.fastForward(31_000);
  await expect(held.getByRole("status")).toContainText("Still sending");
  expect(await failed.evaluate((watch) => watch.finish(true))).toEqual(unchanged);
  await failed.dispose();
  await held.getByRole("button", { name: "Stop trying" }).click();
  await expect(held.getByRole("button", { name: "Retry" })).toBeVisible();
  await expect(held.getByRole("button", { name: "Discard" })).toBeVisible();
  console.log("One refused and one failed transport Send kept their row and controls");
});
