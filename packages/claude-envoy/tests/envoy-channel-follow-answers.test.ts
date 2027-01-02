import { NO_NATIVE_SERVER } from "@legion/envoy-client/envoy-settings"
import { messageFor } from "@legion/envoy-client/errors"
import {
  FOLLOWED_BEFORE_THE_STOP,
  type FollowHost,
  followAnswersConformance,
} from "@legion/envoy-client/test/follow-answers-conformance"
import { createEnvoyClient } from "@legion/envoy-client/transport"
import { type ChannelToolRuntime, executeEnvoyTool } from "../src/envoy-channel-server"
import { inboundOffChannelSession } from "../src/envoy-off"
import { SessionIdentity } from "../src/session-identity"
import { recordingClient, useScratchState } from "./channel-session-harness"
import { startNative, tool } from "./native-session"
import { isolatePaneEnvironment } from "./pane-environment"
import { SESSION } from "./stopped-session"

isolatePaneEnvironment()

const scratchState = useScratchState()

const answers = (run: (name: string, input: object) => Promise<unknown>): FollowHost["call"] => {
  return async (name, args) => {
    try {
      return { answer: await run(name, args) }
    } catch (error) {
      return { refusal: messageFor(error) }
    }
  }
}

async function boot() {
  const run = await startNative()
  const { library } = run.envoy
  const { session } = run.process
  const host: FollowHost = {
    session: SESSION,
    call: answers((name, input) => tool(run, name, input)),
    listed: () => [...library.followed()],
    close: () => session.shutdown(),
  }
  return { host, library, session }
}

followAnswersConformance({
  "messages on": async () => (await boot()).host,
  "messages off": async () => {
    const identity = new SessionIdentity(SESSION, "/tmp")
    const client = {
      ...createEnvoyClient({ baseUrl: "http://127.0.0.1:9", fetch }),
      ...recordingClient([]),
    }
    const session = inboundOffChannelSession({
      identity,
      stateDirectory: scratchState(),
      why: NO_NATIVE_SERVER,
      client,
      stopping: () => false,
    })
    const runtime: ChannelToolRuntime = { identity, client, session, clientInstanceID: "process-1" }
    return {
      session: SESSION,
      call: answers((name, input) => executeEnvoyTool(runtime, name, input)),
      listed: () => [],
      close: () => session.shutdown(),
    }
  },
  stopping: async () => {
    const { host, library, session } = await boot()
    await session.follow([FOLLOWED_BEFORE_THE_STOP])
    const ended = Promise.withResolvers<void>()
    library.endsAfter = ended.promise
    const stopped = session.shutdown()
    return {
      ...host,
      close: async () => {
        ended.resolve()
        await stopped
      },
    }
  },
})
