import { expect, spyOn, test } from "bun:test"
import * as fs from "node:fs"
import * as fsPromises from "node:fs/promises"
import { processTree } from "./device-login-hooks"
import { socketOwner } from "./socket-owner"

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

test("socket ownership lists each process's file descriptors once", async () => {
  const listing = spyOn(fsPromises, "readdir").mockImplementation((async (path: string) => {
    if (path === "/proc") return ["41", "42", "42", "self"]
    if (path === "/proc/41/fd" || path === "/proc/42/fd") return ["3"]
    throw new Error(`unexpected directory ${path}`)
  }) as typeof fsPromises.readdir)
  const link = spyOn(fsPromises, "readlink").mockImplementation((async (path: string) => {
    if (path === "/proc/41/fd/3") return "socket:[12345]"
    if (path === "/proc/42/fd/3") return "socket:[67890]"
    throw new Error(`unexpected link ${path}`)
  }) as typeof fsPromises.readlink)
  const read = spyOn(fsPromises, "readFile").mockImplementation((async (path: string) => {
    if (path === "/proc/net/tcp") {
      return "  sl  local_address rem_address   st\n   0: 0100007F:3039 0100007F:0019 01 0:0 00:0 0 1000 0 12345\n"
    }
    if (path === "/proc/net/tcp6") return "  sl  local_address rem_address   st\n"
    if (path === "/proc/41/comm") return "owner\n"
    throw new Error(`unexpected file ${path}`)
  }) as typeof fsPromises.readFile)
  try {
    expect(await socketOwner(12345, { host: "127.0.0.1", port: 25 })).toBe("owner pid=41")
    expect(listing.mock.calls.map(([path]) => path)).toEqual([
      "/proc",
      "/proc/42/fd",
      "/proc/41/fd",
    ])
  } finally {
    read.mockRestore()
    link.mockRestore()
    listing.mockRestore()
  }
})
