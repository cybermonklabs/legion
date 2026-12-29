import { type InboundOutageKind, UNREACHED_RETRY_TEXT } from "@legion/envoy-client/inbound-outage"

interface OutageLines {
  readonly line: (why: string, retrying?: string) => string
  readonly told: string
  readonly wakes: boolean
}

const RECEIVES_NOTHING: OutageLines = {
  line: (why) =>
    `envoy-channel: this session receives nothing (${why}); registering again every heartbeat\n`,
  told: "that it receives nothing",
  wakes: false,
}

export const INBOUND_UNAVAILABLE_LINES: Record<InboundOutageKind, OutageLines> = {
  unrecorded: {
    line: (why) =>
      `envoy-channel: this session's registration is not recorded for certain (${why}), and the session registers again at every heartbeat\n`,
    told: "that its registration is not recorded for certain",
    wakes: false,
  },
  github_withheld: {
    line: (why) =>
      `envoy-channel: the listener follows none of this session's GitHub topics now (${why}); the session's other messages still reach it if the listener already held its registration, and none reach it until a registration is accepted if it held none; registering again every heartbeat\n`,
    told: "that its GitHub messages are withheld",
    wakes: true,
  },
  refused: RECEIVES_NOTHING,
  unreached: {
    line: (why, retrying = UNREACHED_RETRY_TEXT) =>
      `envoy-channel: this session receives nothing (${why}); ${retrying}\n`,
    told: RECEIVES_NOTHING.told,
    wakes: false,
  },
  no_relay: RECEIVES_NOTHING,
}

interface RestoredLines {
  readonly line: string
  readonly told: string
  readonly wakes: boolean
}

const RECEIVES_AGAIN: RestoredLines = {
  line: "envoy-channel: this session receives again: a registration was accepted\n",
  told: "that it receives again",
  wakes: false,
}

export const INBOUND_RESTORED_LINES: Record<InboundOutageKind, RestoredLines> = {
  unrecorded: {
    line: "envoy-channel: the listener recorded a registration of this session\n",
    told: "that the listener recorded its registration",
    wakes: false,
  },
  github_withheld: {
    line: "envoy-channel: the listener follows this session's GitHub topics again: a registration was accepted\n",
    told: "that the listener follows its GitHub topics again",
    wakes: true,
  },
  refused: RECEIVES_AGAIN,
  unreached: RECEIVES_AGAIN,
  no_relay: RECEIVES_AGAIN,
}
