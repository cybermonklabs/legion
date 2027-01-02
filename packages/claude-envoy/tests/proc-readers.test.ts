import { expect, spyOn, test } from "bun:test"
import * as fs from "node:fs"
import { processTree } from "./device-login-hooks"

test("the process tree reads each listed process's stat once", () => {
  const fsNames: { readdirSync(path: string): string[] } = fs
  const listing = spyOn(fsNames, "readdirSync").mockReturnValue(["42", "42", "self"])
  const stat = spyOn(fs, "readFileSync").mockReturnValue("42 (child) S 41")
  try {
    expect(processTree(41)).toEqual([41, 42])
    expect(stat.mock.calls).toEqual([["/proc/42/stat", "utf8"]])
  } finally {
    stat.mockRestore()
    listing.mockRestore()
  }
})
