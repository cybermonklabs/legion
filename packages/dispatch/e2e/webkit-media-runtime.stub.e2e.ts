/** @stack stub: the browser decodes a generated tone without a Dispatch server. */
import { createHash } from "node:crypto";
import { readdir } from "node:fs/promises";
import { join } from "node:path";

import { expect, test } from "@playwright/test";

// SLOW(>=2s): waits for browser audio metadata and playback.
test("the browser decodes and plays a synthetic waveform @webkit", async ({
  browserName,
  page,
}) => {
  const marker = process.env.DISPATCH_E2E_BAZEL_BROWSER;
  if (browserName === "webkit" && process.env.TEST_SRCDIR !== undefined && marker !== "1") {
    throw new Error("the Bazel WebKit inventory marker is missing");
  }
  if (browserName === "webkit" && marker === "1") {
    const root = process.env.PLAYWRIGHT_BROWSERS_PATH;
    if (root === undefined || root === "") throw new Error("the WebKit runfiles root is missing");
    const plugins = await readdir(join(root, "runtime/usr/lib/x86_64-linux-gnu/gstreamer-1.0"));
    expect(plugins.filter((name) => name.endsWith(".so")).sort()).toEqual([
      "libgstapp.so",
      "libgstaudioconvert.so",
      "libgstaudioparsers.so",
      "libgstaudioresample.so",
      "libgstautodetect.so",
      "libgstcoreelements.so",
      "libgstplayback.so",
      "libgsttypefindfunctions.so",
      "libgstvolume.so",
      "libgstwavparse.so",
    ]);
  }
  await page.setContent("<audio controls></audio>");
  const waveform = await page.locator("audio").evaluate((element: HTMLAudioElement) => {
    const rate = 8_000;
    const samples = rate / 2;
    const bytes = new ArrayBuffer(44 + samples * 2);
    const view = new DataView(bytes);
    const text = (at: number, value: string) => {
      for (let index = 0; index < value.length; index += 1)
        view.setUint8(at + index, value.charCodeAt(index));
    };
    text(0, "RIFF");
    view.setUint32(4, bytes.byteLength - 8, true);
    text(8, "WAVEfmt ");
    view.setUint32(16, 16, true);
    view.setUint16(20, 1, true);
    view.setUint16(22, 1, true);
    view.setUint32(24, rate, true);
    view.setUint32(28, rate * 2, true);
    view.setUint16(32, 2, true);
    view.setUint16(34, 16, true);
    text(36, "data");
    view.setUint32(40, samples * 2, true);
    for (let index = 0; index < samples; index += 1) {
      view.setInt16(
        44 + index * 2,
        Math.round(Math.sin((2 * Math.PI * 440 * index) / rate) * 16_000),
        true
      );
    }
    element.src = URL.createObjectURL(new Blob([bytes], { type: "audio/wav" }));
    return Array.from(new Uint8Array(bytes));
  });
  expect(createHash("sha256").update(Uint8Array.from(waveform)).digest("hex")).toBe(
    "3c005e102128c6d23fa1a6e66106f45c715d1f9966fcda5ce5162adb246114bc"
  );
  const audio = page.locator("audio");
  await expect
    .poll(() => audio.evaluate((element: HTMLAudioElement) => element.duration))
    .toBeCloseTo(0.5, 1);
  await audio.evaluate(async (element: HTMLAudioElement) => {
    element.muted = true;
    await element.play();
  });
  await expect
    .poll(() => audio.evaluate((element: HTMLAudioElement) => element.currentTime))
    .toBeGreaterThan(0.1);
});
