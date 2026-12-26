/** @stack real: synthetic video, a generated test tone and undecodable media */
import { readFile, writeFile } from "node:fs/promises";

import { unplayable } from "../web/src/features/artifacts/file-words";
import { createIssue, createProject, uploadIssueFile } from "./api";
import { filePage, uploadFixture } from "./file-kinds";
import { expect, test } from "./test";
import { withAlice } from "./users";

function testTone(): Buffer {
  const rate = 8_000;
  const samples = rate / 2;
  const wav = Buffer.alloc(44 + samples * 2);
  wav.write("RIFF", 0);
  wav.writeUInt32LE(wav.length - 8, 4);
  wav.write("WAVEfmt ", 8);
  wav.writeUInt32LE(16, 16);
  wav.writeUInt16LE(1, 20);
  wav.writeUInt16LE(1, 22);
  wav.writeUInt32LE(rate, 24);
  wav.writeUInt32LE(rate * 2, 28);
  wav.writeUInt16LE(2, 32);
  wav.writeUInt16LE(16, 34);
  wav.write("data", 36);
  wav.writeUInt32LE(samples * 2, 40);
  for (let index = 0; index < samples; index += 1) {
    wav.writeInt16LE(
      Math.round(Math.sin((2 * Math.PI * 440 * index) / rate) * 16_000),
      44 + index * 2
    );
  }
  return wav;
}

// This checks the same tone without the Dispatch viewer, in the same browser image.
// SLOW(>=2s): waits for the browser's audio decoder.
test("the browser plays the synthetic tone directly @firefox @webkit", async ({ browser }) => {
  await withAlice(browser, async (page) => {
    const data = [...testTone()];
    await page.setContent("<audio controls></audio>");
    await page.locator("audio").evaluate((audio: HTMLAudioElement, bytes: number[]) => {
      audio.src = URL.createObjectURL(new Blob([new Uint8Array(bytes)], { type: "audio/wav" }));
    }, data);
    await expect
      .poll(() => page.locator("audio").evaluate((audio: HTMLAudioElement) => audio.duration))
      .toBeCloseTo(0.5, 1);
    await page.locator("audio").evaluate(async (audio: HTMLAudioElement) => {
      audio.muted = true;
      await audio.play();
    });
    await expect
      .poll(() => page.locator("audio").evaluate((audio: HTMLAudioElement) => audio.currentTime))
      .toBeGreaterThan(0.1);
  });
});

// Each engine's media decoding; the WebKit build on Linux may not decode VP8.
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
    await video.evaluate((element: HTMLVideoElement) => {
      element.currentTime = 0.8;
    });
    await expect
      .poll(() => video.evaluate((element: HTMLVideoElement) => element.currentTime))
      .toBeGreaterThan(0.7);
    await video.evaluate(async (element: HTMLVideoElement) => {
      element.currentTime = 0;
      element.muted = true;
      await element.play();
    });
    await expect
      .poll(() => video.evaluate((element: HTMLVideoElement) => element.currentTime))
      .toBeGreaterThan(0.3);
  });
});

// Each engine's audio decoding.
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
    await page.goto(filePage(issue.key, answer.artifact.slug));
    const audio = page.getByRole("region", { name: "tone.wav version 1" }).locator("audio");
    await expect(audio).toBeVisible();
    await expect(audio).toHaveAttribute("controls", "");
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

// Each engine reports its own undecodable media error.
// SLOW(>=2s): waits for the browser's decoder to reject the file.
test("undecodable media shows the error line @firefox @webkit", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Undecodable media" });
  const file = await uploadFixture(issue.key, "garbage.mp4");
  await withAlice(browser, async (page) => {
    await page.addInitScript(() => {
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
  });
});

// Each engine must release the old media object when the selected version changes.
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
    const view = page.getByRole("region", { name: /versions\.wav version/ });
    await expect(view.getByText(unplayable, { exact: true })).toBeVisible();
    const created = await page.evaluate(() => Reflect.get(window, "createdMediaUrls") as string[]);
    expect(created).toHaveLength(1);
    await page.getByLabel("Version", { exact: true }).click();
    await page.getByRole("option", { name: /^Version 1(?: — |$)/ }).click();
    const audio = view.locator("audio");
    await expect(audio).toHaveAttribute("data-file-view-drawn", "");
    const firstUrl = await audio.getAttribute("src");
    expect(firstUrl).toMatch(/^blob:/);
    await page.getByLabel("Version", { exact: true }).click();
    await page.getByRole("option", { name: /^Version 2(?: — |$)/ }).click();
    await expect(view.getByText(unplayable, { exact: true })).toBeVisible();
    await expect
      .poll(() => page.evaluate(() => Reflect.get(window, "revokedMediaUrls") as string[]))
      .toContain(firstUrl);
    expect(created[0]).toMatch(/^blob:/);
  });
});
