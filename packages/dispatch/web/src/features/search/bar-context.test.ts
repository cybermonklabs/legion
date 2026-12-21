import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { issueQuery, whoAmIQuery } from "../../api/queries";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { issue, specArtifact } from "../margin/margin-fixture";
import { capturePageSelection, pageContext, setSelectedIssues } from "./bar-scope";
import { useBarRequestContext } from "./useBarScope";

const documentPage = { pathname: "/issues/CORE-1/spec", search: "", hash: "" };
const selected = { address: documentPage, selection: { text: "the paragraph", block: "b1" } };

function roleTabClient(): QueryClient {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  return client;
}

function openRoleTab(client: QueryClient, path: string) {
  return renderHook(() => useBarRequestContext(true), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(
        QueryClientProvider,
        { client },
        createElement(MemoryRouter, { initialEntries: [path] }, children)
      ),
  });
}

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

test.each([
  ["plan", "plan_artifact_id", "release-sequence"],
  ["verification", "verification_artifact_id", "acceptance-record"],
] as const)("the %s tab sends its role document and pre-focus selection", (tab, roleField, slug) => {
  const path = `/issues/CORE-1/${tab}`;
  const client = roleTabClient();
  const key = issueQuery("CORE-1").queryKey;
  const details = {
    ...issue,
    artifacts: [
      specArtifact,
      { ...specArtifact, id: "role-doc", name: `${tab}.md`, primary: false, slug },
      { ...specArtifact, id: "not-the-role-doc", name: "notes.md", primary: false, slug: tab },
    ],
    [roleField]: "role-doc",
  };
  client.setQueryData(key, details);
  const editor = document.createElement("div");
  editor.contentEditable = "true";
  editor.setAttribute(BLOCK_ID_ATTRIBUTE, "role-block");
  const words = document.createTextNode("The chosen role text.");
  editor.append(words);
  const search = document.createElement("input");
  document.body.append(editor, search);
  const range = document.createRange();
  range.selectNodeContents(words);
  const selection = window.getSelection();
  editor.focus();
  selection?.removeAllRanges();
  selection?.addRange(range);
  const hook = openRoleTab(client, path);
  try {
    search.focus();
    expect(hook.result.current()).toEqual({
      path,
      project: "CORE",
      issue: "CORE-1",
      document: slug,
      selection: { text: "The chosen role text.", block: "role-block" },
    });
    client.setQueryData(key, { ...details, [roleField]: "" });
    expect(hook.result.current()).toEqual({ path, project: "CORE", issue: "CORE-1" });
  } finally {
    hook.unmount();
    client.clear();
    selection?.removeAllRanges();
    search.remove();
    editor.remove();
  }
});

test.each(["plan", "verification"] as const)("the %s tab does not guess an absent role", (tab) => {
  const path = `/issues/CORE-1/${tab}`;
  const client = roleTabClient();
  client.setQueryData(issueQuery("CORE-1").queryKey, {
    ...issue,
    artifacts: [{ ...specArtifact, primary: false, slug: tab }],
  });
  const hook = openRoleTab(client, path);
  try {
    expect(hook.result.current()).toEqual({ path, project: "CORE", issue: "CORE-1" });
  } finally {
    hook.unmount();
    client.clear();
  }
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
