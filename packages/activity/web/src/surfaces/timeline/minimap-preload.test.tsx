import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ComponentType } from "react";
import type { Selection } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";

const { render, waitFor, within } = await registerDom(
  "http://activity.test/timeline?project=INFRA&hours=168"
);
// React DOM and the page must load after the DOM registration.
const { default: timeline, minimapChunk, loadChart } = await import("./index");

// Fails if the chart's code loads only after the data: a cold page then waits for the data and
// then for a 500 KB chunk, one after the other.
test("the Timeline starts loading its chart while its data is still on the way", async () => {
  const fetchSpy = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(() => new Promise<Response>(() => {}), {
      preconnect: globalThis.fetch.preconnect,
    })
  );
  const load = spyOn(minimapChunk, "load").mockImplementation(() => new Promise(() => {}));
  try {
    const selection: Selection = {
      scope: { kind: "project", project: "INFRA" },
      window: { hours: 168 },
    };
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <timeline.Component
          selection={selection}
          setSelection={() => {}}
          onWindowRead={() => {}}
          queryParameters={new URLSearchParams()}
          setQueryParameters={() => {}}
          ask={() => {}}
        />
      </QueryClientProvider>
    );
    await waitFor(() => expect(fetchSpy).toHaveBeenCalled());
    await waitFor(() => expect(load).toHaveBeenCalledTimes(1));
  } finally {
    load.mockRestore();
    fetchSpy.mockRestore();
  }
});

// Fails if a chunk that does not load throws in the page: React would then clear the whole page,
// rows included, for a chart that only summarizes them.
test("a chart whose code does not load leaves a plain note, not a broken page", async () => {
  const load = spyOn(minimapChunk, "load").mockImplementation(() =>
    Promise.reject(new Error("The chunk answered 503."))
  );
  try {
    const Chart = (await loadChart()).default as unknown as ComponentType;
    const { container } = render(<Chart />);
    expect(within(container).getByRole("note").textContent).toBe(
      "The activity chart could not load. Reload the page to try again."
    );
  } finally {
    load.mockRestore();
  }
});
