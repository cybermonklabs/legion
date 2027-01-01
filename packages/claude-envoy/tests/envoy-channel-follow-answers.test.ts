import { messageFor } from "@legion/envoy-client/errors"
import {
  FOLLOWED_BEFORE_THE_STOP,
  type FollowHost,
  type FollowListener,
  followAnswersConformance,
  NO_NATS_SERVER,
} from "@legion/envoy-client/test/follow-answers-conformance"
import { createEnvoyClient } from "@legion/envoy-client/transport"
import {
  type ChannelSession,
  executeEnvoyTool,
  startChannelSession,
} from "../src/envoy-channel-server"
import { inboundOffChannelSession } from "../src/envoy-off"
import { SessionIdentity } from "../src/session-identity"
import { FakeNats, noInterest, sessionOptions, useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const scratchState = useScratchState()
const SESSION = "ses_answers"

type Options = ReturnType<typeof sessionOptions>

function listenerClient(listener: FollowListener) {
  const listed = new Set<string>()
  const client = createEnvoyClient({
    baseUrl: "http://listener",
    fetch: async (url, init) => {
      const request =
        url instanceof Request ? new Request(url, init) : new Request(String(url), init)
      const { pathname } = new URL(request.url)
      if (request.method === "DELETE") {
        await listener.leave()
        return new Response(null, { status: 200 })
      }
      const row = noInterest(SESSION)
      if (request.method === "GET") return Response.json({ ...row, topics: [...listed] })
      const body = (await request.json()) as { readonly topics?: readonly string[] }
      const topics = body.topics ?? []
      if (pathname === "/v1/interests/subscribe") {
        const failure = listener.failure(topics)
        if (failure !== undefined) return failure
        for (const topic of topics) listed.add(topic)
        return Response.json({ ...row, topics: [...listed], ...listener.warnings(SESSION) })
      }
      if (pathname === "/v1/interests/unsubscribe") {
        const failure = listener.failure()
        if (failure !== undefined) return failure
        for (const topic of topics) listed.delete(topic)
        return Response.json({ removed: topics })
      }
      return Response.json(row)
    },
  })
  return { client, listed }
}

async function boot(
  listener: FollowListener,
  start: (options: Options) => Promise<ChannelSession> = startChannelSession,
) {
  const { client, listed } = listenerClient(listener)
  const identity = new SessionIdentity(SESSION, "/tmp")
  const options = sessionOptions(identity, scratchState(), { connection: new FakeNats(), client })
  const session = await start(options)
  const runtime = { identity, client, session, clientInstanceID: options.clientInstanceID }
  const host: FollowHost = {
    session: SESSION,
    call: async (tool, args) => {
      try {
        return { answer: await executeEnvoyTool(runtime, tool, args) }
      } catch (error) {
        return { refusal: messageFor(error) }
      }
    },
    listed: () => [...listed],
    close: () => session.shutdown(),
  }
  return { host, session }
}

followAnswersConformance({
  "messages on": async (listener) => (await boot(listener)).host,
  "messages off": async (listener) => {
    const start = async ({ identity, stateDirectory }: Options) =>
      inboundOffChannelSession({
        identity,
        stateDirectory,
        why: NO_NATS_SERVER,
        stopping: () => false,
      })
    return (await boot(listener, start)).host
  },
  stopping: async (listener) => {
    const { host, session } = await boot(listener)
    await session.follow([FOLLOWED_BEFORE_THE_STOP])
    const { began, release } = listener.holdLeaving()
    const stopped = session.shutdown()
    await began
    return {
      ...host,
      close: async () => {
        release()
        await stopped
      },
    }
  },
})
