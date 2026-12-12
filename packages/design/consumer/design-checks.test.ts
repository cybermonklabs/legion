import { expect, test } from "bun:test";
import { cpSync, mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join, relative } from "node:path";
import { checkContrast } from "@legion/design/checks/contrast";
import { findCopies } from "@legion/design/checks/copy-search";
import type { DesignApp } from "@legion/design/checks/design-app";
import { checkFontSourceHash } from "@legion/design/checks/font-hash";
import { checkRawColors } from "@legion/design/checks/no-raw-colors";
import { checkOneDefinition } from "@legion/design/checks/one-definition";
import { checkStylesPin } from "@legion/design/checks/styles-pin";
import { checkTextOnBackground } from "@legion/design/checks/text-on-background";
import { checkThemeTokens } from "@legion/design/checks/theme-tokens";
import { CONTRAST_CHECKS } from "@legion/design/theme/classes";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { designApp } from "./design-app";
import { moduleGraph } from "./driver";

const scratch = temporaryDirectories("consumer-check-faults");
type Finding = { readonly file: string; readonly message: string };
type Check = (app: DesignApp) => readonly Finding[] | Promise<readonly Finding[]>;
type FixtureApp = Omit<DesignApp, "classModules"> & { classModules: string[] };
function copyApp(): FixtureApp {
  const root = scratch();
  symlinkSync(join(import.meta.dir, "node_modules"), join(root, "node_modules"), "dir");
  const relocate = (path: string) => join(root, relative(import.meta.dir, path));
  for (const source of designApp.sourceRoots) cpSync(source, relocate(source), { recursive: true });
  const stylesheet = relocate(designApp.stylesheet);
  mkdirSync(dirname(stylesheet), { recursive: true });
  writeFileSync(stylesheet, readFileSync(designApp.stylesheet));
  for (const file of designApp.classModules) {
    mkdirSync(dirname(relocate(file)), { recursive: true });
    writeFileSync(relocate(file), readFileSync(file));
  }
  return {
    ...designApp,
    sourceRoots: designApp.sourceRoots.map(relocate),
    stylesheet,
    assetRoots: designApp.assetRoots.map(relocate),
    classModules: designApp.classModules.map(relocate),
    local: [],
  };
}
function plant(app: DesignApp, file: string, body: string): string {
  const path = join(app.sourceRoots[0], file);
  mkdirSync(dirname(path), { recursive: true });
  writeFileSync(path, body);
  return path;
}
const checks: readonly {
  category: string;
  check: Check;
  plant: (app: FixtureApp) => string;
  diagnostic: RegExp;
}[] = [
  {
    category: "raw colours",
    check: checkRawColors,
    plant: (app) =>
      plant(app, "raw-fault.tsx", 'export const RawFault = () => <div className="bg-white" />;'),
    diagnostic: /bg-white/,
  },
  {
    category: "tokens",
    check: checkThemeTokens,
    plant: (app) =>
      plant(
        app,
        "token-fault.tsx",
        'export const TokenFault = () => <div className="dark:bg-surface" />;'
      ),
    diagnostic: /dark:bg-surface/,
  },
  {
    category: "contrast",
    check: checkContrast,
    plant: (app) => {
      const file = plant(
        app,
        "theme/contrast-fault.ts",
        'import { pair, registerText } from "@legion/design/theme/classes"; import { WHITE } from "@legion/design/theme/palette"; registerText("planted unreadable pair", pair(WHITE), pair(WHITE));'
      );
      app.classModules.push(file);
      return file;
    },
    diagnostic: /planted unreadable pair.*(?:light|dark)|(?:light|dark).*planted unreadable pair/s,
  },
  {
    category: "pairing",
    check: checkTextOnBackground,
    plant: (app) =>
      plant(
        app,
        "pair-fault.tsx",
        'import { textSecondaryOnSurface, calloutDangerBg } from "@legion/design/theme/shell-classes"; export const PairFault = () => <div className={calloutDangerBg}><p className={textSecondaryOnSurface}>Unreadable pairing</p></div>;'
      ),
    diagnostic: /unregistered pair textSecondaryOnSurface on calloutDangerBg/,
  },
  {
    category: "stylesheet swatches",
    check: checkStylesPin,
    plant: (app) => {
      writeFileSync(
        app.stylesheet,
        `${readFileSync(app.stylesheet, "utf8")}\n@theme { --color-surface: #ff00ff; }`
      );
      return app.stylesheet;
    },
    diagnostic: /surface/,
  },
  {
    category: "one-definition",
    check: checkOneDefinition,
    plant: (app) =>
      plant(
        app,
        "table-fault.tsx",
        "export const AnotherTable = () => <table><tbody><tr><td>Copy</td></tr></tbody></table>;"
      ),
    diagnostic: /table/i,
  },
  {
    category: "copy search",
    check: async (app) => (await findCopies(app)).copies,
    plant: (app) =>
      plant(
        app,
        "copy-fault.ts",
        'export { StepButton } from "@legion/design/components/StepButton";'
      ),
    diagnostic: /re-export|StepButton/,
  },
  {
    category: "font source hash",
    check: checkFontSourceHash,
    plant: (app) => {
      const file = plant(app, "font-fault.woff2", "wrong subset bytes");
      writeFileSync(
        app.stylesheet,
        `${readFileSync(app.stylesheet, "utf8")}\n@font-face { font-family: Dispatch Inter; src: url(./font-fault.woff2) format("woff2"); }`
      );
      return file;
    },
    diagnostic: /SHA-256|hash/i,
  },
];
for (const { category, check, plant: fault, diagnostic } of checks) {
  test(`the portable ${category} check accepts the consumer roots and refuses a planted consumer fault`, async () => {
    expect(await check(designApp)).toEqual([]);
    const cleanRegistry = [...CONTRAST_CHECKS];
    try {
      const app = copyApp();
      const file = fault(app);
      const findings = await check(app);
      expect(findings).toContainEqual(
        expect.objectContaining({
          ...(category === "contrast" ? {} : { file }),
          message: expect.stringMatching(diagnostic),
        })
      );
      if (category === "contrast") {
        const messages = findings.map(({ message }) => message).join("\n");
        expect(messages).toContain("light");
        expect(messages).toContain("dark");
      }
    } finally {
      CONTRAST_CHECKS.splice(0, CONTRAST_CHECKS.length, ...cleanRegistry);
    }
  });
}

test("the consumer copy search refuses StepButton copied under a new exported name", async () => {
  const app = copyApp();
  const source = readFileSync(join(import.meta.dir, "../src/components/StepButton.tsx"), "utf8");
  const file = plant(app, "renamed-step.tsx", source.replaceAll("StepButton", "DifferentButton"));
  expect((await findCopies(app)).copies).toContainEqual(
    expect.objectContaining({
      kind: "structural",
      file,
      original: expect.stringContaining("StepButton.tsx"),
    })
  );
});

// The package's own rule (packages/design/AGENTS.md, "Code") names the product code the package
// imports none of: Dispatch, Envoy and Cipher, and their clients @legion/cipher-client and
// @legion/envoy-client. The driver's module-graph read of an independent build must refuse a
// module of each, as it refuses a Dispatch module.
test.each([
  ["a Dispatch module", "packages/dispatch/web/src/lib/issue-key.ts"],
  ["a module of Cipher's client", "packages/cipher-client/src/error-text.ts"],
  ["a module of Envoy's client", "packages/envoy-client/src/actor-text.ts"],
] as const)("the independent build's module graph refuses %s: %s", (_, module) => {
  const built = scratch();
  const root = scratch();
  const react = join(root, "node_modules/react");
  const sources = [
    join(react, "index.js"),
    join(react, "cjs/react-jsx-runtime.production.js"),
    join(root, "node_modules/react-dom/index.js"),
    join(root, module),
  ];
  writeFileSync(join(built, "index.js.map"), JSON.stringify({ version: 3, sources }));
  expect(() => moduleGraph(built, true)).toThrow(/dependency-closure: forbidden product module/);
});
