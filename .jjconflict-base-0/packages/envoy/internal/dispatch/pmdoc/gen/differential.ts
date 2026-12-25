import { closeSync, openSync, readSync, writeSync } from "node:fs";
import { StringDecoder } from "node:string_decoder";
import { parseScriptArgs } from "./args.ts";
import { createMarkdownReader } from "./engine.ts";

function* lines(path: string): Generator<string> {
  const handle = openSync(path, "r");
  try {
    const chunk = Buffer.allocUnsafe(1 << 20);
    const decoder = new StringDecoder("utf8");
    let rest = "";
    while (true) {
      const read = readSync(handle, chunk, 0, chunk.length, null);
      if (read === 0) break;
      rest += decoder.write(chunk.subarray(0, read));
      let start = 0;
      let newline = rest.indexOf("\n", start);
      while (newline !== -1) {
        yield rest.slice(start, newline);
        start = newline + 1;
        newline = rest.indexOf("\n", start);
      }
      rest = rest.slice(start);
    }
    rest += decoder.end();
    if (rest !== "") yield rest;
  } finally {
    closeSync(handle);
  }
}

const usage = "usage: bun differential.ts [--read-only] <in.jsonl> <out.jsonl> <field>...";
const { positionals, values } = parseScriptArgs(usage, {
  options: { "read-only": { type: "boolean", default: false } },
  allowPositionals: true,
});
const readOnly = values["read-only"];
const [input, output, ...fields] = positionals;
if (!input || !output || fields.length === 0) {
  console.error(usage);
  process.exit(2);
}
const { readMarkdown } = await createMarkdownReader(readOnly);
const suffix = readOnly ? "_readonly" : "";

const out = openSync(output, "w");
for (const line of lines(input)) {
  if (!line.trim()) continue;
  const record = JSON.parse(line);
  const read: Record<string, unknown> = { id: record.id };
  for (const field of fields) {
    const markdown = record[field];
    const key = field + suffix;
    if (typeof markdown !== "string") {
      read[key] = null;
      continue;
    }
    read[key] = readMarkdown(markdown);
  }
  const text = `${JSON.stringify(read)}\n`;
  const length = Buffer.byteLength(text);
  const written = writeSync(out, text);
  if (written !== length) {
    throw new Error(`short write to ${output}: ${written} of ${length} bytes`);
  }
}
closeSync(out);
