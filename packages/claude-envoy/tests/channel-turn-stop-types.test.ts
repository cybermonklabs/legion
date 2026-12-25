import type { ClaudeStopHost } from "../src/claude-stop"
import {
  type ChannelSessionOptions,
  claudeTurnStopParts,
  startChannelSession,
} from "../src/envoy-channel-server"

declare const options: ChannelSessionOptions
declare const host: ClaudeStopHost

async function hostAndParts(): Promise<void> {
  await startChannelSession(options)
  await startChannelSession({ ...options, claudeStop: host }, claudeTurnStopParts)
  // @ts-expect-error A session that names a turn-stop host passes that host's parts with it.
  await startChannelSession({ ...options, claudeStop: host })
  // @ts-expect-error The parts hold the host's type, as the option's own type held it before them.
  await startChannelSession({ ...options, claudeStop: 42 }, claudeTurnStopParts)
}

void hostAndParts
