import { expect, test } from "bun:test"
import { once } from "node:events"
import { mkdtempSync, rmSync } from "node:fs"
import { createServer } from "node:net"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { bridgeAdmission } from "../src/legion-inbox"

test("a missing Claude bridge socket cannot confirm actor admission", async () => {
  const directory = mkdtempSync(join(tmpdir(), "actor-"))
  try {
    await expect(bridgeAdmission(join(directory, "inbox"), "close")).rejects.toThrow("the Legion inbox")
  } finally {
    rmSync(directory, { recursive: true })
  }
})

test("a stale Claude bridge reply cannot confirm actor admission", async () => {
  const directory = mkdtempSync(join(tmpdir(), "actor-"))
  const socket = join(directory, "inbox")
  const server = createServer((client) => {
    client.once("data", () => {
      client.end(`${JSON.stringify({ id: "earlier-request", ok: true, admission: { closed: true, turn_running: false } })}\n`)
    })
  })
  try {
    const listening = once(server, "listening")
    server.listen(socket)
    await listening
    await expect(bridgeAdmission(socket, "close")).rejects.toThrow("did not answer with id")
  } finally {
    server.close()
    rmSync(directory, { recursive: true })
  }
})

test("an old Claude bridge acknowledgement cannot confirm a closed turn gate", async () => {
  const directory = mkdtempSync(join(tmpdir(), "actor-"))
  const socket = join(directory, "inbox")
  const server = createServer((client) => {
    let input = ""
    client.on("data", (chunk) => {
      input += chunk.toString()
      if (!input.endsWith("\n")) return
      const { id } = JSON.parse(input) as { id: string }
      client.end(`${JSON.stringify({ id, ok: true })}\n`)
    })
  })
  try {
    const listening = once(server, "listening")
    server.listen(socket)
    await listening
    await expect(bridgeAdmission(socket, "close")).rejects.toThrow("did not confirm actor admission")
  } finally {
    server.close()
    rmSync(directory, { recursive: true })
  }
})
