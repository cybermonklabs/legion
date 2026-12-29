import { expect, spyOn, test } from "bun:test";
import { settled } from "@legion/test-fixtures/wait";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { Selection } from "../../../../shared/contract";
import {
  loadingAttribute,
  parseReadTag,
  type ReadTag,
  readHeader,
  windowKey,
} from "../../../../shared/page-markers";
import type { Markers } from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";
import { pageReceipt, timelineAnswer } from "../../../test/page-answers";
import { timelineReadPath } from "./first-read";

const { render, until, within } = await registerDom("http://activity.test/");
// React DOM must load after the DOM registration.
const { Inspector } = await import("./inspector");

const selection = {
  scope: { kind: "roots", roots: ["DEMO-1"] },
  window: { hours: 168 },
} satisfies Selection;
const receipt = pageReceipt(selection, 48);
const markerWindow = { from: "2026-12-23T20:00:00.000Z", to: receipt.window.to };
const mark = {
  id: "sample-event",
  at: markerWindow.from,
  kind: "compaction",
  label: "The fixture's compaction event",
  href: null,
};
const answer = {
  receipt: { ...receipt, window: markerWindow },
  markers: { rows: [mark], next: null },
} satisfies Markers;

test("a held Events panel marks loading and tags the selection while reading the marker range", async () => {
  const held = Promise.withResolvers<Response>();
  const sent = Promise.withResolvers<{ url: URL; tag: ReadTag | null }>();
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      (input: RequestInfo | URL, init?: RequestInit) => {
        sent.resolve({
          url: new URL(String(input), location.origin),
          tag: parseReadTag(new Headers(init?.headers).get(readHeader)),
        });
        return held.promise;
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  const issue = timelineAnswer(receipt, 1, true).issues.rows[0] ?? expect.unreachable();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <Inspector
        target={{ kind: "group", group: { kind: "issue", key: issue.key, row: issue } }}
        selection={selection}
        receipt={receipt}
        markerWindow={markerWindow}
        initialTab="events"
        headingRef={null}
        phone={false}
        close={() => {}}
        reload={() => {}}
        ask={() => {}}
      />
    </QueryClientProvider>
  );
  try {
    const request = await settled("the Timeline Events request", sent.promise);
    expect(request.url.pathname).toBe(`${timelineReadPath}/markers`);
    const panel = within(view.container).getByRole("tabpanel");
    const loading = within(panel).getByRole("status").hasAttribute(loadingAttribute);
    expect(within(panel).queryByText(mark.label)).toBeNull();
    held.resolve(Response.json(answer));
    await until("the fixture event to appear", () => within(panel).queryByText(mark.label));
    expect(within(panel).queryByRole("status")).toBeNull();
    expect(Object.fromEntries(request.url.searchParams)).toEqual({
      ...markerWindow,
      root: issue.key,
      issue: issue.key,
      generation: receipt.generation,
      visibilityRevision: "1",
    });
    expect({ loading, tag: request.tag }).toEqual({
      loading: true,
      tag: { role: "press", attempt: 1, window: windowKey(selection.window) },
    });
  } finally {
    view.unmount();
    held.resolve(Response.json(answer));
    client.clear();
    fetch.mockRestore();
  }
});
