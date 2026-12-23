import type { DispatchClient } from "@legion/envoy-client/dispatch-http"

/**
 * Gives `client` Dispatch's handoff routes, answered as a Dispatch that takes each handoff record
 * and each clear does, where the stand-in serves none of its own, and returns it: a session that
 * keeps records asks for a record before every hand-over and clears the record of a Send its host
 * refused having written nothing (`../src/user-turn-router`, `recordHandoffByRecords`,
 * `clearHandoff`). Each such call is pushed to `calls` as `record <id>#<attempt>` or
 * `clear <id>#<attempt>`, where given. The routes are put on the stand-in itself, so a session
 * reaches its other calls in as many steps as before; a client that serves both routes, as
 * Dispatch's own does, is left as it is.
 */
export function withHandoffRoutes<T extends DispatchClient | undefined>(
  client: T,
  calls?: string[],
): T {
  if (client === undefined) return client
  const answered = (call: string) => async (id: string, attempt: number) => {
    calls?.push(`${call} ${id}#${attempt}`)
    return { message_id: id, body: "", delivery: "steer" }
  }
  const routes = client as unknown as Record<string, unknown>
  if (!("recordMessageDeliveryHandoff" in routes)) {
    routes["recordMessageDeliveryHandoff"] = answered("record")
  }
  if (!("clearMessageDeliveryHandoff" in routes)) {
    routes["clearMessageDeliveryHandoff"] = answered("clear")
  }
  return client
}
