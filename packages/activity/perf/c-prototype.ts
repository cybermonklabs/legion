// The look check c-prototype: the stylesheet the preview serves holds Dispatch's font, and the
// font file it names is served. A reviewer judges the rest of the check (the shell, controls and
// styles beside Dispatch) from pictures that the third form takes.
//
//   bun perf/c-prototype.ts <origin>           the served stylesheet
//   bun perf/c-prototype.ts --control          a build without Dispatch's stylesheet import
//   bun perf/c-prototype.ts <origin> --pictures <dir> --experiment <id> [--dispatch <url>]
//                                              [--cdp <url> | --chrome <path>]
//
// The origin is the preview's HTTPS address on the private network, or http://127.0.0.1:<port>
// on the preview host, where the script sends the probe caller header that the edge would set.
// The control builds the page from this tree twice, with and without the `@import` of Dispatch's
// stylesheet in web/src/styles.css (in memory; no file changes), and runs the font check on each
// build's stylesheet (perf/font-check.ts). It fails as it must only when the build with the import
// passes and the build without it fails for that reason alone. Exit status: 0 when the check
// passes (or, with --control, when the control fails as it must).
// --pictures writes a picture of the screen and of the whole page for each page (Overview,
// Timeline, Experiment), each window (1 day, 7 days) and each size, and for the --dispatch page.
// The pages show the experiment --experiment names, or else the one the environment variable
// ACTIVITY_EXPERIMENT names; with neither, --pictures stops the script before it sends a request.
// A page that answers an HTTP error, shows a load error, shows the shell's page for an address it
// cannot show ("Invalid selection", "Page not found") or does not draw its data within 30 s
// fails. Dispatch answers a browser that is not signed in with its sign-in page, which the script
// reports as UNKNOWN; --cdp attaches to a signed-in browser and uses its own context. When the
// browser has none of the page's fonts, the script says so: the pictures then show a fallback face.
// The script runs only as the entry point; perf/c-prototype.test.ts imports its page state.
import { mkdir, mkdtemp, readdir, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { build } from "vite";
import { openBrowser, openTab } from "./cdp";
import { controlVerdict, type FontFailure, fontFailures } from "./font-check";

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
    const found = await fontFailures(css, async (path) => {
      const answer = await fetch(new URL(path, url), { headers });
      return answer.ok ? new Uint8Array(await answer.arrayBuffer()) : null;
    });
    failures.push(...found.map(({ text }) => text));
  }
  return failures;
}

/**
 * Builds the page from this tree into a scratch folder and runs the font check on each stylesheet
 * the build wrote. With `dropImport`, the build leaves out the `@import` of Dispatch's stylesheet
 * from web/src/styles.css (in memory; no file changes). Null when the build wrote no stylesheet.
 */
async function builtFontFailures(dropImport: boolean) {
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
            return dropImport ? dropped : code;
          },
        },
      ],
    });
    const assets = join(out, "assets");
    const sheets = (await readdir(assets)).filter((name) => name.endsWith(".css"));
    if (sheets.length === 0) return null;
    const failures: FontFailure[] = [];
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

// What the page shows: "error" when it shows a page's load error (LoadError in
// web/src/receipt.tsx), "empty" when it shows the shell's page for an address it cannot show
// (`main.shell-empty` in web/src/app.tsx: a title, an empty state and a link, none of the page's
// data), "content" when it has drawn its data (no loading or warming notice, no status in view
// that still says "Loading", text in its main region, and on the Timeline the bars of its chart),
// and null while it loads. An error page and the shell's page are never drawn, and are final.
export const pageState = `(() => {
  if (document.querySelector(".load-error[role=alert]")) return "error";
  if (document.querySelector("main.shell-empty")) return "empty";
  if (document.readyState !== "complete") return null;
  if (document.querySelector(".loading, .warming-notice")) return null;
  const visible = (element) => { const box = element.getBoundingClientRect();
    return box.width > 0 && box.height > 0 && box.top < innerHeight && box.bottom > 0; };
  for (const status of document.querySelectorAll("[role=status]"))
    if (visible(status) && /^\\s*Loading/.test(status.textContent ?? "")) return null;
  if ((document.querySelector("main")?.textContent ?? "").trim().length === 0) return null;
  const result = document.querySelector('[data-testid="timeline-result"]');
  if (!result) return "content";
  const canvas = result.querySelector(".minimap-plot canvas");
  if (!canvas || !canvas.width || !canvas.height) return null;
  const pixels = canvas.getContext("2d")?.getImageData(0, 0, canvas.width, canvas.height).data ?? [];
  for (let alpha = 3; alpha < pixels.length; alpha += 4) if (pixels[alpha]) return "content";
  return null;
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
  options: { dispatch?: string; cdpUrl?: string; chrome?: string }
) {
  const base = new URL(origin);
  const shots = ["/", "/timeline", "/experiment"].flatMap((path) =>
    [24, 168].map((hours) => ({
      name: `activity-${path === "/" ? "overview" : path.slice(1)}-${hours}h`,
      url: new URL(`${path}?${new URLSearchParams({ experiment, hours: String(hours) })}`, base),
    }))
  );
  if (options.dispatch) shots.push({ name: "dispatch", url: new URL(options.dispatch) });
  await mkdir(out, { recursive: true });
  const browser = await openBrowser({ cdpUrl: options.cdpUrl, chrome: options.chrome });
  const { cdp } = browser;
  const failures: string[] = [];
  let fontNoted = false;
  try {
    for (const size of pictureSizes) {
      for (const shot of shots) {
        // A browser this script attached to keeps its own sign-ins only in its default context.
        const tab = await openTab(cdp, browser.kind === "launched");
        const { sessionId } = tab;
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
          const documentAnswer = cdp.once<{ response: { status: number } }>(
            "Network.responseReceived",
            sessionId,
            60_000,
            (event) => event.type === "Document"
          );
          await cdp.send("Page.navigate", { url: shot.url.href }, sessionId);
          const [{ response }] = await Promise.all([documentAnswer, loaded]);
          const read = async (expression: string) =>
            (
              await cdp.send<{ result: { value?: unknown } }>(
                "Runtime.evaluate",
                { expression, returnByValue: true },
                sessionId
              )
            ).result.value;
          const deadline = Date.now() + 30_000;
          let state = await read(pageState);
          while (
            state !== "content" &&
            state !== "error" &&
            state !== "empty" &&
            Date.now() < deadline
          ) {
            await Bun.sleep(250);
            state = await read(pageState);
          }
          const label = `${shot.name}-${size.width}x${size.height}`;
          if (response.status >= 400) {
            failures.push(`${label}: the page answered HTTP ${response.status}.`);
          } else if (state === "error") {
            const message = await read(
              `document.querySelector(".load-error[role=alert]")?.textContent ?? ""`
            );
            failures.push(`${label}: the page shows a load error: ${String(message).trim()}`);
          } else if (state === "empty") {
            const title = await read(
              `document.querySelector("main.shell-empty h1")?.textContent ?? ""`
            );
            failures.push(
              `${label}: the page shows "${String(title).trim()}" in place of its data.`
            );
          } else if (state !== "content") {
            failures.push(`${label}: the page did not draw its data within 30 s.`);
          }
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
          await tab.close();
        }
      }
    }
  } finally {
    await browser.stop();
  }
  return failures;
}

async function main() {
  const { values, positionals } = parseArgs({
    args: Bun.argv.slice(2),
    allowPositionals: true,
    options: {
      control: { type: "boolean" },
      pictures: { type: "string" },
      experiment: { type: "string" },
      dispatch: { type: "string" },
      cdp: { type: "string" },
      chrome: { type: "string" },
    },
  });
  if (values.control) {
    // The same build twice, so that a failure can come only from the import the control leaves out.
    const verdict = controlVerdict(await builtFontFailures(false), await builtFontFailures(true));
    console.log(verdict.text);
    process.exit(verdict.ok ? 0 : 1);
  }
  const [origin] = positionals;
  if (!origin) {
    console.error(
      "Usage: bun perf/c-prototype.ts <origin> [--pictures <dir> --experiment <id> [--dispatch <url>] [--cdp <url> | --chrome <path>]] | --control"
    );
    process.exit(2);
  }
  // The script names no experiment of its own: the reader gives the one the pictures show.
  const experiment = values.experiment || process.env.ACTIVITY_EXPERIMENT;
  if (values.pictures && !experiment) {
    console.error(
      "c-prototype: --pictures needs an experiment: give --experiment <id> or set ACTIVITY_EXPERIMENT"
    );
    process.exit(2);
  }
  const failures = await served(origin);
  if (values.pictures && experiment) {
    failures.push(
      ...(await pictures(origin, values.pictures, experiment, {
        dispatch: values.dispatch,
        cdpUrl: values.cdp,
        chrome: values.chrome,
      }))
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
}

if (import.meta.main) await main();
