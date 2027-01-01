import { afterEach, expect, test } from "bun:test"
import { constants } from "node:os"
import { wouldBlock } from "../src/advisory-lock"

const platform = Object.getOwnPropertyDescriptor(process, "platform")

afterEach(() => {
  if (platform !== undefined) Object.defineProperty(process, "platform", platform)
})

for (const named of ["linux", "darwin"] as const) {
  test(`with the platform named ${named}, a lock would block only for this system's EWOULDBLOCK or EAGAIN`, () => {
    Object.defineProperty(process, "platform", { value: named, configurable: true })
    expect(wouldBlock(constants.errno.EWOULDBLOCK)).toBe(true)
    expect(wouldBlock(constants.errno.EAGAIN)).toBe(true)
    expect(wouldBlock(constants.errno.EDEADLK)).toBe(false)
    expect(wouldBlock(constants.errno.ENOLCK)).toBe(false)
  })
}
