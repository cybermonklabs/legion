/** @stack real a page from before the size refusal sends an oversized edit to the current server once, keeps the refused edit and shows the refusal warning it has */
import { baseUrl, getArtifactText } from "./api";
import { measureBrowserLoad } from "./browser-consumption";
import { lastSocket } from "./document-checks";
import { carriesClocks } from "./document-frames";
import {
  expectRefusedOnce,
  openSizeDocument,
  PASTE,
  pasteText,
  seedSizeDocument,
  settledSizeSocket,
} from "./edit-size";
import {
  apiPinCookie,
  binaryB,
  pagePinCookie,
  processPinCookie,
  webDistOf,
} from "./harness-processes";
import { pendingEditRows } from "./kept-edits";
import { expect, test } from "./test";
import { distCommit, readDist } from "./two-builds-pair";
import { asUser } from "./users";

// SLOW(>=2s): the historical web app recovers from the real server's refusal and spends a reconnect window.
test("edit size: a page from before the size refusal warns once and never resends its oversized paste", async ({
  browser,
}, info) => {
  expect(binaryB, "both servers must run the current executable").toBeUndefined();
  const previous = webDistOf("b");
  const expected = process.env.DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE;
  expect(expected, "the comparison declares EARLIER_PAGE_COMMIT").toMatch(/^[a-f0-9]{40}$/u);
  expect(distCommit(previous), "the page is the pinned earlier release").toBe(expected);
  expect(previous).not.toBe(webDistOf("a"));
  const document = await seedSizeDocument("spec");
  const context = await asUser(browser, "alice");
  try {
    await context.addCookies([
      { name: processPinCookie, url: baseUrl, value: "b" },
      { name: pagePinCookie, url: baseUrl, value: "b" },
      { name: apiPinCookie, url: baseUrl, value: "a" },
    ]);
    const page = await context.newPage();
    const transport = await measureBrowserLoad(
      page,
      {
        apiProcess: "a",
        assetProcess: "b",
        dist: readDist(previous),
        origin: baseUrl,
        pageProcess: "b",
        runtimeRum: true,
        side: "earlier-page size refusal",
      },
      info,
      () => openSizeDocument(page, document)
    );
    const before = transport.clientFrames().at(-1)?.index ?? -1;
    await pasteText(page, PASTE);
    await expectRefusedOnce(transport, "DOC_UPDATE_REFUSED");
    const warning = page.getByRole("status", {
      name: /^(connected|offline|Connecting to the document…).*Your last edit was not saved/u,
    });
    await expect(warning).toContainText("Your last edit was not saved");
    await expect(warning).toBeInViewport({ ratio: 1 });
    const pasteFrames = transport
      .clientFrames()
      .filter(
        (frame) =>
          frame.index > before &&
          frame.sync === "update" &&
          Buffer.from(frame.update ?? []).includes(PASTE)
      );
    expect(pasteFrames.length, "the paste reached the real document transport").toBeGreaterThan(0);
    const ranges = pasteFrames.flatMap((frame) => frame.clocks);
    await settledSizeSocket(page, transport, document.id, 0);
    await page.clock.fastForward(30_000);
    const beforeReconnect = lastSocket(transport);
    await transport.sever();
    await settledSizeSocket(page, transport, document.id, beforeReconnect);
    await expect(warning).toBeVisible();
    expect(transport.closes().filter((close) => close.code === 4413)).toHaveLength(1);
    expect(
      transport
        .clientFrames()
        .filter((frame) => frame.socket > 0 && ranges.some((range) => carriesClocks(frame, range))),
      "no later socket resends the refused paste"
    ).toEqual([]);
    expect((await getArtifactText(document.id)).markdown).toBe(document.stored);
    expect(
      (await pendingEditRows(page, document.id)).some((row) => row.parked === true),
      "the historical page retains the refused edit"
    ).toBe(true);
    await info.attach("earlier-page size refusal", {
      body: JSON.stringify({
        closes: transport.closes(),
        expected,
        previous,
        warning: await warning.textContent(),
      }),
      contentType: "application/json",
    });
  } finally {
    await context.close();
  }
});
