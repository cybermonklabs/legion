import { UNREACHED_RETRY_MAX_MS } from "@legion/envoy-client/envoy-settings"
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
  github_withheld: {
    line: (why) =>
      `envoy-channel: the listener follows none of this session's GitHub topics now (${why}); the session's other messages still reach it if the listener already held its registration, and none reach it until a registration is accepted if it held none; registering again every heartbeat\n`,
    told: "that its GitHub messages are withheld",
  },
  refused: RECEIVES_NOTHING,
  unreached: {
    line: (why) =>
      `envoy-channel: this session's registration reached no listener (${why}); registering again within ${UNREACHED_RETRY_MAX_MS / 1000} s until a registration is accepted\n`,
    told: "that its registration reached no listener",
  },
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
  github_withheld: {
    line: "envoy-channel: the listener follows this session's GitHub topics again: a registration was accepted\n",
    told: "that the listener follows its GitHub topics again",
  },
  refused: RECEIVES_AGAIN,
  unreached: RECEIVES_AGAIN,
  no_relay: RECEIVES_AGAIN,
}
