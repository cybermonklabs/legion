import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import * as heavyBodiesModule from "./heavy-bodies";

interface SharedRow {
  readonly id: string;
  readonly goName: string;
  readonly typescriptExport: string;
  readonly length: number;
  readonly sha256: string;
}

interface OneSideRow {
  readonly id: string;
  readonly side: "go" | "typescript";
}

interface DigestTable {
  readonly schema: string;
  readonly shared: SharedRow[];
  readonly oneSideOnly: readonly OneSideRow[];
}

const TABLE_PATH = fileURLToPath(
  new URL(
    "../../envoy/internal/dispatch/pmdoc/heavybodies/testdata/shared-bodies.json",
    import.meta.url
  )
);
const table = JSON.parse(readFileSync(TABLE_PATH, "utf8")) as DigestTable;

const { heavyBodies } = heavyBodiesModule;

const exportedBodies = new Map(
  Object.entries(heavyBodiesModule).filter(
    (entry): entry is [string, string] => typeof entry[1] === "string"
  )
);

describe("the bodies shared-bodies.json shares with Go", () => {
  test("the table shares some body, and this module exports some", () => {
    expect(table.schema).not.toBe("");
    expect(table.shared.length).toBeGreaterThan(0);
    expect(exportedBodies.size).toBeGreaterThan(0);
  });

  test.each(table.shared)("$typescriptExport is the bytes Go's $goName spells", (row) => {
    const body = heavyBodies[row.id];
    if (body === undefined) {
      throw new Error(
        `${TABLE_PATH} shares "${row.id}" (the Go shape "${row.goName}"), which heavy-bodies.ts ` +
          `does not spell: export the body again under that id, or move its row to oneSideOnly ` +
          `with why Go alone has it`
      );
    }
    const exported = exportedBodies.get(row.typescriptExport);
    if (exported === undefined) {
      throw new Error(
        `${TABLE_PATH} has "${row.id}" as heavy-bodies.ts's ${row.typescriptExport}, which that ` +
          `module exports no body under: name the export the body is spelled as now, or export ` +
          `it under that name again`
      );
    }
    if (exported !== body) {
      throw new Error(
        `heavy-bodies.ts's ${row.typescriptExport} is not the body its heavyBodies record holds ` +
          `under "${row.id}": ${TABLE_PATH} names one export for that id, so the two must be ` +
          `the same body`
      );
    }
    const digest = createHash("sha256").update(body, "utf8").digest("hex");
    expect(`${row.id}: ${Buffer.byteLength(body, "utf8")} bytes, sha256 ${digest}`).toBe(
      `${row.id}: ${row.length} bytes, sha256 ${row.sha256}`
    );
  });
});

describe("what shared-bodies.json says this side spells", () => {
  test("every body here stands in the table once, and every row for this side is spelled here", () => {
    const listed = new Map<string, string>();
    for (const row of [
      ...table.shared.map((row) => ({ id: row.id, list: "shared" })),
      ...table.oneSideOnly.map((row) => ({ id: row.id, list: `oneSideOnly (${row.side})` })),
    ]) {
      const first = listed.get(row.id);
      if (first !== undefined) {
        throw new Error(`${TABLE_PATH} names "${row.id}" twice, in ${first} and in ${row.list}`);
      }
      listed.set(row.id, row.list);
    }
    const theirs = [...listed]
      .filter(([, list]) => list !== "oneSideOnly (go)")
      .map(([id]) => id)
      .sort();
    expect(Object.keys(heavyBodies).sort()).toEqual(theirs);
  });

  test("every body this module exports stands in its heavyBodies record, and the other way", () => {
    const idsByBody = new Map<string, string>();
    const collidingIds: string[] = [];
    for (const [id, body] of Object.entries(heavyBodies)) {
      const twin = idsByBody.get(body);
      if (twin === undefined) {
        idsByBody.set(body, id);
      } else {
        collidingIds.push(`${twin} and ${id}`);
      }
    }
    if (idsByBody.size !== Object.keys(heavyBodies).length) {
      throw new Error(
        `heavy-bodies.ts's heavyBodies record holds one body under two ids, ` +
          `${collidingIds.join(", ")}: each body stands under one id here, so that one row of ` +
          `${TABLE_PATH} pins it - drop the second id, or spell the body it is meant to hold`
      );
    }
    const namesByBody = new Map<string, string>();
    for (const [name, body] of exportedBodies) {
      const twin = namesByBody.get(body);
      if (twin !== undefined) {
        throw new Error(
          `heavy-bodies.ts exports one body as both ${twin} and ${name}: each body is spelled ` +
            `once here, so that one row of ${TABLE_PATH} pins it`
        );
      }
      namesByBody.set(body, name);
    }
    const exportedAndUnrecorded = [...exportedBodies]
      .filter(([, body]) => !idsByBody.has(body))
      .map(([name]) => name);
    const recordedAndUnexported = Object.entries(heavyBodies)
      .filter(([, body]) => !namesByBody.has(body))
      .map(([id]) => id);
    expect({ exportedAndUnrecorded, recordedAndUnexported }).toEqual({
      exportedAndUnrecorded: [],
      recordedAndUnexported: [],
    });
  });
});
