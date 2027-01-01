import { writeFileSync } from "node:fs"
import { NatsConnectionImpl } from "@nats-io/nats-core/internal"

const { TEST_STALL_NATS_URL: proxyUrl, TEST_STALL_NATS_OPTIONS: optionsPath } = process.env
if (!proxyUrl || !optionsPath)
  throw new Error("the stall test must name its proxy and options file")
const testPingInterval = Number(process.env["ENVOY_TEST_STALL_PING_MS"])
if (!Number.isSafeInteger(testPingInterval) || testPingInterval <= 0)
  throw new Error("the stall test must set a positive child heartbeat interval")

const connect = NatsConnectionImpl.connect
NatsConnectionImpl.connect = function connectThroughStallProxy(options = {}) {
  const { servers, pingInterval, maxPingOut, timeout, reconnectTimeWait } = options
  if (Array.isArray(servers) && servers.length === 1 && servers[0] === proxyUrl) {
    writeFileSync(
      optionsPath,
      JSON.stringify({ pingInterval, maxPingOut, timeout, reconnectTimeWait }),
    )
    return connect.call(this, { ...options, pingInterval: testPingInterval })
  }
  return connect.call(this, options)
}
