/** @stack real the server serves the same-origin SVG document without application timers or reads
 *  that could hold the admission lock.
 *  Every lock is native and shares the two pages' real browser storage partition. */
import { dashboardOrigin } from "./api";
import { admissionClaims, admissionLock, holdAdmission } from "./background-read-fixture";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const marker = "#dispatch-admission-probe-";

function observer(page: Page) {
  const workers = page.workers().filter((worker) => worker.url().includes(marker));
  expect(workers, "one identifiable native observer per document").toHaveLength(1);
  expect(workers[0].url(), "the observer loads from a Blob URL").toMatch(/^blob:/);
  return workers[0];
}

/** Playwright serializes this function into the page and into its worker, so it reads only its
 *  argument and the native lock state of the realm it runs in. */
async function namedLocks(name: string) {
  const state = await navigator.locks.query();
  const named = (items: readonly LockInfo[] = []) =>
    items
      .filter((lock) => lock.name === name)
      .map(({ name, mode, clientId }) => ({ name, mode, clientId }))
      .sort((a, b) => (a.clientId ?? "").localeCompare(b.clientId ?? ""));
  return { held: named(state.held), pending: named(state.pending) };
}

async function compare(page: Page, stage: string, held: number, pending: number): Promise<void> {
  const fromPage = await page.evaluate(namedLocks, admissionLock);
  expect(fromPage.held, `${stage}: page held`).toHaveLength(held);
  expect(fromPage.pending, `${stage}: page queued`).toHaveLength(pending);
  const fromWorker = await observer(page).evaluate(namedLocks, admissionLock);
  expect(fromWorker, `${stage}: native worker and page see identical clients and queue`).toEqual(
    fromPage
  );
  expect(await admissionClaims(page), `${stage}: fixture counts held plus queued`).toBe(
    held + pending
  );
}

test("the admission observer reads the held and queued claims of its browser context, and ends with its document", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const first = await context.newPage();
    const second = await context.newPage();
    for (const page of [first, second]) {
      const response = await page.goto("/favicon.svg");
      expect(response?.status(), "the actual server's document, not a routed/mock response").toBe(
        200
      );
      expect(
        await page.evaluate(() => ({
          origin: location.origin,
          secure: isSecureContext,
          contentType: document.contentType,
        })),
        "the server's SVG document is same-origin and secure"
      ).toEqual({ origin: dashboardOrigin, secure: true, contentType: "image/svg+xml" });
      expect(await admissionClaims(page), "the fresh document has no admission claims").toBe(0);
      expect(
        await observer(page).evaluate(() => ({
          origin: location.origin,
          secure: isSecureContext,
          name: self.name,
          document: typeof document,
        })),
        "the named worker is same-origin, secure and has no document"
      ).toEqual({
        origin: dashboardOrigin,
        secure: true,
        name: "dispatch-admission-probe",
        document: "undefined",
      });
    }
    expect(first.context(), "the second claimant shares the BrowserContext/storage partition").toBe(
      second.context()
    );
    await compare(first, "zero", 0, 0);
    const releaseFirst = await holdAdmission(first);
    await compare(first, "held-page-claim", 1, 0);
    await compare(second, "held-visible-from-second-page", 1, 0);
    await second.evaluate((name) => {
      const acquired = Promise.withResolvers<void>();
      const release = Promise.withResolvers<void>();
      const request = navigator.locks.request(name, async () => {
        acquired.resolve();
        await release.promise;
      });
      Reflect.set(window, "nativeParityClaim", {
        acquired: acquired.promise,
        release: release.resolve,
        request,
      });
    }, admissionLock);
    // Wait only for the native queue to register, using the suite's existing expect timeout.
    await expect
      .poll(async () => (await first.evaluate(namedLocks, admissionLock)).pending.length)
      .toBe(1);
    await compare(first, "held-and-queued", 1, 1);
    await compare(second, "queue-visible-from-second-page", 1, 1);
    const retained = observer(first);
    expect(
      await Promise.all([admissionClaims(first), admissionClaims(first)]),
      "concurrent samples reusing the existing observer both count the held and queued claims"
    ).toEqual([2, 2]);
    expect(observer(first), "repeated/concurrent samples reuse the same worker").toBe(retained);
    await releaseFirst();
    await second.evaluate(async () => {
      await Reflect.get(window, "nativeParityClaim").acquired;
    });
    await compare(first, "queued-page-now-held", 1, 0);
    await second.evaluate(async () => {
      const claim = Reflect.get(window, "nativeParityClaim");
      claim.release();
      await claim.request;
      Reflect.deleteProperty(window, "nativeParityClaim");
    });
    await compare(first, "released-zero", 0, 0);
    await compare(second, "released-zero-second-page", 0, 0);

    await Promise.all([
      retained.waitForEvent("close"),
      first.evaluate(() => Reflect.get(window, "dispatchAdmissionProbe").dispose()),
    ]);
    await expect(
      retained.evaluate(() => 1),
      "the explicitly disposed worker cannot evaluate"
    ).rejects.toThrow();
    expect(await admissionClaims(first), "a replacement observer reads zero claims").toBe(0);
    const replacement = observer(first);
    expect(replacement, "explicit disposal requires a new worker").not.toBe(retained);

    // A same-document URL change keeps one observer rather than leaking or recreating one.
    await first.evaluate(() => history.replaceState(null, "", "#same-document"));
    expect(await admissionClaims(first), "a same-document URL change leaves zero claims").toBe(0);
    expect(observer(first), "a same-document URL change reuses the worker").toBe(replacement);

    await Promise.all([replacement.waitForEvent("close"), first.reload()]);
    // Every worker the cold pair creates emits this native event before its setup can settle,
    // so a duplicate counts here even when it is disposed before the pair ends.
    const created: string[] = [];
    first.on("worker", (worker) => created.push(worker.url()));
    await expect(
      replacement.evaluate(() => 1),
      "reload ends the old document's worker"
    ).rejects.toThrow();
    const coldSamples =
      "concurrent first samples of a new document read zero claims through one observer";
    await expect(
      Promise.all([admissionClaims(first), admissionClaims(first)]),
      coldSamples
    ).resolves.toEqual([0, 0]);
    expect(
      created.filter((url) => url.includes(marker)),
      coldSamples
    ).toHaveLength(1);
    const afterNavigation = observer(first);
    expect(afterNavigation, "reload requires a new worker").not.toBe(replacement);
    expect(afterNavigation.url(), "each new worker has a unique URL").not.toBe(replacement.url());
    await compare(first, "navigation-zero", 0, 0);

    await Promise.all([afterNavigation.waitForEvent("close"), first.close()]);
    await expect(
      afterNavigation.evaluate(() => 1),
      "page close ends its worker"
    ).rejects.toThrow();
    await expect(admissionClaims(first), "the fixture rejects a closed page").rejects.toThrow();
    await compare(second, "remaining-page-zero", 0, 0);
    const secondWorker = observer(second);
    await Promise.all([secondWorker.waitForEvent("close"), context.close()]);
    await expect(
      secondWorker.evaluate(() => 1),
      "context close ends its worker"
    ).rejects.toThrow();
  } finally {
    await context.close();
  }
});
