import { expect, test } from "bun:test"
import { shorterInterval } from "../src/shorter-interval"

const VARIABLE = "CLAUDE_ENVOY_EXAMPLE_MS"

function read(raw: string | undefined): { readonly ms: number; readonly warned: string[] } {
  const warned: string[] = []
  const ms = shorterInterval({ [VARIABLE]: raw }, VARIABLE, 5_000, (text) => warned.push(text))
  return { ms, warned }
}

test("an unset or empty variable leaves the default, with no warning", () => {
  expect(read(undefined)).toEqual({ ms: 5_000, warned: [] })
  expect(read("")).toEqual({ ms: 5_000, warned: [] })
})

test("a whole number of milliseconds from 1 to the default is the interval", () => {
  expect(read("1")).toEqual({ ms: 1, warned: [] })
  expect(read("250")).toEqual({ ms: 250, warned: [] })
  expect(read("5000")).toEqual({ ms: 5_000, warned: [] })
})

// `Number` reads each of the last five as a whole number from 1 to the default; the variable takes
// digits alone, as cipher-client's and envoy-config's do.
test("a longer, a zero, a fractional, an unreadable or a non-digit value is refused with a warning naming it, and the default stands", () => {
  for (const raw of [
    "5001",
    "0",
    "-250",
    "2.5",
    "soon",
    "0x1F4",
    "0b11",
    "1e3",
    " 250 ",
    "250.0",
  ]) {
    expect(read(raw)).toEqual({
      ms: 5_000,
      warned: [
        `${VARIABLE}=${raw} is no whole number of milliseconds from 1 to 5000 written in digits, so the wait stays 5000 ms`,
      ],
    })
  }
})
