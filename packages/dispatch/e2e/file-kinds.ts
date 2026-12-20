// The files the file views draw (e2e/fixtures/file-kinds/) and the helpers that upload them and
// time a view, shared by each e2e/file-views-*.e2e.ts. `types.tsv` names each fixture's declared
// type and the check of INFRA-3895's verification.md it serves; e2e/acceptance/file-views.sh reads
// the same file, so a fixture is uploaded under one type in the browser rows and against a
// deployed server.
import { readFileSync } from "node:fs";
import { writeFile } from "node:fs/promises";

import { uploadIssueFile } from "./api";
import type { Page, TestInfo } from "./test";

const FIXTURES = new URL("./fixtures/file-kinds/", import.meta.url);

export interface FixtureType {
  readonly check: string;
  readonly name: string;
  readonly type: string;
}

/** Each line of types.tsv, `<name>\t<declared type>\t<check id>`, by name. */
export function fixtureTypes(): ReadonlyMap<string, FixtureType> {
  const lines = readFileSync(new URL("types.tsv", FIXTURES), "utf8").split("\n");
  const types = new Map<string, FixtureType>();
  for (const line of lines.filter((text) => text !== "")) {
    const [name, type, check, ...rest] = line.split("\t");
    if (name === undefined || type === undefined || check === undefined || rest.length > 0) {
      throw new Error(`types.tsv: want <name>\\t<declared type>\\t<check id>, got ${line}`);
    }
    types.set(name, { check, name, type });
  }
  return types;
}

/** The fixture `name`'s bytes read as UTF-8 text, as a row expects a view to draw them. */
export function fixtureText(name: string): string {
  return readFileSync(new URL(name, FIXTURES), "utf8");
}

/** What an upload answers of the file it stored: the id its version address names and the slug
 *  its page address names. */
export interface UploadedFile {
  readonly id: string;
  readonly name: string;
  readonly slug: string;
}

async function upload(
  issue: string,
  name: string,
  bytes: Uint8Array<ArrayBuffer>,
  contentType: string
): Promise<UploadedFile> {
  const answered = await uploadIssueFile(issue, { bytes, contentType, name });
  return { id: answered.artifact.id, name, slug: answered.artifact.slug };
}

/** Uploads the fixture `name` to `issue` under its declared type, as `uploadName` (default
 *  `name`). Each `replacements` key in the fixture's text, such as `__RECORDER__`, is replaced by
 *  its value first; a fixture uploaded with no replacements is sent as its bytes. */
export async function uploadFixture(
  issue: string,
  name: string,
  replacements: Readonly<Record<string, string>> = {},
  uploadName = name
): Promise<UploadedFile> {
  const declared = fixtureTypes().get(name);
  if (declared === undefined) throw new Error(`types.tsv has no line for ${name}`);
  let bytes: Uint8Array<ArrayBuffer> = new Uint8Array(readFileSync(new URL(name, FIXTURES)));
  if (Object.keys(replacements).length > 0) {
    let text = new TextDecoder("utf-8", { fatal: true }).decode(bytes);
    for (const [from, to] of Object.entries(replacements)) text = text.replaceAll(from, to);
    bytes = new TextEncoder().encode(text);
  }
  return upload(issue, uploadName, bytes, declared.type);
}

/** Writes a text file of exactly `bytes` bytes of ASCII lines under the row's output directory and
 *  uploads it to `issue` as text/plain. */
export async function generatedText(
  testInfo: TestInfo,
  issue: string,
  name: string,
  bytes: number
): Promise<UploadedFile> {
  const line = "a generated line of a text file, numbered at its end: 0000000\n";
  const text = line.repeat(Math.ceil(bytes / line.length)).slice(0, bytes);
  const path = testInfo.outputPath(name);
  await writeFile(path, text);
  return upload(issue, name, new Uint8Array(readFileSync(path)), "text/plain");
}

/** Writes a CSV file of `rows` rows under a head row of `columns` columns under the row's output
 *  directory and uploads it to `issue` as text/csv. With `bytes`, its last cell is padded so that
 *  the file is exactly `bytes` long. */
export async function generatedCsv(
  testInfo: TestInfo,
  issue: string,
  name: string,
  shape: { readonly bytes?: number; readonly columns: number; readonly rows: number }
): Promise<UploadedFile> {
  const head = Array.from({ length: shape.columns }, (_, column) => `c${column + 1}`).join(",");
  const lines = [head];
  for (let row = 1; row <= shape.rows; row += 1) {
    lines.push(Array.from({ length: shape.columns }, (_, column) => row + column).join(","));
  }
  let text = `${lines.join("\n")}\n`;
  if (shape.bytes !== undefined) {
    const padding = shape.bytes - text.length;
    if (padding < 0) {
      throw new Error(`${name}: ${shape.rows} rows of ${shape.columns} take ${text.length} bytes`);
    }
    text = `${text.slice(0, -1)}${"9".repeat(padding)}\n`;
  }
  const path = testInfo.outputPath(name);
  await writeFile(path, text);
  return upload(issue, name, new Uint8Array(readFileSync(path)), "text/csv");
}

/** The issue file page of the file `slug`. */
export function filePage(issue: string, slug: string): string {
  return `/issues/${issue}/artifacts/${slug}`;
}

/** The address the page reads a version's bytes from (`getArtifactVersion`). */
export function versionPath(file: UploadedFile, version = 1): string {
  return `/api/v1/artifacts/${encodeURIComponent(file.id)}/versions/${version}`;
}

/** Loads the page again and answers the milliseconds from the end of the answer whose address ends
 *  in `versionPath` (its `performance` resource entry's `responseEnd`) to the end of the first frame
 *  after a `MutationObserver`, installed before the page loads, first sees an element marked
 *  `data-file-view-drawn`: the time a view takes to draw a file whose bytes have arrived, its
 *  layout and paint included. A task after the frame's animation callback runs once the browser
 *  has laid out and painted that frame. */
export async function measureDraw(page: Page, versionPath: string): Promise<number> {
  await page.addInitScript(() => {
    performance.setResourceTimingBufferSize(100_000);
    const observer = new MutationObserver(() => {
      if (document.querySelector("[data-file-view-drawn]") === null) return;
      observer.disconnect();
      requestAnimationFrame(() => {
        setTimeout(() => Reflect.set(window, "fileViewDrawnAt", performance.now()), 0);
      });
    });
    observer.observe(document, { attributes: true, childList: true, subtree: true });
  });
  await page.reload();
  await page.waitForFunction(() => "fileViewDrawnAt" in window, undefined, { timeout: 60_000 });
  return page.evaluate((path) => {
    const drawnAt: unknown = Reflect.get(window, "fileViewDrawnAt");
    if (typeof drawnAt !== "number") throw new Error("no view was marked data-file-view-drawn");
    const answer = performance
      .getEntriesByType("resource")
      .filter((entry) => new URL(entry.name).pathname.endsWith(path))
      .at(-1);
    if (!(answer instanceof PerformanceResourceTiming)) {
      throw new Error(`no resource entry ends in ${path}`);
    }
    return drawnAt - answer.responseEnd;
  }, versionPath);
}
