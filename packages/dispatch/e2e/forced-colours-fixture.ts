import { fileURLToPath } from "node:url";
import { expect, type Page } from "@playwright/test";
import type { Rollup } from "vite";

/** Where the fixture is served, on the origin of the app under test: a path no route of the app
 *  answers and the row's own handler takes before any request reaches the server. */
const FIXTURE_PATH = "/__forced-colours-fixture/";

/** The fixture's entry, `forced-colours-fixture-page.tsx`, which imports the app's components. */
const ENTRY = fileURLToPath(new URL("./forced-colours-fixture-page.tsx", import.meta.url));

/** The app's own directory, the build's root. The build reads no `web/vite.config.ts`
 *  (`configFile: false`): an import resolves by Vite's defaults, without that file's `alias` and
 *  `dedupe`, and none of its plugins runs. */
const WEB_ROOT = fileURLToPath(new URL("../web", import.meta.url));

/** The content type of each kind of file the fixture's build writes. */
const CONTENT_TYPES: Readonly<Record<string, string>> = {
  ".css": "text/css",
  ".js": "text/javascript",
};

interface BuiltFixture {
  /** The entry chunk's file name, under `FIXTURE_PATH`. */
  readonly entry: string;
  /** Each file the build wrote, by its file name. */
  readonly files: ReadonlyMap<string, string | Uint8Array>;
}

/** The fixture's bundle, built once for each worker that opens it. */
let built: Promise<BuiltFixture> | undefined;

/** Builds `forced-colours-fixture-page.tsx` with Vite into memory: React and the components it
 *  draws, as the app's build bundles them, with no Tailwind of its own. Its styles are the
 *  stylesheet of the app under test, which the page links (`openControlFixture`). */
async function buildFixture(): Promise<BuiltFixture> {
  // Loaded here and not at the top: Playwright loads this module whenever it collects the suite,
  // and only the row that opens the fixture needs Vite.
  const { build } = await import("vite");
  const result = await build({
    base: FIXTURE_PATH,
    build: {
      copyPublicDir: false,
      minify: false,
      modulePreload: false,
      reportCompressedSize: false,
      rollupOptions: { input: ENTRY },
      write: false,
    },
    configFile: false,
    // The value the app's own build stamps into its entry (`web/vite.config.ts`).
    define: { __DISPATCH_BUILD__: JSON.stringify("forced-colours-fixture") },
    esbuild: { jsx: "automatic" },
    logLevel: "error",
    mode: "production",
    root: WEB_ROOT,
  });
  const results: readonly (Rollup.RollupOutput | Rollup.RollupWatcher)[] = Array.isArray(result)
    ? result
    : [result];
  const outputs = results.flatMap((one) => ("output" in one ? one.output : []));
  const files = new Map<string, string | Uint8Array>();
  let entry: string | undefined;
  for (const output of outputs) {
    files.set(output.fileName, output.type === "chunk" ? output.code : output.source);
    if (output.type === "chunk" && output.isEntry) entry = output.fileName;
  }
  if (entry === undefined) throw new Error("the fixture's build wrote no entry chunk");
  return { entry, files };
}

/** The stylesheets the app under test links from its document, by their paths on its origin. */
async function appStylesheets(page: Page): Promise<string[]> {
  const answer = await page.request.get("/");
  expect(answer.ok(), "the app's document did not load").toBe(true);
  const html = await answer.text();
  const links = [...html.matchAll(/<link\b[^>]*>/g)].map((match) => match[0]);
  const sheets = links
    .filter((link) => /\brel="stylesheet"/.test(link))
    .flatMap((link) => /\bhref="([^"]+)"/.exec(link)?.[1] ?? []);
  expect(sheets, "the app's document links no stylesheet").not.toEqual([]);
  return sheets;
}

/** Opens the fixture page in `page`, on the origin of the app under test, in the app's own
 *  stylesheet, and waits until React has drawn it. The row's handler answers every request under
 *  `FIXTURE_PATH`, so the fixture is served by no route of the app. */
export async function openControlFixture(page: Page): Promise<void> {
  built ??= buildFixture();
  const fixture = await built;
  const sheets = await appStylesheets(page);
  const fixturePage = [
    '<!doctype html><html lang="en"><head><meta charset="UTF-8" />',
    '<meta name="viewport" content="width=device-width, initial-scale=1.0" />',
    "<title>Forced colours fixture</title>",
    ...sheets.map((sheet) => `<link rel="stylesheet" href="${sheet}" />`),
    `</head><body><div id="root"></div><script type="module" src="${FIXTURE_PATH}${fixture.entry}"></script></body></html>`,
  ].join("");
  await page.route(
    (url) => url.pathname.startsWith(FIXTURE_PATH),
    async (route) => {
      const name = new URL(route.request().url()).pathname.slice(FIXTURE_PATH.length);
      if (name === "") {
        await route.fulfill({ body: fixturePage, contentType: "text/html" });
        return;
      }
      const file = fixture.files.get(name);
      const type = CONTENT_TYPES[name.slice(name.lastIndexOf("."))];
      if (file === undefined || type === undefined) {
        await route.fulfill({ body: `${name} is no file of the fixture`, status: 404 });
        return;
      }
      await route.fulfill({
        body: typeof file === "string" ? file : Buffer.from(file),
        contentType: type,
      });
    }
  );
  await page.goto(FIXTURE_PATH);
  await expect(
    page.getByRole("region", { name: "The issue page's pills" }),
    "the fixture page drew nothing"
  ).toBeVisible();
}
