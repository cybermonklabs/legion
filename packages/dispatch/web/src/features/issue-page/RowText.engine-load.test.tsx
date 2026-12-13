import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { loadedEngine } from "../refs/engine-state";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { RowText } from "./RowText";

test("a mounted row waits for the engine before drawing a refused block, then leaves its source lines out", async () => {
  expect(loadedEngine()).toBeUndefined();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReferenceNamesProvider>
          <RowText
            markdown={"Before.\n\n:::note\nInside.\n:::\n"}
            tree={{
              type: "doc",
              content: [
                { type: "paragraph", content: [{ type: "text", text: "Before." }] },
                { type: "paragraph", content: [{ type: "text", text: ":::note" }] },
                { type: "paragraph", content: [{ type: "text", text: "Inside." }] },
                { type: "paragraph", content: [{ type: "text", text: ":::" }] },
              ],
            }}
          />
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    expect(view.container.textContent).toBe("");
    await waitFor(() => expect(view.container.textContent).toContain("Inside."));
    expect(view.container.textContent).not.toContain(":::");
  } finally {
    view.unmount();
    client.clear();
  }
});
