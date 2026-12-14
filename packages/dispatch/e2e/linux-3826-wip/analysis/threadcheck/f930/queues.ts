// Usage: bun queues.ts <pairs dir>
// One line per update: frames, the page's first post-release fetch call, when Playwright's Node
// process first saw a read (its request event), the median fetchStart -> requestStart wait and the
// median requestStart -> responseStart wait, candidate/base, all in ms from the release.
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

const dir = process.argv[2];
const median = (values: number[]) => {
  const sorted = [...values].sort((a, b) => a - b);
  return sorted.length === 0 ? NaN : Math.round(sorted[Math.floor(sorted.length / 2)] * 10) / 10;
};
for (const run of readdirSync(dir).filter((name) => !name.startsWith(".")).sort()) {
  const parity = JSON.parse(readFileSync(join(dir, run, "parity.json"), "utf8")) as {
    records: { key: string; replyPair?: { releasedAt: number; selected: { paintedFrame: number; contentAt: number }; control: { paintedFrame: number; contentAt: number } } }[];
  };
  for (const file of readdirSync(join(dir, run)).filter((name) => name.endsWith("-read-timing.json")).sort()) {
    const timing = JSON.parse(readFileSync(join(dir, run, file), "utf8")) as {
      releasedAt: number;
      sides: { calls: { at: number }[]; reads: { start: number; resource: { fetchStart: number; requestStart: number; responseStart: number } | null }[] }[];
    };
    const [, kind, update] = /^reply-(.*)-1-(add|edit|delete)-read-timing\.json$/.exec(file) ?? [];
    const record = parity.records.find((entry) => entry.key === `reply-pair/${kind}/${update}`)?.replyPair;
    const r = timing.releasedAt;
    const sides = timing.sides.map((side) => {
      const reads = side.reads.filter((read) => read.resource !== null);
      return {
        call: side.calls.filter((call) => call.at >= r).map((call) => call.at - r)[0],
        seen: Math.min(...side.reads.map((read) => read.start - r)),
        queue: median(reads.map((read) => read.resource!.requestStart - read.resource!.fetchStart)),
        server: median(reads.map((read) => read.resource!.responseStart - read.resource!.requestStart)),
      };
    });
    const pairOf = (pick: (side: (typeof sides)[number]) => number) => sides.map((side) => (Number.isFinite(pick(side)) ? Math.round(pick(side) * 10) / 10 : "-")).join("/");
    console.log(
      `${run.replace(/^inbox-thread-old-client\.mu-[0-9a-f]+-al-delivery-add-edit-delete-chromium/, "rep").padEnd(12)} ${kind}/${update}`.padEnd(42) +
        ` frames ${record ? `${record.selected.paintedFrame}/${record.control.paintedFrame}` : "?"}` +
        ` content ${record ? `${record.selected.contentAt - r}/${record.control.contentAt - r}` : "?"}` +
        ` call ${pairOf((side) => side.call)} seen ${pairOf((side) => side.seen)} queue ${pairOf((side) => side.queue)} server ${pairOf((side) => side.server)}` +
        ` first ${sides[0].seen < sides[1].seen ? "candidate" : "base"}`
    );
  }
}
