import {
  FOLLOWED_BEFORE_THE_STOP,
  type FollowHost,
  type FollowListener,
  followAnswersConformance,
} from "@legion/envoy-client/test/follow-answers-conformance"
import { codexConversations } from "./codex-record-fixture"

const openConversation = codexConversations()
const SESSION = "01a2b5d3-56bd-7681-b489-339810d0ce49"

async function boot(listener: FollowListener, env: Readonly<Record<string, string>> = {}) {
  const run = openConversation(SESSION, { listener })
  await run.start(run.rollout({ made: 1 }), { env })
  await run.callTool("envoy_whoami", {})
  const host: FollowHost = {
    session: SESSION,
    call: async (tool, args) => {
      const { result, error } = await run.callOnce(tool, args)
      return result === undefined
        ? { refusal: error?.message ?? "" }
        : { answer: JSON.parse(result.content[0]?.text ?? "") }
    },
    listed: run.listed,
    close: run.kill,
  }
  return { run, host }
}

followAnswersConformance({
  "messages on": async (listener) => (await boot(listener)).host,
  "messages off": async (listener) => (await boot(listener, { ENVOY_NATS_URL: "" })).host,
  stopping: async (listener) => {
    const { run, host } = await boot(listener)
    await run.callTool("envoy_subscribe", { topics: [FOLLOWED_BEFORE_THE_STOP] })
    const { began, release } = listener.holdLeaving()
    run.terminate()
    await began
    return {
      ...host,
      close: async () => {
        release()
        await run.kill()
      },
    }
  },
})
