import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { displayTree } from "../../__tests__/display-trees";
import { architectureTree } from "../../__tests__/search-fixture";
import { api } from "../../api/client";
import type { ArchitectureComponentRead } from "../../api/types";
import { warmMarkdownRenderer } from "./markdown-engine";
import { architectureQuery, useReferenceTarget } from "./reference-target";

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
  // The engine gives each block an id of its own at each reading, so the described row's own
  // tree is the one its card must carry.
  const relay = component("relay", "The relay", "Carries **events** between sessions.");
  const tree = architectureTree({
    components: [
      relay,
      component("server", "Dispatch server", ""),
      component("broker", "Secrets broker", "  \n"),
    ],
  });
  // The architecture read holds no `staleTime`, so a mount asks it again: the spy answers the
  // tree the cache holds, and no read reaches the network.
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
