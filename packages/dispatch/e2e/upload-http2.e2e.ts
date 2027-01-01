/** @stack real an upload over a slow HTTP/2 connection, against the server's own answers */
import { baseUrl, createIssue, createProject } from "./api";
import { type Http2Line, openHttp2Line } from "./http2-line";
import { pendingWrites, recordUploadAttempts, type UploadAttempt } from "./keyed-writes";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const KIB = 1024;

test.skip(({ browserName }) => browserName !== "chromium", "the rule follows Chromium's progress");
test.skip(!baseUrl.startsWith("http://127.0.0.1:"), "the line needs a loopback Dispatch server");

async function onHttp2Line(
  browser: Parameters<typeof asUser>[0],
  check: (at: {
    readonly attempts: () => Promise<UploadAttempt[]>;
    readonly line: Http2Line;
    readonly page: Page;
    readonly upload: (name: string, bytes: number, kibPerSecond: number) => Promise<void>;
  }) => Promise<void>
): Promise<void> {
  await createProject({ key: "HL", name: "HTTP/2 line" });
  const issue = await createIssue({ project: "HL", title: "An upload over HTTP/2" });
  const line = await openHttp2Line();
  try {
    const alice = await asUser(browser, "alice", { baseURL: line.origin, ignoreHTTPSErrors: true });
    try {
      const page = await alice.newPage();
      const attempts = await recordUploadAttempts(page, `/api/v1/issues/${issue.key}/artifacts`);
      await page.goto(`/issues/${issue.key}`);
      await page.getByRole("tab", { name: "Artifacts" }).click();
      const protocol = await page.evaluate(
        () =>
          (performance.getEntriesByType("navigation")[0] as PerformanceNavigationTiming)
            .nextHopProtocol
      );
      expect(protocol).toBe("h2");
      await check({
        attempts,
        line,
        page,
        upload: async (name, bytes, kibPerSecond) => {
          await page.getByLabel("Upload artifact").setInputFiles({
            buffer: Buffer.alloc(bytes, 7),
            mimeType: "application/octet-stream",
            name,
          });
          line.slowTo(kibPerSecond * KIB);
          await page.getByRole("button", { exact: true, name: "Upload" }).click();
        },
      });
    } finally {
      await alice.close();
    }
  } finally {
    await line.close();
  }
}

// SLOW(>=2s): The last 1 MiB must really be on its way for longer than the 15 s a silent try has.
test("a file whose last part takes longer than 15 s over HTTP/2 lands in one attempt", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await onHttp2Line(browser, async ({ attempts, page, upload }) => {
    const pressed = performance.now();
    await upload("slow-http2.bin", 2 * 1024 * KIB, 56);
    await expect
      .poll(async () => (await attempts())[0]?.ended, { timeout: 50_000 })
      .toEqual(expect.any(String));
    const tookMs = performance.now() - pressed;
    console.log(`upload-http2 landed ms=${Math.round(tookMs)}`);

    expect(await attempts()).toEqual([{ ended: "load", key: expect.any(String), status: 201 }]);
    expect(tookMs, "the line was too fast to show the fault").toBeGreaterThan(34_000);
    await expect(page.getByTestId("artifact-slow-http2-bin")).toContainText("1 version");
  });
});

// SLOW(>=2s): The page must really wait for the last part before it says that the try has failed.
test("an upload cut off in its last part over HTTP/2 is given up after the stated wait, and the page says that it is still trying", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await onHttp2Line(browser, async ({ attempts, line, page, upload }) => {
    await upload("cut-http2.bin", 700 * KIB, 64);
    await expect.poll(() => line.waiting()).toBeGreaterThan(600 * KIB);
    line.cut();
    const cut = performance.now();
    await expect(pendingWrites(page)).toContainText("Uploading…");

    await expect
      .poll(async () => (await attempts())[0]?.ended, { timeout: 30_000 })
      .toBe("abort");
    const gaveUpMs = performance.now() - cut;
    await expect(pendingWrites(page)).toContainText("still trying", { timeout: 15_000 });
    console.log(
      `upload-http2 cut gaveUpMs=${Math.round(gaveUpMs)} saidMs=${Math.round(performance.now() - cut)}`
    );
    expect(gaveUpMs).toBeGreaterThan(20_000);
    expect(gaveUpMs).toBeLessThan(26_000);
  });
});
