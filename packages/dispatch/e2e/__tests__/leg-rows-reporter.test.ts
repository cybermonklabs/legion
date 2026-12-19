/** `e2e/leg-rows-reporter.ts` as the alone job's chromium-alone legs load it
 *  (.github/scripts/dispatch-browser-alone-suite.sh): each leg of `--project=chromium-alone`
 *  listed through it with `--shard=<n>/2`, under the two variables the alone suite sets, and the
 *  merge job's check, `e2e/tools/leg-rows.ts`, run over what the legs wrote. The merge job's own
 *  harness (`.github/scripts/dispatch-browser-reading-rows.test.sh`) puts a stand-in in that
 *  check's place, so this file is what holds the reporter to writing both lists of each leg under
 *  the names the check reads.
 *
 *  The legs are listed one after the other, and once for the file, as `shard-split.test.ts` lists
 *  a selection's legs: a listing of the full config is a `node` of about 300 to 500 MiB. */
import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { type Listing, rowsOfListing } from "../configurations";
import { shownRow } from "../leg-rows";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { listing } from "./playwright-listing";

/** The project the alone job shards and its leg count (`_CHROMIUM_ALONE_SHARDS`,
 *  packages/dispatch/BUILD.bazel). */
const project = "chromium-alone";
const shards = 2;
/** Each leg as the alone suite names it to the reporter and the merge job names it to the check. */
const legs = Array.from({ length: shards }, (_, index) => `alone-${project}-shard-${index + 1}`);

const check = fileURLToPath(new URL("../tools/leg-rows.ts", import.meta.url));
const lists = temporaryDirectory("leg-rows-reporter");

/** A leg's name and what its listing reported. */
type ListedLeg = { leg: string; listing: Listing };

let listings: Promise<ListedLeg[]> | undefined;

/** Each leg listed through the reporter into `lists`, the first time a row asks: the directory is
 *  made by the hook `temporaryDirectory` registers, which runs after this module. */
function listedLegs(): Promise<ListedLeg[]> {
  listings ??= (async () => {
    const sharded: ListedLeg[] = [];
    for (const [index, leg] of legs.entries()) {
      sharded.push({
        leg,
        listing: await listing(
          import.meta.url,
          "e2e/playwright.config.ts",
          { DISPATCH_E2E_LEG_ROWS_DIR: lists, DISPATCH_E2E_LEG_ROWS_LEG: leg },
          [`--project=${project}`, `--shard=${index + 1}/${shards}`, "--workers=1"],
          ["./e2e/leg-rows-reporter.ts"]
        ),
      });
    }
    return sharded;
  })();
  return listings;
}

/** The rows of the list at `path`, one a line, which the row first holds to be there. */
function listRows(path: string): string[] {
  expect(existsSync(path), `${path} was written`).toBe(true);
  return readFileSync(path, "utf8")
    .split("\n")
    .filter((line) => line !== "");
}

/** The merge job's check over the lists in `dir`: its exit status and the lines it printed. It
 *  gets none of this process's environment, so no GITHUB_STEP_SUMMARY of CI's runner. */
async function checked(dir: string): Promise<{ code: number; lines: string[] }> {
  const { code, stderr, stdout } = await runBounded({
    argv: [process.execPath, check, dir, ...legs],
    bound: "short",
    env: { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "" },
    from: import.meta.url,
  });
  expect(stderr).toBe("");
  return { code, lines: stdout.trimEnd().split("\n") };
}

test(
  "each chromium-alone leg writes the whole selection and the rows its shard left it, and the merge job's check finds each row on exactly one leg",
  async () => {
    const sharded = await listedLegs();
    const [selection = [], ...others] = legs.map((leg) =>
      listRows(join(lists, `${leg}.selection.jsonl`))
    );
    expect(selection.length).toBeGreaterThan(0);
    for (const other of others) expect(other).toEqual(selection);
    for (const listed of sharded) {
      expect(
        listRows(join(lists, `${listed.leg}.ran.jsonl`)),
        `the rows ${listed.leg} ran against its listing`
      ).toHaveLength(rowsOfListing(listed.listing).length);
    }
    expect(await checked(lists)).toEqual({
      code: 0,
      lines: [
        `::notice title=dispatch-browser leg rows::the ${shards} legs selected ` +
          `${selection.length} rows between them and ran each on exactly one leg of those that selected it`,
      ],
    });
  },
  rowLimit("listing", "listing", "short")
);

test(
  "a row deleted from one leg's list of the rows it ran is named by the merge job's check",
  async () => {
    await listedLegs();
    const dropped = join(lists, "dropped");
    mkdirSync(dropped, { recursive: true });
    for (const leg of legs) {
      for (const kind of ["selection", "ran"]) {
        const name = `${leg}.${kind}.jsonl`;
        writeFileSync(join(dropped, name), readFileSync(join(lists, name)));
      }
    }
    const leg = `alone-${project}-shard-${shards}`;
    const [row, ...kept] = listRows(join(lists, `${leg}.ran.jsonl`));
    if (row === undefined) throw new Error(`${leg} ran no row`);
    writeFileSync(join(dropped, `${leg}.ran.jsonl`), kept.map((line) => `${line}\n`).join(""));
    expect(await checked(dropped)).toEqual({
      code: 1,
      lines: [
        `::error title=dispatch-browser leg rows::1 rows of the selection ran on no leg: ${shownRow(row)}`,
      ],
    });
  },
  rowLimit("listing", "listing", "short")
);
