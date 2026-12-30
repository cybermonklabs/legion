import { expect, test } from "bun:test"
import { shorterInterval } from "../src/shorter-interval"

const VARIABLE = "CLAUDE_ENVOY_EXAMPLE_MS"

function read(raw: string | undefined): { readonly ms: number; readonly warned: string[] } {
  const warned: string[] = []
  const ms = shorterInterval({ [VARIABLE]: raw }, VARIABLE, 5_000, (text) => warned.push(text))
  return { ms, warned }
}

test.each([
  [undefined, 5_000],
  ["", 5_000],
  ["1", 1],
  ["250", 250],
  ["5000", 5_000],
] as const)(
  "an interval of %j gives %d ms without warning",
  (raw, ms) => {
    expect(read(raw)).toEqual({ ms, warned: [] })
  },
  150_000,
)

test.each(["5001", "0", "-250", "2.5", "soon", "0x1F4", "0b11", "1e3", " 250 ", "250.0"])(
  "an invalid interval of %j keeps the default and warns",
  (raw) => {
    const { ms, warned } = read(raw)
    expect(ms).toBe(5_000)
    expect(warned).toHaveLength(1)
    expect(warned[0]).toContain(`${VARIABLE}=${raw}`)
  },
  150_000,
)
