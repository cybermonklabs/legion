import { expect, test } from "bun:test"
import { noticeCopies } from "./retention-request-copies"

const notice = "messages may be missing"
const msg = (content: unknown) => ({ content })
const req = (...messages: unknown[]) => ({ body: { messages } })
const block = { type: "text", text: notice }

test("a later request can include the same notice from conversation history", () => {
  expect(
    noticeCopies([req(msg("before")), req(msg(notice)), req(msg(notice), msg("next"))]),
  ).toEqual([0, 1, 1])
})

test("one request exposes duplicate notices in two messages, two blocks or one string", () => {
  expect(
    noticeCopies([
      req(msg(notice), msg(notice)),
      req(msg([block, block])),
      req(msg(notice + notice)),
    ]),
  ).toEqual([2, 2, 2])
})

test("unrelated request data and missing messages give no evidence of a notice", () => {
  expect(
    noticeCopies([{ body: { other: notice } }, req(msg([])), req(msg([{ text: 7 }]))]),
  ).toEqual([0, 0, 0])
})
