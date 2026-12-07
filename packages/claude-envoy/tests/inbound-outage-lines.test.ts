import { expect, test } from "bun:test"
import { INBOUND_RESTORED_LINES, INBOUND_UNAVAILABLE_LINES } from "../src/inbound-outage-lines"

test("each kind of outage is written to stderr in exactly its own words", () => {
  const unavailable = Object.fromEntries(
    Object.entries(INBOUND_UNAVAILABLE_LINES).map(([kind, lines]) => [
      kind,
      { line: lines.line("WHY"), told: lines.told },
    ]),
  )

  expect(unavailable).toEqual({
    unrecorded: {
      line: "envoy-channel: this session's registration is not recorded for certain (WHY), and the session registers again at every heartbeat\n",
      told: "that its registration is not recorded for certain",
    },
    refused: {
      line: "envoy-channel: this session receives nothing (WHY); registering again every heartbeat\n",
      told: "that it receives nothing",
    },
    no_relay: {
      line: "envoy-channel: this session receives nothing (WHY); registering again every heartbeat\n",
      told: "that it receives nothing",
    },
  })
})

test("the end of each kind of outage is written to stderr in exactly its own words", () => {
  expect(INBOUND_RESTORED_LINES).toEqual({
    unrecorded: {
      line: "envoy-channel: the listener recorded a registration of this session\n",
      told: "that the listener recorded its registration",
    },
    refused: {
      line: "envoy-channel: this session receives again: a registration was accepted\n",
      told: "that it receives again",
    },
    no_relay: {
      line: "envoy-channel: this session receives again: a registration was accepted\n",
      told: "that it receives again",
    },
  })
})
