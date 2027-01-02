import { test } from "bun:test";
import { documentFromJSON } from "../src/document-json.js";
import { createServerText } from "../src/server-text.js";
import { serverBlockSchema } from "./block-schema-fixture.js";

test("probe", async () => {
  const text = await createServerText(serverBlockSchema);
  const paragraph = (words: string) => ({ type: "paragraph", ...(words && { content: [{ type: "text", text: words }] }) });
  const item = (checked: boolean | null, spread: boolean, ...content: unknown[]) => ({ type: "list_item", attrs: { checked, label: "•", listType: "bullet", spread }, content });
  const list = (spread: boolean, ...content: unknown[]) => ({ type: "bullet_list", attrs: { spread }, content });
  const sub = list(false, item(true, false, paragraph("sub")));
  const cases: Record<string, unknown> = {
    "task, empty + paragraph, spread": list(false, item(false, false, paragraph("one")), item(true, true, paragraph(""), paragraph("two")), item(false, false, paragraph("three"))),
    "the same, no checkbox": list(false, item(false, false, paragraph("one")), item(null, true, paragraph(""), paragraph("two")), item(false, false, paragraph("three"))),
    "task, empty + list": list(false, item(false, false, paragraph("one")), item(true, false, paragraph(""), sub)),
    "the same, no checkbox ": list(false, item(false, false, paragraph("one")), item(null, false, paragraph(""), sub)),
    "task, empty alone": list(false, item(false, false, paragraph("")), item(true, false, paragraph("two"))),
    "task, empty + empty": list(false, item(true, true, paragraph(""), paragraph("")), item(true, false, paragraph("two"))),
    "task, empty + paragraph + list": list(false, item(true, true, paragraph(""), paragraph("two"), sub)),
  };
  for (const [name, block] of Object.entries(cases)) {
    const doc = documentFromJSON(text.editor.schema, { type: "doc", content: [block] } as never);
    const [writing] = text.writeRuns([{ blocks: doc.children, place: "inside", footnotes: [], before: [], readBack: true }]);
    const read = "read" in writing ? writing.read?.map((node) => node.toString()).join(" | ") : undefined;
    console.log(`PROBE ${name}: ${JSON.stringify("markdown" in writing ? writing.markdown : writing)} same ${"same" in writing && writing.same} read ${read}`);
  }
});
