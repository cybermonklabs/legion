import { describe, expect, test } from "bun:test"
import { runStops, type Stop } from "./cleanup-sequence"

describe("runStops", () => {
  test("runs the last registered stop first, and a stop registered while it runs", async () => {
    const ran: string[] = []
    const stops: Stop[] = []
    stops.push(() => {
      ran.push("first")
    })
    stops.push(() => {
      ran.push("second")
      stops.push(() => {
        ran.push("registered by the second")
      })
    })
    await runStops(stops)
    expect(ran).toEqual(["second", "registered by the second", "first"])
    expect(stops).toEqual([])
  })

  test("runs every stop after one fails, and fails with the first failure's own message", async () => {
    const ran: string[] = []
    const stops: Stop[] = [
      () => {
        ran.push("a")
        throw new Error("a later failure")
      },
      () => {
        ran.push("b")
      },
      async () => {
        ran.push("c")
        throw new Error("the stop's own named failure")
      },
    ]
    const failure = await runStops(stops).then(
      () => undefined,
      (error: unknown) => error,
    )
    expect(ran).toEqual(["c", "b", "a"])
    expect(failure).toBeInstanceOf(AggregateError)
    const { message, errors } = failure as AggregateError
    expect(message).toBe("the stop's own named failure")
    expect(errors.map((error: Error) => error.message)).toEqual([
      "the stop's own named failure",
      "a later failure",
    ])
  })

  test("throws a lone failure as it is", async () => {
    const alone = new Error("the only failure")
    const stops: Stop[] = [
      () => undefined,
      () => {
        throw alone
      },
    ]
    expect(
      await runStops(stops).then(
        () => undefined,
        (error: unknown) => error,
      ),
    ).toBe(alone)
  })
})
