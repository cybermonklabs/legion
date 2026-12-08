import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { parseArgs } from "node:util";
import { subsetScriptValue } from "../fonts/subset-script";
import { linkedStylesheets } from "./built-css-tokens";
import { ruleDeclarations, topLevelBlocks, withoutComments } from "./css-source";
import type { DesignApp, Finding } from "./design-app";
import { stylesheetSources } from "./stylesheet-sources";

/** Each real font asset named by a face, including minified, unquoted family names. */
function fontAssets(css: string): string[] {
  const assets: string[] = [];
  const visit = (sheet: string): void => {
    for (const { prelude, body } of topLevelBlocks(withoutComments(sheet))) {
      if (prelude !== "@font-face") {
        if (prelude.startsWith("@")) visit(body);
        continue;
      }
      const declarations = new Map(
        ruleDeclarations(body).map(({ property, value }) => [property, value])
      );
      const family = declarations
        .get("font-family")
        ?.trim()
        .replace(/^(["'])(.*)\1$/, "$2");
      if (family !== "Dispatch Inter") continue;
      const source = declarations.get("src") ?? "";
      const asset = /url\(\s*(?:"([^"]+)"|'([^']+)'|([^\s)]+))\s*\)/i.exec(source);
      if (asset === null) throw new Error(`Dispatch Inter face names no font asset: ${source}`);
      assets.push(asset[1] ?? asset[2] ?? asset[3]);
    }
  };
  visit(css);
  return assets;
}

function localAsset(root: string, from: string, asset: string): string {
  if (/^(?:[a-z][a-z\d+.-]*:|\/\/)/i.test(asset))
    throw new Error(`Font asset is no local file: ${asset}`);
  const path = decodeURIComponent(asset.split(/[?#]/)[0]);
  return path.startsWith("/") ? resolve(root, `.${path}`) : resolve(dirname(from), path);
}

export function resolveBuiltFont(builtDir: string): string {
  const index = join(builtDir, "index.html");
  const sheets = linkedStylesheets(readFileSync(index, "utf8"));
  for (const href of sheets) {
    const stylesheet = localAsset(builtDir, index, href);
    const assets = fontAssets(readFileSync(stylesheet, "utf8"));
    if (assets.length > 0) return localAsset(builtDir, stylesheet, assets[0]);
  }
  throw new Error(`${index} links no stylesheet with a Dispatch Inter font face`);
}

export function checkFontHash(input: { file: string } | { built: string }): {
  file: string;
  sha256: string;
} {
  const file = "file" in input ? input.file : resolveBuiltFont(input.built);
  const sha256 = createHash("sha256").update(readFileSync(file)).digest("hex");
  const expected = subsetScriptValue("SUBSET_SHA256");
  if (sha256 !== expected) throw new Error(`${file}: SHA-256 ${sha256}, expected ${expected}`);
  return { file, sha256 };
}

/** Checks every source face, so an additional bad face cannot hide behind the shared one. */
export function checkFontSourceHash(app: DesignApp): Finding[] {
  const findings: Finding[] = [];
  for (const { path, text } of stylesheetSources(app.stylesheet)) {
    for (const asset of fontAssets(text)) {
      const file = localAsset(dirname(app.stylesheet), path, asset);
      try {
        checkFontHash({ file });
      } catch (error) {
        findings.push({ file, message: String(error) });
      }
    }
  }
  return findings;
}

if (import.meta.main) {
  try {
    const { values } = parseArgs({
      options: { file: { type: "string" }, built: { type: "string" } },
      strict: true,
    });
    let result: { file: string; sha256: string };
    if (values.file !== undefined && values.built === undefined) {
      result = checkFontHash({ file: values.file });
    } else if (values.built !== undefined && values.file === undefined) {
      result = checkFontHash({ built: values.built });
    } else {
      throw new Error("Font hash input invariant: pass exactly one of --file or --built.");
    }
    console.log(`${result.file}: SHA-256 ${result.sha256} matches the shared subset.`);
  } catch (error) {
    console.error(String(error));
    process.exitCode = 1;
  }
}
