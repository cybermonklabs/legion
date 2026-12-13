import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { classStringsOf } from "@legion/design/checks/class-strings";
import { appSourceFiles, branchesOf, inputFileCount } from "@legion/design/checks/design-app";
import { checkTextOnBackground, createTextCheck } from "@legion/design/checks/text-on-background";
import * as classes from "@legion/design/theme/classes";
import * as shellClasses from "@legion/design/theme/shell-classes";
import { designApp } from "../../scripts/design-app";
import * as classesFeature from "./classes";
import * as shellClassesFeature from "./shell-classes";

const classesAll = { ...classes, ...classesFeature };
const shellClassesAll = { ...shellClasses, ...shellClassesFeature };
const SHELL_CLASS_FUNCTION_BRANCHES = branchesOf(designApp);
const {
  bgComposites,
  textComposites,
  classifyComposite,
  scanFile,
  findOffenders,
  oneColourScan,
  describeElement,
  conflictsOf,
  tokensOf,
  describeConflict,
} = await createTextCheck(designApp);

const componentFiles = appSourceFiles(designApp).filter((file) => file.endsWith(".tsx"));
const offenders = componentFiles.flatMap((file) =>
  findOffenders(file, scanFile(file, readFileSync(file, "utf8")))
);

test("reads a sheet role through the swatch pair declared by THEME_COLORS", () => {
  const expected = {
    bg: { dark: "sheet-primary", light: "sheet-primary" },
    text: { dark: "white", light: "white" },
  };
  expect(classifyComposite(shellClasses.primaryButtonBg)).toEqual(expected);
  expect(bgComposites.get("primaryButtonBg")).toEqual(expected.bg);
  expect(textComposites.get("primaryButtonBg")).toEqual(expected.text);
});

test("refuses a bg-/text- colour utility that names no declared colour token", () => {
  // A Tailwind shade, at rest and under a variant, is a colour no swatch pair of the tables says;
  // so is a token of `styles.css` that neither table holds (`root-ink` is a rule's own).
  expect(() => classifyComposite("bg-slate-50 text-ink-primary")).toThrow(
    `"bg-slate-50" of the theme's class string "bg-slate-50 text-ink-primary" names no token`
  );
  expect(() => classifyComposite("text-ink-primary hover:text-sky-700")).toThrow(
    `"hover:text-sky-700" of the theme's class string`
  );
  expect(() => classifyComposite("text-root-ink")).toThrow(`"text-root-ink" of the theme's`);
  // A tint, a keyword, an opacity, a variant and a utility that sets no colour give no resting
  // colour, and no error.
  expect(
    classifyComposite(
      "bg-details-scrim text-transparent bg-backdrop/40 hover:bg-surface-muted text-sm bg-[linear-gradient(transparent,var(--color-bg)_8px)]"
    )
  ).toEqual({});
});

describe("every text-on-background composition with a statically resolvable background is registered", () => {
  test("scans a non-trivial number of components", () => {
    expect(inputFileCount(designApp, componentFiles)).toBeGreaterThan(20);
  });
  test("no component composes a text role onto a background role the contrast table doesn't cover", () => {
    expect(offenders).toEqual([]);
  });
});

test("a template-literal export of the theme's modules of classes is classified and its pairs are checked", () => {
  expect(shellClasses.kbdHint).toBe("bg-surface-muted text-ink-muted-strong");
  expect(classes.primaryButton).toContain(shellClasses.primaryButtonBg);
  expect(bgComposites.get("kbdHint")).toEqual({
    dark: "sheet-surface-hover-dark",
    light: "sheet-surface-hover-light",
  });
  expect(textComposites.get("kbdHint")).toEqual({
    dark: "sheet-text-muted-dark",
    light: "sheet-text-muted-light",
  });
  expect(bgComposites.get("primaryButton")).toEqual({
    dark: "sheet-primary",
    light: "sheet-primary",
  });
  expect(textComposites.get("primaryButton")).toEqual({ dark: "white", light: "white" });

  // Shared muted aliases have the same registered pair; primary fill and the fixed-dark rail do not.
  const file = "controls.tsx";
  const findings = scanFile(
    file,
    [
      "<>",
      "  <kbd className={kbdHint}><span className={textMutedOnSurface} /></kbd>",
      "  <button className={primaryButton}><span className={textMutedOnSurface} /></button>",
      "  <div className={surfaceMutedBg}><span className={textMutedOnSurface} /></div>",
      "  <div className={railBg}><span className={textMutedOnSurface} /></div>",
      "</>",
    ].join("\n")
  );
  expect(findings).toContainEqual({
    bgIdentifiers: ["kbdHint"],
    line: 2,
    textIdentifier: "kbdHint",
  });
  expect(findings).toContainEqual({
    bgIdentifiers: ["primaryButton"],
    line: 3,
    textIdentifier: "primaryButton",
  });
  expect(findOffenders(file, findings)).toEqual([
    { bgIdentifier: "primaryButton", file, line: 3, textIdentifier: "textMutedOnSurface" },
    { bgIdentifier: "railBg", file, line: 5, textIdentifier: "textMutedOnSurface" },
  ]);
});

test("no element composes two distinct colour utilities of one property under one variant chain", () => {
  const files = componentFiles;
  let classNames = 0;
  const elements: Parameters<typeof describeElement>[0][] = [];
  for (const path of files) {
    const scan = oneColourScan(path, readFileSync(path, "utf8"));
    classNames += scan.classNames;
    elements.push(...scan.elements);
  }
  const themeStrings = [
    ...classStringsOf(shellClassesAll, SHELL_CLASS_FUNCTION_BRANCHES).map(
      ([path, value]): [string, string] => [`theme/shell-classes.ts ${path}`, value]
    ),
    ...classStringsOf(classesAll).map(([path, value]): [string, string] => [
      `theme/classes.ts ${path}`,
      value,
    ]),
  ];
  const themeConflicts = themeStrings.flatMap(([path, classString]) =>
    conflictsOf({ keys: new Map(), pieces: tokensOf(classString) }).map(
      (conflict) => `${path}: ${describeConflict(conflict)}`
    )
  );
  console.log(
    `one colour per property: read ${files.length} .tsx files and ${classNames} className values, and ${themeStrings.length} class strings of the modules of classes`
  );
  expect(files.length).toBeGreaterThan(0);
  expect(classNames).toBeGreaterThan(0);
  expect(themeStrings.length).toBeGreaterThan(0);
  expect([...elements.map(describeElement), ...themeConflicts]).toEqual([]);
});
describe("the one-colour-per-property scan", () => {
  const imports = [
    'import { controlHoverBorder, selectedCardBorder } from "../../theme/classes";',
    'import { borderDefault, borderStrong, card, surfaceMutedBg, textMutedOnSurface } from "../../theme/shell-classes";',
  ].join("\n");

  const scanOf = (body: string) =>
    oneColourScan("features/fixture/Planted.tsx", `${imports}\n${body}\n`);

  test("refuses two utilities written inline for one property, naming both", () => {
    const scan = scanOf(
      'export function PlantedPair() { return <div className="border-border border-border-strong" />; }'
    );
    expect(scan.elements.map(describeElement)).toEqual([
      "features/fixture/Planted.tsx:3: border-color under no variant: border-border gives border-border, border-border-strong gives border-border-strong",
    ]);
  });
});

test("Dispatch passes the portable text/background check", async () => {
  expect(await checkTextOnBackground(designApp)).toEqual([]);
});
