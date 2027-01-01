import { type InboundOutageKind, UNREACHED_RETRY_TEXT } from "@legion/envoy-client/inbound-outage"

interface OutageLines {
  readonly line: (why: string, retrying?: string) => string
}

const RECEIVES_NOTHING: OutageLines = {
  line: (why) =>
    `envoy-channel: this session receives nothing (${why}); registering again every heartbeat\n`,
}

export const INBOUND_UNAVAILABLE_LINES: Record<InboundOutageKind, OutageLines> = {
  unrecorded: {
    line: (why) =>
      `envoy-channel: this session's registration is not recorded for certain (${why}), and the session registers again at every heartbeat\n`,
  },
  github_withheld: {
    line: (why) =>
      `envoy-channel: the listener follows none of this session's GitHub topics now (${why}); the session's other messages still reach it if the listener already held its registration, and none reach it until a registration is accepted if it held none; registering again every heartbeat\n`,
  },
  refused: RECEIVES_NOTHING,
  unreached: {
    line: (why, retrying = UNREACHED_RETRY_TEXT) =>
      `envoy-channel: this session receives nothing (${why}); ${retrying}\n`,
  },
  no_relay: RECEIVES_NOTHING,
}

interface RestoredLines {
  readonly line: string
}

const RECEIVES_AGAIN: RestoredLines = {
  line: "envoy-channel: this session receives again: a registration was accepted\n",
}

export const INBOUND_RESTORED_LINES: Record<InboundOutageKind, RestoredLines> = {
  unrecorded: {
    line: "envoy-channel: the listener recorded a registration of this session\n",
  },
  github_withheld: {
    line: "envoy-channel: the listener follows this session's GitHub topics again: a registration was accepted\n",
  },
  refused: RECEIVES_AGAIN,
  unreached: RECEIVES_AGAIN,
  no_relay: RECEIVES_AGAIN,
}
