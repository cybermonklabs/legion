import { describe, expect, test } from "bun:test"
import type { InboundOutage } from "@legion/envoy-client/inbound-outage"
import { EnvoyApiError } from "@legion/envoy-client/transport"
import { inboundUnavailableWithTopics } from "./withheld-topics-outage"

function repositoriesUnknownError(): EnvoyApiError {
  return new EnvoyApiError({
    method: "POST",
    url: "/v1/interests/subscribe",
    status: 503,
    responseBody: JSON.stringify({
      error: "repositories unknown",
      reason: "repositories_unknown",
    }),
  })
}

describe("inboundUnavailableWithTopics", () => {
  test("forwards sessionChanged to the wrapped tracker", () => {
    const told: InboundOutage[] = []
    const restored: InboundOutage[] = []
    const tracker = inboundUnavailableWithTopics((outage) => told.push(outage), {
      restored: (outage) => restored.push(outage),
    })
    tracker.sessionChanged()
    expect(told).toEqual([])
    expect(restored).toEqual([])
  })

  test("passes github_withheld to restored when superseded by a deeper outage", () => {
    const told: InboundOutage[] = []
    const restored: InboundOutage[] = []
    const tracker = inboundUnavailableWithTopics((outage) => told.push(outage), {
      restored: (outage) => restored.push(outage),
    })

    tracker.refused(repositoriesUnknownError())
    expect(told).toHaveLength(1)
    expect(told[0]?.kind).toBe("github_withheld")

    tracker.refused(new Error("connection refused"))
    expect(told).toHaveLength(2)
    expect(told[1]?.kind).toBe("refused")

    tracker.accepted()

    const kinds = restored.map(({ kind }) => kind)
    expect(kinds).toContain("refused")
    expect(kinds).toContain("github_withheld")
  })

  test("does not duplicate github_withheld in restored when it is already the deepest", () => {
    const told: InboundOutage[] = []
    const restored: InboundOutage[] = []
    const tracker = inboundUnavailableWithTopics((outage) => told.push(outage), {
      restored: (outage) => restored.push(outage),
    })

    tracker.refused(repositoriesUnknownError())

    tracker.accepted()

    const githubRestored = restored.filter(({ kind }) => kind === "github_withheld")
    expect(githubRestored).toHaveLength(1)
  })

  test("second cycle after recovery produces a separate restored call", () => {
    const told: InboundOutage[] = []
    const restored: InboundOutage[] = []
    const tracker = inboundUnavailableWithTopics((outage) => told.push(outage), {
      restored: (outage) => restored.push(outage),
    })

    tracker.refused(repositoriesUnknownError())
    tracker.refused(new Error("refused completely"))
    tracker.accepted()
    const afterFirst = restored.filter(({ kind }) => kind === "github_withheld").length

    tracker.refused(repositoriesUnknownError())
    tracker.accepted()
    const afterSecond = restored.filter(({ kind }) => kind === "github_withheld").length
    expect(afterSecond).toBe(afterFirst + 1)
  })

  test("sessionChanged clears tracked withheld so the wrapper does not add a duplicate on accepted", () => {
    const told: InboundOutage[] = []
    const restored: InboundOutage[] = []
    const tracker = inboundUnavailableWithTopics((outage) => told.push(outage), {
      restored: (outage) => restored.push(outage),
    })

    tracker.refused(repositoriesUnknownError())
    tracker.refused(new Error("refused completely"))
    tracker.sessionChanged()
    tracker.accepted()

    const githubCount = restored.filter(({ kind }) => kind === "github_withheld").length
    expect(githubCount).toBe(0)
  })

  test("deeper outage first, then github_withheld: both appear in restored", () => {
    const told: InboundOutage[] = []
    const restored: InboundOutage[] = []
    const tracker = inboundUnavailableWithTopics((outage) => told.push(outage), {
      restored: (outage) => restored.push(outage),
    })

    tracker.refused(new Error("connection refused"))
    expect(told).toHaveLength(1)
    expect(told[0]?.kind).toBe("refused")

    tracker.refused(repositoriesUnknownError())
    expect(told).toHaveLength(1)

    tracker.accepted()

    const kinds = restored.map(({ kind }) => kind)
    expect(kinds).toContain("refused")
    expect(kinds).toContain("github_withheld")
  })

  test("red control: tell does not fire for github_withheld when a deeper outage is current", () => {
    const toldKinds: string[] = []
    const tracker = inboundUnavailableWithTopics((outage) => toldKinds.push(outage.kind), {})

    tracker.refused(new Error("connection refused"))
    expect(toldKinds).toEqual(["refused"])

    tracker.refused(repositoriesUnknownError())
    expect(toldKinds).toEqual(["refused"])

    tracker.accepted()
    tracker.refused(repositoriesUnknownError())
    expect(toldKinds).toEqual(["refused", "github_withheld"])
  })
})

describe("episode counter: late rejection does not clear the new episode's flag", () => {
  test("delayed failure from episode 0 does not reset episode 1's flag", async () => {
    let githubWithheldNoticed = false
    let githubWithheldEpisode = 0
    const errors: string[] = []
    let rejectNotice: ((err: Error) => void) | undefined
    let settled: Promise<void> | undefined

    const sendOnce = (_text: string): void => {
      if (githubWithheldNoticed) return
      githubWithheldNoticed = true
      const episode = githubWithheldEpisode
      const { promise, reject } = Promise.withResolvers<void>()
      rejectNotice = reject
      settled = promise.catch((err: Error) => {
        if (githubWithheldEpisode === episode) {
          githubWithheldNoticed = false
        }
        errors.push(err.message)
      })
    }

    sendOnce("episode 0 withheld")
    expect(githubWithheldNoticed).toBe(true)
    expect(rejectNotice).toBeDefined()
    expect(settled).toBeDefined()
    const rejectEpisode0 = rejectNotice as (err: Error) => void
    const settled0 = settled as Promise<void>

    githubWithheldNoticed = false
    githubWithheldEpisode += 1

    sendOnce("episode 1 withheld")
    expect(githubWithheldNoticed).toBe(true)

    rejectEpisode0(new Error("notice failed"))
    await settled0

    expect(githubWithheldNoticed).toBe(true)
    expect(errors).toEqual(["notice failed"])
  })

  test("red control: without the episode check, late failure clears the new episode's flag", async () => {
    let flag = false
    let rejectNotice: ((err: Error) => void) | undefined
    let settled: Promise<void> | undefined

    const sendBroken = (): void => {
      if (flag) return
      flag = true
      const { promise, reject } = Promise.withResolvers<void>()
      rejectNotice = reject
      settled = promise.catch(() => {
        flag = false
      })
    }

    sendBroken()
    expect(flag).toBe(true)
    expect(rejectNotice).toBeDefined()
    expect(settled).toBeDefined()
    const reject0 = rejectNotice as (err: Error) => void
    const settled0 = settled as Promise<void>

    flag = false

    sendBroken()
    expect(flag).toBe(true)

    reject0(new Error("late"))
    await settled0

    expect(flag).toBe(false)
  })
})

describe("late Claude episode rejection through real callbacks", () => {
  test("refused→accepted→refused cycle: late rejection from first episode does not clear the second", async () => {
    let githubWithheldNoticed = false
    let githubWithheldEpisode = 0
    let rejectNotice: ((err: Error) => void) | undefined
    let settled: Promise<void> | undefined
    const errors: string[] = []
    const restoredKinds: string[] = []

    const sendOnce = (_outage: { kind: string; why: string }): void => {
      if (githubWithheldNoticed) return
      githubWithheldNoticed = true
      const episode = githubWithheldEpisode
      const { promise, reject } = Promise.withResolvers<void>()
      rejectNotice = reject
      settled = promise.catch((err: Error) => {
        if (githubWithheldEpisode === episode) {
          githubWithheldNoticed = false
        }
        errors.push(err.message)
      })
    }

    const tracker = inboundUnavailableWithTopics(
      (outage) => {
        if (outage.kind === "github_withheld") {
          sendOnce(outage)
        }
      },
      {
        restored: (ended) => {
          restoredKinds.push(ended.kind)
          if (ended.kind === "github_withheld") {
            sendOnce(ended)
            githubWithheldNoticed = false
            githubWithheldEpisode += 1
          }
        },
      },
    )

    tracker.refused(repositoriesUnknownError())
    expect(githubWithheldNoticed).toBe(true)
    expect(githubWithheldEpisode).toBe(0)
    expect(rejectNotice).toBeDefined()
    expect(settled).toBeDefined()
    const rejectEpisode0 = rejectNotice as (err: Error) => void
    const settled0 = settled as Promise<void>

    tracker.accepted()
    expect(restoredKinds).toContain("github_withheld")
    expect(githubWithheldEpisode).toBe(1)
    expect(githubWithheldNoticed).toBe(false)

    tracker.refused(repositoriesUnknownError())
    expect(githubWithheldNoticed).toBe(true)
    expect(githubWithheldEpisode).toBe(1)

    rejectEpisode0(new Error("notice delivery failed"))
    await settled0

    expect(githubWithheldNoticed).toBe(true)
    expect(errors).toEqual(["notice delivery failed"])
  })

  test("red control: without the episode guard, late rejection clears the new episode's flag", async () => {
    let flag = false
    let rejectNotice: ((err: Error) => void) | undefined
    let settled: Promise<void> | undefined
    const restoredKinds: string[] = []

    const sendBroken = (): void => {
      if (flag) return
      flag = true
      const { promise, reject } = Promise.withResolvers<void>()
      rejectNotice = reject
      settled = promise.catch(() => {
        flag = false
      })
    }

    const tracker = inboundUnavailableWithTopics(
      (outage) => {
        if (outage.kind === "github_withheld") sendBroken()
      },
      {
        restored: (ended) => {
          restoredKinds.push(ended.kind)
          if (ended.kind === "github_withheld") {
            sendBroken()
            flag = false
          }
        },
      },
    )

    tracker.refused(repositoriesUnknownError())
    expect(flag).toBe(true)
    expect(rejectNotice).toBeDefined()
    expect(settled).toBeDefined()
    const reject0 = rejectNotice as (err: Error) => void
    const settled0 = settled as Promise<void>

    tracker.accepted()
    expect(restoredKinds).toContain("github_withheld")
    expect(flag).toBe(false)

    tracker.refused(repositoriesUnknownError())
    expect(flag).toBe(true)

    reject0(new Error("late"))
    await settled0

    expect(flag).toBe(false)
  })
})
