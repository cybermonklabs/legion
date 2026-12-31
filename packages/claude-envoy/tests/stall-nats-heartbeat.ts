import { writeFileSync } from "node:fs"
import { NatsConnectionImpl } from "@nats-io/nats-core/internal"

const { TEST_STALL_NATS_URL: proxyUrl, TEST_STALL_NATS_OPTIONS: optionsPath } = process.env
if (!proxyUrl || !optionsPath)
  throw new Error("the stall test must name its proxy and options file")

const connect = NatsConnectionImpl.connect
NatsConnectionImpl.connect = function connectThroughStallProxy(options = {}) {
  const { servers, pingInterval, maxPingOut, timeout, reconnectTimeWait } = options
  if (Array.isArray(servers) && servers.length === 1 && servers[0] === proxyUrl) {
    writeFileSync(
      optionsPath,
      JSON.stringify({ pingInterval, maxPingOut, timeout, reconnectTimeWait }),
    )
    return connect.call(this, { ...options, pingInterval: 2_000 })
  }
  return connect.call(this, options)
}
