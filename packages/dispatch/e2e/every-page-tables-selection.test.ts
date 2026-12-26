import { expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";

import { type Listing, rowsOfListing } from "./configurations";

const dispatch = fileURLToPath(new URL("..", import.meta.url));
const fixture = "every-page-tables.e2e.ts";
const ordinary = "smoke.e2e.ts";

const cases = [
  { name: "local default", deployed: false, project: undefined, file: ordinary },
  { name: "local Chromium", deployed: false, project: "chromium", file: ordinary },
  { name: "deployed default", deployed: true, project: undefined, file: ordinary },
  { name: "deployed Chromium", deployed: true, project: "chromium", file: ordinary },
  {
    name: "standalone stored-roster fixture",
    deployed: false,
    project: "chromium-every-page-tables",
    file: fixture,
  },
  {
    name: "deployed standalone stored-roster fixture",
    deployed: true,
    project: "chromium-every-page-tables",
    file: fixture,
  },
] as const;

for (const row of cases) {
  test(`${row.name} selects its own browser row without selecting the other fixture`, () => {
    const listed = spawnSync(
      "node",
      [
        "node_modules/@playwright/test/cli.js",
        "test",
        "--config=e2e/playwright.config.ts",
        ...(row.project === undefined ? [] : [`--project=${row.project}`]),
        `e2e/${fixture.replaceAll(".", "\\.")}$`,
        `e2e/${ordinary.replaceAll(".", "\\.")}$`,
        "--list",
        "--reporter=json",
      ],
      {
        cwd: dispatch,
        encoding: "utf8",
        env: {
          HOME: process.env.HOME,
          PATH: process.env.PATH,
          ...(row.deployed ? { PLAYWRIGHT_BASE_URL: "http://127.0.0.1:1" } : {}),
        },
        maxBuffer: 4 * 1024 * 1024,
        timeout: 30_000,
      }
    );
    if (listed.error) throw listed.error;
    expect(listed.status, listed.stderr || listed.stdout).toBe(0);
    const rows = rowsOfListing(JSON.parse(listed.stdout) as Listing);
    expect(
      rows.map(({ file, project, expectedStatus }) => ({ file, project, expectedStatus }))
    ).toEqual([
      {
        file: row.file,
        project: row.project ?? "chromium",
        expectedStatus: "passed",
      },
    ]);
  }, 35_000);
}
