import { expect, test } from "bun:test"
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts"
import { DIRECT_POST, directReplyStandIn } from "@legion/envoy-client/test/direct-reply-stand-in"
import { ANSWER, type Host, SESSION, useAnsweringSessions } from "./answering-session"
import { personPostFrame } from "./dispatch-frames"

const { clock, machineOf, start, waitUntil } = useAnsweringSessions()

for (const host of ["Claude Code", "Codex"] as const satisfies readonly Host[]) {
  test.each([
    ["side question", "btw", "What blocks the release?", "answered-side-question"],
    ["command", "steer", "/model anthropic/opus", "answered-command"],
  ] as const)(
    `a ${host} %s answer retried after a session move keeps its original author and key`,
    async (_, mode, body, completion) => {
      const machine = await machineOf(host)
      const standIn = directReplyStandIn(() => "unavailable", body)
      const requests: { readonly key: string | null; readonly body: unknown }[] = []
      const fetchImpl = (async (input, init) => {
        const url = new URL(input instanceof Request ? input.url : input)
        if (url.pathname === `/api/v1/comments/${DIRECT_POST}/direct-replies`) {
          const headers = input instanceof Request ? input.headers : new Headers(init?.headers)
          const text = input instanceof Request ? await input.clone().text() : String(init?.body)
          requests.push({ key: headers.get(IDEMPOTENCY_KEY_HEADER), body: JSON.parse(text) })
        }
        return await standIn.fetchImpl(input, init)
      }) as typeof fetch
      const session = await start(machine, { ...standIn, fetchImpl })
      const raw = personPostFrame({
        session: SESSION,
        eventId: "reply-move",
        postId: DIRECT_POST,
        body,
        mode,
      })
      const answers = session.relay(raw)
      await waitUntil("the original session's first reply attempt", () => requests.length === 1)

      session.identity.set("ses_after_new")
      standIn.answers = () => "stored"
      await clock().advanceUntil(
        "the original answer to be confirmed",
        () => answers().includes("done"),
        {
          within: 1000,
          owner: `${session.scope}/answer:${DIRECT_POST}`,
        },
      )

      expect(requests).toHaveLength(2)
      expect(requests[0]?.key).toBeString()
      expect(requests[0]?.key).not.toBe("")
      expect(requests[1]).toEqual(requests[0])
      expect(requests[1]?.body).toMatchObject({ actor: { kind: "session", id: SESSION } })
      if (mode === "btw") expect(requests[1]?.body).toMatchObject({ body: ANSWER })
      else {
        expect(requests[1]?.body).toMatchObject({
          command_outcome: host === "Codex" ? "refused" : "ran",
        })
      }
      expect(await machine.completions()).toEqual([completion])
      expect(session.notices()).toEqual([])
    },
  )
}
