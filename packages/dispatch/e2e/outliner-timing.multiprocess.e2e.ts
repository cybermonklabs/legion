/** @stack real: both frontend builds edit and observe a live document through one Dispatch server */
import { readFileSync } from "node:fs";
import { baseUrl, createIssue, createProject } from "./api";
import { documentEditor, documentTexts, openSpec, placeCaret } from "./editor";
import {
  apiPinCookie,
  type DispatchProcess,
  entryChunkOf,
  pagePinCookie,
  webDistOf,
} from "./harness-processes";
import {
  measureOutlineEnter,
  observeOutlinePaint,
  outlineTimingFixtures,
  setOutlineTimingViewport,
} from "./outline-timing";
import { expect, type Page, type TestInfo, test } from "./test";
import { asUser } from "./users";

const samplesPerBuild = 11;
const pairs = Array.from({ length: samplesPerBuild }, (_, index) =>
  index % 2 === 0 ? (["a", "b"] as const) : (["b", "a"] as const)
);
const maxAddedPeerMs = 20;
const maxLoad = 16;
const peerDelayMs = Number(process.env.OUTLINE_PEER_DELAY_MS ?? 0);

test.use({ screenshot: "off", trace: "off", video: "off" });

async function pinBuild(page: Page, build: DispatchProcess) {
  await page.context().addCookies([
    { name: pagePinCookie, url: baseUrl, value: build },
    { name: apiPinCookie, url: baseUrl, value: "a" },
  ]);
}

async function armPeerDelay(page: Page, artifactId: string) {
  let armed = false;
  await page.routeWebSocket(
    (url) => url.pathname === `/ws/doc/${encodeURIComponent(artifactId)}`,
    (socket) => {
      const server = socket.connectToServer();
      server.onMessage((message) => {
        if (armed) setTimeout(() => socket.send(message), peerDelayMs);
        else socket.send(message);
      });
    }
  );
  return () => {
    armed = true;
  };
}

function median(samples: number[]): number {
  return [...samples].sort((left, right) => left - right)[Math.floor(samples.length / 2)];
}

function compare(main: number[], outline: number[]) {
  const mainMedian = median(main);
  const outlineMedian = median(outline);
  let state = 0x3a2d4c7f;
  const estimates = Array.from({ length: 10_000 }, () => {
    const mainPairs: number[] = [];
    const outlinePairs: number[] = [];
    for (let draw = 0; draw < main.length; draw++) {
      state = (Math.imul(1_664_525, state) + 1_013_904_223) >>> 0;
      const index = Math.floor((state / 0x1_0000_0000) * main.length);
      mainPairs.push(main[index]);
      outlinePairs.push(outline[index]);
    }
    return median(outlinePairs) - median(mainPairs);
  }).sort((left, right) => left - right);
  const percentile = (fraction: number) => estimates[Math.ceil(fraction * estimates.length) - 1];
  return {
    mainMedian,
    outlineMedian,
    addedMs: outlineMedian - mainMedian,
    confidence95: [percentile(0.025), percentile(0.975)],
  };
}

function oneMinuteLoad() {
  const first = readFileSync("/proc/loadavg", "utf8").split(" ", 1)[0];
  const load = Number(first);
  if (!first || !Number.isFinite(load)) throw new Error(`Invalid one-minute load: ${first}`);
  return load;
}

async function startTiming(info: TestInfo) {
  const load = oneMinuteLoad();
  await info.attach("outline timing start load", { body: String(load), contentType: "text/plain" });
  test.skip(load > maxLoad, `UNKNOWN: one-minute load at start is ${load}, above ${maxLoad}`);
  return load;
}

async function reportTiming(
  info: TestInfo,
  name: string,
  start: number,
  comparison: ReturnType<typeof compare> & Record<string, unknown>
) {
  const end = oneMinuteLoad();
  await info.attach(name, {
    body: JSON.stringify({ ...comparison, load: { start, end } }),
    contentType: "application/json",
  });
  test.skip(end > maxLoad, `UNKNOWN: one-minute load at end is ${end}, above ${maxLoad}`);
}

for (const fixture of outlineTimingFixtures) {
  // SLOW(>=2s): Opens fresh documents in two readers and alternates samples from each build.
  test(`outline peer paint adds at most 20 ms in ${fixture.name}`, async ({
    page,
    browser,
  }, testInfo) => {
    test.setTimeout(360_000);
    const start = await startTiming(testInfo);
    expect(Number.isFinite(peerDelayMs) && peerDelayMs >= 0).toBe(true);
    const entries = { a: entryChunkOf(webDistOf("a")), b: entryChunkOf(webDistOf("b")) };
    expect(entries.a, "A serves S1 and B serves the main frontend").not.toBe(entries.b);
    await setOutlineTimingViewport(page);
    const { deviceScaleFactor, hasTouch, isMobile, userAgent } = testInfo.project.use;
    const bob = await asUser(browser, "bob", {
      deviceScaleFactor,
      hasTouch,
      isMobile,
      userAgent,
      viewport: page.viewportSize(),
    });
    try {
      const other = await bob.newPage();
      const readings: Record<DispatchProcess, { localMs: number; peerMs: number }[]> = {
        a: [],
        b: [],
      };
      await createProject({ key: "CORE", name: "Core" });
      for (const [index, builds] of pairs.entries()) {
        for (const build of builds) {
          const issue = await createIssue({
            force: true,
            project: "CORE",
            title: `Peer paint ${build} sample ${index + 1}`,
            spec: `${fixture.body}\n\nTyping perch\n`,
          });
          await Promise.all([pinBuild(page, build), pinBuild(other, build)]);
          const delay =
            build === "a" && peerDelayMs > 0
              ? await armPeerDelay(other, issue.primary_artifact_id)
              : undefined;
          await Promise.all([
            openSpec(page, issue.key, "Typing perch"),
            openSpec(other, issue.key, "Typing perch"),
          ]);
          for (const reader of [page, other]) {
            await expect(reader.locator(`script[src="${entries[build]}"]`)).toHaveCount(1);
            const editor = documentEditor(reader);
            await expect(editor.locator("[data-outline-row]")).toHaveCount(
              build === "a" ? fixture.rows : 0
            );
            if (fixture.rows === 2) await expect(editor.locator("tr")).toHaveCount(620);
            else await expect(editor.locator(":scope > p")).toHaveCount(fixture.rows);
          }
          const actor = documentEditor(page).locator(fixture.target).first();
          const peer = documentEditor(other).locator(fixture.target).first();
          await Promise.all([actor.scrollIntoViewIfNeeded(), peer.scrollIntoViewIfNeeded()]);
          await placeCaret(page, "after", fixture.text, actor);
          expect(await documentTexts(actor)).toEqual([fixture.text]);
          expect(await documentTexts(peer)).toEqual([fixture.text]);
          await expect(actor).toBeInViewport();
          await expect(peer).toBeInViewport();
          const text = `${fixture.text}x`;
          const [local, remote] = await Promise.all([
            observeOutlinePaint(actor, { input: "x", text }),
            observeOutlinePaint(peer, { text }),
          ]);
          delay?.();
          await page.keyboard.press("x");
          const [localPaint, peerPaint] = await Promise.all([
            local.evaluate(({ paint }) => paint),
            remote.evaluate(({ paint }) => paint),
          ]);
          await Promise.all([local.dispose(), remote.dispose()]);
          if (localPaint?.inputAt == null || !peerPaint) {
            throw new Error(
              `The matching edit did not paint in build ${build}, sample ${index + 1}`
            );
          }
          readings[build].push({
            localMs: localPaint.paintAt - localPaint.inputAt,
            peerMs: peerPaint.paintAt - localPaint.inputAt,
          });
          await expect.poll(() => documentTexts(peer)).toEqual([text]);
        }
      }
      const comparison = compare(
        readings.b.map(({ peerMs }) => peerMs),
        readings.a.map(({ peerMs }) => peerMs)
      );
      const report = { entries, pairs, readings, ...comparison };
      await reportTiming(testInfo, "outline peer paint comparison in milliseconds", start, report);
      for (const { localMs, peerMs } of [...readings.a, ...readings.b]) {
        expect(localMs, "typing browser key to paint (ms)").toBeGreaterThanOrEqual(0);
        expect(localMs, "typing browser key to paint (ms)").toBeLessThan(200);
        expect(peerMs, "second browser key to paint (ms)").toBeGreaterThanOrEqual(0);
      }
      expect(
        comparison.addedMs,
        `second browser median added latency (ms) ${JSON.stringify(report)}`
      ).toBeLessThanOrEqual(maxAddedPeerMs);
    } finally {
      await bob.close();
    }
  });
}

// SLOW(>=2s): Alternates freshly opened 4,392-block documents from each frontend.
test("outline Enter in 4,392 blocks meets the project timing limit", async ({ page }, testInfo) => {
  test.setTimeout(360_000);
  const start = await startTiming(testInfo);
  const fixture = outlineTimingFixtures[0];
  const native = testInfo.project.name === "webkit-iphone";
  const entries = { a: entryChunkOf(webDistOf("a")), b: entryChunkOf(webDistOf("b")) };
  expect(entries.a, "A serves S1 and B serves the main frontend").not.toBe(entries.b);
  await setOutlineTimingViewport(page);
  await createProject({ key: "CORE", name: "Core" });
  const readings: Record<DispatchProcess, number[]> = { a: [], b: [] };
  for (const [index, builds] of pairs.entries()) {
    for (const build of builds) {
      const issue = await createIssue({
        force: true,
        project: "CORE",
        title: `Enter paint ${build} sample ${index + 1}`,
        spec: `${fixture.body}\n\nTyping perch\n`,
      });
      await pinBuild(page, build);
      await openSpec(page, issue.key, "Typing perch");
      await expect(page.locator(`script[src="${entries[build]}"]`)).toHaveCount(1);
      const editor = documentEditor(page);
      const paragraphs = editor.locator(":scope > p");
      await expect(paragraphs).toHaveCount(fixture.rows);
      await expect(editor.locator("[data-outline-row]")).toHaveCount(
        build === "a" ? fixture.rows : 0
      );
      readings[build].push(
        await measureOutlineEnter(page, paragraphs.first(), fixture.splitText, {
          native,
          legacy: build === "b",
        })
      );
      await expect(paragraphs).toHaveCount(fixture.rows + 1);
    }
  }
  const comparison = compare(readings.b, readings.a);
  const report = { entries, pairs, readings, ...comparison };
  await reportTiming(testInfo, "outline Enter comparison in milliseconds", start, report);
  for (const ms of [...readings.a, ...readings.b]) {
    expect(ms, "Enter key-to-paint latency (ms)").toBeGreaterThanOrEqual(0);
    if (!native) expect(ms, "Enter key-to-paint latency (ms)").toBeLessThan(200);
  }
  if (native) {
    expect(
      comparison.addedMs,
      `Enter median added latency (ms) ${JSON.stringify(report)}`
    ).toBeLessThanOrEqual(20);
  }
});
