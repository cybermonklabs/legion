import { expect, test } from "bun:test";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { createHeadlessProof } from "@legion/proof-editor/headless";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import { gfmTaskListItem } from "micromark-extension-gfm-task-list-item";

import { itemWords, type MarkdownNode } from "../../__tests__/markdown-list-items";
import { listTabEdit } from "./textarea-list-tab";

type Tree = readonly (readonly [string, Tree])[];

interface Json {
  type: string;
  text?: string;
  content?: Json[];
}

const engine = createHeadlessProof();

function markdownTree(markdown: string): Tree {
  const items = (node: MarkdownNode): Tree =>
    (node.children ?? []).flatMap(
      (child): Tree =>
        child.type === "listItem" ? [[itemWords(child), items(child)]] : items(child)
    );
  return items(
    fromMarkdown(markdown, {
      extensions: [gfmTaskListItem()],
      mdastExtensions: [gfmTaskListItemFromMarkdown()],
    })
  );
}

function proofTree(node: ProseMirrorNode): Tree {
  const items: (readonly [string, Tree])[] = [];
  node.forEach((child) => {
    if (child.type.name !== "list_item") items.push(...proofTree(child));
    else {
      const first = child.firstChild;
      items.push([first?.type.name === "paragraph" ? first.textContent : "", proofTree(child)]);
    }
  });
  return items;
}

function typedTree(tree: Tree, typed: string): Tree {
  return tree.map(([words, items]) => [words.replaceAll("|", typed), typedTree(items, typed)]);
}

function lastItem(node: Json): Json | undefined {
  for (const child of [...(node.content ?? [])].reverse()) {
    const item = lastItem(child);
    if (item !== undefined) return item;
  }
  return node.type === "list_item" ? node : undefined;
}

for (const [before, tree] of [
  ["- A\n- B|", [["A", [["B|", []]]]]],
  ["- A\n- |", [["A", [["|", []]]]]],
  [
    "- A\n-\n- B|",
    [
      ["A", []],
      ["", [["B|", []]]],
    ],
  ],
  [
    "- A\n-\n- |",
    [
      ["A", []],
      ["", [["|", []]]],
    ],
  ],
  ["1. A\n2. B|", [["A", [["B|", []]]]]],
  ["1. A\n2. |", [["A", [["|", []]]]]],
  [
    "1. A\n2.\n3. B|",
    [
      ["A", []],
      ["", [["B|", []]]],
    ],
  ],
  [
    "1. A\n2.\n3. |",
    [
      ["A", []],
      ["", [["|", []]]],
    ],
  ],
  ["- [ ] A\n- [ ] B|", [["A", [["B|", []]]]]],
  ["- [ ] A\n- |", [["A", [["|", []]]]]],
  [
    "- [ ] A\n-\n- [ ] B|",
    [
      ["A", []],
      ["", [["B|", []]]],
    ],
  ],
  [
    "- [ ] A\n-\n- |",
    [
      ["A", []],
      ["", [["|", []]]],
    ],
  ],
  ["> - A\n> - B|", [["A", [["B|", []]]]]],
  ["> - A\n> - |", [["A", [["|", []]]]]],
  [
    "> - A\n> -\n> - B|",
    [
      ["A", []],
      ["", [["B|", []]]],
    ],
  ],
  [
    "> - A\n> -\n> - |",
    [
      ["A", []],
      ["", [["|", []]]],
    ],
  ],
  ["-\n  -\n  - |", [["", [["", [["|", []]]]]]]],
] satisfies readonly (readonly [string, Tree])[]) {
  test(`the textarea's Tab nests the last item, and the Proof engine saves and reopens that nesting: ${JSON.stringify(before)}`, async () => {
    const caret = before.indexOf("|");
    const text = before.replaceAll("|", "");
    const edit = listTabEdit(text, caret, false);
    expect(edit).toBeDefined();
    if (edit === undefined) throw new Error("No list edit");
    const typed = `${text.slice(0, edit.start)}${edit.replacement}${text.slice(edit.end)}T`;
    expect(markdownTree(typed)).toEqual(typedTree(tree, "T"));

    const proof = await engine;
    const json = proof.parseMarkdown(typed).toJSON() as Json;
    const words = lastItem(json)?.content?.[0]?.content ?? [];
    const last = words.at(-1);
    expect(last?.text?.endsWith("T")).toBe(true);
    if (last?.text === undefined) throw new Error("No typed text");
    last.text = last.text.slice(0, -1);
    if (last.text === "") words.pop();
    const saved = proof.serializeMarkdown(proof.schema.nodeFromJSON(json));
    const untyped = typedTree(tree, "");
    expect(markdownTree(saved)).toEqual(untyped);
    expect(proofTree(proof.parseMarkdown(saved))).toEqual(untyped);
  });
}
