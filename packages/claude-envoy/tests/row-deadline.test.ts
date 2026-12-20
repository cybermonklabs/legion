import { describe, expect, test } from "bun:test"
import { settled, until } from "@legion/test-fixtures/wait"
import { collected } from "./row-deadline"

describe("collected", () => {
  test("cancel ends the read with what the stream carried, while a writer still holds it open", async () => {
    const stream = new ReadableStream<Uint8Array>({
      start: (controller) => controller.enqueue(new TextEncoder().encode("written before")),
    })
    const reader = collected(stream)
    await until("the first chunk read", () => reader.text() === "written before")
    reader.cancel()
    expect(await settled("the cancelled read to end", reader.ended)).toBe("written before")
  })
})
