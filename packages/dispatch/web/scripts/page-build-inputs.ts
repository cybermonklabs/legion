/**
 * What Vite's build of the page reads, for .github/scripts/check-image-build-inputs.sh, which
 * holds the listener image's web step (`bun run build:web` in packages/envoy/docker/Dockerfile)
 * to the COPY lines above it. Its table, .github/scripts/image_build_entries.py, names
 * `pageBuildInputs` as a reported build: the check calls it with a scratch directory, and it
 * builds the page there and returns the absolute path of every file the build read.
 * `bun web/scripts/page-build-inputs.ts <scratch dir>`, from packages/dispatch, builds the page
 * into that directory and prints the same files the check reads, relative to the repository root.
 *
 * Bun's bundler follows the page's modules from web/src/main.tsx as Vite does, with the target and
 * the `bun` condition the table's other web rows give `bun build`, but Bun's CSS bundler refuses
 * web/src/styles.css: Bun takes an `@import` only before every other rule but `@charset` and
 * `@layer`, and styles.css imports each shared part of the design package where its rules stand in
 * Dispatch's cascade, since Tailwind puts each imported sheet in the place of its `@import`. So Bun
 * parses no style sheet here: a plugin hands Bun each one as an empty module and keeps its path.
 * Each sheet is then read as Tailwind reads it, through `stylesheetFiles`: its walk follows the
 * sheet's `@import`s wherever they stand, a relative one from the importing sheet's directory and a
 * `@legion/design/...` one through that package's exports, and names every sheet it opens, one that
 * holds nothing but imports among them. An import the walk does not follow throws, naming the
 * import and its sheet, so the check calls what the step reads unknown rather than missing a file;
 * only Tailwind's own sheet (`tailwindcss`) passes, since it resolves into node_modules, which the
 * check leaves out. Each `url()` of every sheet reached, read from its whole text with its comments
 * out, names a file in that sheet's own directory, as Tailwind rebases a `url()` of an imported
 * sheet before Vite resolves it. A build that fails throws with its logs, so it returns no partial
 * trace.
 */

import { readFileSync, realpathSync, statSync } from "node:fs";
import { dirname, relative, resolve, sep } from "node:path";
import { withoutComments } from "@legion/design/checks/css-source";
import { stylesheetFiles } from "@legion/design/checks/stylesheet-sources";

const ENTRY = resolve(import.meta.dir, "..", "src", "main.tsx");

/** The one import a sheet may leave unfollowed: Tailwind's own sheet, which resolves into
 *  node_modules. */
const TAILWIND = "tailwindcss";

/** A style sheet's `url(…)`, with its address quoted or bare. */
const URL_FUNCTION = /url\(\s*(?:"([^"]+)"|'([^']+)'|([^\s"')]+))\s*\)/gi;

/** An address that names no file of the repository: one with a scheme (`data:`, `https:`), a
 *  root-relative or protocol-relative one, or a fragment of the document itself. */
const NO_FILE = /^(?:[a-z][a-z\d+.-]*:|\/|#)/i;

/** Builds the page into `outdir` and returns the absolute path of every file the build read: each
 *  module Bun loads from web/src/main.tsx, each style sheet those modules import and every sheet
 *  that one imports, and each file a `url()` of those sheets names. */
export async function pageBuildInputs(outdir: string): Promise<string[]> {
  const sheets = new Set<string>();
  const result = await Bun.build({
    entrypoints: [ENTRY],
    outdir,
    target: "browser",
    conditions: ["bun"],
    metafile: true,
    // Bun's default, written out: a failed build rejects with an AggregateError of its logs, which
    // Bun prints when it ends the process, rather than resolving with `success: false`.
    throw: true,
    plugins: [
      {
        name: "style-sheets-unparsed",
        setup(build) {
          build.onLoad({ filter: /\.css$/ }, ({ path }) => {
            sheets.add(path);
            return { contents: "", loader: "js" };
          });
        },
      },
    ],
  });
  if (!result.metafile) throw new Error("Bun.build returned no metafile");
  // The metafile names each module relative to the working directory.
  const read = new Set(Object.keys(result.metafile.inputs).map((input) => resolve(input)));
  for (const sheet of sheets) {
    const { files, unfollowed } = stylesheetFiles(sheet);
    for (const { specifier, from } of unfollowed) {
      if (specifier !== TAILWIND) {
        throw new Error(
          `${from} imports "${specifier}", which this trace does not follow, so what the page's build reads is unknown`
        );
      }
    }
    for (const file of files) {
      read.add(file);
      const text = withoutComments(readFileSync(file, "utf8"));
      for (const [, double, single, bare] of text.matchAll(URL_FUNCTION)) {
        const address = double ?? single ?? bare;
        if (NO_FILE.test(address)) continue;
        read.add(resolve(dirname(file), address.replace(/[?#].*$/, "")));
      }
    }
  }
  return [...read];
}

// The command: it prints, sorted and one per line, the files the check keeps of what
// `pageBuildInputs` returns (`kept` in .github/scripts/check-image-build-inputs.sh), each a file
// inside the repository and outside node_modules, by its real path relative to the repository's
// root.
if (import.meta.main) {
  const [outdir] = process.argv.slice(2);
  if (outdir === undefined) {
    console.error("usage: bun web/scripts/page-build-inputs.ts <scratch dir>");
    process.exit(2);
  }
  let read: string[];
  try {
    read = await pageBuildInputs(resolve(outdir));
  } catch (error) {
    // A failed build's AggregateError says only that the build failed; its errors are its logs.
    const messages = error instanceof AggregateError ? [error, ...error.errors] : [error];
    for (const message of messages) {
      console.error(message instanceof Error ? message.message : String(message));
    }
    process.exit(1);
  }
  const repo = resolve(import.meta.dir, "..", "..", "..", "..");
  const files = new Set<string>();
  for (const file of read) {
    if (!statSync(file, { throwIfNoEntry: false })?.isFile()) continue;
    const path = relative(repo, realpathSync(file));
    if (path.startsWith("..") || path.split(sep).includes("node_modules")) continue;
    files.add(path);
  }
  for (const file of [...files].sort()) console.log(file);
}
