// The look check c-prototype: the stylesheet the preview serves holds Dispatch's font, and the
// font file it names is served. A reviewer judges the rest of the check (the shell, controls and
// styles beside Dispatch) from pictures that the third form takes.
//
//   bun perf/c-prototype.ts <origin>           the served stylesheet
//   bun perf/c-prototype.ts --control          a build without Dispatch's stylesheet import
//   bun perf/c-prototype.ts <origin> --pictures <dir> [--experiment <id>] [--dispatch <url>] [--cdp <ws>]
//
// The origin is the preview's HTTPS address on the private network, or http://127.0.0.1:<port>
// on the preview host, where the script sends the probe caller header that the edge would set.
// The control builds the page from this tree with the `@import` of Dispatch's stylesheet left out
// of web/src/styles.css (in memory; no file changes) and runs the same check on its stylesheet,
// which must fail. Exit status: 0 when the check passes (or, with --control, when it fails).
// --pictures writes a picture of the screen and of the whole page for each page (Overview,
// Timeline, Experiment), each window (1 day, 7 days) and each size, and for the --dispatch page.
// Dispatch answers a browser that is not signed in with its sign-in page, which the script reports
// as UNKNOWN; --cdp attaches to a signed-in browser and uses its own context. When the browser has
// none of the page's fonts, the script says so: the pictures then show a fallback face.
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

// The page has drawn its data: no loading or warming notice, no status in view that still says
// "Loading", text in its main region, and on the Timeline the bars of its chart.
const drawn = `(() => {
  if (document.readyState !== "complete") return false;
  if (document.querySelector(".loading, .warming-notice")) return false;
  const visible = (element) => { const box = element.getBoundingClientRect();
    return box.width > 0 && box.height > 0 && box.top < innerHeight && box.bottom > 0; };
  for (const status of document.querySelectorAll("[role=status]"))
    if (visible(status) && /^\\s*Loading/.test(status.textContent ?? "")) return false;
  if ((document.querySelector("main")?.textContent ?? "").trim().length === 0) return false;
  const result = document.querySelector('[data-testid="timeline-result"]');
  if (!result) return true;
  const canvas = result.querySelector(".minimap-plot canvas");
  if (!canvas || !canvas.width || !canvas.height) return false;
  const pixels = canvas.getContext("2d")?.getImageData(0, 0, canvas.width, canvas.height).data ?? [];
  for (let alpha = 3; alpha < pixels.length; alpha += 4) if (pixels[alpha]) return true;
  return false;
})()`;

// The body's fonts when none of them is installed and the text falls back to a monospace face, as
// in a pod without desktop fonts: the pictures then cannot show type. Null when one is drawn.
const fallbackFont = `(() => {
  const context = document.createElement("canvas").getContext("2d");
  const family = getComputedStyle(document.body).fontFamily;
  context.font = "16px " + family;
  const page = context.measureText("Activity Wmi 0123").width;
  context.font = "16px monospace";
  return page === context.measureText("Activity Wmi 0123").width ? family : null;
})()`;

// Dispatch answers a browser that is not signed in with its sign-in page.
const signIn = `!!document.querySelector('input[type=password], a[href*="login"], a[href*="oauth"]') ||
  /\\bSign in\\b/.test(document.querySelector("main, body")?.textContent ?? "")`;

async function pictures(
  origin: string,
  out: string,
  experiment: string,
  dispatch?: string,
  cdpUrl?: string
) {
  const base = new URL(origin);
  const shots = ["/", "/timeline", "/experiment"].flatMap((path) =>
    [24, 168].map((hours) => ({
      name: `activity-${path === "/" ? "overview" : path.slice(1)}-${hours}h`,
      url: new URL(`${path}?${new URLSearchParams({ experiment, hours: String(hours) })}`, base),
    }))
  );
  if (dispatch) shots.push({ name: "dispatch", url: new URL(dispatch) });
  await mkdir(out, { recursive: true });
  const browser = await openBrowser({ cdpUrl });
  const { cdp } = browser;
  const failures: string[] = [];
  let fontNoted = false;
  try {
    for (const size of pictureSizes) {
      for (const shot of shots) {
        // A browser this script attached to keeps its own sign-ins only in its default context.
        const browserContextId =
          browser.kind === "launched"
            ? (await cdp.send<{ browserContextId: string }>("Target.createBrowserContext", {}))
                .browserContextId
            : undefined;
        const { targetId } = await cdp.send<{ targetId: string }>("Target.createTarget", {
          url: "about:blank",
          ...(browserContextId ? { browserContextId } : {}),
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
          const read = async (expression: string) =>
            (
              await cdp.send<{ result: { value?: unknown } }>(
                "Runtime.evaluate",
                { expression, returnByValue: true },
                sessionId
              )
            ).result.value;
          const deadline = Date.now() + 30_000;
          let ready = false;
          while (!ready && Date.now() < deadline) {
            ready = (await read(drawn)) === true;
            if (!ready) await Bun.sleep(250);
          }
          const label = `${shot.name}-${size.width}x${size.height}`;
          if (!ready) failures.push(`${label}: the page did not draw its data within 30 s.`);
          if (shot.name === "dispatch" && (await read(signIn)) === true) {
            failures.push(
              `UNKNOWN ${label}: Dispatch shows its sign-in page; attach a signed-in browser with --cdp.`
            );
          }
          const fallback = await read(fallbackFont);
          if (typeof fallback === "string" && !fontNoted) {
            fontNoted = true;
            console.log(
              `NOTE: this browser has none of ${fallback} and draws the text in a monospace face; judge type from the stylesheet, not the pictures.`
            );
          }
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
          if (browserContextId)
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
    cdp: { type: "string" },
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
    "Usage: bun perf/c-prototype.ts <origin> [--pictures <dir> [--experiment <id>] [--dispatch <url>] [--cdp <ws url>]] | --control"
  );
  process.exit(2);
}
const failures = await served(origin);
if (values.pictures) {
  failures.push(
    ...(await pictures(origin, values.pictures, values.experiment, values.dispatch, values.cdp))
  );
}
for (const failure of failures) console.log(failure);
console.log(
  failures.length === 0
    ? "PASS: the served stylesheet holds Dispatch's font."
    : failures.every((failure) => failure.startsWith("UNKNOWN"))
      ? "UNKNOWN"
      : "FAIL"
);
process.exit(failures.length === 0 ? 0 : 1);
