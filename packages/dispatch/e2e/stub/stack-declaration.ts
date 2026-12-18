/** The one reader of a spec file's `@stack` declaration: whether its rows run stubbed or on the
 *  real stack, and why (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 *
 *  A declaration is a JSDoc tag, the last part of the `/**` comment that starts at the file's
 *  first byte: `@stack real` and the server behaviour its rows need, or `@stack stub` and why a
 *  recording or a builder can answer them. Its text runs to the end of the comment. Drop each
 *  line's leading `*`, join the lines, and replace runs of whitespace with one space.
 *  Doc text may stand before the tag.
 *
 *  The `.stub.e2e.ts` suffix is what routes a file to the stubbed layer's projects, `stub` and
 *  `stub-phone`, or `stub-layout` for the layout rows (e2e/playwright.config.ts), so the reader
 *  refuses a choice the name does not agree with, and a file cannot run in one layer while it
 *  declares the other.
 *
 *  `bun e2e/stub/stack-declaration.ts` prints each spec file with its choice and its text as JSON,
 *  each file named from `packages/dispatch`, as `git ls-files 'e2e/*.e2e.ts'` names it. */
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { stubProjectNames, stubSpecs } from "../configurations";
import { sourceFiles } from "../source-files";

export type StackChoice = "real" | "stub";
export type StackDeclaration = { readonly choice: StackChoice; readonly text: string };

/** Read the stack choice and its text from the spec's opening JSDoc, or explain its fault. The
 *  census's `spec-choices` rule reads each spec file with this, as `stackDeclarations` does. */
export function stackDeclaration(
  file: string,
  source: string
): StackDeclaration | { fault: string } {
  const header = /^\/\*\*([\s\S]*?)\*\//.exec(source);
  if (header === null) {
    return { fault: "Start the file with a /** JSDoc comment at the first byte." };
  }
  const body = header[1]
    .split("\n")
    .map((line) => line.replace(/^\s*\*? ?/, "").trimEnd())
    .join(" ")
    .replace(/\s+/g, " ")
    .trim();
  const tags = /(?<=^|\s)@stack(?=\s|$)/g;
  if (tags.exec(body) === null) {
    return { fault: "The header has no @stack tag; add one at the end of the header." };
  }
  const afterTag = body.slice(tags.lastIndex).trimStart();
  if (tags.exec(body) !== null) {
    return { fault: "The header has more than one @stack tag; keep exactly one." };
  }
  const [choice] = afterTag.split(" ", 1);
  if (choice !== "real" && choice !== "stub") {
    return { fault: "The @stack tag must start with the choice real or stub." };
  }
  const text = afterTag.slice(choice.length + 1);
  if (text === "") {
    return {
      fault:
        choice === "real"
          ? "The @stack real tag has no text; name the server behaviour its rows need."
          : "The @stack stub tag has no text; say why a recording or a builder can answer its rows.",
    };
  }
  const stubFile = stubSpecs.test(file);
  if (choice === "real" && stubFile) {
    return {
      fault:
        "The @stack real tag disagrees with .stub.e2e.ts; Playwright routes this name to " +
        `the stubbed layer's projects (${stubProjectNames.join(", ")}).`,
    };
  }
  if (choice === "stub" && !stubFile) {
    return {
      fault:
        "The @stack stub tag needs a .stub.e2e.ts name; Playwright routes this name to " +
        "the real-stack projects.",
    };
  }
  return { choice, text };
}

/** Read every spec's declaration, keyed by path relative to directory, or report all faults. */
export function stackDeclarations(directory: string): Record<string, StackDeclaration> {
  const files = sourceFiles(directory, {
    directory: (name) =>
      name !== "node_modules" && name !== "playwright-report" && name !== "test-results",
    file: (name) => name.endsWith(".e2e.ts"),
  });
  const declarations: Record<string, StackDeclaration> = {};
  const faults: string[] = [];
  for (const file of files) {
    const declaration = stackDeclaration(file, readFileSync(join(directory, file), "utf8"));
    if ("fault" in declaration) faults.push(`  ${file}: ${declaration.fault}`);
    else declarations[file] = declaration;
  }
  if (faults.length > 0) {
    throw new Error(
      "Each spec must declare @stack real <text> or @stack stub <text> in its opening JSDoc:\n" +
        faults.join("\n")
    );
  }
  return declarations;
}

if (import.meta.main) {
  try {
    const declarations = stackDeclarations(fileURLToPath(new URL("..", import.meta.url)));
    const entries = Object.entries(declarations).map(([file, declaration]) => ({
      file: `e2e/${file}`,
      ...declaration,
    }));
    console.log(JSON.stringify(entries, null, 2));
  } catch (error) {
    console.error(error instanceof Error ? error.message : error);
    process.exitCode = 1;
  }
}
