/** @stack real synthetic video, a generated test tone and undecodable media */
import { readFile, writeFile } from "node:fs/promises";

import { readFailed, unplayable } from "../web/src/features/artifacts/file-words";
import { baseUrl, createIssue, createProject, uploadIssueFile } from "./api";
import { filePage, uploadFixture } from "./file-kinds";
import { stackValue } from "./harness-ports";
import { databaseAddress } from "./pg-url";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, type Page, test } from "./test";
import { expectQueriesSettled, watchLoad } from "./traffic";
import { withAlice } from "./users";
import { testTone } from "./wav-fixture";

async function focusAfterStale(page: Page): Promise<void> {
  await page.evaluate(() => {
    const previous = Date.now.bind(Date);
    Date.now = () => previous() + 31_000;
    window.dispatchEvent(new Event("visibilitychange"));
  });
}

// SLOW(>=2s): plays identical synthetic bytes in a stock element and the uploaded file view.
test("the stock audio element and the uploaded file play the same waveform @firefox @webkit", async ({
  browser,
}) => {
  const tone = testTone(3);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Synthetic audio comparison" });
  const file = await uploadIssueFile(issue.key, {
    name: "comparison.wav",
    contentType: "audio/wav",
    bytes: new Uint8Array(tone),
  });
  await withAlice(browser, async (page) => {
    await page.setContent("<audio controls></audio>");
    const stock = page.locator("audio");
    await stock.evaluate(
      (element: HTMLAudioElement, bytes: number[]) => {
        element.src = URL.createObjectURL(new Blob([new Uint8Array(bytes)], { type: "audio/wav" }));
      },
      [...tone]
    );
    await expect
      .poll(() => stock.evaluate((element: HTMLAudioElement) => element.duration))
      .toBeCloseTo(3, 1);
    await stock.evaluate(async (element: HTMLAudioElement) => {
      element.muted = true;
      await element.play();
    });
    await expect
      .poll(() => stock.evaluate((element: HTMLAudioElement) => element.currentTime))
      .toBeGreaterThan(0.1);
    await stock.evaluate((element: HTMLAudioElement) => URL.revokeObjectURL(element.src));

    await page.goto(filePage(issue.key, file.artifact.slug));
    const viewed = page.getByRole("region", { name: "comparison.wav version 1" }).locator("audio");
    await expect(viewed).toHaveAttribute("data-file-view-drawn", "");
    await expect
      .poll(() => viewed.evaluate((element: HTMLAudioElement) => element.duration))
      .toBeCloseTo(3, 1);
    await viewed.evaluate(async (element: HTMLAudioElement) => {
      element.muted = true;
      await element.play();
    });
    await expect
      .poll(() => viewed.evaluate((element: HTMLAudioElement) => element.currentTime))
      .toBeGreaterThan(0.1);
  });
});

// SLOW(>=2s): waits for playback to advance.
test("a video can be sought and played @firefox", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Video file" });
  const file = await uploadFixture(issue.key, "clip.webm");
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, file.slug));
    const video = page.getByRole("region", { name: "clip.webm version 1" }).locator("video");
    await expect(video).toBeVisible();
    await expect(video).toHaveAttribute("controls", "");
    await expect(video).toHaveAttribute("data-file-view-drawn", "");
    expect(
      Math.abs((await video.evaluate((element: HTMLVideoElement) => element.duration)) - 1)
    ).toBeLessThanOrEqual(0.1);
    await video.evaluate(async (element: HTMLVideoElement) => {
      const seeked = new Promise<void>((resolve) =>
        element.addEventListener("seeked", () => resolve(), { once: true })
      );
      element.currentTime = 0.8;
      await seeked;
    });
    expect(await video.evaluate((element: HTMLVideoElement) => element.seeking)).toBe(false);
    expect(
      await video.evaluate((element: HTMLVideoElement) => element.currentTime)
    ).toBeGreaterThan(0.7);
    await video.evaluate(async (element: HTMLVideoElement) => {
      element.muted = true;
      await element.play();
    });
    await expect
      .poll(() => video.evaluate((element: HTMLVideoElement) => element.currentTime))
      .toBeGreaterThan(0.9);
  });
});

// SLOW(>=2s): writes the tone and waits for playback to advance.
test("a generated test tone can play @firefox @webkit", async ({ browser }, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Audio file" });
  const wav = testTone();
  const path = testInfo.outputPath("tone.wav");
  await writeFile(path, wav);
  const answer = await uploadIssueFile(issue.key, {
    bytes: new Uint8Array(await readFile(path)),
    contentType: "audio/wav",
    name: "tone.wav",
  });
  await withAlice(browser, async (page) => {
    const versionPath = `/api/v2/artifacts/${encodeURIComponent(answer.artifact.id)}/versions/1`;
    const versionRead = page.waitForResponse(
      (response) => new URL(response.url()).pathname === versionPath
    );
    await page.goto(filePage(issue.key, answer.artifact.slug));
    const served = await versionRead;
    expect(served.status()).toBe(200);
    expect((await served.body()).equals(wav)).toBe(true);
    const audio = page.getByRole("region", { name: "tone.wav version 1" }).locator("audio");
    await expect(audio).toBeVisible();
    await expect(audio).toHaveAttribute("controls", "");
    await expect(audio).toHaveAttribute("src", /^blob:/);
    await expect(audio).toHaveAttribute("data-file-view-drawn", "");
    expect(
      Math.abs((await audio.evaluate((element: HTMLAudioElement) => element.duration)) - 0.5)
    ).toBeLessThanOrEqual(0.1);
    await audio.evaluate(async (element: HTMLAudioElement) => {
      element.muted = true;
      await element.play();
    });
    await expect
      .poll(() => audio.evaluate((element: HTMLAudioElement) => element.currentTime))
      .toBeGreaterThan(0.1);
  });
});

// SLOW(>=2s): waits for the browser's decoder to reject the file.
test("undecodable media shows the error line @firefox @webkit", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Undecodable media" });
  const file = await uploadFixture(issue.key, "garbage.mp4");
  await withAlice(browser, async (page) => {
    await page.addInitScript(() => {
      const created: string[] = [];
      const revoked: string[] = [];
      Reflect.set(window, "invalidMediaUrls", created);
      Reflect.set(window, "invalidMediaRevoked", revoked);
      const create = URL.createObjectURL.bind(URL);
      const revoke = URL.revokeObjectURL.bind(URL);
      URL.createObjectURL = (value) => {
        const url = create(value);
        if (value instanceof Blob && value.type === "video/mp4") created.push(url);
        return url;
      };
      URL.revokeObjectURL = (url) => {
        revoked.push(url);
        revoke(url);
      };
      document.addEventListener(
        "error",
        (event) => {
          if (event.target instanceof HTMLMediaElement) {
            Reflect.set(window, "syntheticMediaError", event.target.error?.code ?? 0);
          }
        },
        true
      );
    });
    await page.goto(filePage(issue.key, file.slug));
    const view = page.getByRole("region", { name: "garbage.mp4 version 1" });
    await expect(view.getByText(unplayable, { exact: true })).toBeVisible();
    await expect
      .poll(() => page.evaluate(() => Reflect.get(window, "syntheticMediaError")))
      .toBeGreaterThan(0);
    await expect(view.locator("video")).toHaveCount(0);
    const created = await page.evaluate(() => Reflect.get(window, "invalidMediaUrls") as string[]);
    expect(created).toHaveLength(1);
    await expect
      .poll(() => page.evaluate(() => Reflect.get(window, "invalidMediaRevoked") as string[]))
      .toContain(created[0]);
  });
});

type FailedVideo = { readonly src: string; readonly type: string | undefined };

// SLOW(>=2s): waits for native decoder failures before and after the artifact's name changes.
test("renaming undecodable media retries the decoder for the new type", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Rename undecodable media" });
  const file = await uploadFixture(issue.key, "garbage.mp4");
  await withAlice(browser, async (page) => {
    await page.addInitScript(() => {
      const types = new Map<string, string>();
      const failures: FailedVideo[] = [];
      Reflect.set(window, "failedVideos", failures);
      const create = URL.createObjectURL.bind(URL);
      URL.createObjectURL = (object) => {
        const src = create(object);
        if (object instanceof Blob) types.set(src, object.type);
        return src;
      };
      document.addEventListener(
        "error",
        (event) => {
          const video = event.target;
          if (!(video instanceof HTMLVideoElement) || video.error === null) return;
          failures.push({ src: video.src, type: types.get(video.src) });
        },
        true
      );
    });
    await page.goto(filePage(issue.key, file.slug));
    const before = page.getByRole("region", { name: "garbage.mp4 version 1", exact: true });
    await expect(before.getByText(unplayable, { exact: true })).toBeVisible();
    const originalFailures = await page.evaluate(
      () => Reflect.get(window, "failedVideos") as FailedVideo[]
    );
    expect(originalFailures).toEqual([{ src: expect.stringMatching(/^blob:/), type: "video/mp4" }]);

    async function renameFileFixture(previous: string, name: string): Promise<void> {
      const renamed = await sql(
        `WITH renamed AS (
           UPDATE artifacts SET name = ${sqlLiteral(name)}
           WHERE id = ${sqlLiteral(file.id)} AND name = ${sqlLiteral(previous)}
           RETURNING name
         ) SELECT name FROM renamed`
      );
      expect(renamed, "the test artifact was renamed in the database").toBe(name);
      await focusAfterStale(page);
    }

    await renameFileFixture("garbage.mp4", "renamed.m4v");
    const sameType = page.getByRole("region", { name: "renamed.m4v version 1", exact: true });
    await expect(sameType.getByText(unplayable, { exact: true })).toBeVisible();
    expect(await page.evaluate(() => Reflect.get(window, "failedVideos"))).toEqual(
      originalFailures
    );

    await renameFileFixture("renamed.m4v", "garbage.webm");
    const renamed = page.getByRole("region", { name: "garbage.webm version 1", exact: true });
    await expect(renamed).toBeVisible();
    await expect(renamed.getByText(unplayable, { exact: true })).toBeVisible();
    const failures = await page.evaluate(
      () => Reflect.get(window, "failedVideos") as FailedVideo[]
    );
    expect(failures).toEqual([
      originalFailures[0],
      { src: expect.stringMatching(/^blob:/), type: "video/webm" },
    ]);
    expect(failures[1]?.src).not.toBe(failures[0]?.src);
    await expect(renamed.locator("video")).toHaveCount(0);
  });
});

// SLOW(>=2s): opens two versions and waits for the decoder.
test("switching media versions releases the previous object @firefox @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Media versions" });
  const wav = Buffer.alloc(8_044);
  wav.write("RIFF", 0);
  wav.writeUInt32LE(wav.length - 8, 4);
  wav.write("WAVEfmt ", 8);
  wav.writeUInt32LE(16, 16);
  wav.writeUInt16LE(1, 20);
  wav.writeUInt16LE(1, 22);
  wav.writeUInt32LE(8_000, 24);
  wav.writeUInt32LE(16_000, 28);
  wav.writeUInt16LE(2, 32);
  wav.writeUInt16LE(16, 34);
  wav.write("data", 36);
  wav.writeUInt32LE(8_000, 40);
  const first = await uploadIssueFile(issue.key, {
    name: "versions.wav",
    contentType: "audio/wav",
    bytes: new Uint8Array(wav),
  });
  const second = await uploadIssueFile(issue.key, {
    name: "versions.wav",
    contentType: "audio/wav",
    bytes: new TextEncoder().encode("not a wave file"),
  });
  expect(second.artifact.id).toBe(first.artifact.id);
  await withAlice(browser, async (page) => {
    await page.addInitScript(() => {
      const created: string[] = [];
      Reflect.set(window, "createdMediaUrls", created);
      const create = URL.createObjectURL.bind(URL);
      URL.createObjectURL = (blob) => {
        const url = create(blob);
        created.push(url);
        return url;
      };
      const revoked: string[] = [];
      Reflect.set(window, "revokedMediaUrls", revoked);
      const revoke = URL.revokeObjectURL.bind(URL);
      URL.revokeObjectURL = (url) => {
        revoked.push(url);
        revoke(url);
      };
    });
    await page.goto(filePage(issue.key, first.artifact.slug));
    const invalid = page.getByRole("region", { name: "versions.wav version 2" });
    await expect(invalid.getByText(unplayable, { exact: true })).toBeVisible();
    const created = await page.evaluate(() => Reflect.get(window, "createdMediaUrls") as string[]);
    expect(created).toHaveLength(1);
    await page.getByLabel("Version", { exact: true }).click();
    await page.getByRole("option", { name: /^Version 1(?: — |$)/ }).click();
    const audio = page.getByRole("region", { name: "versions.wav version 1" }).locator("audio");
    await expect(audio).toHaveAttribute("data-file-view-drawn", "");
    const firstUrl = await audio.getAttribute("src");
    expect(firstUrl).toMatch(/^blob:/);
    await page.getByLabel("Version", { exact: true }).click();
    await page.getByRole("option", { name: /^Version 2(?: — |$)/ }).click();
    await expect(invalid.getByText(unplayable, { exact: true })).toBeVisible();
    await expect
      .poll(() => page.evaluate(() => Reflect.get(window, "revokedMediaUrls") as string[]))
      .toContain(firstUrl);
    expect(created[0]).toMatch(/^blob:/);
  });
});

// SLOW(>=2s): plays a synthetic tone through repeated authenticated version rereads.
test("rereads that succeed or get no answer keep the same playing media @firefox @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Media reread" });
  const file = await uploadIssueFile(issue.key, {
    name: "long.wav",
    contentType: "audio/wav",
    bytes: new Uint8Array(testTone(60)),
  });
  await withAlice(browser, async (page) => {
    const path = `/api/v2/artifacts/${encodeURIComponent(file.artifact.id)}/versions/1`;
    let reads = 0;
    let answered = true;
    await page.route(`**${path}`, async (route) => {
      reads += 1;
      await (answered ? route.continue() : route.abort());
    });
    const traffic = await watchLoad(page);
    await page.goto(filePage(issue.key, file.artifact.slug));
    const audio = page.getByRole("region", { name: "long.wav version 1" }).locator("audio");
    await expect(audio).toHaveAttribute("data-file-view-drawn", "");
    await audio.evaluate(async (element: HTMLAudioElement) => {
      element.muted = true;
      element.currentTime = 0.5;
      await element.play();
      Reflect.set(window, "originalMediaElement", element);
    });
    const url = await audio.getAttribute("src");
    const currentTime = () => audio.evaluate((element: HTMLAudioElement) => element.currentTime);
    const expectSamePlayerPlaying = async (before: number) => {
      expect(
        await page.evaluate(
          () => document.querySelector("audio") === Reflect.get(window, "originalMediaElement")
        )
      ).toBe(true);
      expect(await audio.getAttribute("src")).toBe(url);
      await expect(audio).toHaveJSProperty("paused", false);
      await expect.poll(currentTime).toBeGreaterThan(before);
    };
    for (let attempt = 0; attempt < 2; attempt += 1) {
      const before = await currentTime();
      const refreshed = page.waitForResponse(
        (response) => new URL(response.url()).pathname === path && response.status() === 200
      );
      await focusAfterStale(page);
      await refreshed;
      await expectQueriesSettled(page, traffic, async () => {});
      expect(reads).toBeGreaterThanOrEqual(attempt + 2);
      await expectSamePlayerPlaying(before);
    }

    const old = page.getByText("Could not refresh this artifact. Showing what was last loaded.");
    const beforeLoss = await currentTime();
    answered = false;
    await focusAfterStale(page);
    await expect(old).toBeVisible();
    await expectSamePlayerPlaying(beforeLoss);

    const beforeRetry = await currentTime();
    answered = true;
    await page.getByRole("alert").filter({ has: old }).getByRole("button").click();
    await expect(old).toHaveCount(0);
    await expectSamePlayerPlaying(beforeRetry);
  });
});

// SLOW(>=2s): loads a synthetic file, refuses its reread and then allows recovery.
test("a refused reread stops and releases cached media @firefox @webkit", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Media access changes" });
  const file = await uploadIssueFile(issue.key, {
    name: "long.wav",
    contentType: "audio/wav",
    bytes: new Uint8Array(testTone(20)),
  });
  await withAlice(browser, async (page) => {
    const path = `/api/v2/artifacts/${encodeURIComponent(file.artifact.id)}/versions/1`;
    let refusalStatus: number | undefined;
    let reads = 0;
    await page.addInitScript(() => {
      const revoked: string[] = [];
      Reflect.set(window, "revokedMediaUrls", revoked);
      const premature: string[] = [];
      const reused: string[] = [];
      const metadata = new WeakSet<HTMLMediaElement>();
      const metadataUrls: string[] = [];
      Reflect.set(window, "prematureMediaReady", premature);
      Reflect.set(window, "reusedMediaUrls", reused);
      Reflect.set(window, "mediaMetadataUrls", metadataUrls);
      document.addEventListener(
        "loadedmetadata",
        (event) => {
          if (event.target instanceof HTMLMediaElement) {
            metadata.add(event.target);
            metadataUrls.push(event.target.src);
          }
        },
        true
      );
      const originalSetAttribute = Element.prototype.setAttribute;
      Element.prototype.setAttribute = function (name: string, value: string): void {
        if (this instanceof HTMLMediaElement) {
          if (name === "src" && revoked.includes(value)) reused.push(value);
          if (name === "data-file-view-drawn" && !metadata.has(this)) premature.push(this.src);
        }
        originalSetAttribute.call(this, name, value);
      };
      const sourceProperty = Object.getOwnPropertyDescriptor(HTMLMediaElement.prototype, "src");
      if (sourceProperty?.set === undefined) throw new Error("media src setter is unavailable");
      Object.defineProperty(HTMLMediaElement.prototype, "src", {
        ...sourceProperty,
        set(value: string) {
          if (revoked.includes(value)) reused.push(value);
          sourceProperty.set?.call(this, value);
        },
      });
      const original = URL.revokeObjectURL.bind(URL);
      URL.revokeObjectURL = (url) => {
        revoked.push(url);
        original(url);
      };
    });
    await page.route(`**${path}`, async (route) => {
      reads += 1;
      if (refusalStatus !== undefined) {
        await route.fulfill({
          status: refusalStatus,
          contentType: "application/json",
          body: JSON.stringify({ code: refusalStatus === 404 ? "NOT_FOUND" : "FORBIDDEN" }),
        });
      } else {
        await route.continue();
      }
    });
    const traffic = await watchLoad(page);
    await page.goto(filePage(issue.key, file.artifact.slug));
    const view = page.getByRole("region", { name: "long.wav version 1" });
    const audio = view.locator("audio");
    for (const status of [403, 404]) {
      await expect(audio).toHaveAttribute("data-file-view-drawn", "");
      await audio.evaluate(async (element: HTMLAudioElement) => {
        element.muted = true;
        await element.play();
        Reflect.set(window, "detachedMedia", element);
      });
      const url = await audio.getAttribute("src");
      refusalStatus = status;
      const refusal = page.waitForResponse(
        (response) => new URL(response.url()).pathname === path && response.status() === status
      );
      await focusAfterStale(page);
      await refusal;
      await expect(view.getByText(readFailed(status), { exact: true })).toBeVisible();
      await expect(view.locator("audio")).toHaveCount(0);
      await expect
        .poll(() => page.evaluate(() => Reflect.get(window, "revokedMediaUrls") as string[]))
        .toContain(url);
      await expect
        .poll(() =>
          page.evaluate(() => (Reflect.get(window, "detachedMedia") as HTMLMediaElement).paused)
        )
        .toBe(true);
      expect(
        await page.evaluate(async (address) => {
          if (address === null) throw new Error("the player had no object URL");
          try {
            await fetch(address);
            return true;
          } catch {
            return false;
          }
        }, url)
      ).toBe(false);
      refusalStatus = undefined;
      const recovery = page.waitForResponse(
        (response) => new URL(response.url()).pathname === path && response.status() === 200
      );
      await focusAfterStale(page);
      await recovery;
      await expectQueriesSettled(page, traffic, async () => {
        await expect(view.locator("audio")).toHaveAttribute("data-file-view-drawn", "");
      });
      const replacement = await audio.getAttribute("src");
      expect(replacement).not.toBe(url);
      await expect
        .poll(() => page.evaluate(() => Reflect.get(window, "mediaMetadataUrls") as string[]))
        .toContain(replacement);
      expect(await page.evaluate(() => Reflect.get(window, "reusedMediaUrls"))).toEqual([]);
      expect(await page.evaluate(() => Reflect.get(window, "prematureMediaReady"))).toEqual([]);
      await audio.evaluate(async (element: HTMLAudioElement) => {
        element.muted = true;
        await element.play();
      });
      await expect
        .poll(() => audio.evaluate((element: HTMLAudioElement) => element.currentTime))
        .toBeGreaterThan(0.1);
    }
    expect(reads).toBeGreaterThanOrEqual(5);
  });
});

for (const number of [1, 2]) {
  // SLOW(>=2s): plays an uploaded tone before revoking a disposable browser session.
  test(`a real sign-out refuses media version ${number} without disabling HTTP cache @firefox @webkit`, async ({
    browser,
  }) => {
    const dispatch = new URL(baseUrl);
    const database = stackValue(process.env, "DATABASE_URL");
    const databaseHost = database === undefined ? undefined : databaseAddress(database);
    const store = stackValue(process.env, "DISPATCH_E2E_FILE_STORE_ENDPOINT");
    const bucket = stackValue(process.env, "DISPATCH_E2E_FILE_STORE_BUCKET");
    if (
      process.env.PLAYWRIGHT_BASE_URL ||
      process.env.DATABASE_URL ||
      !process.env.DISPATCH_E2E_STACKS ||
      dispatch.hostname !== "127.0.0.1" ||
      databaseHost === undefined ||
      !("path" in databaseHost || databaseHost.host === "127.0.0.1") ||
      (store === undefined && process.env.DISPATCH_FILE_STORE_BUCKET !== undefined) ||
      (store !== undefined &&
        (new URL(store).hostname !== "127.0.0.1" ||
          bucket === undefined ||
          !/^dispatch-e2e-files(?:-worker-\d+)?$/.test(bucket)))
    ) {
      test.skip(true, "session revocation requires a harness-owned database and local file store");
      return;
    }
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Synthetic session revocation" });
    const firstTone = new Uint8Array(testTone(20));
    const secondTone = new Uint8Array(testTone(21));
    const file = await uploadIssueFile(issue.key, {
      name: "session.wav",
      contentType: "audio/wav",
      bytes: firstTone,
    });
    const updated = await uploadIssueFile(issue.key, {
      name: "session.wav",
      contentType: "audio/wav",
      bytes: secondTone,
    });
    expect(updated.artifact.id).toBe(file.artifact.id);
    await withAlice(browser, async (page) => {
      const path = `/api/v2/artifacts/${encodeURIComponent(file.artifact.id)}/versions/${number}`;
      await page.addInitScript(() => {
        const revoked: string[] = [];
        Reflect.set(window, "revokedMediaUrls", revoked);
        const original = URL.revokeObjectURL.bind(URL);
        URL.revokeObjectURL = (url) => {
          revoked.push(url);
          original(url);
        };
      });
      const first = page.waitForResponse((response) => new URL(response.url()).pathname === path);
      await page.goto(filePage(issue.key, file.artifact.slug));
      if (number === 1) {
        await page.getByLabel("Version", { exact: true }).click();
        await page.getByRole("option", { name: /^Version 1(?: — |$)/ }).click();
      }
      const firstAnswer = await first;
      expect(firstAnswer.status()).toBe(200);
      const expectedTone = number === 1 ? firstTone : secondTone;
      expect(new Uint8Array(await firstAnswer.body())).toEqual(expectedTone);
      const view = page.getByRole("region", { name: `session.wav version ${number}` });
      const audio = view.locator("audio");
      await expect(audio).toHaveAttribute("data-file-view-drawn", "");
      await audio.evaluate(async (element: HTMLAudioElement) => {
        element.muted = true;
        await element.play();
        Reflect.set(window, "signedOutMedia", element);
      });
      const address = await audio.getAttribute("src");
      const logout = await page.context().request.post(new URL("/auth/logout", baseUrl).href, {
        headers: { Origin: dispatch.origin },
      });
      expect(logout.status()).toBe(200);
      // The page learns of the sign-out by whichever comes first: the reads of the focus below,
      // which wait for the background budget, or the live socket the server closes with the
      // session. When the socket comes first, the page signs out and does not read the media
      // again. So the case reads the media itself, and each read of it after the sign-out that
      // gets an answer is refused.
      const afterSignOut: Promise<number | undefined>[] = [];
      page.on("request", (request) => {
        if (new URL(request.url()).pathname === path) {
          afterSignOut.push(request.response().then((response) => response?.status()));
        }
      });
      expect(
        (await page.context().request.get(new URL("/auth/whoami", baseUrl).href)).status()
      ).toBe(401);
      expect(await page.evaluate(async (url) => (await fetch(url)).status, path)).toBe(401);
      await focusAfterStale(page);
      await expect(page.locator("audio")).toHaveCount(0);
      await expect
        .poll(() =>
          page.evaluate(() => (Reflect.get(window, "signedOutMedia") as HTMLMediaElement).paused)
        )
        .toBe(true);
      expect(address).not.toBeNull();
      await expect
        .poll(() => page.evaluate(() => Reflect.get(window, "revokedMediaUrls") as string[]))
        .toContain(address);
      const answers = await Promise.all(afterSignOut);
      expect(answers.filter((status) => status !== undefined && status !== 401)).toEqual([]);
    });
  });
}
