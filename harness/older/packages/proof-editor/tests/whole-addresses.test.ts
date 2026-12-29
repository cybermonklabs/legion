import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { createHeadlessProof } from "../src/lib-headless.js";
import { withMarksEditor } from "./marks-editor";
import { pastePlainText } from "./paste";

const PARAGRAPH =
  "Ask dispatch://person/john.doe@example.com and dispatch://person/person-2@example.com now.";

function texts(doc: ProseMirrorNode): { marks: string[]; text: string }[] {
  const found: { marks: string[]; text: string }[] = [];
  doc.descendants((node) => {
    if (node.isText) {
      found.push({ marks: node.marks.map((mark) => mark.type.name), text: node.text ?? "" });
    }
    return true;
  });
  return found;
}

test("the headless engine reads a person's address whose login holds a dot or a hyphen as one text with no link", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  expect(texts(parseMarkdown(`${PARAGRAPH}\n`))).toEqual([{ marks: [], text: PARAGRAPH }]);
});

test("a paste into the live editor keeps a person's address whose login holds a dot or a hyphen whole, with no link", async () => {
  await withMarksEditor("", async ({ view }) => {
    pastePlainText(view, `${PARAGRAPH}\n`);
    expect(texts(view.state.doc)).toEqual([{ marks: [], text: PARAGRAPH }]);
  });
});

test("the headless engine links an email typed straight after a link address's parenthesis", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  expect(texts(parseMarkdown("Mail \\[w](dispatch://ACME-1)me@example.com now.\n"))).toEqual([
    { marks: [], text: "Mail [w](dispatch://ACME-1)" },
    { marks: ["link"], text: "me@example.com" },
    { marks: [], text: " now." },
  ]);
});

test("the headless engine reads an empty document", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  expect(texts(parseMarkdown(""))).toEqual([]);
});
