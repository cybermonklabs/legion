/** @stack real uploads of text files, SVG and BMP pictures and other files, drawn on the file's page */
import { TEXT_FILE_BYTES } from "../web/src/features/artifacts/file-bounds";
import {
  notUtf8,
  otherType,
  textTooLarge,
  unreadablePicture,
} from "../web/src/features/artifacts/file-words";
import { createIssue, createProject } from "./api";
import {
  filePage,
  fixtureText,
  generatedText,
  type UploadedFile,
  uploadFixture,
  versionPath,
} from "./file-kinds";
import { expect, type Locator, type Page, test } from "./test";
import { withAlice } from "./users";

// INFRA-3895's checks c-text, c-pictures and c-other. Each file is uploaded through the API as
// alice, and its issue file page is opened as her. A view draws under the file page's header, in
// the section named for the file's version, above the size and the Download link.

function fileView(page: Page, file: UploadedFile): Locator {
  return page.getByRole("region", { name: `${file.name} version 1` });
}

function drawnText(page: Page, file: UploadedFile): Locator {
  return fileView(page, file).locator("pre[data-file-view-drawn]");
}

async function newIssue(title: string): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  return (await createIssue({ project: "CORE", title })).key;
}

async function naturalWidth(picture: Locator): Promise<number> {
  return picture.evaluate((image: HTMLImageElement) => image.naturalWidth);
}

async function box(locator: Locator): Promise<{ height: number; y: number }> {
  await expect(locator).toBeVisible();
  // This measures the visible element's current box, not a choice between loading states.
  const found = await locator.boundingBox();
  if (found === null) throw new Error(`${locator} has no box`);
  return found;
}

// SLOW(>=2s): opens three file pages.
test("a log file, a patch stored as application/octet-stream and a JSON file show their whole text in a fixed-width font", async ({
  browser,
}) => {
  const issue = await newIssue("Text files");
  const files = [
    await uploadFixture(issue, "log.txt"),
    await uploadFixture(issue, "change.patch"),
    await uploadFixture(issue, "not-a-table.json"),
  ];
  await withAlice(browser, async (page) => {
    for (const file of files) {
      await page.goto(filePage(issue, file.slug));
      const text = drawnText(page, file);
      await expect(text).toHaveJSProperty("textContent", fixtureText(file.name));
      expect(await text.evaluate((element) => getComputedStyle(element).fontFamily)).toContain(
        "monospace"
      );
    }
  });
});

// SLOW(>=2s): uploads two text files of 5 MiB and draws one of them.
test("a text file over 5 MiB shows its size and the limit and reads nothing, and one under the limit draws", async ({
  browser,
}, testInfo) => {
  const issue = await newIssue("Large text files");
  const over = await generatedText(testInfo, issue, "over.txt", TEXT_FILE_BYTES + 1);
  const under = await generatedText(testInfo, issue, "under.txt", TEXT_FILE_BYTES - 1);
  await withAlice(browser, async (page) => {
    const reads = new Map<string, number>();
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      reads.set(path, (reads.get(path) ?? 0) + 1);
    });
    await page.goto(filePage(issue, over.slug));
    await expect(
      fileView(page, over).getByText(textTooLarge(TEXT_FILE_BYTES + 1, TEXT_FILE_BYTES), {
        exact: true,
      })
    ).toBeVisible();
    await expect(fileView(page, over).locator("pre")).toHaveCount(0);

    // The control: a file one byte under the limit draws its text.
    await page.goto(filePage(issue, under.slug));
    await expect(drawnText(page, under)).toBeVisible();
    expect(await drawnText(page, under).evaluate((element) => element.textContent?.length)).toBe(
      TEXT_FILE_BYTES - 1
    );

    // Checked once the second page has drawn, so a late read of the first file is counted. The
    // second line is the control: the listener sees the read of a file the view draws.
    expect(reads.get(versionPath(over)) ?? 0).toBe(0);
    expect(reads.get(versionPath(under)) ?? 0).toBeGreaterThanOrEqual(1);
  });
});

// SLOW(>=2s): opens two file pages.
test("a text file whose bytes are not UTF-8 says so, and the same word in UTF-8 draws", async ({
  browser,
}) => {
  const issue = await newIssue("Text encodings");
  const latin1 = await uploadFixture(issue, "latin1.txt");
  const utf8 = await uploadFixture(issue, "utf8.txt");
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue, latin1.slug));
    await expect(fileView(page, latin1).getByText(notUtf8, { exact: true })).toBeVisible();
    await expect(fileView(page, latin1).locator("pre")).toHaveCount(0);

    // The control: the same word in UTF-8 draws, so the line follows the bytes.
    await page.goto(filePage(issue, utf8.slug));
    await expect(drawnText(page, utf8)).toHaveJSProperty("textContent", "café\n");
  });
});

// Each engine's own rules for an SVG in an img: whether it draws, and that its script never runs.
test("an SVG file draws as a picture and its script does not run @firefox @webkit", async ({
  browser,
}) => {
  const issue = await newIssue("SVG pictures");
  const chart = await uploadFixture(issue, "chart.svg");
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue, chart.slug));
    const picture = fileView(page, chart).getByRole("img", { name: "chart.svg version 1" });
    await expect(picture).toHaveAttribute("src", /^data:image\/svg\+xml[;,]/);
    await expect.poll(() => naturalWidth(picture)).toBeGreaterThan(0);
    // The image is decoded; an SVG script would already have run during its load.
    expect(await page.evaluate(() => Reflect.get(window, "svgProbe"))).toBeUndefined();

    // The control: the same markup put into the page's own document runs its script, so the
    // probe above could have fired. Chromium and WebKit run no SVG script that
    // createContextualFragment parsed, and Firefox does, so each such script is made again by
    // the DOM, which each engine runs.
    await page.evaluate((markup) => {
      const fragment = document.createRange().createContextualFragment(markup);
      for (const parsed of fragment.querySelectorAll("script")) {
        const script = document.createElementNS(parsed.namespaceURI, "script");
        script.textContent = parsed.textContent;
        parsed.replaceWith(script);
      }
      const scratch = document.createElement("div");
      scratch.append(fragment);
      document.body.append(scratch);
    }, fixtureText("chart.svg"));
    await expect.poll(() => page.evaluate(() => Reflect.get(window, "svgProbe"))).toBe(1);
  });
});

// Each engine's own SVG decoding, from the page's typed copy and from an untyped answer.
// SLOW(>=2s): Firefox and WebKit take 3 to 4 s to open a file page in the browser suite's image.
test("an SVG file uploaded as application/octet-stream draws from the page's typed copy @firefox @webkit", async ({
  browser,
}) => {
  const issue = await newIssue("Untyped SVG pictures");
  const untyped = await uploadFixture(issue, "chart-untyped.svg");
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue, untyped.slug));
    const picture = fileView(page, untyped).getByRole("img", {
      name: "chart-untyped.svg version 1",
    });
    await expect.poll(() => naturalWidth(picture)).toBeGreaterThan(0);

    // The control: the version address answers the stored type, from which a browser draws no
    // SVG, so the row needs the page's typed copy.
    const fromAddress = await page.evaluate(async (src) => {
      const image = new Image();
      image.src = src;
      await image.decode().catch(() => undefined);
      return image.naturalWidth;
    }, versionPath(untyped));
    expect(fromAddress).toBe(0);
  });
});

// Each engine's own BMP decoding.
// SLOW(>=2s): Firefox and WebKit take 3 to 4 s to open a file page in the browser suite's image.
test("a BMP file draws as a picture @firefox @webkit", async ({ browser }) => {
  const issue = await newIssue("BMP pictures");
  const pixel = await uploadFixture(issue, "pixel.bmp");
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue, pixel.slug));
    const picture = fileView(page, pixel).getByRole("img", { name: "pixel.bmp version 1" });
    await expect.poll(() => naturalWidth(picture)).toBe(1);
  });
});

// SLOW(>=2s): saves a download and opens two file pages.
test("a file of another kind says why", async ({ browser }) => {
  const issue = await newIssue("Other files");
  const archive = await uploadFixture(issue, "archive.bin");
  const patch = await uploadFixture(issue, "change.patch");
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue, archive.slug));
    const view = fileView(page, archive);
    const line = view.getByText(otherType("application/octet-stream"), { exact: true });
    await expect(line).toBeVisible();
    const download = view.getByRole("link", { name: "Download version 1" });
    const [lineBox, linkBox] = [await box(line), await box(download)];
    expect(lineBox.y + lineBox.height).toBeLessThanOrEqual(linkBox.y);
    const saved = page.waitForEvent("download");
    await download.click();
    expect((await saved).suggestedFilename()).toBe("archive.bin");

    // The control: change.patch is stored as application/octet-stream too, and its name selects
    // its text, so the line follows the kind the name selects and not the type alone.
    await page.goto(filePage(issue, patch.slug));
    await expect(drawnText(page, patch)).toBeVisible();
    await expect(
      fileView(page, patch).getByText(otherType("application/octet-stream"))
    ).toHaveCount(0);
  });
});

// Its control: pixel.bmp and chart-untyped.svg draw from the same typed copy (rows above).
test("a picture file whose bytes no browser can draw says so", async ({ browser }) => {
  const issue = await newIssue("Undrawable pictures");
  const broken = await uploadFixture(issue, "not-a-picture.png");
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue, broken.slug));
    await expect(
      fileView(page, broken).getByText(unreadablePicture, { exact: true })
    ).toBeVisible();
    await expect(fileView(page, broken).locator("img")).toHaveCount(0);
  });
});
