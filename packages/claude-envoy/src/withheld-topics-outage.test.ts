import { describe, expect, test } from "bun:test"
import type { InboundOutage } from "@legion/envoy-client/inbound-outage"
import { EnvoyApiError, EnvoyUnreachedError } from "@legion/envoy-client/transport"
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
    expect(told.map((o) => o.kind)).toEqual(["refused", "github_withheld"])

    tracker.accepted()

    const kinds = restored.map(({ kind }) => kind)
    expect(kinds).toContain("refused")
    expect(kinds).toContain("github_withheld")
  })

  for (const kind of ["refused", "unreached", "no_relay"]) {
    test(`GitHub loss after ${kind} is told once even across an hour`, () => {
      let now = 0
      const told: string[] = []
      const tracker = inboundUnavailableWithTopics((o) => told.push(o.kind), { now: () => now })
      tracker.accepted()
      if (kind === "no_relay") tracker.noRelay(new Error("no relay"))
      else if (kind === "unreached") tracker.refused(new EnvoyUnreachedError("no listener"))
      else tracker.refused(new Error("no_grant"))
      tracker.refused(repositoriesUnknownError())
      now += 3_600_001
      tracker.refused(repositoriesUnknownError())
      expect(told).toEqual([kind, "github_withheld"])
      tracker.accepted()
      tracker.refused(repositoriesUnknownError())
      expect(told).toEqual([kind, "github_withheld", "github_withheld"])
    })
  }

  for (const end of ["accepted", "sessionChanged"] as const) {
    test(`a failed notice retries, but its late rejection after ${end} cannot rearm the next notice`, () => {
      const attempts: (() => void)[] = []
      const tracker = inboundUnavailableWithTopics((o, telling) => {
        if (o.kind === "github_withheld") attempts.push(telling.rearm)
      })
      tracker.refused(new Error("no_grant"))
      tracker.refused(repositoriesUnknownError())
      expect(attempts).toHaveLength(1)
      const retry = attempts[0]
      if (!retry) throw new Error("missing retry for the first display")
      retry()
      tracker.refused(repositoriesUnknownError())
      expect(attempts).toHaveLength(2)
      tracker[end]()
      tracker.refused(repositoriesUnknownError())
      const stale = attempts[1]
      if (!stale) throw new Error("missing retry for the second display")
      stale()
      tracker.refused(repositoriesUnknownError())
      expect(attempts).toHaveLength(3)
    })
  }
})
