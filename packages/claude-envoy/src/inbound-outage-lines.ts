import type { InboundOutageKind } from "@legion/envoy-client/inbound-outage"

interface OutageLines {
  readonly line: (why: string) => string
  readonly told: string
}

const RECEIVES_NOTHING: OutageLines = {
  line: (why) =>
    `envoy-channel: this session receives nothing (${why}); registering again every heartbeat\n`,
  told: "that it receives nothing",
}

export const INBOUND_UNAVAILABLE_LINES: Record<InboundOutageKind, OutageLines> = {
  unrecorded: {
    line: (why) =>
      `envoy-channel: this session's registration is not recorded for certain (${why}), and the session registers again at every heartbeat\n`,
    told: "that its registration is not recorded for certain",
  },
  deferred: {
    line: (why) =>
      `envoy-channel: the listener put this session's registration off (${why}) and changed nothing: a consumer the session already has keeps delivering, and the session registers again at every heartbeat\n`,
    told: "that the listener put its registration off",
  },
  refused: RECEIVES_NOTHING,
  no_relay: RECEIVES_NOTHING,
}

interface RestoredLines {
  readonly line: string
  readonly told: string
}

const RECEIVES_AGAIN: RestoredLines = {
  line: "envoy-channel: this session receives again: a registration was accepted\n",
  told: "that it receives again",
}

export const INBOUND_RESTORED_LINES: Record<InboundOutageKind, RestoredLines> = {
  unrecorded: {
    line: "envoy-channel: the listener recorded a registration of this session\n",
    told: "that the listener recorded its registration",
  },
  deferred: {
    line: "envoy-channel: the listener accepted a registration of this session after it put one off\n",
    told: "that the listener accepted its registration",
  },
  refused: RECEIVES_AGAIN,
  no_relay: RECEIVES_AGAIN,
}
