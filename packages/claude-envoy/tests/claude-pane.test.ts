import { expect, test } from "bun:test"
import { installPane, paneArgs } from "../bin/claude-pane"

test("a different executable cannot receive the pinned native controller", () => {
  const image = Buffer.from("a different Claude Code release")
  expect(() => installPane(image, "/plugin/dist/mod-dialog.js")).toThrow("2.1.311")
  expect(image.toString()).toBe("a different Claude Code release")
})

test("managed pane start and resume keep the caller's asking policy and plugin selection", () => {
  expect(paneArgs("/plugin", ["--session-id", "new", "--permission-mode", "default"])).toEqual([
    "--disallowed-tools", "AskUserQuestion", "--plugin-dir", "/plugin",
    "--session-id", "new", "--permission-mode", "default",
  ])
  expect(paneArgs("/plugin", ["--resume", "saved", "--plugin-dir", "/previous", "--permission-mode", "bypassPermissions"])).toEqual([
    "--disallowed-tools", "AskUserQuestion", "--resume", "saved", "--plugin-dir", "/previous",
    "--permission-mode", "bypassPermissions",
  ])
})
