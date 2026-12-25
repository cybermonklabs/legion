import type { DispatchClient } from "@legion/envoy-client/dispatch-http"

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
