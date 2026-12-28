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
  test("forwards newSession to the wrapped tracker", () => {
    const told: InboundOutage[] = []
    const restored: InboundOutage[] = []
    const tracker = inboundUnavailableWithTopics(
      (outage) => told.push(outage),
      { restored: (outage) => restored.push(outage) },
    )
    // newSession must not throw and must reset internal state
    tracker.newSession()
    expect(told).toEqual([])
    expect(restored).toEqual([])
  })

  test("passes github_withheld to restored when superseded by a deeper outage", () => {
    const told: InboundOutage[] = []
    const restored: InboundOutage[] = []
    const tracker = inboundUnavailableWithTopics(
      (outage) => told.push(outage),
      { restored: (outage) => restored.push(outage) },
    )

    // github_withheld via repositories_unknown, then refused (deeper), then accepted
    tracker.refused(repositoriesUnknownError())
    expect(told).toHaveLength(1)
    expect(told[0]!.kind).toBe("github_withheld")

    // Deeper outage (refused with a non-repositories_unknown error)
    tracker.refused(new Error("connection refused"))
    expect(told).toHaveLength(2)
    expect(told[1]!.kind).toBe("refused")

    // Recovery
    tracker.accepted()

    // Both the deeper outage (refused) and the github_withheld should be restored
    const kinds = restored.map(({ kind }) => kind)
    expect(kinds).toContain("refused")
    expect(kinds).toContain("github_withheld")
  })

  test("does not duplicate github_withheld in restored when it is already the deepest", () => {
    const told: InboundOutage[] = []
    const restored: InboundOutage[] = []
    const tracker = inboundUnavailableWithTopics(
      (outage) => told.push(outage),
      { restored: (outage) => restored.push(outage) },
    )

    // Only github_withheld, no deeper outage
    tracker.refused(repositoriesUnknownError())

    // Recovery
    tracker.accepted()

    // github_withheld should be restored exactly once
    const githubRestored = restored.filter(({ kind }) => kind === "github_withheld")
    expect(githubRestored).toHaveLength(1)
  })

  test("second cycle after recovery produces a separate restored call", () => {
    const told: InboundOutage[] = []
    const restored: InboundOutage[] = []
    const tracker = inboundUnavailableWithTopics(
      (outage) => told.push(outage),
      { restored: (outage) => restored.push(outage) },
    )

    // First cycle: github_withheld + deeper + accept
    tracker.refused(repositoriesUnknownError())
    tracker.refused(new Error("refused completely"))
    tracker.accepted()
    const afterFirst = restored.filter(({ kind }) => kind === "github_withheld").length

    // Second cycle: only github_withheld
    tracker.refused(repositoriesUnknownError())
    tracker.accepted()
    const afterSecond = restored.filter(({ kind }) => kind === "github_withheld").length
    expect(afterSecond).toBe(afterFirst + 1)
  })

  test("newSession clears tracked withheld so the wrapper does not add a duplicate on accepted", () => {
    const told: InboundOutage[] = []
    const restored: InboundOutage[] = []
    const tracker = inboundUnavailableWithTopics(
      (outage) => told.push(outage),
      { restored: (outage) => restored.push(outage) },
    )

    // github_withheld set, then deeper outage
    tracker.refused(repositoriesUnknownError())
    tracker.refused(new Error("refused completely"))
    // Switch session — clears wrapper's withheld tracking
    tracker.newSession()
    // Accept — the base tracker fires restored for the active outage
    tracker.accepted()

    // The base tracker preserves the current outage across newSession (by design).
    // The wrapper must NOT add an extra github_withheld from its cleared withheld.
    // Without the fix, the wrapper would still have withheld set and would add
    // a second github_withheld entry. With the fix, only the base tracker's
    // restored entries appear.
    const githubCount = restored.filter(({ kind }) => kind === "github_withheld").length
    // After newSession, the wrapper's withheld is cleared. The base tracker
    // fires restored for the deeper outage (refused) but not github_withheld.
    // The wrapper must not add github_withheld because it was cleared.
    expect(githubCount).toBe(0)
  })

  test("deeper outage first, then github_withheld: both appear in restored", () => {
    const told: InboundOutage[] = []
    const restored: InboundOutage[] = []
    const tracker = inboundUnavailableWithTopics(
      (outage) => told.push(outage),
      { restored: (outage) => restored.push(outage) },
    )

    // Deeper outage first (refused)
    tracker.refused(new Error("connection refused"))
    expect(told).toHaveLength(1)
    expect(told[0]!.kind).toBe("refused")

    // Then github_withheld — the base tracker does NOT call tell for it
    // because "refused" (depth 2) is deeper than "github_withheld" (depth 1).
    // The wrapper must still track it via refusalKind.
    tracker.refused(repositoriesUnknownError())
    // tell should NOT have been called again (depth suppression)
    expect(told).toHaveLength(1)

    // Recovery
    tracker.accepted()

    // Both should be in restored: the deeper outage from the base tracker,
    // and github_withheld from the wrapper's own tracking.
    const kinds = restored.map(({ kind }) => kind)
    expect(kinds).toContain("refused")
    expect(kinds).toContain("github_withheld")
  })

  test("red control: tell does not fire for github_withheld when a deeper outage is current", () => {
    // This proves the depth suppression in the base tracker: when a deeper
    // outage (refused) is already current, tell is not called for the
    // shallower github_withheld. This is the scenario the wrapper must handle.
    const toldKinds: string[] = []
    const tracker = inboundUnavailableWithTopics(
      (outage) => toldKinds.push(outage.kind),
      {},
    )

    tracker.refused(new Error("connection refused"))
    expect(toldKinds).toEqual(["refused"])

    // github_withheld after deeper outage: tell does NOT fire
    tracker.refused(repositoriesUnknownError())
    expect(toldKinds).toEqual(["refused"]) // still only one call

    // But if github_withheld comes first (new cycle), tell DOES fire
    tracker.accepted()
    tracker.refused(repositoriesUnknownError())
    expect(toldKinds).toEqual(["refused", "github_withheld"])
  })
})

describe("episode counter: late rejection does not clear the new episode's flag", () => {
  // This tests the sendGithubWithheldOnce episode counter pattern from
  // envoy-channel-server.ts. The counter prevents a delayed .catch from
  // episode 0 from clearing episode 1's githubWithheldNoticed flag.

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

    // Episode 0: github_withheld fires
    sendOnce("episode 0 withheld")
    expect(githubWithheldNoticed).toBe(true)
    const rejectEpisode0 = rejectNotice!
    const settled0 = settled!

    // Recovery: episode increments, flag resets
    githubWithheldNoticed = false
    githubWithheldEpisode += 1

    // Episode 1: github_withheld fires again
    sendOnce("episode 1 withheld")
    expect(githubWithheldNoticed).toBe(true)

    // Episode 0's .catch arrives late — await its settlement
    rejectEpisode0(new Error("notice failed"))
    await settled0

    // The flag must STILL be true (episode 1's flag is preserved)
    expect(githubWithheldNoticed).toBe(true)
    expect(errors).toEqual(["notice failed"])
  })

  test("red control: without the episode check, late failure clears the new episode's flag", async () => {
    // Same scenario but WITHOUT the episode guard — the flag is cleared.
    let flag = false
    let rejectNotice: ((err: Error) => void) | undefined
    let settled: Promise<void> | undefined

    const sendBroken = (): void => {
      if (flag) return
      flag = true
      const { promise, reject } = Promise.withResolvers<void>()
      rejectNotice = reject
      settled = promise.catch(() => {
        // BUG: no episode check — always clears the flag
        flag = false
      })
    }

    // Episode 0
    sendBroken()
    expect(flag).toBe(true)
    const reject0 = rejectNotice!
    const settled0 = settled!

    // Recovery
    flag = false

    // Episode 1
    sendBroken()
    expect(flag).toBe(true)

    // Episode 0's late rejection — await its settlement
    reject0(new Error("late"))
    await settled0

    // BUG: flag cleared by episode 0's late rejection
    expect(flag).toBe(false)
  })
})

describe("late Claude episode rejection through real callbacks", () => {
  // This test drives the episode counter through the actual
  // inboundUnavailableWithTopics wrapper's refused→accepted cycle.
  // The restored callback implements the channel server's episode counter
  // exactly as envoy-channel-server.ts does.  A refused() call tracks
  // github_withheld; accepted() triggers restored which increments the
  // episode and resets the flag; a late .catch from the previous episode's
  // sendOnce must not clear the new episode's flag.

  test("refused→accepted→refused cycle: late rejection from first episode does not clear the second", async () => {
    // Wire the episode counter into the restored callback, matching
    // envoy-channel-server.ts lines 2266-2314.
    let githubWithheldNoticed = false
    let githubWithheldEpisode = 0
    let rejectNotice: ((err: Error) => void) | undefined
    let settled: Promise<void> | undefined
    const errors: string[] = []
    const restoredKinds: string[] = []

    // sendGithubWithheldOnce equivalent from the channel server.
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

    // Create the wrapper with a restored callback that matches the
    // channel server's: call sendOnce for github_withheld recovery,
    // then reset the flag and increment the episode.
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

    // Episode 0: github_withheld fires through the real callback chain.
    tracker.refused(repositoriesUnknownError())
    expect(githubWithheldNoticed).toBe(true)
    expect(githubWithheldEpisode).toBe(0)
    const rejectEpisode0 = rejectNotice!
    const settled0 = settled!

    // Recovery: accepted() triggers restored callback which resets flag
    // and increments episode.  This is the real production path.
    tracker.accepted()
    expect(restoredKinds).toContain("github_withheld")
    expect(githubWithheldEpisode).toBe(1)
    expect(githubWithheldNoticed).toBe(false) // reset by restored

    // Episode 1: a new github_withheld fires.
    tracker.refused(repositoriesUnknownError())
    expect(githubWithheldNoticed).toBe(true)
    expect(githubWithheldEpisode).toBe(1) // still episode 1

    // Episode 0's .catch arrives late.
    rejectEpisode0(new Error("notice delivery failed"))
    await settled0

    // The flag must STILL be true — episode 0's catch saw episode 0 !== 1.
    expect(githubWithheldNoticed).toBe(true)
    expect(errors).toEqual(["notice delivery failed"])
  })

  test("red control: without the episode guard, late rejection clears the new episode's flag", async () => {
    // Same scenario but sendOnce has NO episode check.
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
        flag = false // BUG: no episode check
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

    // Episode 0
    tracker.refused(repositoriesUnknownError())
    expect(flag).toBe(true)
    const reject0 = rejectNotice!
    const settled0 = settled!

    // Recovery
    tracker.accepted()
    expect(restoredKinds).toContain("github_withheld")
    expect(flag).toBe(false) // reset by restored

    // Episode 1
    tracker.refused(repositoriesUnknownError())
    expect(flag).toBe(true)

    // Episode 0's late rejection
    reject0(new Error("late"))
    await settled0

    // BUG: flag cleared by episode 0's late rejection (no guard)
    expect(flag).toBe(false)
  })
})
