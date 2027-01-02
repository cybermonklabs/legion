import { expect, test } from "bun:test"
import { constants } from "node:os"
import { wouldBlock } from "../src/advisory-lock"

for (const [platform, contention, deadlock] of [
  ["Linux", 11, 35],
  ["Darwin", 35, 11],
] as const) {
  test(`only the ${platform} contention errno would block`, () => {
    const { EWOULDBLOCK, EAGAIN } = constants.errno
    Object.assign(constants.errno, { EWOULDBLOCK: contention, EAGAIN: contention })
    try {
      expect(wouldBlock(contention)).toBe(true)
      expect(wouldBlock(deadlock)).toBe(false)
      expect(wouldBlock(constants.errno.ENOLCK)).toBe(false)
    } finally {
      Object.assign(constants.errno, { EWOULDBLOCK, EAGAIN })
    }
  })
}
