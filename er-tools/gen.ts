import { createReadStream } from "node:fs";
import { createInterface } from "node:readline";
const root = `${process.env.CHECKOUT ?? "/legion/scratch/tmp/er-wt"}/packages/proof-editor/`;
const { createServerText } = await import(`${root}src/server-text.js`);
const { serverBlockSchema } = await import(`${root}tests/block-schema-fixture.ts`);
const { compareEdit } = await import(`${root}tests/recorded-edits.ts`);
const [file, kinds = "", show = "3", ways = "whole"] = process.argv.slice(2);
const wanted = kinds ? kinds.split(",") : undefined;
const text = await createServerText(serverBlockSchema);
const counts = new Map<string, number>();
const faults = new Map<string, { edit: any; message: string; count: number }>();
const add = (key: string) => counts.set(key, (counts.get(key) ?? 0) + 1);
const [first, most] = (process.env.ROWS ?? "0-1e9").split("-").map(Number);
let row = -1;
for await (const line of createInterface({ input: createReadStream(file, { highWaterMark: 1 << 18 }) })) {
  row++;
  if (row < first) continue;
  if (row >= most) break;
  if (row % 50 === 49) Bun.gc(true);
  if (!line) continue;
  const edit = JSON.parse(line);
  const shapes: string[] = edit.shapes ?? edit.ops.map((op: any) => op.op);
  if (wanted && !shapes.every((shape) => wanted.includes(shape) || wanted.includes(shape.split(":")[0]))) continue;
  for (const way of ways.split(",")) {
    try {
      let held = edit;
      try {
        compareEdit(text, edit, way as any);
      } catch (error) {
        held = (edit.others ?? []).find((other: any) => {
          try {
            compareEdit(text, { ...edit, answer: other.answer, refused: other.refused }, way as any);
            return true;
          } catch {
            return false;
          }
        });
        if (held === undefined) throw error;
        add("whose words are text");
      }
      add(held.answer.refusal === undefined ? "same" : held.refused ? "same refusal" : "refused by the server");
    } catch (error: any) {
      add(`FAULT ${shapes.join(" ")}`);
      const message = String(error.message).replace(/\x1b\[[0-9;]*m/g, "");
      const changed = message.split("\n").filter((line) => /^[-+] *[^ ]/.test(line) && !/^[-+] (Expected|Received)/.test(line));
      const asked = [...message.matchAll(/"is":"([^"]*)"/g)].map(([, need]) => need).join(",");
      const what = message.startsWith("asked too often") ? `asked too often ${asked}` : changed.length > 0 ? changed.slice(0, 4).map((line) => line.replace(/ +/g, " ")).join("") : message.split("\n")[0].replace(/"(?:[^"\\]|\\.)*"/g, '"…"').slice(0, 130);
      const key = `${way} | ${edit.answer.refusal ? "refused" : "accepted"} | ${what}`;
      const held = faults.get(key);
      const size = JSON.stringify(edit.document).length + 40 * edit.ops.length;
      if (!held || size < JSON.stringify(held.edit.document).length + 40 * held.edit.ops.length) faults.set(key, { edit, message, count: (held?.count ?? 0) + 1 });
      else held.count++;
    }
  }
}
console.log([...counts].sort((a, b) => b[1] - a[1]).filter(([key]) => !key.startsWith("FAULT")).map(([key, count]) => `${count} ${key}`).join("\n"));
for (const [key, { edit, message, count }] of [...faults].sort((a, b) => b[1].count - a[1].count).slice(0, Number(show))) {
  console.log(`\n==== ${count} × ${key}\n${edit.name} ${JSON.stringify(edit.ops)}\nwant refusal: ${edit.answer.refusal ?? "-"}\n${message.slice(0, 1800)}\n${JSON.stringify(edit.document).slice(0, 1500)}`);
}
