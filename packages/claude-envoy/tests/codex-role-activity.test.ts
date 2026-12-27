import { expect, test } from "bun:test"
import { LegionActivityRequest, type LegionActivityRequestBody } from "@legion/contracts/legion-api"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { until } from "@legion/test-fixtures/wait"
import { codexRoleFixture, registration, startPhaseFixture, threadId } from "./codex-role-fixture"

const { socketScratch } = codexRoleFixture()

async function lifecycleBeside(answer: () => Response) {
  const reports: LegionActivityRequestBody[] = []
  const daemon = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    async fetch(request) {
      switch (new URL(request.url).pathname) {
        case "/legion/v1/claims/register":
          return Response.json(registration)
        case "/legion/v1/claims/ready":
          return new Response(null, { status: 204 })
        case "/legion/v1/claims/owed":
          return Response.json({ owes: false })
        case "/legion/v1/claims/activity":
          reports.push(LegionActivityRequest.parse(await request.json()))
          return answer()
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
  const lifecycle = await startPhaseFixture({
    home: socketScratch(),
    daemon: daemon.url.origin,
    generation: 3,
  })
  return { daemon, lifecycle, reports }
}

test("a Codex worker reports its background work when it changes and after each turn", async () => {
  const { daemon, lifecycle, reports } = await lifecycleBeside(
    () => new Response(null, { status: 204 }),
  )
  const work = () => reports.map(({ activity }) => activity.backgroundWork)
  try {
    const before = Date.now()
    await lifecycle.send(
      { event: "turn-started", text: "Work" },
      { event: "activity", kinds: ["subagent"] },
    )
    await lifecycle.handled()
    await until("the daemon to hear of the child", () => reports.length === 1)
    expect(work()).toEqual([{ running: true, kinds: ["subagent"] }])
    expect(reports[0]).toMatchObject({
      claimToken: registration.claimToken,
      sessionId: threadId,
      secret: registration.secret,
    })

    await lifecycle.send({ event: "turn-ended", lastAssistantText: "The child still works." })
    await lifecycle.handled()
    await until("the daemon to hear of the turn's end", () => reports.length > 1)
    expect(work().at(-1)).toEqual({ running: true, kinds: ["subagent"] })
    expect(Date.parse(reports.at(-1)?.activity.at ?? "")).toBeGreaterThanOrEqual(before)

    const heard = reports.length
    await lifecycle.send({ event: "activity", kinds: [] })
    await lifecycle.handled()
    await until("the daemon to hear that nothing runs", () => reports.length > heard)
    expect(work().at(-1)).toEqual({ running: false, kinds: [] })
    await lifecycle.close()
  } finally {
    await lifecycle.kill()
    await daemon.stop(true)
  }
})

test("a Codex worker whose control never said what runs reports no activity", async () => {
  const { daemon, lifecycle, reports } = await lifecycleBeside(
    () => new Response(null, { status: 204 }),
  )
  try {
    await lifecycle.send(
      { event: "turn-started", text: "Work" },
      { event: "turn-ended", lastAssistantText: "A command still runs." },
      { event: "probe" },
    )
    await lifecycle.handled()
    await lifecycle.close()
    expect(reports, "the daemon may close the pod of a worker that reports no work").toEqual([])
  } finally {
    await lifecycle.kill()
    await daemon.stop(true)
  }
})

test("a daemon that refuses an activity report does not stop the Codex worker", async () => {
  const { daemon, lifecycle, reports } = await lifecycleBeside(() =>
    Response.json({ error: "Invalid session secret" }, { status: 403 }),
  )
  try {
    await lifecycle.send({ event: "activity", kinds: ["async-job"] }, { event: "probe" })
    await lifecycle.handled()
    await until("the daemon to refuse the report", () => reports.length === 1)
    const said = await lifecycle.close()
    expect(said.trim(), "a refused report leaves a line for the operator").not.toBe("")
    expect(said).not.toContain(registration.secret)
  } finally {
    await lifecycle.kill()
    await daemon.stop(true)
  }
})
