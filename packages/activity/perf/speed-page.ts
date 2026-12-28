// The part of c-speed (perf/c-speed.ts) that runs in the page: c-speed adds this script to every
// document of a sample's context, before the page's own scripts.
import type { PageName } from "./speed-verdict";

/** How long c-speed waits for a frame on the page: a load's first content, or a change's data. */
export const pageWaitMs = 30_000;
// The window control answers a held read this long after the address names its window.
const windowHoldMs = 500;

// Runs before the page's own scripts in every document of a context. It notes each /api/ read the
// page sends, and the first one for another window than the address's: its read ahead. The delay
// control holds every /api/ read --delay-ms; the window control holds each /api/ read for another
// window than the one the page loaded until the address names that window, and then
// `windowHoldMs` more.
export function pageScript(
  page: PageName,
  control: "delay" | "window" | undefined,
  delayMs: number
) {
  return `(() => {
  const apiDelayMs = ${control === "delay" ? delayMs : 0};
  const holdWindows = ${control === "window"};
  const sleep = (ms) => new Promise((done) => setTimeout(done, ms));
  const hoursOf = (href) => new URL(href, location.href).searchParams.get("hours");
  const loadedHours = hoursOf(location.href);
  let readAhead;
  window.__speedReadAhead = new Promise((done) => { readAhead = done; });
  // The page's /api/ reads still on their way, and when the last of them answered: a window change
  // waits until the page is quiet, so that it comes after the read ahead, as a reader's would.
  window.__speedApiOpen = 0;
  window.__speedApiAnswered = 0;
  // Each /api/ read, as an ApiRead (perf/speed-verdict.ts): its path and query, whether it was for
  // another window than the address named when the page sent it (the read ahead), its HTTP status
  // (null with no answer), and when the page sent it and had its whole answer, in ms from
  // navigation start to a tenth (the end null while it is on its way).
  window.__speedApiReads = [];
  const now = () => Math.round(performance.now() * 10) / 10;
  const fetch = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const url = new URL(String(input instanceof Request ? input.url : input), location.href);
    if (!url.pathname.startsWith("/api/")) return fetch(input, init);
    const hours = url.searchParams.get("hours");
    const ahead = hours !== null && hours !== hoursOf(location.href);
    const noted = { read: url.pathname + url.search, readAhead: ahead, status: null,
      startMs: now(), endMs: null };
    window.__speedApiReads.push(noted);
    if (ahead && window.__speedReadAheadAt === undefined) {
      window.__speedReadAheadAt = performance.now();
      readAhead(window.__speedReadAheadAt);
    }
    window.__speedApiOpen += 1;
    const settled = () => {
      window.__speedApiOpen -= 1;
      window.__speedApiAnswered = performance.now();
      noted.endMs = now();
    };
    try {
      if (apiDelayMs > 0) await sleep(apiDelayMs);
      if (holdWindows && hours !== null && hours !== loadedHours) {
        while (hoursOf(location.href) !== hours) await sleep(5);
        await sleep(${windowHoldMs});
      }
      const answer = await fetch(input, init);
      noted.status = answer.status;
      // The read has answered once its body is in; the page reads its own copy meanwhile.
      answer.clone().arrayBuffer().catch(() => {}).finally(settled);
      return answer;
    } catch (error) {
      settled();
      throw error;
    }
  };
  const visible = (element) => {
    const box = element.getBoundingClientRect();
    return box.width > 0 && box.height > 0 && box.bottom > 0 && box.right > 0 &&
      box.top < innerHeight && box.left < innerWidth;
  };
  const inked = (canvas) => {
    if (!canvas || !canvas.width || !canvas.height) return false;
    const pixels = canvas.getContext("2d")?.getImageData(0, 0, canvas.width, canvas.height).data;
    if (!pixels) return false;
    for (let alpha = 3; alpha < pixels.length; alpha += 4) if (pixels[alpha]) return true;
    return false;
  };
  // What the page shows now: "content", "error", or null while it loads.
  window.__speedState = () => {
    if (document.querySelector(".load-error[role=alert]")) return "error";
    if (document.querySelector(".loading, .warming-notice")) return null;
    if (!document.querySelector("header h1")) return null;
    if (${JSON.stringify(page)} === "timeline") {
      if (document.querySelector('[data-testid="timeline-empty"]')) return "content";
      const result = document.querySelector('[data-testid="timeline-result"]');
      if (!result || !result.querySelector("button")) return null;
      return inked(result.querySelector(".minimap-plot canvas")) ? "content" : null;
    }
    const parts = document.querySelectorAll("main section, main table, main dl");
    for (const part of parts) if (visible(part)) return "content";
    return null;
  };
  // Calls back on the first animation frame at which test() holds, with that frame's time.
  window.__speedFrame = (test, timeoutMs) => new Promise((done) => {
    const started = performance.now();
    // The frame's own timestamp can precede the input that caused it, so read the clock.
    const check = () => {
      const value = test();
      if (value) return done({ ms: performance.now(), value });
      if (performance.now() - started > timeoutMs) return done({ ms: null, value: "timeout" });
      requestAnimationFrame(check);
    };
    requestAnimationFrame(check);
  });
  const first = () => window.__speedFrame(window.__speedState, ${pageWaitMs}).then(({ ms, value }) => {
    window.__speedPaint = { ms, state: value };
  });
  if (document.readyState === "loading") addEventListener("DOMContentLoaded", first);
  else first();
})();`;
}
