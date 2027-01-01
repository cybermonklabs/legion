import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { DisplayTree, GraphReferences } from "@legion/contracts";
import type { ArchitectureComponentRead } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { displayTree } from "../../__tests__/display-trees";
import { graphNodeFields } from "../../__tests__/graph-fixture";
import { architectureTree } from "../../__tests__/search-fixture";
import { api } from "../../api/client";
import { warmMarkdownRenderer } from "./markdown-engine";
import { architectureQuery } from "./reference-queries";
import { blockText, blockTextTree, useReferenceTarget } from "./reference-target";
import { parseNodeReference } from "./routes";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = () => {};

afterEach(() => {
  restore();
});

function renderTarget(queryClient: QueryClient, route: Parameters<typeof useReferenceTarget>[0]) {
  return renderHook(() => useReferenceTarget(route, { text: false }), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client: queryClient }, children),
  });
}

test("a component's card is described by its prose, and one whose prose is blank has no description", () => {
  const component = (id: string, title: string, prose: string): ArchitectureComponentRead => ({
    dependencies: [],
    depends_on: [],
    done: 0,
    external: false,
    id,
    issues: [],
    own_done: 0,
    own_total: 0,
    parent: null,
    paths: [],
    prose,
    prose_tree: displayTree(prose),
    source: "cybermonklabs/legion",
    title,
    total: 0,
  });
  const relay = component("relay", "The relay", "Carries **events** between sessions.");
  const tree = architectureTree({
    components: [
      relay,
      component("server", "Dispatch server", ""),
      component("broker", "Secrets broker", "  \n"),
    ],
  });
  const getArchitecture = spyOn(api, "getArchitecture").mockResolvedValue(tree);
  restore = () => getArchitecture.mockRestore();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(architectureQuery("CORE").queryKey, tree);
  const read = (id: string) => {
    const hook = renderTarget(queryClient, { id, kind: "component", project: "CORE" });
    const { description, descriptionTree, title } = hook.result.current;
    hook.unmount();
    return { description, descriptionTree, title };
  };
  expect(read("relay")).toEqual({
    description: "Carries **events** between sessions.",
    descriptionTree: relay.prose_tree,
    title: "The relay",
  });
  expect(read("server")).toEqual({
    description: undefined,
    descriptionTree: undefined,
    title: "Dispatch server",
  });
  expect(read("broker")).toEqual({
    description: undefined,
    descriptionTree: undefined,
    title: "Secrets broker",
  });
});

const PLAN_TASK = "dispatch://CORE-1/artifact/plan-md#b-t1";

function blockRead(text: string, tree?: DisplayTree): GraphReferences {
  const node = { ...graphNodeFields(), block_id: "t1", id: "plan-md#t1", kind: "block" as const };
  return { edges: [], node: { ...node, ref: PLAN_TASK, text, text_tree: tree } };
}

test.each([
  [
    "cut inside a long opener",
    `:::plan_task{#t1 serves="${"dispatch://CORE-1/spec#b-r1 ".repeat(20)}`,
    "",
  ],
  [
    "a short opener before its words",
    ':::plan_task{#t1 serves="dispatch://CORE-1/spec#b-r1"}\nShip it on Friday.',
    "Ship it on Friday.",
  ],
] as const)(
  "a block read without its tree, %s, is titled by its words or not at all",
  async (_, text, words) => {
    const tree = displayTree(text);
    expect(blockText(blockRead(text).node)).toBe(words);
    expect(blockTextTree(blockRead(text, tree).node)).toBe(words === "" ? undefined : tree);
    const getReferences = spyOn(api, "getReferences").mockResolvedValue(blockRead(text));
    restore = () => getReferences.mockRestore();
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const hook = renderTarget(queryClient, parseNodeReference(PLAN_TASK));
    try {
      await waitFor(() => expect(hook.result.current.answered).toBe(true));
      expect(hook.result.current.title).toBe(words);
      expect(hook.result.current.description).toBeUndefined();
    } finally {
      hook.unmount();
    }
  }
);
