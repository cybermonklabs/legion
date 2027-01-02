import { expect, test } from "bun:test"
import { chmodSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { resendCommand } from "../src/send-arguments"

test("parses a target session followed by the message words", async () => {
  const { parseSendArguments } = await import("../src/send-arguments")
  expect(parseSendArguments(["ses_target", "ready", "for", "QA"])).toEqual({
    targetSession: "ses_target",
    message: "ready for QA",
  })
})

// If this test fails because it is brittle, delete it.
test("rejects a missing target or an empty message", async () => {
  const { parseSendArguments } = await import("../src/send-arguments")
  expect(() => parseSendArguments(["ses_target"])).toThrow()
  expect(() => parseSendArguments(["", "hello"])).toThrow()
})

test("takes the key an unconfirmed send named, ahead of the target", async () => {
  const { parseSendArguments } = await import("../src/send-arguments")
  expect(
    parseSendArguments(["--idempotency-key", "k-1", "ses_receiver", "ready", "for", "QA"]),
  ).toEqual({ targetSession: "ses_receiver", message: "ready for QA", idempotencyKey: "k-1" })
  expect(parseSendArguments(["ses_receiver", "--idempotency-key", "x"])).toEqual({
    targetSession: "ses_receiver",
    message: "--idempotency-key x",
  })
  expect(() => parseSendArguments(["--idempotency-key"])).toThrow()
})

test("a resend whose URL setting carries user info of any length prints no command", () => {
  const resend = {
    script: "envoy-send.ts",
    cwd: "/work",
    idempotencyKey: "k-1",
    targetSession: "ses_receiver",
    message: "hello",
  }
  for (const url of [
    "http://u:p@127.0.0.1:8080",
    "http://u@127.0.0.1:8080",
    "http://:p@127.0.0.1:8080",
    "http://user:p@ssw0rd",
    "http://127.0.0.1:8080/?token=x",
  ]) {
    const printed = resendCommand({ ...resend, settings: [["ENVOY_URL", url]] })
    expect(printed, url).toEqual({ unprinted: "ENVOY_URL" })
  }
  expect(resendCommand({ ...resend, settings: [["ENVOY_URL", "http://127.0.0.1:8080"]] })).toEqual({
    command:
      "cd /work && ENVOY_URL=http://127.0.0.1:8080 bun envoy-send.ts --idempotency-key k-1 ses_receiver hello",
  })
})

const zsh = process.env["LEGION_TEST_ZSH"] ?? Bun.which("zsh")

const standInBunDirectory = temporaryDirectories("resend-bun")

function standInBun(): string {
  const bin = standInBunDirectory()
  writeFileSync(join(bin, "bun"), `#!/bin/sh\nprintf '%s\\0' "$ENVOY_CONFIG_FILE" "$@"\n`)
  chmodSync(join(bin, "bun"), 0o755)
  return bin
}

const AWKWARD = [
  "=ls",
  "=",
  "a=b",
  "plain",
  "it's here; done",
  "$(id)",
  "`id`",
  "!x",
  "-n",
  "~",
  "*",
  "two\nlines",
  "",
]

async function sameWordsUnder(shell: string, argv: (command: string) => string[]): Promise<void> {
  const bin = standInBun()
  for (const word of AWKWARD) {
    const printed = resendCommand({
      script: "=envoy-send.ts",
      cwd: bin,
      settings: [["ENVOY_CONFIG_FILE", `=${word}`]],
      idempotencyKey: `=${word}`,
      targetSession: word || "ses_receiver",
      message: word,
    })
    if (!("command" in printed)) throw new Error(`no command was built for ${JSON.stringify(word)}`)
    const run = Bun.spawnSync(argv(printed.command), {
      env: { PATH: `${bin}:${process.env["PATH"] ?? ""}` },
      stdout: "pipe",
      stderr: "pipe",
    })
    expect(
      run.exitCode,
      `${shell} exited for ${JSON.stringify(word)}: ${run.stderr.toString()}`,
    ).toBe(0)
    expect(run.stdout.toString().split("\0").slice(0, -1)).toEqual([
      `=${word}`,
      "=envoy-send.ts",
      "--idempotency-key",
      `=${word}`,
      word || "ses_receiver",
      word,
    ])
  }
}

test("the resend command gives the same words under bash", async () => {
  await sameWordsUnder("bash", (command) => ["bash", "-c", command])
}, 20_000)

test.skipIf(zsh === null && process.env["GITHUB_ACTIONS"] !== "true")(
  "the resend command gives the same words under zsh",
  async () => {
    await sameWordsUnder("zsh", (command) => [zsh ?? "zsh", "-f", "-c", command])
  },
  20_000,
)
