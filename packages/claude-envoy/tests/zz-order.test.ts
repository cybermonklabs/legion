import { expect, test } from "bun:test"
import { codexConversations, inputRows } from "./codex-record-fixture"

const open = codexConversations()
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const SEND = "019c0000-0000-7000-8000-000000000001"
const FAULTS = {
  "refuses the sign-in": () => Response.json({ code: "UNAUTHENTICATED", error: "the token is not accepted" }, { status: 401 }),
  "answers 503": () => Response.json({ code: "UNAVAILABLE", error: "starting" }, { status: 503 }),
  "never answers": () => new Promise<Response>(() => undefined),
} as const

for (const [name, fault] of Object.entries(FAULTS)) {
  for (const own of [false, true]) {
    for (const managed of [false, true]) {
      test(`ZZ Dispatch ${name}, own attempt on record ${own}, managed ${managed}`, async () => {
        const run = open(THREAD, { managed })
        const journal = run.rollout({ made: 1 })
        const env = managed ? { env: run.managedRole(journal) } : {}
        await run.start(journal, env)
        const asked = run.person(SEND, "Ship it.")
        if (own) {
          await run.killAt(asked, "accept", "before it")
          await run.start(journal, env)
        }
        const answer = run.dispatch.answer.bind(run.dispatch)
        let isOut = true
        const requests: string[] = []
        run.dispatch.answer = (url, init) => {
          if (!isOut || !url.pathname.includes(SEND)) return answer(url, init)
          requests.push(`${init?.method ?? "GET"}${url.pathname.split(SEND)[1]}`)
          return fault()
        }
        const start = performance.now()
        const sent = run.send({ ...asked, delivered: 2 })
        const mail = run.send(run.mail("evt-later", "later mail"))
        const order: string[] = []
        for (let shown = 0; shown < 2 && !mail.answers().includes("done"); shown += 1) {
          const queued = await run.nextRun()
          order.push(`${queued.message.includes("later mail") ? "mail" : "person"} at ${((performance.now() - start) / 1_000).toFixed(1)} s`)
          queued.end()
          journal.append(...inputRows(queued.message, queued.clientId))
          await run.until("a frame's answer", () => [sent, mail].some(({ answers }) => answers().includes(order.at(-1)?.startsWith("mail") ? "done" : "done")))
        }
        const before = JSON.stringify(sent.answers())
        isOut = false
        console.log(`ZZ ${name}, own attempt ${own}, managed ${managed}: person's message ${before}; order ${order.join(", ")}; asked ${requests.join(" ")}`)
        expect(order.some((each) => each.startsWith("mail"))).toBe(true)
      })
    }
  }
}
