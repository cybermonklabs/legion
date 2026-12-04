import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { rowsOfListing, titleSeparator } from "../configurations";
import { legRowFaults } from "../leg-rows";
import type { Row } from "../shard-split";
import { listing } from "./playwright-listing";

const scratch = temporaryDirectories("row-keys");
const rowKey = ({ project, file, title }: Pick<Row, "project" | "file" | "title">) =>
  JSON.stringify([project, file, title]);

test("a serial describe, a default-mode describe and a file of a project that is not fully parallel each stay on one leg, two serial describes of one title are placed apart, and free rows spread", async () => {
  const config = "e2e/__tests__/fixtures/shard-groups.config.ts";
  const legs = 6;
  const whole = rowsOfListing(
    await listing(import.meta.url, config, {}, [], [], "fixturePlaywright")
  );
  const reports = await Promise.all(
    Array.from({ length: legs }, (_, index) =>
      listing(
        import.meta.url,
        config,
        {},
        [`--shard=${index + 1}/${legs}`],
        ["./e2e/shard-reporter.ts"],
        "fixturePlaywright"
      )
    )
  );
  const legRows = reports.map((report) => rowsOfListing(report));
  const selection = whole.map(rowKey);
  expect(whole).toHaveLength(44);
  expect(
    legRowFaults(
      legRows.map((rows, index) => ({
        leg: `shard-${index + 1}`,
        ran: rows.map(rowKey),
        selection,
      }))
    ),
    `the ${legs} legs of the fixture against its whole listing`
  ).toEqual([]);

  const legsHolding = (project: string, match: (title: string) => boolean) =>
    legRows.flatMap((rows, index) =>
      rows.some((row) => row.project === project && match(row.title)) ? [index + 1] : []
    );
  expect(
    legsHolding("parallel", (title) => title.startsWith(`serial rows${titleSeparator}`))
  ).toHaveLength(1);
  expect(
    legsHolding("parallel", (title) => title.startsWith(`default-mode rows${titleSeparator}`))
  ).toHaveLength(1);
  expect(legsHolding("sequential", () => true)).toHaveLength(1);
  // The two serial describes share one key but must each stay on a separate leg.
  const first = legsHolding("parallel", (title) =>
    title.startsWith(`twin rows${titleSeparator}first twin row `)
  );
  const second = legsHolding("parallel", (title) =>
    title.startsWith(`twin rows${titleSeparator}second twin row `)
  );
  expect(first).toHaveLength(1);
  expect(second).toHaveLength(1);
  expect(first).not.toEqual(second);
  expect(legsHolding("parallel", (title) => title.startsWith("free row ")).length).toBeGreaterThan(
    1
  );
});

test("the reporter keys each row as the listing does, inside a describe with no title and with a newline in its title too", async () => {
  const keys = join(scratch(), "keys.json");
  const listed = await listing(
    import.meta.url,
    "e2e/__tests__/fixtures/row-keys.config.ts",
    { ROW_KEYS_OUTPUT: keys },
    [],
    ["./e2e/__tests__/fixtures/row-keys.reporter.ts"],
    "fixturePlaywright"
  );
  const listedRows = rowsOfListing(listed);
  expect(listedRows.map((row) => row.title)).toEqual([
    "a top-level row",
    "a row of\ntwo lines",
    `a titled describe${titleSeparator}a row in a titled describe`,
    `${titleSeparator}a row in an untitled describe`,
    `${titleSeparator}a titled describe in an untitled one${titleSeparator}a row two describes down`,
  ]);
  const reported = JSON.parse(readFileSync(keys, "utf8")) as Pick<
    Row,
    "project" | "file" | "title"
  >[];
  expect(reported.map(rowKey).sort()).toEqual(listedRows.map(rowKey).sort());
});
