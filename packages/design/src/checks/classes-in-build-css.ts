import { join } from "node:path";
import { builtStylesheets, rootTokenNames, themeTokenDeclarations } from "./built-css-tokens";
import { classStringsOf } from "./class-strings";
import { classSelectorNames } from "./css-source";
import {
  branchesOf,
  classModules,
  type DesignApp,
  designAppFromArgs,
  type Finding,
} from "./design-app";
import { stylesheetSources } from "./stylesheet-sources";

export async function collectClassTokens(app: DesignApp): Promise<Set<string>> {
  const tokens = new Set<string>();
  const branches = branchesOf(app);
  for (const { values } of await classModules(app))
    for (const [, text] of classStringsOf(values, branches))
      for (const token of text.split(/\s+/)) if (token.length > 0) tokens.add(token);
  return tokens;
}

export async function checkClassesInBuildCss(app: DesignApp): Promise<Finding[]> {
  const index = join(app.builtDir, "index.html");
  const sheets = [...builtStylesheets(app.builtDir)];
  if (sheets.length === 0) throw new Error(`${index} links no stylesheet.`);
  const css = sheets.map(({ text }) => text).join("\n");
  const emitted = classSelectorNames(css);
  const tokens = await collectClassTokens(app);
  const findings: Finding[] = [];
  if (app.minimums.classes !== undefined && tokens.size <= app.minimums.classes)
    findings.push({
      file: index,
      message: `Expected more than ${app.minimums.classes} class tokens; read ${tokens.size}.`,
    });
  for (const token of [...tokens].sort())
    if (!emitted.has(token))
      findings.push({ file: index, message: `"${token}" has no rule in the built stylesheet.` });
  const light = new Set<string>();
  const dark = new Set<string>();
  for (const { text } of stylesheetSources(app.stylesheet))
    for (const { block, property } of themeTokenDeclarations(text))
      (block === "dark :root" ? dark : light).add(property);
  const built = rootTokenNames(css);
  for (const token of light)
    if (!built.light.has(token))
      findings.push({
        file: index,
        message: `${token}, of a @theme block, is not in the built @layer theme`,
      });
  for (const token of dark)
    if (!built.dark.has(token))
      findings.push({
        file: index,
        message: `${token}, of the dark scheme's :root, is not in the built dark scheme`,
      });
  console.log(
    `Checked ${tokens.size} class tokens, ${light.size} light and ${dark.size} dark colour tokens across ${sheets.length} linked stylesheet(s).`
  );
  return findings;
}

if (import.meta.main) {
  try {
    const findings = await checkClassesInBuildCss(await designAppFromArgs("classes-in-build-css"));
    for (const finding of findings) console.error(`${finding.file}: ${finding.message}`);
    if (findings.length > 0) process.exitCode = 1;
  } catch (error) {
    console.error(String(error));
    process.exitCode = 1;
  }
}
