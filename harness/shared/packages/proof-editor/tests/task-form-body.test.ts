import { expect, test } from "bun:test";
import type { DocumentJSON } from "../src/document-json";
import { fixtures, parseFixture } from "./task-form-fixtures";

const forms = fixtures.filter(({ name }) => name.startsWith("task-form-"));

function isComment(node: DocumentJSON): boolean {
  return node.type === "html" && /^<!--[\s\S]*-->$/.test(String(node.attrs?.value ?? ""));
}

function withoutComments(node: DocumentJSON): DocumentJSON {
  if (node.content === undefined) return node;
  const { content, ...rest } = node;
  const kept = content.filter((child) => !isComment(child)).map(withoutComments);
  return kept.length === 0 ? rest : { ...rest, content: kept };
}

function formItems(node: DocumentJSON): DocumentJSON[] {
  const [first] = node.content ?? [];
  const opensWithComment =
    node.type === "list_item" &&
    typeof node.attrs?.checked === "boolean" &&
    first?.type === "paragraph" &&
    first.content?.length === 1 &&
    first.content[0]?.attrs?.value === "<!-- -->";
  const inner = (node.content ?? []).flatMap(formItems);
  return opensWithComment ? [node, ...inner] : inner;
}

function byBlockId(tree: DocumentJSON, id: unknown): DocumentJSON | undefined {
  if (tree.attrs?.blockId === id) return tree;
  for (const child of tree.content ?? []) {
    const found = byBlockId(child, id);
    if (found !== undefined) return found;
  }
  return undefined;
}

for (const { name, markdown, pm_json } of forms) {
  test(`${name}: a body reads its tasks with their state, an empty first paragraph and the blocks`, () => {
    const body = parseFixture(markdown, "space", "text").toJSON() as DocumentJSON;
    expect(body).toEqual(withoutComments(pm_json));
    for (const item of formItems(pm_json)) {
      const read = byBlockId(body, item.attrs?.blockId);
      expect(read?.attrs?.checked, `${name}: the task's state`).toBe(item.attrs?.checked);
      expect(read?.content?.[0]?.type, `${name}: the first block`).toBe("paragraph");
      expect(read?.content?.[0]?.content, `${name}: the first paragraph`).toBeUndefined();
      expect(read?.content?.length, `${name}: the blocks after it`).toBe(item.content?.length);
    }
  });
}
