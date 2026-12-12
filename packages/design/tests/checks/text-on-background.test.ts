import { describe, expect, test } from "bun:test";
import { appSourceFiles } from "../../src/checks/design-app";
import { checkTextOnBackground, createTextCheck } from "../../src/checks/text-on-background";
import * as shellClasses from "../../src/theme/shell-classes";
import { packageApp } from "./package-app";

const {
  bgComposites,
  textComposites,
  registeredPairs,
  oneColourScan,
  describeElement,
  colourUtility,
} = await createTextCheck(packageApp);

test("classifies a non-trivial number of background and text composites", () => {
  // A regression guard on the classification itself.
  expect(bgComposites.size).toBeGreaterThan(15);
  expect(textComposites.size).toBeGreaterThan(30);
});

test("registers a non-trivial number of contrast checks", () => {
  expect(registeredPairs.size).toBeGreaterThan(20);
});
test("the package registers every resolvable text pair and composes one colour per property", async () => {
  expect(await checkTextOnBackground(packageApp)).toEqual([]);
});
describe("the one-colour-per-property scan", () => {
  const imports = [
    'import { controlHoverBorder, selectedCardBorder } from "@legion/design/theme/classes";',
    'import { borderDefault, borderStrong, card, surfaceMutedBg, textMutedOnSurface } from "@legion/design/theme/shell-classes";',
  ].join("\n");

  const scanOf = (body: string) =>
    oneColourScan("features/fixture/Planted.tsx", `${imports}\n${body}\n`);

  test("reads the two sides of a ternary as two elements, never as one", () => {
    const scan = scanOf(
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
      "export const Row = ({ active }) => <div className={`border ${active ? selectedCardBorder : borderDefault}`} />;"
    );
    expect(scan.classNames).toBe(1);
    expect(scan.elements).toEqual([]);
  });

  test("reads a border width and style beside a border colour as one colour", () => {
    const scan = scanOf(
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
      "export const Box = () => <div className={`border border-dashed ${borderDefault}`} />;"
    );
    expect(scan.elements).toEqual([]);
  });

  test("reads a resting colour and a hover colour as two variant chains", () => {
    const scan = scanOf(
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
      "export const Box = () => <div className={`border ${borderDefault} ${controlHoverBorder}`} />;"
    );
    expect(scan.elements).toEqual([]);
  });

  test("reads the same utility from two exports as one colour", () => {
    // `card` and `borderDefault` give the same border utility, whatever its name.
    const borderOf = (classString: string) =>
      classString
        .split(/\s+/)
        .map(colourUtility)
        .find((colour) => colour?.property === "border-color" && colour.chain === "");
    expect(borderOf(shellClasses.card)).toBeDefined();
    expect(borderOf(shellClasses.card)).toEqual(borderOf(shellClasses.borderDefault));
    const scan = scanOf(
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
      "export const Box = () => <div className={`border ${card} ${borderDefault}`} />;"
    );
    expect(scan.elements).toEqual([]);
  });

  test("refuses two exports that give one property two colours, naming both", () => {
    const scan = scanOf(
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
      "export function PlantedConflict() { return <div className={`${card} ${borderStrong}`} />; }"
    );
    expect(scan.elements.map(({ file, line }) => `${file}:${line}`)).toEqual([
      "features/fixture/Planted.tsx:3",
    ]);
    const [element] = scan.elements.map(describeElement);
    expect(element).toContain("border-color under no variant");
    expect(element).toContain("card gives");
    expect(element).toContain("borderStrong gives");
  });

  test("refuses two colours of one property composed in a local table, naming both exports", () => {
    const scan = scanOf(
      [
        // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
        "const PLANTED_ROWS = { row: `${borderDefault} ${selectedCardBorder}` };",
        "export function PlantedTable() { return <div className={PLANTED_ROWS.row} />; }",
      ].join("\n")
    );
    expect(scan.elements.map(({ line }) => line)).toEqual([4]);
    const [element] = scan.elements.map(describeElement);
    expect(element).toContain("borderDefault (via PLANTED_ROWS.row :3) gives");
    expect(element).toContain("selectedCardBorder (via PLANTED_ROWS.row :3) gives");
  });

  test("reads the fields of a table read at an unknown key from one key at a time", () => {
    const scan = scanOf(
      [
        "const RECIPE = {",
        // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
        "  compact: { head: textMutedOnSurface, sticky: `sticky top-0 ${card}` },",
        // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
        "  roomy: { head: `border-b ${surfaceMutedBg} ${borderDefault}`, sticky: 'sticky top-0' },",
        "};",
        "export function Head({ size }) {",
        "  const recipe = RECIPE[size];",
        // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
        "  return <thead className={`${recipe.sticky} ${RECIPE[size].head}`} />;",
        "}",
        "export function Crossed({ size, other }) {",
        // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
        "  return <thead className={`${RECIPE[size].sticky} ${RECIPE[other].head}`} />;",
        "}",
      ].join("\n")
    );
    // `recipe` and `RECIPE[size]` read one key; `RECIPE[size]` and `RECIPE[other]` may not.
    expect(scan.elements.map(({ line }) => line)).toEqual([12]);
  });

  test("reads a local helper's classes where an element calls it", () => {
    const scan = scanOf(
      [
        "export function List({ rows }) {",
        "  const rowClassName = (active) =>",
        // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
        "    `border-b ${borderDefault} ${active ? `${surfaceMutedBg} ${selectedCardBorder}` : ''}`;",
        "  return rows.map((row) => <button className={rowClassName(row.active)} />);",
        "}",
      ].join("\n")
    );
    expect(scan.elements.map(({ line }) => line)).toEqual([6]);
    const [element] = scan.elements.map(describeElement);
    expect(element).toContain("borderDefault (via rowClassName :4) gives");
    expect(element).toContain("selectedCardBorder (via rowClassName :4) gives");
  });

  test('reads [...].filter(Boolean).join(" ") as the parts side by side', () => {
    const scan = scanOf(
      "export const Box = ({ on }) => <div className={[borderDefault, on && selectedCardBorder].filter(Boolean).join(' ')} />;"
    );
    expect(scan.elements.map(({ line }) => line)).toEqual([3]);
  });
});

test("shared files cannot satisfy an app's component scan minimum", async () => {
  const app = { ...packageApp, sourceRoots: [], minimums: { components: 20 } };
  expect(appSourceFiles(app).filter((file) => file.endsWith(".tsx")).length).toBeGreaterThan(20);
  expect(await checkTextOnBackground(app)).toContainEqual({
    file: packageApp.stylesheet,
    message: "Expected more than 20 components; read 0.",
  });
});
