import { expect, test } from "bun:test"
import { cutText, tailStart } from "./text-cut"

test("the local text-cut module loads standalone without workspace imports", () => {
  expect(typeof cutText).toBe("function")
  expect(typeof tailStart).toBe("function")
})

test("cutText at an ASCII boundary returns the head", () => {
  expect(cutText("abcdef", 3)).toBe("abc")
})

test("cutText at zero returns empty", () => {
  expect(cutText("abc", 0)).toBe("")
})

test("cutText under the limit returns the whole string", () => {
  expect(cutText("abc", 10)).toBe("abc")
})

test("cutText at the exact limit returns the whole string", () => {
  expect(cutText("abc", 3)).toBe("abc")
})

test("cutText backs off a lone high surrogate at the cut", () => {
  expect(cutText("ab\uD800cd", 3)).toBe("ab")
})

test("cutText backs off a lone low surrogate at the cut", () => {
  expect(cutText("ab\uDC00cd", 3)).toBe("ab")
})

test("cutText backs off a surrogate pair that straddles the cut", () => {
  expect(cutText("ab\uD83D\uDE00c", 3)).toBe("ab")
})

test("cutText keeps a surrogate pair that fits before the cut", () => {
  expect(cutText("a\uD83D\uDE00c", 3)).toBe("a\uD83D\uDE00")
})

test("tailStart at a surrogate pair boundary moves past the low surrogate", () => {
  const text = "a\uD83D\uDE00c"
  expect(tailStart(text, 2)).toBe(3)
})

test("tailStart at a non-pair boundary stays put", () => {
  expect(tailStart("abcd", 2)).toBe(2)
})

test("tailStart at the start stays put", () => {
  expect(tailStart("abcd", 0)).toBe(0)
})

test("tailStart at the end stays put", () => {
  const text = "abcd"
  expect(tailStart(text, text.length)).toBe(text.length)
})
