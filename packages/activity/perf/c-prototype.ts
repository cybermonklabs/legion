// The look check c-prototype: the stylesheet the preview serves holds Dispatch's font, and the
// font file it names is served. A reviewer judges the rest of the check (the shell, controls and
// styles beside Dispatch) from pictures that the third form takes.
//
//   bun perf/c-prototype.ts <origin>           the served stylesheet
//   bun perf/c-prototype.ts --control          a build without Dispatch's stylesheet import
//   bun perf/c-prototype.ts <origin> --pictures <dir> [--experiment <id>] [--dispatch <url>]
//
// The origin is the preview's HTTPS address on the private network, or http://127.0.0.1:<port>
// on the preview host, where the script sends the probe caller header that the edge would set.
// The control builds the page from this tree with the `@import` of Dispatch's stylesheet left out
// of web/src/styles.css (in memory; no file changes) and runs the same check on its stylesheet,
// which must fail. Exit status: 0 when the check passes (or, with --control, when it fails).
// --pictures writes a picture of the screen and of the whole page for each page (Overview,
// Timeline, Experiment), each window (1 day, 7 days) and each size, and for the --dispatch page.
import { mkdir, mkdtemp, readdir, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { build } from "vite";
import { openBrowser } from "./cdp";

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

function identityFor(base: URL): Record<string, string> {
  const loopback = base.protocol === "http:" && ["127.0.0.1", "localhost"].includes(base.hostname);
  return loopback ? { "Tailscale-User-Login": "activity-preview-probe@localhost" } : {};
}

async function served(origin: string) {
  const base = new URL(origin);
  const headers = identityFor(base);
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

const pictureSizes = [
  { width: 1280, height: 800, mobile: false },
  { width: 390, height: 844, mobile: true },
] as const;

// The page has drawn its data: no loading or warming notice, and its main region has text.
const drawn = `(() => document.readyState === "complete" &&
  !document.querySelector(".loading, .warming-notice") &&
  (document.querySelector("main")?.textContent ?? "").trim().length > 0)()`;

async function pictures(origin: string, out: string, experiment: string, dispatch?: string) {
  const base = new URL(origin);
  const shots = ["/", "/timeline", "/experiment"].flatMap((path) =>
    [24, 168].map((hours) => ({
      name: `activity-${path === "/" ? "overview" : path.slice(1)}-${hours}h`,
      url: new URL(`${path}?${new URLSearchParams({ experiment, hours: String(hours) })}`, base),
    }))
  );
  if (dispatch) shots.push({ name: "dispatch", url: new URL(dispatch) });
  await mkdir(out, { recursive: true });
  const browser = await openBrowser({});
  const { cdp } = browser;
  const failures: string[] = [];
  try {
    for (const size of pictureSizes) {
      for (const shot of shots) {
        const { browserContextId } = await cdp.send<{ browserContextId: string }>(
          "Target.createBrowserContext",
          {}
        );
        const { targetId } = await cdp.send<{ targetId: string }>("Target.createTarget", {
          url: "about:blank",
          browserContextId,
        });
        const { sessionId } = await cdp.send<{ sessionId: string }>("Target.attachToTarget", {
          targetId,
          flatten: true,
        });
        try {
          await cdp.send("Page.enable", {}, sessionId);
          await cdp.send("Network.enable", {}, sessionId);
          const headers = shot.url.origin === base.origin ? identityFor(base) : {};
          await cdp.send("Network.setExtraHTTPHeaders", { headers }, sessionId);
          await cdp.send(
            "Emulation.setDeviceMetricsOverride",
            { width: size.width, height: size.height, deviceScaleFactor: 2, mobile: size.mobile },
            sessionId
          );
          await cdp.send("Emulation.setTouchEmulationEnabled", { enabled: size.mobile }, sessionId);
          const loaded = cdp.once("Page.loadEventFired", sessionId, 60_000);
          await cdp.send("Page.navigate", { url: shot.url.href }, sessionId);
          await loaded;
          const deadline = Date.now() + 30_000;
          let ready = false;
          while (!ready && Date.now() < deadline) {
            const answer = await cdp.send<{ result: { value?: unknown } }>(
              "Runtime.evaluate",
              { expression: drawn, returnByValue: true },
              sessionId
            );
            ready = answer.result.value === true;
            if (!ready) await Bun.sleep(250);
          }
          const label = `${shot.name}-${size.width}x${size.height}`;
          if (!ready) failures.push(`${label}: the page did not draw its data within 30 s.`);
          for (const whole of [false, true]) {
            const { data } = await cdp.send<{ data: string }>(
              "Page.captureScreenshot",
              { format: "png", captureBeyondViewport: whole },
              sessionId
            );
            const file = join(out, `${label}${whole ? "-full" : ""}.png`);
            await writeFile(file, Buffer.from(data, "base64"));
            console.log(file);
          }
        } finally {
          await cdp.send("Target.closeTarget", { targetId }).catch(() => undefined);
          await cdp.send("Target.disposeBrowserContext", { browserContextId });
        }
      }
    }
  } finally {
    await browser.stop();
  }
  return failures;
}

const { values, positionals } = parseArgs({
  args: Bun.argv.slice(2),
  allowPositionals: true,
  options: {
    control: { type: "boolean" },
    pictures: { type: "string" },
    experiment: { type: "string", default: "linux-exp-vlx-x86-02" },
    dispatch: { type: "string" },
  },
});
if (values.control) {
  const failures = await withoutDispatchImport();
  for (const failure of failures) console.log(failure);
  console.log(
    failures.length > 0
      ? "Control fails as it must: without Dispatch's stylesheet the font check fails."
      : "BROKEN: the font check passed without Dispatch's stylesheet."
  );
  process.exit(failures.length > 0 ? 0 : 1);
}
const [origin] = positionals;
if (!origin) {
  console.error(
    "Usage: bun perf/c-prototype.ts <origin> [--pictures <dir> [--experiment <id>] [--dispatch <url>]] | --control"
  );
  process.exit(2);
}
const failures = await served(origin);
if (values.pictures) {
  failures.push(...(await pictures(origin, values.pictures, values.experiment, values.dispatch)));
}
for (const failure of failures) console.log(failure);
console.log(failures.length === 0 ? "PASS: the served stylesheet holds Dispatch's font." : "FAIL");
process.exit(failures.length === 0 ? 0 : 1);
