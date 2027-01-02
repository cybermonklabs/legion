import {
  FOLLOWED_BEFORE_THE_STOP,
  type FollowHost,
  followAnswersConformance,
} from "@legion/envoy-client/test/follow-answers-conformance"
import { during, THREAD } from "./codex-native-session"
import { codexConversations } from "./codex-record-fixture"

const openConversation = codexConversations()

async function boot(env: Readonly<Record<string, string>> = {}) {
  const run = openConversation(THREAD)
  await run.start(run.rollout({ made: 1 }), { env })
  await run.callTool("envoy_whoami", {})
  const host: FollowHost = {
    session: THREAD,
    call: async (tool, args) => {
      const answer = run.askServer(tool, args)
      const { result, error } = await during(run, `the answer of ${tool}`, answer)
      return result == null
        ? { refusal: error?.message ?? "" }
        : { answer: JSON.parse(result.content[0]?.text ?? "") }
    },
    listed: run.listed,
    close: run.kill,
  }
  return { run, host }
}

followAnswersConformance({
  "messages on": async () => (await boot()).host,
  "messages off": async () => (await boot({ ENVOY_NATIVE_NATS_URL: "" })).host,
  stopping: async () => {
    const { run, host } = await boot()
    await run.callTool("envoy_subscribe", { topics: [FOLLOWED_BEFORE_THE_STOP] })
    await run.native.call("holdClose", THREAD)
    run.terminate()
    await run.until("the stop to close the session", async () => (await run.libraryOf())?.isClosed)
    return host
  },
})
