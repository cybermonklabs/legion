import { expect, test } from "bun:test";
import { type ListedRow, type Listing, rowsOfListing } from "./configurations";

// The c-doc-links driver runs only as one side of a comparison of two builds, which names its mode
// (e2e/README.md, "The c-doc-links driver"). `chromium` lists its row only where DOC_LINKS_MODE is
// set, so a hand run of the whole suite has no row that fails for want of a mode, and a run that
// names the driver without one finds no test and fails.
const driver = "doc-links.e2e.ts";
const control = "broadcast.e2e.ts";

interface Listed {
  readonly code: number;
  readonly output: string;
  readonly rows: readonly ListedRow[];
}

async function listChromium(mode: string | undefined, files: readonly string[]): Promise<Listed> {
  const env: Record<string, string | undefined> = { ...process.env };
  for (const name of [
    "DISPATCH_E2E_PROCESSES",
    "DOC_LINKS_MODE",
    "PLAYWRIGHT_JSON_OUTPUT_NAME",
    "TEST_UNDECLARED_OUTPUTS_DIR",
    "XML_OUTPUT_FILE",
  ]) {
    delete env[name];
  }
  if (mode !== undefined) env.DOC_LINKS_MODE = mode;
  const child = Bun.spawn(
    [
      "bunx",
      "--no-install",
      "playwright",
      "test",
      "--config",
      "e2e/playwright.config.ts",
      "--project=chromium",
      "--list",
      "--reporter=json",
      ...files.map((file) => `e2e/${file}`),
    ],
    { env, stderr: "pipe", stdout: "pipe" }
  );
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  const output = `${stdout}\n${stderr}`;
  if (code !== 0) return { code, output, rows: [] };
  return { code, output, rows: rowsOfListing(JSON.parse(stdout) as Listing) };
}

function rowsOf(listed: Listed, file: string): readonly string[] {
  return listed.rows.filter((row) => row.file === file).map((row) => row.title);
}

test("without DOC_LINKS_MODE, chromium lists the control's rows and no row of the c-doc-links driver", async () => {
  const listed = await listChromium(undefined, [driver, control]);
  expect(listed.code, listed.output).toBe(0);
  expect(rowsOf(listed, control).length).toBeGreaterThan(0);
  expect(rowsOf(listed, driver)).toEqual([]);
});

test("with DOC_LINKS_MODE=head, chromium lists the c-doc-links driver's row beside the control's", async () => {
  const listed = await listChromium("head", [driver, control]);
  expect(listed.code, listed.output).toBe(0);
  expect(rowsOf(listed, control).length).toBeGreaterThan(0);
  expect(rowsOf(listed, driver)).toEqual([
    "c-doc-links: a document's link titles are read together, and a reference again only once it can have changed",
  ]);
});

test("a selection that names only the c-doc-links driver, without DOC_LINKS_MODE, finds no test and fails", async () => {
  const listed = await listChromium(undefined, [driver]);
  expect(listed.code).not.toBe(0);
  expect(listed.output).toContain("No tests found");
});
