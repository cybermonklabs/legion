import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { classModulePaths, inputFileCount } from "@legion/design/checks/design-app";
import {
  checkRawColors,
  dynamicClassOffenders,
  rawColorFiles,
  rawColorOffenders,
} from "@legion/design/checks/no-raw-colors";
import { designApp } from "../../scripts/design-app";

const SCANNED_FILES = rawColorFiles(designApp).map(
  (file) => [relative(join(import.meta.dir, "../../.."), file), file] as const
);
describe("no raw Tailwind color utilities outside theme/", () => {
  test("scans a non-trivial number of source files", () => {
    const appFiles = inputFileCount(
      designApp,
      SCANNED_FILES.map(([, file]) => file)
    );
    console.log(
      `raw colours: read ${appFiles} app and ${SCANNED_FILES.length - appFiles} shared source files`
    );
    expect(appFiles).toBeGreaterThan(20);
    expect(checkRawColors(designApp)).toEqual([]);
  });
  test.each(SCANNED_FILES)("%s has no raw color utility literal", (_relativePath, file) => {
    expect(rawColorOffenders(readFileSync(file, "utf8"))).toEqual([]);
  });
});
describe("no dynamic Tailwind class construction in classes.ts or shell-classes.ts", () => {
  test("neither module of classes glues a hyphen directly onto a template expression", () => {
    expect(
      classModulePaths(designApp).flatMap((file) =>
        dynamicClassOffenders(readFileSync(file, "utf8")).map((hit) => ({ file, ...hit }))
      )
    ).toEqual([]);
  });
});
