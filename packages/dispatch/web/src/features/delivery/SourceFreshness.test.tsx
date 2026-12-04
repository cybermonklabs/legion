import { expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { setPeriodForTests } from "../../lib/periods";
import { SourceFreshness } from "./SourceFreshness";

test("the freshness line redraws once its injected tick passes, not before", async () => {
  const tickMs = 73;
  setPeriodForTests("sourceFreshnessTick", tickMs);
  await onFakeClock(async () => {
    jest.setSystemTime(new Date("2026-09-10T12:00:00.000Z"));
    const client = new QueryClient();
    const view = render(
      <QueryClientProvider client={client}>
        <SourceFreshness
          freshness={{
            last_error: null,
            last_event_at: null,
            last_reconcile_at: null,
            unfetchable_count: 0,
          }}
          readAtMs={Date.now() - (1_000 - tickMs)}
        />
      </QueryClientProvider>
    );
    try {
      await jump(tickMs - 2);
      expect(view.getByText("Dispatch 0 s ago")).toBeInTheDocument();
      await jump(0);
      expect(view.getByText("Dispatch 1 s ago")).toBeInTheDocument();
    } finally {
      view.unmount();
      client.clear();
    }
  });
});
