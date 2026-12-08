import { expect, jest, test } from "bun:test";
import { act, type RenderResult, render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, onRealTurns } from "../../../__tests__/fake-clock";
import { createApiClient } from "../../../api/client";
import { DispatchQueryClient } from "../../../api/query-client";
import { openInteractiveScope, READ_SCOPE_QUIET_MS } from "../../../api/read-purpose";
import { issueDetails } from "../decisions-filter/decisions-fixtures";
import { AppProviders } from "./stage-fixtures";
import { ViewDashboardSlot } from "./view-dashboard";

// Dashboard's code comes in a chunk of its own, which can take longer than a scope's quiet wait.
// The view's reads are the reads of the press that opened it all the same: what the view draws
// while the chunk loads holds the scope open (`useReadScopeHold`). This file draws the view once,
// so its first run waits for that chunk. Warm reruns keep the resolved lazy view and can read
// within the press's scope as soon as it draws.
test("Dashboard's first read, once its code lands after the quiet wait, is the press's", async () => {
  // Each read the page sends, as `<purpose> <path>`, with no answer: the row reads what each
  // read named itself, and nothing that an answer would draw.
  const sent: string[] = [];
  const client = new DispatchQueryClient({
    api: createApiClient((input, init) => {
      sent.push(`${new Headers(init?.headers).get("Dispatch-Web-Read")} ${String(input)}`);
      const { promise, reject } = Promise.withResolvers<Response>();
      const signal = init?.signal;
      signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    }),
    defaultOptions: { queries: { retry: false } },
  });
  const issue = issueDetails();
  let view: RenderResult | undefined;
  try {
    await onFakeClock(async () => {
      // The press that opens Dashboard opens a scope, as the page's watch of presses does.
      openInteractiveScope(client);
      view = render(
        <MemoryRouter>
          <AppProviders client={client}>
            <ViewDashboardSlot
              issue={issue}
              onAddressDrawn={() => {}}
              route={{ key: issue.key, kind: "issue" }}
            />
          </AppProviders>
        </MemoryRouter>
      );
      // When Dashboard is still undrawn, no other read may hold the scope open. A warm rerun
      // can already have drawn it and started its reads inside the press's scope.
      const dashboard = view.container.querySelector("[data-dashboard]");
      expect(dashboard).not.toBeNull();
      if (dashboard?.childElementCount === 0) {
        expect(client.isFetching()).toBe(0);
      }
      // On a cold run, the quiet wait runs out before the chunk lands.
      act(() => {
        jest.advanceTimersByTime(READ_SCOPE_QUIET_MS * 2);
      });
    });
    await onRealTurns(() => sent.length > 0, "Dashboard's first read");
    expect(sent.length).toBeGreaterThan(0);
    expect(sent[0]).toStartWith("interactive ");
  } finally {
    view?.unmount();
    client.clear();
  }
});
