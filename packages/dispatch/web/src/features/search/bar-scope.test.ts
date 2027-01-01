import { expect, test } from "bun:test";

import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { barTargets, scopeAtCursor } from "./bar-scope";

const block = "the block “The sextant sights the horizon.”";
const page = { block, issue: "CORE-1", project: "CORE" };

test("the chip the page leaves: the handoff acts on the issue, the new issue on its project", () => {
  expect(barTargets("page", page)).toEqual({ block: undefined, issue: "CORE-1", project: "CORE" });
});

test("the chip after Backspace: the handoff has no issue to act on, the new issue has the project", () => {
  expect(barTargets("project", page)).toEqual({
    block: undefined,
    issue: undefined,
    project: "CORE",
  });
});

test("the chip after Tab: the handoff acts on that block of its issue, the new issue on the project", () => {
  expect(barTargets("block", page)).toEqual({ block, issue: "CORE-1", project: "CORE" });
});

test("a page naming no block or issue leaves the block and the issue to no offer", () => {
  const bare = { block: undefined, issue: undefined, project: "CORE" };
  expect(barTargets("block", bare)).toEqual(bare);
  expect(barTargets("page", bare)).toEqual(bare);
});

test("with the cursor in a diagram's source, the chip names the block by that source alone", () => {
  const editable = document.createElement("div");
  editable.setAttribute("contenteditable", "true");
  editable.innerHTML =
    `<div ${BLOCK_ID_ATTRIBUTE}="b-1"><div contenteditable="false">Unable to render.</div>` +
    '<details open><summary contenteditable="false">Mermaid source</summary>' +
    "<pre><code>graph TD\n  Reader --&gt; Writer</code></pre></details></div>";
  document.body.append(editable);
  try {
    editable.focus();
    const source = editable.querySelector("code")?.firstChild;
    if (source == null) throw new Error("the diagram has no source");
    window.getSelection()?.collapse(source, 3);

    expect(scopeAtCursor()).toEqual({
      id: "b-1",
      label: "the block “graph TD Reader --> Writer”",
    });
  } finally {
    window.getSelection()?.removeAllRanges();
    editable.remove();
  }
});
