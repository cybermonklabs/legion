import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ComponentType } from "react";
import type { Selection } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";
import { pageReceipt, timelineAnswer } from "../../../test/page-answers";

const { render, waitFor, within } = await registerDom(
  "http://activity.test/timeline?project=STARLING&hours=168"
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
      scope: { kind: "project", project: "STARLING" },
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
  const style = document.createElement("style");
  try {
    const Chart = (await loadChart()).default as unknown as ComponentType;
    const { container } = render(<Chart />);
    const note = within(container).getByRole("note");
    expect(note.textContent).toBe(
      "The activity chart could not load. Reload the page to try again."
    );
    // Fails if the note takes the chart's colour: that colour on the page background is too faint
    // to read as text.
    style.textContent = (
      await Bun.file(new URL("../../styles.css", import.meta.url)).text()
    ).replace(/^@(import|source) .*$/gm, "");
    // The colour tokens come from the design system, which the Vite build imports.
    style.textContent += ":root { --activity-medium: rgb(1, 2, 3); --color-text: rgb(4, 5, 6); }";
    document.head.append(style);
    expect(getComputedStyle(note).color).toBe("rgb(4, 5, 6)");
  } finally {
    style.remove();
    load.mockRestore();
  }
});

// Fails if one failed load of the chart's code leaves every later page with the note: React keeps
// what a lazy component loaded, so without a new one the chunk is never asked for again.
test("a chart whose code did not load is tried again by the next page that draws it", async () => {
  const selection: Selection = {
    scope: { kind: "project", project: "STARLING" },
    window: { hours: 168 },
  };
  const answer = timelineAnswer(pageReceipt(selection), 168, true);
  const fetchSpy = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(async () => Response.json(answer), { preconnect: globalThis.fetch.preconnect })
  );
  const load = spyOn(minimapChunk, "load").mockImplementation(() =>
    Promise.reject(new Error("The chunk answered 503."))
  );
  async function draw() {
    const view = render(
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
    await waitFor(() =>
      expect(view.container.querySelector(".chart-unavailable") !== null).toBe(true)
    );
    view.unmount();
    return load.mock.calls.length;
  }
  try {
    const first = await draw();
    // The second page asks for the chunk as it mounts, ahead of its data, and its chart asks again.
    expect((await draw()) - first).toBe(2);
  } finally {
    load.mockRestore();
    fetchSpy.mockRestore();
  }
});
