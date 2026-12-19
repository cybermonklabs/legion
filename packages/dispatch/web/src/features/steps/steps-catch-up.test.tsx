import { expect, spyOn, test } from "bun:test";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { api } from "../../__tests__/shared-api";
import { issueStepsQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import type { IssueSteps } from "../../api/types";
import { type StepsCatchUpStart, useStepsCatchUp } from "./steps-catch-up";

/**
 * The shown readers of one issue's steps share one catch-up (`useStepsCatchUp`): the history in
 * Details (`catch-up`) and the Plan view (`once-if-unread`) shown together send the reads the
 * history sends alone, a read at once and one at each of the six catch-up times, on mount and
 * after an event that moves the steps.
 */

const NO_STEPS: IssueSteps = { issue: "CORE-1", tasks: [] };

function Reader({ start }: { start: StepsCatchUpStart }) {
  useQuery({ ...issueStepsQuery("CORE-1"), enabled: false, retry: false });
  useStepsCatchUp("CORE-1", true, start);
  return null;
}

/** The steps reads sent on mount and after one refresh of the read, with `starts` shown. */
async function readsOf(
  starts: readonly StepsCatchUpStart[]
): Promise<{ event: number; mount: number }> {
  let reads = 0;
  const listSteps = spyOn(api, "listSteps").mockImplementation(async () => {
    reads += 1;
    return NO_STEPS;
  });
  const client = new DispatchQueryClient();
  let mount = 0;
  try {
    await onFakeClock(async () => {
      const view = render(
        <QueryClientProvider client={client}>
          {starts.map((start) => (
            <Reader key={start} start={start} />
          ))}
        </QueryClientProvider>
      );
      await tick(400_000, 1_000);
      mount = reads;
      reads = 0;
      act(() =>
        refreshQueries(client, [{ exact: true, queryKey: issueStepsQuery("CORE-1").queryKey }])
      );
      await tick(400_000, 250);
      view.unmount();
    });
  } finally {
    client.clear();
    listSteps.mockRestore();
  }
  return { event: reads, mount };
}

test("the history in Details and the Plan view shown together read the steps as the history does alone", async () => {
  const alone = await readsOf(["catch-up"]);
  const both = await readsOf(["catch-up", "once-if-unread"]);
  expect(alone).toEqual({ event: 7, mount: 7 });
  expect(both).toEqual(alone);
});
