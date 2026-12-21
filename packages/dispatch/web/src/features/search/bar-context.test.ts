import { expect, test } from "bun:test";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { capturePageSelection, pageContext, setSelectedIssues } from "./bar-scope";

const documentPage = { pathname: "/issues/CORE-1/spec", search: "", hash: "" };
const selected = { address: documentPage, selection: { text: "the paragraph", block: "b1" } };

test("the page reads the editor's selection before the search box takes focus", () => {
  const editor = document.createElement("div");
  editor.contentEditable = "true";
  const paragraph = document.createElement("p");
  paragraph.setAttribute(BLOCK_ID_ATTRIBUTE, "b1");
  const words = document.createTextNode("Take this paragraph only.");
  paragraph.append(words);
  editor.append(paragraph);
  const search = document.createElement("input");
  document.body.append(editor, search);
  const range = document.createRange();
  range.setStart(words, 5);
  range.setEnd(words, 19);
  editor.focus();
  const selection = window.getSelection();
  try {
    selection?.removeAllRanges();
    selection?.addRange(range);
    const captured = capturePageSelection(documentPage);
    search.focus();
    expect(pageContext(documentPage, false, captured).selection).toEqual({
      text: "this paragraph",
      block: "b1",
    });
    expect(capturePageSelection(documentPage)).toBeUndefined();
  } finally {
    selection?.removeAllRanges();
    search.remove();
    editor.remove();
  }
});
test("command context keeps selection only on the page that captured it", () => {
  expect(pageContext(documentPage, false, selected)).toEqual({
    path: "/issues/CORE-1/spec",
    project: "CORE",
    issue: "CORE-1",
    document: "spec",
    selection: { text: "the paragraph", block: "b1" },
  });
  expect(
    pageContext({ ...documentPage, pathname: "/issues/CORE-2/spec" }, false, selected)
  ).toEqual({
    path: "/issues/CORE-2/spec",
    project: "CORE",
    issue: "CORE-2",
    document: "spec",
  });
});

test("an issue list and a live agent use only the current page's context", () => {
  const list = { pathname: "/projects/CORE/issues", search: "", hash: "" };
  setSelectedIssues(["CORE-2", "CORE-1"], list);
  try {
    expect(pageContext(list, false).issues).toEqual(["CORE-2", "CORE-1"]);
    expect(
      pageContext({ ...list, pathname: "/projects/OTHER/issues" }, false).issues
    ).toBeUndefined();
    expect(pageContext({ ...list, search: "?q=new%20filter" }, false).issues).toBeUndefined();
    const session = "1e1b4068-ddf7-4732-a9f0-f1ee1d157a8a";
    const agent = { pathname: `/agents/${session}/live`, search: "", hash: "" };
    expect(pageContext(agent, false, selected)).toEqual({ path: agent.pathname, session });
  } finally {
    setSelectedIssues([]);
  }
});
