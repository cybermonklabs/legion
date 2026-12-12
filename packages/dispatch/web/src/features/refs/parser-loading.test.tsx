import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import type { DisplayTree } from "../../api/types";
import { useDraftPills } from "../conversation/draft-pills";
import { textareaListKey } from "../conversation/textarea-list-tab";
import { useNodeLine } from "../issue-page/node-line";
import { RowText } from "../issue-page/RowText";
import * as engineState from "./engine-state";
import * as markdownEngine from "./markdown-engine";
import { ReferenceNamesProvider } from "./reference-names";

const TREE: DisplayTree = {
  type: "doc",
  content: [{ type: "paragraph", content: [{ type: "text", text: "Server words" }] }],
};

function providers() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return {
    clear: () => client.clear(),
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
        </MemoryRouter>
      </QueryClientProvider>
    ),
  };
}

/** Keep the parser cold even if another row loaded it. These rows observe load requests, not
 * parse answers; the engine and display tests exercise the real assembly. */
function coldParser() {
  const snapshot = spyOn(engineState, "useLoadedMarkdownEngine").mockReturnValue(undefined);
  const warm = spyOn(markdownEngine, "warmMarkdownRenderer").mockResolvedValue(undefined);
  return {
    warm,
    restore: () => {
      warm.mockRestore();
      snapshot.mockRestore();
    },
  };
}

test("RowText starts no parser load with a server tree and starts one when the tree is missing", async () => {
  const parser = coldParser();
  const context = providers();
  const view = render(<RowText markdown="Fallback words" tree={TREE} />, context);
  try {
    await waitFor(() => expect(view.container.textContent).toBe("Server words"));
    expect(parser.warm).not.toHaveBeenCalled();
    view.rerender(<RowText markdown="Fallback words" />);
    expect(parser.warm).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    context.clear();
    parser.restore();
  }
});

test("useNodeLine starts no parser load with a server tree and starts one when the tree is missing", async () => {
  const parser = coldParser();
  const context = providers();
  const node = {
    id: "comment",
    source: undefined,
    text: "Fallback words",
    type: "comment" as const,
  };
  const view = renderHook(
    ({ tree }: { tree: DisplayTree | undefined }) =>
      useNodeLine({ ...node, tree }, { surface: "node-row-first-line" }),
    { ...context, initialProps: { tree: TREE as DisplayTree | undefined } }
  );
  try {
    await waitFor(() => expect(view.result.current.line).toBe("Server words"));
    expect(parser.warm).not.toHaveBeenCalled();
    view.rerender({ tree: undefined });
    expect(parser.warm).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    context.clear();
    parser.restore();
  }
});

test("useDraftPills starts no parser load for an empty draft and starts one for a nonempty draft", async () => {
  const parser = coldParser();
  const context = providers();
  const view = renderHook(({ draft }) => useDraftPills(draft, undefined), {
    ...context,
    initialProps: { draft: "" },
  });
  try {
    expect(parser.warm).not.toHaveBeenCalled();
    view.rerender({ draft: "Draft words" });
    await waitFor(() => expect(parser.warm).toHaveBeenCalledTimes(1));
  } finally {
    view.unmount();
    context.clear();
    parser.restore();
  }
});

test("a textarea host starts the parser load after its first paint", async () => {
  const loaded = spyOn(engineState, "loadedEngine").mockReturnValue(undefined);
  const warm = spyOn(markdownEngine, "warmMarkdownRenderer").mockResolvedValue(undefined);
  const view = renderHook(() => markdownEngine.useWarmMarkdownEngineAfterPaint());
  try {
    expect(warm).not.toHaveBeenCalled();
    await waitFor(() => expect(warm).toHaveBeenCalledTimes(1));
  } finally {
    view.unmount();
    warm.mockRestore();
    loaded.mockRestore();
  }
});

test("Tab before the parser is ready keeps native Tab and leaves the text unchanged", () => {
  const loaded = spyOn(engineState, "loadedEngine").mockReturnValue(undefined);
  const field = document.createElement("textarea");
  field.value = "- one\n- two";
  document.body.append(field);
  field.focus();
  field.setSelectionRange(field.value.length, field.value.length);
  const event = new KeyboardEvent("keydown", { cancelable: true, key: "Tab" });
  try {
    expect(textareaListKey(event, field)).toBe(false);
    expect(event.defaultPrevented).toBe(false);
    expect(field.value).toBe("- one\n- two");
  } finally {
    field.remove();
    loaded.mockRestore();
  }
});
