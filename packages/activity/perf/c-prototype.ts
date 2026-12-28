// The programmatic part of the look check c-prototype: the stylesheet the preview serves holds
// Dispatch's font, and the font file it names is served. A reviewer judges the rest of the check
// (the shell, controls and styles beside Dispatch, with pictures).
//
//   bun perf/c-prototype.ts <origin>           the served stylesheet
//   bun perf/c-prototype.ts --control          a build without Dispatch's stylesheet import
//
// The origin is the preview's HTTPS address on the private network, or http://127.0.0.1:<port>
// on the preview host, where the script sends the probe caller header that the edge would set.
// The control builds the page from this tree with the `@import` of Dispatch's stylesheet left out
// of web/src/styles.css (in memory; no file changes) and runs the same check on its stylesheet,
// which must fail. Exit status: 0 when the check passes (or, with --control, when it fails).
import { mkdtemp, readdir, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { build } from "vite";

// Dispatch's own face for Inter (packages/dispatch/web/src/styles.css).
const dispatchFont = "Dispatch Inter";
const dispatchFontFile = join(
  import.meta.dir,
  "../../dispatch/web/src/fonts/inter/InterVariable-subset.woff2"
);

/** The failures of the font check on one stylesheet; `fetchAsset` reads a file it names. */
async function fontFailures(css: string, fetchAsset: (path: string) => Promise<Uint8Array | null>) {
  const failures: string[] = [];
  const faces = [...css.matchAll(/@font-face\s*{([^}]*)}/g)].map(([, body]) => body ?? "");
  const face = faces.find((body) =>
    new RegExp(`font-family:\\s*["']?${dispatchFont}["']?\\s*;`).test(body)
  );
  if (!face) return [`The stylesheet has no @font-face for "${dispatchFont}".`];
  const source = /url\(["']?([^"')]+\.woff2)["']?\)/.exec(face)?.[1];
  if (!source) return [`The "${dispatchFont}" face names no woff2 file.`];
  const bytes = await fetchAsset(source);
  const expected = new Uint8Array(await Bun.file(dispatchFontFile).arrayBuffer());
  if (!bytes) failures.push(`The font file ${source} is not served.`);
  else if (Buffer.compare(Buffer.from(bytes), Buffer.from(expected)) !== 0) {
    failures.push(`The font file ${source} is not Dispatch's InterVariable-subset.woff2.`);
  }
  // Dispatch applies the face only under html[data-issue-page-drawn], its issue page; its other
  // pages, like these, use the theme's --font-sans. So the check asks for the face and its file.
  return failures;
}

async function served(origin: string) {
  const base = new URL(origin);
  const loopback = base.protocol === "http:" && ["127.0.0.1", "localhost"].includes(base.hostname);
  const headers: Record<string, string> = loopback
    ? { "Tailscale-User-Login": "activity-preview-probe@localhost" }
    : {};
  const html = await (await fetch(new URL("/experiment", base), { headers })).text();
  const sheets = [...html.matchAll(/<link[^>]+rel="stylesheet"[^>]+href="([^"]+)"/g)].map(
    ([, href]) => href as string
  );
  if (sheets.length === 0) return ["The page links no stylesheet."];
  const failures: string[] = [];
  for (const sheet of sheets) {
    const url = new URL(sheet, base);
    const css = await (await fetch(url, { headers })).text();
    failures.push(
      ...(await fontFailures(css, async (path) => {
        const answer = await fetch(new URL(path, url), { headers });
        return answer.ok ? new Uint8Array(await answer.arrayBuffer()) : null;
      }))
    );
  }
  return failures;
}

async function withoutDispatchImport() {
  const out = await mkdtemp(join(tmpdir(), "activity-look-control-"));
  try {
    await build({
      configFile: join(import.meta.dir, "../vite.config.ts"),
      logLevel: "error",
      build: { outDir: out, emptyOutDir: true },
      plugins: [
        {
          // A load hook, because Tailwind's own pre-transform resolves the import before any
          // other transform sees the file.
          name: "drop-dispatch-stylesheet",
          enforce: "pre",
          async load(id) {
            if (!id.endsWith("/web/src/styles.css")) return undefined;
            const code = await Bun.file(id).text();
            const dropped = code.replace(/^@import "[^"]*dispatch\/web\/src\/styles\.css";$/m, "");
            if (dropped === code) throw new Error("The control found no Dispatch import to drop.");
            return dropped;
          },
        },
      ],
    });
    const assets = join(out, "assets");
    const sheets = (await readdir(assets)).filter((name) => name.endsWith(".css"));
    if (sheets.length === 0) return ["The control build wrote no stylesheet."];
    const failures: string[] = [];
    for (const sheet of sheets) {
      failures.push(
        ...(await fontFailures(await Bun.file(join(assets, sheet)).text(), async (path) => {
          const file = Bun.file(join(out, new URL(path, "http://web/assets/").pathname));
          return (await file.exists()) ? new Uint8Array(await file.arrayBuffer()) : null;
        }))
      );
    }
    return failures;
  } finally {
    await rm(out, { recursive: true, force: true });
  }
}

const [argument] = Bun.argv.slice(2);
if (!argument) {
  console.error("Usage: bun perf/c-prototype.ts <origin> | --control");
  process.exit(2);
}
const control = argument === "--control";
const failures = control ? await withoutDispatchImport() : await served(argument);
for (const failure of failures) console.log(failure);
if (control) {
  console.log(
    failures.length > 0
      ? "Control fails as it must: without Dispatch's stylesheet the font check fails."
      : "BROKEN: the font check passed without Dispatch's stylesheet."
  );
  process.exit(failures.length > 0 ? 0 : 1);
}
console.log(failures.length === 0 ? "PASS: the served stylesheet holds Dispatch's font." : "FAIL");
process.exit(failures.length === 0 ? 0 : 1);
