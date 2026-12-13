import { spawnSync } from "node:child_process";
import {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { dirname, extname, isAbsolute, join, resolve } from "node:path";
import { builtStylesheets } from "@legion/design/checks/built-css-tokens";
import { checkClassesInBuildCss } from "@legion/design/checks/classes-in-build-css";
import { checkContrast } from "@legion/design/checks/contrast";
import { findCopies } from "@legion/design/checks/copy-search";
import type { DesignApp, Finding } from "@legion/design/checks/design-app";
import {
  checkFontHash,
  checkFontSourceHash,
  resolveBuiltFont,
} from "@legion/design/checks/font-hash";
import { checkRawColors } from "@legion/design/checks/no-raw-colors";
import { checkOneDefinition } from "@legion/design/checks/one-definition";
import { checkStylesPin } from "@legion/design/checks/styles-pin";
import { checkTextOnBackground } from "@legion/design/checks/text-on-background";
import { checkThemeTokens } from "@legion/design/checks/theme-tokens";
import { LAYOUT_WIDTHS } from "@legion/design/layout/measure";
// Defer browser tooling so importing moduleGraph does not initialize Playwright.
import type { Browser, Locator, Page } from "@playwright/test";
import ts from "typescript";
import { designApp } from "./design-app";
import { consumerFaults, runFaults } from "./faults";

const checkout = resolve(import.meta.dir, "../../..");
const consumer = import.meta.dir;
const dispatch = join(checkout, "packages/dispatch");
const sharedPalette = join(checkout, "packages/design/src/theme/palette.ts");
const productPath =
  /(?:^|\/)(?:packages\/(?:dispatch|envoy|contracts|proof-editor|cipher-client|envoy-client)|cipher)(?:\/|$)/;

function requireThat(ok: unknown, diagnostic: string): asserts ok {
  if (!ok) throw new Error(diagnostic);
}
function command(args: readonly string[], cwd = checkout): string {
  console.log(`COMMAND (${cwd}): ${args.join(" ")}`);
  const result = spawnSync(args[0], args.slice(1), {
    cwd,
    encoding: "utf8",
    maxBuffer: 64 * 1024 * 1024,
  });
  process.stdout.write(result.stdout ?? "");
  process.stderr.write(result.stderr ?? "");
  requireThat(
    result.status === 0,
    `Command exited ${result.status}: ${args.join(" ")} ${result.error ?? ""}`
  );
  return result.stdout;
}
function files(root: string): string[] {
  return readdirSync(root, { withFileTypes: true }).flatMap((entry) => {
    if (["node_modules", ".git", ".jj"].includes(entry.name)) return [];
    const file = join(root, entry.name);
    return entry.isDirectory() ? files(file) : [file];
  });
}

/** Source maps retain Vite's resolved physical dependency paths, including duplicate installs.
 *  The independent build must hold the palette's module: the controls reach only the class
 *  recipes, whose swatches the build drops, so only the consumer's own palette import keeps it. */
export function moduleGraph(built: string, independent: boolean): void {
  const maps = files(built).filter((file) => file.endsWith(".js.map"));
  requireThat(maps.length > 0, `module-graph: ${built} has no JavaScript source maps`);
  const groups = new Map<string, Set<string>>();
  const roots = {
    react: new Set<string>(),
    "react-dom": new Set<string>(),
    "react/jsx-runtime": new Set<string>(),
  };
  let sources = 0;
  let holdsPalette = false;
  for (const map of maps) {
    const data: { sourceRoot?: string; sources: string[] } = JSON.parse(readFileSync(map, "utf8"));
    for (const source of data.sources) {
      // Dispatch rebases maps to the checkout before moving them to source-maps/.
      const file = resolve(independent ? dirname(map) : checkout, data.sourceRoot ?? "", source);
      sources++;
      if (file === sharedPalette) holdsPalette = true;
      if (independent)
        requireThat(
          !productPath.test(file),
          `dependency-closure: forbidden product module ${file}`
        );
      const marker = file.lastIndexOf("/node_modules/");
      if (marker < 0) continue;
      const suffix = file.slice(marker + "/node_modules/".length).split("/");
      const name = suffix[0].startsWith("@") ? suffix.slice(0, 2).join("/") : suffix[0];
      const root = file.slice(0, marker + "/node_modules/".length) + name;
      const members = groups.get(root) ?? new Set<string>();
      members.add(file);
      groups.set(root, members);
      if (name === "react" || name === "react-dom") roots[name].add(root);
      if (
        name === "react" &&
        /\/(?:cjs\/)?react-jsx-runtime(?:\.[^/]*)?\.js$|\/jsx-runtime\.js$/.test(file)
      )
        roots["react/jsx-runtime"].add(root);
    }
  }
  for (const [root, modules] of [...groups].sort())
    console.log(`RESOLVED ${root}: ${[...modules].sort().join(", ")}`);
  for (const [name, resolved] of Object.entries(roots)) {
    requireThat(
      resolved.size === 1,
      `single-react: ${name} resolves to ${resolved.size} roots in ${built}: ${[...resolved].join(", ")}`
    );
    console.log(`single-react: ${built} ${name}: ${[...resolved][0]}`);
  }
  if (independent) {
    requireThat(
      holdsPalette,
      `module-graph: the source maps of ${built} hold no ${sharedPalette}, the module of @legion/design/theme/palette`
    );
    console.log(`module-graph: ${built} holds the shared palette ${sharedPalette}`);
  }
  console.log(
    `module-graph: ${maps.length} maps; ${sources} sources; ${groups.size} dependency roots in ${built}`
  );
}

function moduleGraphs(): void {
  moduleGraph(join(dispatch, "web/dist"), false);
  moduleGraph(designApp.builtDir, true);
}

function dependencyClosure(): void {
  const resolvedFiles = new Set<string>();
  const options: ts.CompilerOptions = {
    moduleResolution: ts.ModuleResolutionKind.Bundler,
    module: ts.ModuleKind.ESNext,
    jsx: ts.JsxEmit.ReactJSX,
  };
  const canonicalName = ts.sys.useCaseSensitiveFileNames
    ? (name: string) => name
    : (name: string) => name.toLowerCase();
  const resolutionCache = ts.createModuleResolutionCache(checkout, canonicalName, options);
  for (const project of [join(consumer, "../tsconfig.json"), join(consumer, "tsconfig.json")]) {
    const listing = command(["bunx", "tsc", "--listFilesOnly", "-p", project]);
    for (const file of listing.split(/\r?\n/).filter((line) => isAbsolute(line))) {
      const physical = realpathSync(file);
      resolvedFiles.add(physical);
      requireThat(
        !productPath.test(physical),
        `dependency-closure: forbidden product module ${physical}`
      );
    }
  }
  // Resolve imports from every owned source, test and script, not only the production entry.
  for (const root of [consumer, join(consumer, "../src"), join(consumer, "../tests")]) {
    for (const file of files(root).filter(
      (path) => /\.[cm]?tsx?$/.test(path) && !path.includes("/dist/")
    )) {
      const parsed = ts.preProcessFile(readFileSync(file, "utf8"), true, true);
      for (const entry of parsed.importedFiles) {
        const target = ts.resolveModuleName(
          entry.fileName,
          file,
          options,
          ts.sys,
          resolutionCache
        ).resolvedModule;
        if (target === undefined) continue; // tsc owns unresolved type/builtin diagnostics.
        const physical = realpathSync(target.resolvedFileName);
        requireThat(
          !productPath.test(physical),
          `dependency-closure: ${file} imports forbidden product module ${physical}`
        );
      }
    }
  }
  console.log(
    `dependency-closure: ${resolvedFiles.size} resolved files; no product-application module`
  );
}

const portable: Record<
  string,
  (app: DesignApp) => readonly Finding[] | Promise<readonly Finding[]>
> = {
  "raw-colours": checkRawColors,
  "theme-tokens": checkThemeTokens,
  contrast: checkContrast,
  "text-on-background": checkTextOnBackground,
  "styles-pin": checkStylesPin,
  "one-definition": checkOneDefinition,
  "built-classes": checkClassesInBuildCss,
  "font-source-hash": checkFontSourceHash,
};
async function findings(
  name: string,
  check: (app: DesignApp) => readonly Finding[] | Promise<readonly Finding[]>
) {
  const result = await check(designApp);
  for (const finding of result) console.error(`${name}: ${finding.file}: ${finding.message}`);
  requireThat(result.length === 0, `${name}: ${result.length} finding(s)`);
}
async function copySearch(app: DesignApp) {
  const result = await findCopies(app);
  for (const finding of result.copies)
    console.error(`copy-search: ${finding.file}: ${finding.message}`);
  console.log(
    `Copy search: read ${result.scannedFiles} files; found ${result.copies.length} copies.`
  );
  requireThat(result.copies.length === 0, `copy-search: ${result.copies.length} copies`);
}

function serve() {
  const types: Record<string, string> = {
    ".html": "text/html",
    ".js": "text/javascript",
    ".css": "text/css",
    ".woff2": "font/woff2",
  };
  return Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const pathname = decodeURIComponent(new URL(request.url).pathname);
      const path = resolve(designApp.builtDir, `.${pathname === "/" ? "/index.html" : pathname}`);
      if (
        !path.startsWith(`${designApp.builtDir}/`) ||
        !existsSync(path) ||
        !statSync(path).isFile()
      )
        return new Response("Not found", { status: 404 });
      return new Response(Bun.file(path), {
        headers: { "Content-Type": types[extname(path)] ?? "application/octet-stream" },
      });
    },
  });
}
async function fontLoad(page: Page, url: string) {
  const { expect } = await import("@playwright/test");
  const font = resolveBuiltFont(designApp.builtDir);
  const responses: { url: string; type: string; status: number }[] = [];
  page.on("response", (response) => {
    if (new URL(response.url()).pathname.endsWith(".woff2"))
      responses.push({
        url: response.url(),
        type: response.headers()["content-type"] ?? "",
        status: response.status(),
      });
  });
  await page.goto(url);
  await expect(page.locator("[data-consumer]")).toBeVisible();
  const loaded = await page
    .evaluate(async () => {
      const faces = await document.fonts.load('400 15px "Dispatch Inter"', "Sample");
      return {
        faces: faces.length,
        loaded: faces.every((face) => face.status === "loaded"),
        family: getComputedStyle(document.querySelector("[data-consumer]") as Element).fontFamily,
      };
    })
    .catch((error: unknown) => {
      throw new Error(`font-load: ${font}: ${String(error)}`);
    });
  requireThat(
    loaded.faces > 0 && loaded.loaded && loaded.family.startsWith('"Dispatch Inter"'),
    `font-load: ${font}: face was not loaded/activated: ${JSON.stringify(loaded)}`
  );
  requireThat(
    responses.length === 1 &&
      responses[0].status === 200 &&
      responses[0].type.startsWith("font/woff2"),
    `font-load: ${font}: expected one WOFF2 fetch, read ${JSON.stringify(responses)}`
  );
  console.log(`font-load: ${font}: ${JSON.stringify({ loaded, responses })}`);
}
async function layout(page: Page, width: number, scheme: string) {
  const { judgeReading, measureSettledPage } = await import("@legion/design/layout/check");
  const reading = await measureSettledPage(page);
  const failures = judgeReading({ route: "consumer", state: scheme, width }, reading, {
    minElements: 50,
  });
  for (const failure of failures) console.error(`layout: ${failure.message}`);
  requireThat(
    failures.length === 0,
    `layout: ${failures.map((failure) => failure.message).join("; ")}`
  );
  console.log(`layout: ${scheme} ${width}: ${JSON.stringify(reading)}`);
}
async function rowInteractions(page: Page) {
  // A module-graph-only import of this driver must not initialize browser tooling.
  const { expect } = await import("@playwright/test");
  const section = page.getByRole("region", { name: "rows family", exact: true });
  const row = section.getByTestId("fragment-row");
  const grid = row.locator(".design-row");
  const selection = row.getByRole("checkbox", { name: "Select sample agent" });
  const toggle = row.getByRole("button", { name: "Sample agent", exact: true });
  const copyID = row.getByRole("button", { name: "Copy sample ID sample-123" });
  const copyTitle = row.getByRole("button", { name: "Copy sample title Sample agent" });
  const roles = row.locator("[data-layout-more]");
  const pin = row.getByRole("button", { name: "Pin sample", exact: true });
  const controls = [
    selection,
    toggle,
    row.getByRole("link", { name: "Live sample" }),
    copyID,
    copyTitle,
    row.getByRole("link", { name: "Sample machine" }),
    roles,
    row.getByRole("button", { name: "Unread 2" }),
    row.getByRole("link", { name: "Needs you 1" }),
    row.getByRole("link", { name: "Waiting on agent 1" }),
    pin,
  ];
  await selection.focus();
  for (let index = 0; index < controls.length; index++) {
    if (index > 0) await page.keyboard.press("Tab");
    await expect(controls[index] as Locator).toBeFocused();
    await expect(controls[index] as Locator).toBeInViewport();
  }
  for (let index = controls.length - 2; index >= 0; index--) {
    await page.keyboard.press("Shift+Tab");
    await expect(controls[index] as Locator).toBeFocused();
  }
  const fault = process.env.DESIGN_ROW_FRAGMENT_FAULT;
  if (fault !== undefined) {
    requireThat(
      ["copy-outside", "copy-overlap", "field-owner", "field-overlap"].includes(fault),
      `Unknown DESIGN_ROW_FRAGMENT_FAULT: ${fault}`
    );
    await grid.evaluate((grid, fault) => {
      const copy = grid.querySelector<HTMLElement>('[data-row-fragment="copy-id"]');
      const title = grid.querySelector<HTMLElement>('[data-row-fragment="copy-title"]');
      const activity = grid.querySelector<HTMLElement>("[data-consumer-row-activity]");
      if (!copy || !title || !activity) throw new Error("Missing consumer fragment fault target");
      if (fault === "copy-outside") copy.style.gridColumn = "1";
      if (fault === "copy-overlap") title.style.gridColumn = getComputedStyle(copy).gridColumn;
      if (fault === "field-owner") copy.append(activity);
      if (fault === "field-overlap") {
        const from = activity.getBoundingClientRect();
        const to = copy.getBoundingClientRect();
        activity.style.transform = `translate(${to.x - from.x}px, ${to.y - from.y}px)`;
      }
    }, fault);
  }
  const geometry = async (target = grid) => {
    const reading = await target.evaluate((grid) => {
      const origin = grid.getBoundingClientRect();
      const rect = (element: Element) => {
        const box = element.getBoundingClientRect();
        return { x: box.x - origin.x, y: box.y - origin.y, width: box.width, height: box.height };
      };
      const fragments = [...grid.querySelectorAll<HTMLElement>(":scope > [data-row-fragment]")];
      const parts = fragments.map((fragment) => ({
        id: fragment.dataset.rowFragment,
        part: fragment.dataset.rowPart,
        index: Number(fragment.dataset.rowFragmentIndex),
        box: rect(fragment),
        controls: [
          ...fragment.querySelectorAll<HTMLElement>(
            'button, a[href], input:not([type="hidden"]):not([aria-hidden="true"]), label, [data-consumer-row-activity]'
          ),
        ]
          .filter((element) => {
            const style = getComputedStyle(element);
            const box = element.getBoundingClientRect();
            return (
              style.display !== "none" &&
              style.visibility !== "hidden" &&
              box.width > 0 &&
              box.height > 0
            );
          })
          .map((element) => ({
            name: element.getAttribute("aria-label") ?? element.innerText,
            box: rect(element),
          })),
      }));
      const style = getComputedStyle(grid);
      const columns = [...style.gridTemplateColumns.matchAll(/([\d.]+)px/gu)].map((match) =>
        Number(match[1])
      );
      const rows = [...style.gridTemplateRows.matchAll(/([\d.]+)px/gu)].map((match) =>
        Number(match[1])
      );
      return {
        parts,
        columns,
        rows,
        box: rect(grid),
        gap: Number.parseFloat(style.columnGap),
        rowGap: Number.parseFloat(style.rowGap),
        activityOwner: grid
          .querySelector("[data-consumer-row-activity]")
          ?.closest("[data-row-fragment]")
          ?.getAttribute("data-row-fragment"),
      };
    });
    console.log(`row-fragments: ${JSON.stringify(reading)}`);
    const contains = (
      outer: { x: number; y: number; width: number; height: number },
      inner: { x: number; y: number; width: number; height: number }
    ) =>
      inner.x >= outer.x - 1 &&
      inner.y >= outer.y - 1 &&
      inner.x + inner.width <= outer.x + outer.width + 1 &&
      inner.y + inner.height <= outer.y + outer.height + 1;
    const overlaps = (
      left: { x: number; y: number; width: number; height: number },
      right: { x: number; y: number; width: number; height: number }
    ) =>
      Math.min(left.x + left.width, right.x + right.width) - Math.max(left.x, right.x) > 1 &&
      Math.min(left.y + left.height, right.y + right.height) - Math.max(left.y, right.y) > 1;
    expect(reading.activityOwner, "consumer activity remains attribution, not an action").toBe(
      "activity"
    );
    const actions = reading.parts.filter((part) => part.part === "actions");
    const narrow = reading.columns.length === actions.length + 2;
    expect(reading.columns.length).toBe(actions.length + (narrow ? 2 : 5));
    for (const action of actions) {
      const column = (narrow ? 2 : 5) + action.index;
      const track = {
        x:
          reading.box.x +
          reading.columns.slice(0, column).reduce((sum, value) => sum + value, 0) +
          reading.gap * column,
        y:
          reading.box.y +
          (narrow
            ? reading.rows.slice(0, 4).reduce((sum, value) => sum + value, 0) + reading.rowGap * 4
            : 0),
        width: reading.columns[column] ?? 0,
        height: narrow
          ? (reading.rows[4] ?? 0)
          : reading.rows.slice(0, 2).reduce((sum, value) => sum + value, 0) + reading.rowGap,
      };
      expect(contains(track, action.box), `consumer ${action.id}: actual actions subtrack`).toBe(
        true
      );
    }
    for (let left = 0; left < reading.parts.length; left++) {
      const part = reading.parts[left];
      if (part === undefined) throw new Error("Missing measured row fragment");
      expect(part.box.width).toBeGreaterThan(0);
      expect(part.box.height).toBeGreaterThan(0);
      expect(contains(reading.box, part.box), `consumer ${part.id}: row containment`).toBe(true);
      for (const control of part.controls) {
        expect(
          contains(part.box, control.box),
          `consumer ${part.id}/${control.name}: field containment`
        ).toBe(true);
      }
      for (const other of reading.parts.slice(left + 1)) {
        expect(
          overlaps(part.box, other.box),
          `consumer fragments ${part.id}/${other.id} overlap`
        ).toBe(false);
      }
    }
    return reading;
  };
  const before = await geometry();
  const defaultParts = section.getByTestId("default-row").locator("[data-row-part]");
  const defaultBefore = await defaultParts.evaluateAll((parts) =>
    parts.map((part) => {
      const box = part.getBoundingClientRect();
      const owner = part.parentElement?.getBoundingClientRect();
      if (owner === undefined) throw new Error("Missing default row grid");
      return {
        part: part.getAttribute("data-row-part"),
        x: box.x - owner.x,
        y: box.y - owner.y,
        width: box.width,
        height: box.height,
      };
    })
  );
  await pin.focus();
  await page.keyboard.press("Enter");
  const unpin = row.getByRole("button", { name: "Unpin sample", exact: true });
  await expect(unpin).toHaveAttribute("aria-pressed", "true");
  await expect(section.getByTestId("default-row")).toContainText("Saving…");
  const after = await geometry();
  expect(
    after.parts.map(({ id, part, index, box, controls }) => ({
      id,
      part,
      index,
      box,
      controls: controls.map(({ box }) => box),
    }))
  ).toEqual(
    before.parts.map(({ id, part, index, box, controls }) => ({
      id,
      part,
      index,
      box,
      controls: controls.map(({ box }) => box),
    }))
  );
  const defaultAfter = await defaultParts.evaluateAll((parts) =>
    parts.map((part) => {
      const box = part.getBoundingClientRect();
      const owner = part.parentElement?.getBoundingClientRect();
      if (owner === undefined) throw new Error("Missing default row grid");
      return {
        part: part.getAttribute("data-row-part"),
        x: box.x - owner.x,
        y: box.y - owner.y,
        width: box.width,
        height: box.height,
      };
    })
  );
  for (const [index, part] of defaultBefore.entries()) {
    const next = defaultAfter[index];
    if (next === undefined) throw new Error(`Missing default row part ${part.part}`);
    for (const dimension of ["x", "y", "width", "height"] as const) {
      expect(
        Math.abs(next[dimension] - part[dimension]),
        `default row ${part.part}/${dimension}`
      ).toBeLessThanOrEqual(1);
    }
  }
  await page.evaluate(() => {
    const copied: string[] = [];
    (window as typeof window & { __rowCopies?: string[] }).__rowCopies = copied;
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: {
        writeText: async (value: string) => {
          copied.push(value);
        },
      },
    });
  });
  for (const control of [copyID, copyTitle]) {
    await control.focus();
    await page.keyboard.press("Enter");
  }
  await expect
    .poll(() =>
      page.evaluate(() => (window as typeof window & { __rowCopies?: string[] }).__rowCopies ?? [])
    )
    .toEqual(["sample-123", "Sample agent"]);
  await expect(row.locator("[data-copy-status]")).toHaveCount(0);
  await roles.focus();
  await page.keyboard.press("Enter");
  await expect(row.getByText("observer", { exact: true })).toBeVisible();
  await geometry();
  await page.keyboard.press("Enter");
  await expect(row.getByText("observer", { exact: true })).toHaveCount(0);
  await selection.focus();
  await page.keyboard.press("Space");
  await expect(selection).toBeChecked();
  await toggle.focus();
  await page.keyboard.press("Enter");
  const draft = row.getByRole("textbox", { name: "Sample draft" });
  await draft.fill("Retained consumer draft");
  await toggle.press("Enter");
  await expect(draft).toBeHidden();
  await expect(row.getByRole("link", { name: "Sample machine" })).toBeVisible();
  await toggle.press("Enter");
  await expect(draft).toHaveValue("Retained consumer draft");
  await toggle.press("Enter");
  await section.getByRole("button", { name: "Toggle title copy" }).click();
  await expect(copyTitle).toHaveCount(0);
  await expect(unpin).toHaveAttribute("aria-pressed", "true");
  await geometry();
  await section.getByRole("button", { name: "Toggle title copy" }).click();
  await expect(copyTitle).toBeVisible();
  await geometry();
  await compoundRowInteractions(page, geometry);
}

async function compoundRowInteractions(page: Page, geometry: (grid: Locator) => Promise<unknown>) {
  const { expect } = await import("@playwright/test");
  for (const suppressed of [false, true]) {
    const row = page.getByTestId(suppressed ? "compound-row-suppressed" : "compound-row");
    const grid = row.locator(".design-row");
    const copy = row.getByRole("button", {
      name: "Copy sample document sample/document",
      exact: true,
    });
    const approval = row.getByRole("button", { name: "Approved v1", exact: true });
    const version = row.getByRole("button", { name: /^Sample version Version [12]$/u });
    const diff = row.getByRole("button", { name: "Diff", exact: true });
    const controls = [copy, approval, version, diff];
    const nodes = await Promise.all(controls.map((control) => control.elementHandle()));
    if (nodes.some((node) => node === null)) throw new Error("Missing native compound row control");
    const sameControls = async () => {
      for (const [index, control] of controls.entries()) {
        expect(
          await control.evaluate((element, original) => element === original, nodes[index]),
          `compound control ${index} keeps its native identity`
        ).toBe(true);
      }
    };
    const popup = async (words: string) => {
      const tooltip = page.getByRole("tooltip");
      await expect(tooltip).toHaveText(words);
      const id = await tooltip.getAttribute("id");
      expect(id).not.toBeNull();
      expect((await approval.getAttribute("aria-describedby"))?.split(/\s+/u)).toContain(id);
    };
    const pick = async (value: string) => {
      await version.focus();
      await page.keyboard.press("Enter");
      const search = page.getByRole("combobox", { name: "Search sample versions", exact: true });
      await expect(search).toBeFocused();
      await search.fill(value);
      await expect(
        page.getByRole("option", { name: `Version ${value}`, exact: true })
      ).toBeVisible();
      await page.keyboard.press("Enter");
      await expect(version).toBeFocused();
      await expect(version).toHaveAccessibleName(`Sample version Version ${value}`);
      await sameControls();
      await geometry(grid);
    };
    try {
      await copy.focus();
      for (const control of controls.slice(1)) {
        await page.keyboard.press("Tab");
        await expect(control).toBeFocused();
      }
      await geometry(grid);
      await approval.hover();
      if (suppressed) {
        await page.waitForTimeout(400);
        await expect(page.getByRole("tooltip")).toHaveCount(0);
        await expect(row.locator("[data-consumer-approval-facts]")).toHaveText(
          "Approved version 1; current version 2"
        );
      } else {
        await popup("Approved version 1; current version 2");
      }
      await page.mouse.move(0, 0);
      await expect(page.getByRole("tooltip")).toHaveCount(0);
      await pick("1");
      await page.keyboard.press("Shift+Tab");
      await expect(approval).toBeFocused();
      await page.waitForTimeout(400);
      await expect(page.getByRole("tooltip")).toHaveCount(0);
      await expect(approval).not.toHaveAttribute("aria-describedby");
      await pick("2");
      await page.keyboard.press("Shift+Tab");
      await expect(approval).toBeFocused();
      if (suppressed) {
        await page.waitForTimeout(400);
        await expect(page.getByRole("tooltip")).toHaveCount(0);
        await expect(row.locator("[data-consumer-approval-facts]")).toHaveText(
          "Approved version 1; current version 2"
        );
      } else {
        await popup("Approved version 1; current version 2");
      }
      await page.keyboard.press("Enter");
      const dialog = page.getByRole("dialog", { name: "Sample reviews", exact: true });
      await expect(dialog).toBeVisible();
      const close = dialog.getByRole("button", { name: "Close sample reviews", exact: true });
      await expect(close).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
      await expect(approval).toBeFocused();
      await sameControls();
      await diff.focus();
      await page.keyboard.press("Enter");
      await expect(diff).toHaveAttribute("aria-pressed", "true");
      const before = await page.evaluate(
        () => (window as typeof window & { __rowCopies?: string[] }).__rowCopies?.length ?? 0
      );
      await copy.focus();
      await page.keyboard.press("Enter");
      await expect
        .poll(() =>
          page.evaluate(
            (from) =>
              (window as typeof window & { __rowCopies?: string[] }).__rowCopies?.slice(from),
            before
          )
        )
        .toEqual(["sample/document"]);
      await sameControls();
      await geometry(grid);
    } finally {
      await Promise.all(nodes.map((node) => node?.dispose()));
    }
  }
}

async function headerInteractions(page: Page) {
  const { expect } = await import("@playwright/test");
  const header = page
    .getByRole("region", { name: "headers family", exact: true })
    .getByTestId("conditional-header");
  const title = header.getByRole("link", { name: "Sample decision", exact: true });
  await header.scrollIntoViewIfNeeded();
  const node = await title.elementHandle();
  if (node === null) throw new Error("The real header title is absent");
  const measure = () =>
    header.evaluate((element) => {
      const box = (target: Element) => {
        const rect = target.getBoundingClientRect();
        return { x: rect.x, y: rect.y, width: rect.width, height: rect.height };
      };
      return {
        frame: box(element),
        places: [...element.querySelectorAll("[data-place]")].map((part) => ({
          place: part.getAttribute("data-place"),
          box: box(part),
        })),
      };
    });
  try {
    const before = await measure();
    await header.getByRole("button", { name: "Keep", exact: true }).click();
    await expect(header.locator('[data-place="status"]')).toHaveText("Kept");
    await expect(header.getByRole("button")).toHaveCount(0);
    await expect(title).toHaveText("Sample decision");
    expect(await title.evaluate((element, original) => element === original, node)).toBe(true);
    const after = await measure();
    expect(after.places.map((part) => part.place)).toEqual(before.places.map((part) => part.place));
    const stable = (left: typeof before.frame, right: typeof before.frame, label: string) => {
      for (const dimension of ["x", "y", "width", "height"] as const) {
        expect(
          Math.abs(right[dimension] - left[dimension]),
          `${label} ${dimension}`
        ).toBeLessThanOrEqual(1);
      }
    };
    stable(before.frame, after.frame, "header after its completion removes actions");
    for (const [index, part] of before.places.entries()) {
      const next = after.places[index];
      if (next === undefined) throw new Error(`Header lost its ${part.place} place`);
      stable(part.box, next.box, `header ${part.place} after actions disappear`);
    }
  } finally {
    await node.dispose();
  }
}

async function interactions(page: Page) {
  const { expect } = await import("@playwright/test");
  const section = (name: string) =>
    page.getByRole("region", { name: `${name} family`, exact: true });
  const table = section("tables");
  const cells = table.locator("tbody tr[data-sample-row] td");
  await expect(cells).toHaveText(["Beta", "Alpha", "Gamma"]);
  await table.getByRole("searchbox", { name: "Table search" }).fill("bet");
  await expect(cells).toHaveText(["Beta"]);
  await table.getByRole("searchbox").fill("");
  await table.getByRole("button", { name: "Table category", exact: true }).click();
  await page.getByRole("option", { name: "Blue", exact: true }).click();
  await expect(cells).toHaveText(["Beta"]);
  await page.keyboard.press("Escape");
  await table.getByRole("button", { name: /Table category/ }).click();
  await page.getByRole("option", { name: "Blue", exact: true }).click();
  await page.keyboard.press("Escape");
  await table.getByRole("button", { name: /Name/ }).click();
  await expect(cells).toHaveText(["Alpha", "Beta", "Gamma"]);
  await table.getByRole("button", { name: /^Rows per page/ }).click();
  await page.getByRole("option", { name: "2 per page", exact: true }).click();
  await expect(cells).toHaveText(["Alpha", "Beta"]);
  await table.getByRole("button", { name: "Next ›" }).click();
  await expect(cells).toHaveText(["Gamma"]);
  const pager = section("pager");
  await pager.getByRole("button", { name: "Next ›" }).click();
  await expect(pager.getByRole("status")).toHaveText("Gamma");
  const tabs = section("tabs");
  await tabs.getByRole("tab", { name: "Overview" }).focus();
  await page.keyboard.press("ArrowRight");
  await expect(tabs.getByRole("tab", { name: "History" })).toBeFocused();
  await expect(tabs.getByRole("tabpanel")).toHaveText("Past samples");
  await section("search").getByRole("searchbox").fill("bet");
  await expect(section("search").getByRole("listitem")).toHaveText("Beta");
  await section("filters").getByRole("button", { name: "Category", exact: true }).click();
  await page.getByRole("option", { name: "Blue", exact: true }).click();
  await expect(section("filters").getByRole("listitem")).toHaveText("Beta");
  await page.keyboard.press("Escape");
  await section("segmented").getByRole("button", { name: "Compact", exact: true }).click();
  await expect(section("segmented").getByRole("status")).toHaveText("Compact samples");
  await section("chips").getByRole("button", { name: "Remove Blue filter" }).click();
  await expect(section("chips").getByRole("status")).toHaveText("No filters");
  await section("badges").getByRole("button", { name: "Resolve one" }).click();
  await expect(section("badges").getByRole("status")).toHaveText("2");
  await section("buttons").getByRole("button", { name: "Run sample", exact: true }).click();
  const refused = section("buttons").getByRole("button", { name: "Unavailable action" });
  await expect(refused).toHaveAttribute("aria-disabled", "true");
  await expect(refused).toHaveAccessibleDescription("No sample is selected.");
  // Playwright treats aria-disabled as disabled: DOM click exercises the refusal handler itself.
  await refused.evaluate((element: HTMLButtonElement) => element.click());
  await expect(section("buttons").getByRole("status")).toHaveText("Ran 1 sample");
  await section("selection").getByRole("checkbox", { name: "Select Alpha" }).check();
  await expect(section("selection").getByRole("toolbar")).toContainText("1 selected");
  await section("selection").getByRole("button", { name: "Archive selected" }).click();
  await expect(section("selection").getByRole("checkbox", { name: "Select Alpha" })).toHaveCount(0);
  await expect(section("selection").getByRole("toolbar")).toHaveCount(0);
  await expect(section("empty").getByRole("region", { name: "No samples" })).toContainText(
    "No samples match."
  );
  await section("empty").getByRole("button", { name: "Reset filters" }).click();
  await expect(section("empty").getByRole("listitem")).toHaveText("Alpha");
  const trigger = section("dialogs").getByRole("button", { name: "Open confirmation" });
  await trigger.focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("dialog", { name: "Run sample?" });
  await expect(dialog).toHaveAttribute("aria-modal", "true");
  await expect(dialog.getByRole("button", { name: "Confirm run" })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(dialog.getByRole("button", { name: "Cancel", exact: true })).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(trigger).toBeFocused();
  const settingsTrigger = section("dialogs").getByRole("button", { name: "Open settings sample" });
  await page.keyboard.press("Tab");
  await expect(settingsTrigger).toBeFocused();
  await page.keyboard.press("Enter");
  const settings = page.getByRole("dialog", { name: "Sample settings", exact: true });
  const firstSetting = settings.getByRole("button", { name: "First setting", exact: true });
  const summary = settings.locator("summary").filter({ hasText: /^More settings$/ });
  await expect(firstSetting).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(summary).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(firstSetting).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await expect(summary).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await expect(firstSetting).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(settings).toHaveCount(0);
  await expect(settingsTrigger).toBeFocused();
  await rowInteractions(page);
  await headerInteractions(page);
}
async function browserCheck(mode = "browser") {
  const { chromium } = await import("@playwright/test");
  const { pinFontFaces } = await import("@legion/design/layout/check");
  const server = serve();
  let browser: Browser | undefined;
  const evidence = process.env.DESIGN_EVIDENCE_DIR ?? join(designApp.builtDir, "evidence");
  console.log(`STATIC ${designApp.builtDir}: ${server.url}; evidence: ${evidence}`);
  try {
    browser = await chromium.launch({ headless: true });
    mkdirSync(evidence, { recursive: true });
    for (const colorScheme of ["light", "dark"] as const) {
      for (const width of [...new Set([...LAYOUT_WIDTHS, 1024, 390])]) {
        const context = await browser.newContext({
          colorScheme,
          viewport: { width, height: 900 },
        });
        const page = await context.newPage();
        await context.tracing.start({ screenshots: true, snapshots: true });
        try {
          await fontLoad(page, String(server.url));
          if (mode !== "font-load") await pinFontFaces(page);
          if (mode === "browser") await interactions(page);
          if (mode !== "font-load") await layout(page, width, colorScheme);
          console.log(
            `PASS browser ${mode} ${colorScheme} ${width}: all requested assertions completed`
          );
        } finally {
          await page.screenshot({
            path: join(evidence, `${mode}-${colorScheme}-${width}.png`),
            fullPage: true,
          });
          await context.tracing.stop({
            path: join(evidence, `${mode}-${colorScheme}-${width}.zip`),
          });
          console.log(`EVIDENCE ${evidence}: ${mode}-${colorScheme}-${width}.{png,zip}`);
          await context.close();
        }
      }
    }
  } finally {
    await browser?.close();
    await server.stop(true);
  }
}

/** A browser reads the used custom property in each scheme, not an output-file hash. */
async function tokenValues(built: string): Promise<Record<string, string>> {
  const { chromium } = await import("@playwright/test");
  const css = [...builtStylesheets(built)].map(({ text }) => text).join("\n");
  const browser = await chromium.launch({ headless: true });
  const values: Record<string, string> = {};
  try {
    for (const colorScheme of ["light", "dark"] as const) {
      const page = await browser.newPage({ colorScheme });
      await page.setContent(
        '<html><body><div id="probe" style="color:var(--color-root-ink)">Sample</div></body></html>'
      );
      await page.addStyleTag({ content: css });
      values[colorScheme] = await page
        .locator("#probe")
        .evaluate((element) => getComputedStyle(element).color);
      await page.close();
    }
  } finally {
    await browser.close();
  }
  return values;
}
async function snapshotTokens(file: string) {
  writeFileSync(
    file,
    JSON.stringify({
      consumer: await tokenValues(designApp.builtDir),
      dispatch: await tokenValues(join(dispatch, "web/dist")),
    })
  );
}
async function propagation(file: string, stable = false) {
  const before: Record<string, Record<string, string>> = JSON.parse(readFileSync(file, "utf8"));
  for (const [app, built] of [
    ["dispatch", join(dispatch, "web/dist")],
    ["consumer", designApp.builtDir],
  ]) {
    const after = await tokenValues(built);
    for (const scheme of ["light", "dark"]) {
      if (stable)
        requireThat(
          before[app][scheme] === after[scheme],
          `token-stability: ${app} --color-root-ink ${scheme} changed from ${before[app][scheme]} to ${after[scheme]}`
        );
      else
        requireThat(
          before[app][scheme] !== after[scheme],
          `token-propagation: ${app} --color-root-ink ${scheme} emitted value stayed ${after[scheme]}`
        );
    }
    console.log(
      `token-propagation: ${app} --color-root-ink ${JSON.stringify(before[app])} -> ${JSON.stringify(after)}`
    );
  }
}

async function run(withFaults: boolean) {
  const completed: string[] = [];
  const step = async (name: string, action: () => unknown | Promise<unknown>) => {
    await action();
    completed.push(name);
    console.log(`PASS step ${name}`);
  };
  await step("frozen-install", () => command(["bun", "install", "--frozen-lockfile"]));
  await step("build-dispatch", () => command(["bun", "run", "build:web"], dispatch));
  await step("build-consumer", () => command(["bun", "run", "build"], consumer));
  await step("module-graphs", moduleGraphs);
  await step("dependency-closure", dependencyClosure);
  for (const [name, check] of Object.entries(portable))
    await step(name, () => findings(name, check));
  await step("font-hash", () =>
    console.log(JSON.stringify(checkFontHash({ built: designApp.builtDir })))
  );
  await step("copy-search-dispatch", () => command(["bun", "run", "copy-search"], dispatch));
  await step("copy-search-consumer", () => copySearch(designApp));
  await step("static-server-and-browser", () => browserCheck());
  let faults = 0;
  if (withFaults) {
    await runFaults();
    faults = consumerFaults.length;
  }
  console.log(
    `PASS consumer driver: ${completed.join(", ")}; ${faults} planted faults refused: ${withFaults ? consumerFaults.map((fault) => fault.name).join(", ") : "none"}; no skipped steps`
  );
}

if (import.meta.main) {
  try {
    const [mode, argument] = process.argv.slice(2);
    if (mode === "--check") {
      if (argument === "dependencies") dependencyClosure();
      else if (argument === "module-graphs") moduleGraphs();
      else if (argument === "copy-search") await copySearch(designApp);
      else if (argument === "font-hash")
        console.log(JSON.stringify(checkFontHash({ built: designApp.builtDir })));
      else if (["browser", "layout", "font-load"].includes(argument)) await browserCheck(argument);
      else if (argument === "token-propagation") await propagation(process.argv[4]);
      else if (argument === "token-stability") await propagation(process.argv[4], true);
      else if (argument === "snapshot-tokens") await snapshotTokens(process.argv[4]);
      else if (argument in portable) await findings(argument, portable[argument]);
      else throw new Error(`Unknown consumer check: ${argument}`);
    } else {
      requireThat(mode === undefined || mode === "--faults", "usage: run-driver.sh [--faults]");
      await run(mode === "--faults");
    }
  } catch (error) {
    console.error(String(error));
    process.exitCode = 1;
  }
}
