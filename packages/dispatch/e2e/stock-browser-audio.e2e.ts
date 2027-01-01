/** @stack real the stock browser from the real browser shard decodes and plays a synthetic WAV */
import { createHash } from "node:crypto";

import { expect, test } from "./test";
import { testTone } from "./wav-fixture";

test.use({ signedIn: false });

// SLOW(>=2s): waits for the browser's audio decoder and playback clock.
test("the browser plays the synthetic tone directly @firefox @webkit", async ({
  page,
}, testInfo) => {
  const tone = testTone();
  expect(createHash("sha256").update(tone).digest("hex")).toBe(
    "3c005e102128c6d23fa1a6e66106f45c715d1f9966fcda5ce5162adb246114bc"
  );
  await testInfo.attach("synthetic-tone.wav", { body: tone, contentType: "audio/wav" });
  await page.setContent("<audio controls></audio>");
  const audio = page.locator("audio");
  const source = await page.evaluate(
    (bytes) => URL.createObjectURL(new Blob([new Uint8Array(bytes)], { type: "audio/wav" })),
    [...tone]
  );
  expect(source).toMatch(/^blob:/);
  await test.step("decode and play the WAV in a stock audio element", async () => {
    await audio.evaluate(async (element: HTMLAudioElement, src) => {
      element.muted = true;
      element.src = src;
      await element.play();
    }, source);
    expect(await audio.evaluate((element: HTMLAudioElement) => element.duration)).toBeCloseTo(
      0.5,
      1
    );
    await expect
      .poll(() => audio.evaluate((element: HTMLAudioElement) => element.currentTime))
      .toBeGreaterThan(0.1);
  });
});
