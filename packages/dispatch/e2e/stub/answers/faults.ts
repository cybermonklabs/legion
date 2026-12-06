/** The server's fault points (plan D11): `PUT /api/v1/_test/faults/{point}` sets one and `DELETE`
 *  clears it, each answered 204 (`packages/envoy/internal/dispatch/api/fault_hook.go`), on a
 *  server run with `DISPATCH_TEST_HOOKS=1`. A state that needs the server's own 5xx sets its point;
 *  the value test clears every point before it makes the next state, since a point outlives a
 *  database reset. */
import type { StateHarness } from "./types";

export const FAULT_POINTS = ["event-head", "search-results"] as const;

export type FaultPoint = (typeof FAULT_POINTS)[number];

/** Sets (`PUT`) or clears (`DELETE`) `point` on the server `api` reaches, as the e2e agent. */
export async function writeFaultPoint(
  api: StateHarness["api"],
  method: "PUT" | "DELETE",
  point: FaultPoint
): Promise<void> {
  const response = await fetch(new URL(`/api/v1/_test/faults/${point}`, api.baseUrl), {
    method,
    headers: {
      Authorization: `Bearer ${api.e2eAgentToken}`,
      Origin: api.dashboardOrigin,
    },
  });
  if (response.status !== 204) {
    throw new Error(
      `${method} /api/v1/_test/faults/${point} failed: ${response.status} ${await response.text()}`
    );
  }
}
