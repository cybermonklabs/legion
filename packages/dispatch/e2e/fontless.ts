import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import type { PlaywrightWorkerArgs, PlaywrightWorkerOptions } from "@playwright/test";

import { type Browser, expect, type Locator, type Page, type TestInfo } from "./test";
import { asUser } from "./users";

export type FontlessLaunch = Pick<PlaywrightWorkerArgs, "playwright"> &
  Pick<PlaywrightWorkerOptions, "browserName" | "channel" | "headless" | "launchOptions"> & {
    readonly baseURL: string | undefined;
  };

export interface FontlessSize {
  readonly height: number;
  readonly width: number;
}

async function launchFontless(launch: FontlessLaunch, testInfo: TestInfo): Promise<Browser> {
  const fonts = testInfo.outputPath("no-fonts");
  mkdirSync(join(fonts, "none"), { recursive: true });
  const conf = join(fonts, "fonts.conf");
  writeFileSync(
    conf,
    `<?xml version="1.0"?><fontconfig><dir>${join(fonts, "none")}</dir><cachedir>${join(fonts, "cache")}</cachedir></fontconfig>`
  );
  const {
    FONTCONFIG_PATH: _path,
    FONTCONFIG_SYSROOT: _sysroot,
    ...env
  } = launch.launchOptions.env ?? process.env;
  return await launch.playwright[launch.browserName].launch({
    ...launch.launchOptions,
    channel: launch.channel,
    env: { ...env, FONTCONFIG_FILE: conf, LEGION_BROWSER_FONTCONFIG_FILE: conf },
    headless: launch.headless,
  });
}

export async function drawsInk(place: Locator): Promise<boolean> {
  await place.evaluate((element) => {
    if (!(element instanceof HTMLElement)) throw new Error("a drawn place is an HTML element");
    const { height, width } = element.getBoundingClientRect();
    element.dataset.fontlessStyle = element.getAttribute("style") ?? "";
    const hold = (name: string, value: string) =>
      element.style.setProperty(name, value, "important");
    if (getComputedStyle(element).display === "inline") hold("display", "inline-block");
    hold("box-sizing", "border-box");
    hold("flex", "none");
    for (const name of ["width", "min-width", "max-width"]) hold(name, `${width}px`);
    for (const name of ["height", "min-height", "max-height"]) hold(name, `${height}px`);
  });
  const held = place.page().locator("[data-fontless-style]");
  try {
    const drawn = await held.screenshot({ animations: "disabled" });
    await held.evaluate((element) => {
      const hidden = document.createElement("span");
      hidden.dataset.fontlessHeld = "";
      hidden.hidden = true;
      hidden.append(...element.childNodes);
      element.replaceChildren(hidden);
    });
    try {
      const blank = await held.screenshot({
        animations: "disabled",
        style:
          "[data-fontless-style]::before, [data-fontless-style]::after { content: none !important; }",
      });
      return !drawn.equals(blank);
    } finally {
      await held.evaluate((element) => {
        const hidden = element.querySelector(":scope > [data-fontless-held]");
        if (hidden !== null) element.replaceChildren(...hidden.childNodes);
      });
    }
  } finally {
    await held.evaluate((element) => {
      if (!(element instanceof HTMLElement)) return;
      const style = element.dataset.fontlessStyle;
      delete element.dataset.fontlessStyle;
      if (style === undefined || style === "") element.removeAttribute("style");
      else element.setAttribute("style", style);
    });
  }
}

async function expectNoText(page: Page): Promise<void> {
  await page.evaluate(async () => {
    const probe = document.createElement("span");
    probe.dataset.fontProbe = "";
    probe.style.cssText =
      "position:fixed;left:0;top:0;z-index:2147483647;padding:4px;font-size:24px;color:#000;background:#fff";
    probe.textContent = "Mm?";
    document.body.append(probe);
    const { fontFamily, fontSize } = getComputedStyle(probe);
    await document.fonts.load(`${fontSize} ${fontFamily}`, probe.textContent);
    await document.fonts.ready;
  });
  const probe = page.locator("[data-font-probe]");
  try {
    expect(await drawsInk(probe), "this page draws text, so it has a font").toBe(false);
  } finally {
    await probe.evaluate((element) => element.remove());
  }
}

export async function withFontlessPage(
  launch: FontlessLaunch,
  testInfo: TestInfo,
  size: FontlessSize,
  use: (page: Page) => Promise<void>
): Promise<void> {
  const fontless = await launchFontless(launch, testInfo);
  try {
    const alice = await asUser(fontless, "alice", { baseURL: launch.baseURL, viewport: size });
    const page = await alice.newPage();
    await page.addInitScript(() => {
      const systemFontsOnly = new CSSStyleSheet();
      systemFontsOnly.replaceSync("*, ::before, ::after { font-family: sans-serif !important }");
      document.adoptedStyleSheets.push(systemFontsOnly);
    });
    await expectNoText(page);
    await use(page);
  } finally {
    await fontless.close();
  }
}

export async function blankPlaces(
  places: readonly (readonly [name: string, place: Locator])[]
): Promise<string[]> {
  const blank: string[] = [];
  for (const [name, place] of places) {
    await expect(place, `${name} is on the page`).toHaveCount(1);
    await expectNoText(place.page());
    const boxed = await place.waitFor({ state: "visible", timeout: 5_000 }).then(
      () => true,
      () => false
    );
    if (!(boxed && (await drawsInk(place)))) blank.push(name);
  }
  return blank;
}
