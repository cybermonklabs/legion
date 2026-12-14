// Usage: bun scrolls.ts <scroll-census.json>
// Per side: the scroller at install and end, each distinct top turn over the witness reads, every
// scroll event and every scroll call with its first app stack frames, times from the release.
import { readFileSync } from "node:fs";

const record = JSON.parse(readFileSync(process.argv[2], "utf8")) as {
  releasedAt: number | null;
  failed: boolean;
  sides: {
    installedAt: number;
    installed: { scrollTop: number | null; top: { turn: string; offset: number } | null };
    ended: { scrollTop: number | null; top: { turn: string; offset: number } | null };
    frames: { at: number; scrollTop: number | null; top: { turn: string; offset: number } | null }[];
    scrolls: { at: number; target: string; scrollTop: number; top: { turn: string; offset: number } | null }[];
    calls: { at: number; method: string; target: string; args: string; scrollTopBefore: number | null; stack: string[] }[];
    witness?: unknown;
  }[] | { error: string };
};
if (!Array.isArray(record.sides)) throw new Error(JSON.stringify(record.sides));
const r = record.releasedAt ?? 0;
const t = (at: number) => Math.round(at - r);
const where = (top: { turn: string; offset: number } | null) => (top === null ? "-" : `${top.turn}${top.offset >= 0 ? "+" : ""}${top.offset}`);
for (const [index, side] of record.sides.entries()) {
  console.log(`-- ${index === 0 ? "candidate" : "base"}: install @${t(side.installedAt)} scrollTop ${side.installed.scrollTop} top ${where(side.installed.top)}; end scrollTop ${side.ended.scrollTop} top ${where(side.ended.top)}; ${side.frames.length} frames`);
  let last = "";
  for (const frame of side.frames) {
    const now = `${frame.scrollTop} ${where(frame.top)}`;
    if (now !== last) console.log(`   frame @${t(frame.at)} scrollTop ${now}`);
    last = now;
  }
  for (const scroll of side.scrolls) console.log(`   scroll @${t(scroll.at)} ${scroll.target} scrollTop ${scroll.scrollTop} top ${where(scroll.top)}`);
  for (const call of side.calls)
    console.log(`   call @${t(call.at)} ${call.method} ${call.target} ${call.args} before ${call.scrollTopBefore} :: ${call.stack.slice(0, 4).join(" | ").slice(0, 300)}`);
  if (side.witness !== undefined) console.log(`   witness ${JSON.stringify(side.witness).slice(0, 300)}`);
}
