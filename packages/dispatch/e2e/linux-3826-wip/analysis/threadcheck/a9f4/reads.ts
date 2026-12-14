// Usage: bun reads.ts <read-timing.json>
// One line per post-release API read per side: times from the release in ms, from the page's own
// Resource Timing entry (call -> fetchStart -> requestStart -> responseStart -> responseEnd),
// whether the connection was new, how many page fetches were open at the call, and the process.
import { readFileSync } from "node:fs";

type Read = {
  path: string;
  start: number;
  playwright: { connectStart: number; connectEnd: number; requestStart: number; responseStart: number; responseEnd: number };
  resource: {
    url: string;
    fetchStart: number;
    connectStart: number;
    connectEnd: number;
    requestStart: number;
    responseStart: number;
    responseEnd: number;
    protocol: string;
  } | null;
  openAtCall: number | null;
  status: number | null;
  attribution: string | null;
  pin: string | null;
};
const record = JSON.parse(readFileSync(process.argv[2], "utf8")) as {
  releasedAt: number | null;
  sides: { openAtInstall: { path: string; calledAt: number }[]; calls: { at: number; url: string; method: string; open: number; settledAt: number | null }[]; reads: Read[] }[];
};
const r = record.releasedAt ?? 0;
const f = (value: number) => Math.round((value - r) * 10) / 10;
for (const [index, side] of record.sides.entries()) {
  console.log(`-- ${index === 0 ? "candidate" : "base"}: open at install ${JSON.stringify(side.openAtInstall.map((entry) => entry.path))}`);
  const calls = side.calls.filter((call) => call.at >= r - 1 && call.at <= r + 400);
  console.log(
    `   calls after release: ${calls.map((call) => `${call.method} ${new URL(call.url).pathname.replace(/[0-9a-f-]{36}/g, "{id}")}${new URL(call.url).search ? "?" : ""}@${f(call.at)} open=${call.open}`).join(" | ")}`
  );
  for (const read of side.reads.sort((a, b) => a.start - b.start)) {
    const res = read.resource;
    const process = read.attribution === null ? null : (JSON.parse(read.attribution) as { process: string }).process;
    const reused = res === null ? null : res.connectStart === res.fetchStart && res.connectEnd === res.fetchStart;
    console.log(
      `   ${read.path.replace(/[0-9a-f-]{36}/g, "{id}").padEnd(42)} start ${f(read.start)}` +
        (res === null
          ? " resource=none"
          : ` fetch ${f(res.fetchStart)} conn ${f(res.connectStart)}-${f(res.connectEnd)}${reused ? " (reused)" : " (NEW)"} req ${f(res.requestStart)} resp ${f(res.responseStart)} end ${f(res.responseEnd)} [queue ${Math.round((res.requestStart - res.fetchStart) * 10) / 10} wait ${Math.round((res.responseStart - res.requestStart) * 10) / 10} body ${Math.round((res.responseEnd - res.responseStart) * 10) / 10}]`) +
        ` pw(req ${read.playwright.requestStart.toFixed(1)} resp ${read.playwright.responseStart.toFixed(1)})` +
        ` open=${read.openAtCall} proc=${process} pin=${read.pin} ${read.status}`
    );
  }
}
