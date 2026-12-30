import { readFileSync } from "node:fs";
interface Line { n: number; at: string; change: string; what: string; hits?: number; views?: number; played?: number; setup?: { limit: number; seed: number; options: unknown }; inputs?: { dt: number; jump?: boolean; hold?: boolean; ev: Record<string, unknown> }[]; difference?: { base: string; mutant: string }; error?: string }
const [file = "", ...only] = process.argv.slice(2);
const S = /"?01a267a6-17fb-7979-a5bc-036fb89fb69a"?/g;
const strip = (v: unknown): unknown => {
  if (Array.isArray(v)) return v.map(strip);
  if (v === null || typeof v !== "object") return v;
  const o = v as Record<string, unknown>;
  if ("map" in o) return Object.fromEntries((o.map as [string, unknown][]).map(([k, x]) => [k === "01a267a6-17fb-7979-a5bc-036fb89fb69a" ? "S" : k, strip(x)]));
  if ("message_id" in o && "seq" in o) return `<${o.message_id}@${o.seq}${o.log_seq === undefined ? "" : `/${o.log_id}:${o.log_seq}`}${o.before === undefined ? "" : `<${o.before}`} list${o.list_seq}${o.kind === "message" ? "" : ` ${o.kind}`}${typeof o.body === "string" && !/^\{"event_id":"[^"]*","source":"agent".*"sender":\{"session_id":"ses_a"\}\}$/.test(o.body) ? ` BODY ${o.body.slice(-60)}` : ""}>`;
  if ("seq" in o && "log_seq" in o && !("message_id" in o)) return `@${o.seq}/${o.log_id}:${o.log_seq}`;
  const drop = new Set(["leaves_out", "request_id", "given_again", "session", "envelope", "publisher", "new_session"]);
  return Object.fromEntries(Object.entries(o).filter(([k]) => !drop.has(k)).map(([k, x]) => [k, strip(x)]));
};
const text = (v: unknown) => JSON.stringify(strip(v)).replace(/"/g, "").replace(S, "S");
for (const line of readFileSync(file, "utf8").split("\n").filter(Boolean)) {
  const o = JSON.parse(line) as Line;
  if (only.length > 0 && !only.includes(String(o.n))) continue;
  console.log(`#${o.n} ${o.at} ${o.change}\n   => ${o.what} hits ${o.hits ?? 0} views ${o.views ?? 0} ${o.played ?? ""} ${o.error ?? ""}`);
  if (o.setup) console.log(`   limit ${o.setup.limit} ${text(o.setup.options)}`);
  for (const i of o.inputs ?? []) {
    const { k, ...ev } = i.ev;
    console.log(`   +${i.dt}${i.jump ? " JUMP" : ""}${i.hold ? " HOLD" : ""} ${k} ${text(ev)}`);
  }
  if (o.difference) { let b = o.difference.base; let m = o.difference.mutant; try { b = text(JSON.parse(b)); m = text(JSON.parse(m)); } catch {} console.log(`   BASE ${b}\n   MUT  ${m}`); }
}
