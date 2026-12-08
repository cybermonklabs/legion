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
const WEB_SRC_ROOT = designApp.sourceRoots[0];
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
const componentSources = (_root: string) => componentFiles;
const offenders = componentFiles.flatMap((file) =>
  findOffenders(file, scanFile(file, readFileSync(file, "utf8")))
);

test("reads a page token through the swatch pair PAGE_COLORS says it renders", () => {
  // `pageInkFill` is `bg-page-ink text-page-paper`: each token is a name of `PAGE_COLORS`, whose
  // light swatch is the prototype's own and whose dark swatch is a Tailwind shade.
  expect(shellClassesFeature.pageInkFill).toBe("bg-page-ink text-page-paper");
  const expected = {
    bg: { dark: "slate-100", light: "page-ink" },
    text: { dark: "slate-950", light: "page-paper" },
  };
  expect(classifyComposite(shellClassesFeature.pageInkFill)).toEqual(expected);
  expect(bgComposites.get("pageInkFill")).toEqual(expected.bg);
  expect(textComposites.get("pageInkFill")).toEqual(expected.text);
});

test("refuses a bg-/text- colour utility that names no token of THEME_COLORS or PAGE_COLORS", () => {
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
      "bg-details-scrim text-transparent bg-backdrop/40 hover:bg-surface-muted text-sm bg-[linear-gradient(transparent,var(--color-page-paper)_8px)]"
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
  // `kbdHint` interpolates two theme roles, which `THEME_COLORS` reads; `pageHeaderControl` writes
  // page tokens, which `PAGE_COLORS` reads, and interpolates a focus ring, which is no resting
  // colour.
  expect(shellClasses.kbdHint).toBe("bg-surface-muted text-ink-muted-strong");
  expect(classesFeature.pageHeaderControl).toContain(
    "border-page-line bg-page-paper text-page-muted"
  );
  expect(classesFeature.pageHeaderControl).toEndWith(shellClasses.focusVisibleRing);
  expect(bgComposites.get("kbdHint")).toEqual({ dark: "slate-800", light: "slate-100" });
  expect(textComposites.get("kbdHint")).toEqual({ dark: "slate-400", light: "slate-600" });
  expect(bgComposites.get("pageHeaderControl")).toEqual({ dark: "slate-950", light: "page-paper" });
  expect(textComposites.get("pageHeaderControl")).toEqual({
    dark: "slate-300",
    light: "page-muted",
  });

  // Each resting pair is registered. The inherited muted text of a different surface is not.
  const file = "controls.tsx";
  const findings = scanFile(
    file,
    [
      "<>",
      "  <kbd className={kbdHint}><span className={textMutedOnSurface} /></kbd>",
      "  <button className={pageHeaderControl}><span className={textMutedOnSurface} /></button>",
      "  <div className={surfaceMutedBg}><span className={textMutedOnSurface} /></div>",
      "</>",
    ].join("\n")
  );
  expect(findings).toContainEqual({
    bgIdentifiers: ["kbdHint"],
    line: 2,
    textIdentifier: "kbdHint",
  });
  expect(findings).toContainEqual({
    bgIdentifiers: ["pageHeaderControl"],
    line: 3,
    textIdentifier: "pageHeaderControl",
  });
  expect(findOffenders(file, findings)).toEqual([
    { bgIdentifier: "kbdHint", file, line: 2, textIdentifier: "textMutedOnSurface" },
    { bgIdentifier: "pageHeaderControl", file, line: 3, textIdentifier: "textMutedOnSurface" },
    { bgIdentifier: "surfaceMutedBg", file, line: 4, textIdentifier: "textMutedOnSurface" },
  ]);
});

test("no element composes two distinct colour utilities of one property under one variant chain", () => {
  const files = componentSources(WEB_SRC_ROOT);
  let classNames = 0;
  const elements: Parameters<typeof describeElement>[0][] = [];
  for (const path of files) {
    const scan = oneColourScan(path.slice(WEB_SRC_ROOT.length + 1), readFileSync(path, "utf8"));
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
      'export function PlantedPair() { return <div className="border-page-line border-page-hair" />; }'
    );
    expect(scan.elements.map(describeElement)).toEqual([
      "features/fixture/Planted.tsx:3: border-color under no variant: border-page-line gives border-page-line, border-page-hair gives border-page-hair",
    ]);
  });
});

test("Dispatch passes the portable text/background check", async () => {
  expect(await checkTextOnBackground(designApp)).toEqual([]);
});
