// First useful paint of the Timeline on a running preview, in headless Chromium at the two sizes
// the requirements name. Usage:
//   bun perf/hosted.ts <origin> <revision> <timeline query> [<budget ms>] [result|empty]
// The origin is the preview's HTTPS address on the private network, or http://127.0.0.1:<port>
// on the preview host, where the script sends the probe caller header that the edge would set.
// Each size opens a new browser session (no cache), then reloads once (warm). A page records the
// time from navigation start until the Timeline shows its rows and the density chart has drawn
// data, or shows the empty result; the browser's own clock measures it, not this script.
import assert from "node:assert/strict";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const [origin, revision, query, budgetText, expected = "result"] = Bun.argv.slice(2);
assert.ok(
  origin && revision && query && (expected === "result" || expected === "empty"),
  "Usage: bun perf/hosted.ts <origin> <revision> <timeline query> [<budget ms>] [result|empty]"
);
const budgetMs = Number(budgetText ?? 2_000);
const base = new URL(origin);
const loopback = base.protocol === "http:" && base.hostname === "127.0.0.1";
assert.ok(base.protocol === "https:" || loopback, "Use HTTPS, or HTTP on 127.0.0.1.");
const headers: Record<string, string> = loopback
  ? { "Tailscale-User-Login": "activity-preview-probe@localhost" }
  : {};

const preview = await fetch(new URL("/api/preview", base), {
  headers,
  signal: AbortSignal.timeout(5_000),
});
assert.equal(preview.status, 200, "The preview did not answer /api/preview.");
const served = (await preview.json()) as { revision?: string; caller?: string };
assert.equal(served.revision, revision, "The preview serves another revision.");

// Runs before the page's own scripts. It stops at the first frame that shows a usable result.
const recorder = `(() => {
  const record = (kind, ink) => {
    if (!window.__activityPaint) window.__activityPaint = { ms: performance.now(), kind, ink };
  };
  const inked = (canvas) => {
    if (!canvas.width || !canvas.height) return false;
    const pixels = canvas.getContext("2d")?.getImageData(0, 0, canvas.width, canvas.height).data;
    if (!pixels) return false;
    for (let alpha = 3; alpha < pixels.length; alpha += 4) if (pixels[alpha]) return true;
    return false;
  };
  const check = () => {
    if (window.__activityPaint) return;
    if (document.querySelector('[data-testid="timeline-empty"]')) return record("empty");
    const result = document.querySelector('[data-testid="timeline-result"]');
    const canvas = result?.querySelector(".minimap-plot canvas");
    // A scope with no activity in the window draws an empty chart, so ink is reported, not awaited
    // past the first second.
    if (result && canvas && result.querySelector("button")) {
      if (inked(canvas)) return record("result", true);
      if (performance.now() > 1_000 && canvas.width && canvas.height) return record("result", false);
    }
    requestAnimationFrame(check);
  };
  requestAnimationFrame(check);
})();
`;

const directory = await mkdtemp(join(tmpdir(), "activity-hosted-"));
const session = `activity-hosted-${process.pid}`;
async function browser(...args: string[]) {
  const child = Bun.spawn(["agent-browser", "--session", session, ...args], {
    stdout: "pipe",
    stderr: "pipe",
  });
  const [out, error, status] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  assert.equal(status, 0, `agent-browser ${args.join(" ")}: ${error || out}`);
  return out.trim();
}

const address = new URL(`/timeline?${query}`, base).href;
const results: { size: string; phase: string; ms: number; kind: string }[] = [];
try {
  const script = join(directory, "recorder.js");
  await writeFile(script, recorder);
  for (const [width, height] of [
    [1280, 800],
    [390, 844],
  ] as const) {
    await browser("--init-script", script, "open", "about:blank");
    try {
      await browser("set", "viewport", String(width), String(height));
      if (loopback) await browser("set", "headers", JSON.stringify(headers));
      for (const phase of ["cold", "warm"] as const) {
        if (phase === "cold") await browser("open", address);
        else await browser("reload");
        const wait = String(Math.max(budgetMs * 5, 10_000));
        await browser("wait", "--timeout", wait, "--fn", "window.__activityPaint");
        const paint = JSON.parse(await browser("eval", "window.__activityPaint")) as {
          ms: number;
          kind: string;
          ink?: boolean;
        };
        const result = {
          size: `${width}x${height}`,
          phase,
          kind: paint.kind,
          ink: paint.ink ?? null,
          ms: Math.round(paint.ms),
        };
        results.push(result);
        console.log(JSON.stringify({ revision, query, ...result }));
      }
    } finally {
      await browser("close");
    }
  }
} finally {
  await rm(directory, { recursive: true, force: true });
}
// A scope expected to hold issues must not paint the empty result, and the reverse.
assert.deepEqual(
  results.filter(({ kind }) => kind !== expected),
  [],
  `Expected the ${expected} page`
);
const slow = results.filter(({ ms }) => ms > budgetMs);
assert.deepEqual(slow, [], `First useful paint over ${budgetMs} ms`);
