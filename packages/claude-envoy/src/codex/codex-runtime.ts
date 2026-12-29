import { createHash, randomUUID } from "node:crypto"
import {
  cp,
  lstat,
  mkdir,
  mkdtemp,
  readdir,
  readFile,
  rename,
  rm,
  utimes,
  writeFile,
} from "node:fs/promises"
import { basename, dirname, join } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { processStarted } from "./codex-process-reads"

const REQUIRED = ["dist", "package.json"] as const
const RELEASE = /^\d+\.\d+\.\d+/
const LEASE_RENEW_MS = 60 * 60 * 1000
const LEASE_EXPIRY_MS = 3 * 24 * 60 * 60 * 1000
const USERS = "users"

export function codexRuntimesDirectory(stateDirectory: string): string {
  return join(stateDirectory, "runtime")
}

async function digestOf(root: string): Promise<string> {
  for (const entry of REQUIRED) await lstat(join(root, entry))
  const hash = createHash("sha256")
  for (const file of (await readdir(root, { recursive: true })).sort()) {
    if (!(await lstat(join(root, file))).isFile()) continue
    const bytes = await readFile(join(root, file))
    hash.update(`${file}\0${bytes.length}\0`)
    hash.update(bytes)
  }
  return hash.digest("hex")
}

async function isDirectory(path: string): Promise<boolean> {
  return (await lstat(path).catch(() => undefined))?.isDirectory() === true
}

export async function codexRuntime(installRoot: string, stateDirectory: string): Promise<string> {
  const digest = await digestOf(installRoot)
  const runtimes = codexRuntimesDirectory(stateDirectory)
  const root = join(runtimes, `${basename(installRoot)}-${digest.slice(0, 16)}`)
  for (let attempt = 1; ; attempt++) {
    await mkdir(runtimes, { recursive: true })
    if (!(await isDirectory(join(root, "dist")))) await place(installRoot, runtimes, root, digest)
    try {
      await holdCodexRuntime(root)
      if (await isDirectory(join(root, "dist"))) break
    } catch (error) {
      if (!hasErrnoCode(error, "ENOENT")) throw error
    }
    if (attempt === 3) throw new Error(`${root} was deleted each time it was made`)
  }
  await removeUnused(runtimes, root)
  return root
}

async function place(
  installRoot: string,
  runtimes: string,
  root: string,
  digest: string,
): Promise<void> {
  const staging = await mkdtemp(join(runtimes, ".copy-"))
  try {
    await cp(installRoot, staging, { recursive: true })
    if ((await digestOf(staging)) !== digest) {
      throw new Error(`${installRoot} changed while it was copied`)
    }
    await rename(staging, root).catch(async (error: unknown) => {
      if (!(await isDirectory(join(root, "dist")))) throw error
    })
  } finally {
    await rm(staging, { force: true, recursive: true })
  }
}

async function newerInstalled(installRoot: string): Promise<boolean> {
  const version = basename(installRoot)
  const beside = await readdir(dirname(installRoot)).catch(() => [])
  return (
    RELEASE.test(version) &&
    beside.some((other) => RELEASE.test(other) && Bun.semver.order(other, version) > 0)
  )
}

export async function putBackInstall(copy: string, installRoot: string): Promise<void> {
  if ((await isDirectory(installRoot)) || !(await newerInstalled(installRoot))) return
  const staging = await mkdtemp(join(dirname(copy), ".copy-"))
  try {
    const whole = join(staging, "install")
    await cp(copy, whole, { filter: (from) => from !== join(copy, USERS), recursive: true })
    if (!(await newerInstalled(installRoot))) return
    await rename(whole, installRoot).catch(async (error: unknown) => {
      if (!(await isDirectory(installRoot))) throw error
    })
  } finally {
    await rm(staging, { force: true, recursive: true })
  }
}

let held: string | undefined
let renewal: ReturnType<typeof setInterval> | undefined

async function record(root: string): Promise<void> {
  await mkdir(join(root, USERS)).catch((error: unknown) => {
    if (!hasErrnoCode(error, "EEXIST")) throw error
  })
  await writeFile(join(root, USERS, String(process.pid)), processStarted(process.pid) ?? "")
  const now = new Date()
  await utimes(root, now, now)
}

export async function holdCodexRuntime(root: string): Promise<void> {
  await record(root)
  held = root
  renewal ??= setInterval(() => {
    if (held !== undefined) void record(held).catch(() => undefined)
  }, LEASE_RENEW_MS)
  renewal.unref()
  const users = join(root, USERS)
  for (const name of await readdir(users)) {
    if (name !== String(process.pid) && !(await runs(join(users, name)))) {
      await rm(join(users, name), { force: true })
    }
  }
}

async function runs(file: string): Promise<boolean> {
  const started = processStarted(Number(basename(file)))
  if (started === undefined) return false
  const recorded = await readFile(file, "utf8").catch(() => undefined)
  return recorded === undefined || recorded === "" || recorded === started
}

async function unused(path: string): Promise<boolean> {
  const entry = await lstat(path).catch(() => undefined)
  if (entry === undefined || entry.mtimeMs >= Date.now() - LEASE_EXPIRY_MS) return false
  const users = await readdir(join(path, USERS)).catch(() => [])
  for (const name of users) if (await runs(join(path, USERS, name))) return false
  return true
}

async function removeUnused(runtimes: string, keep: string): Promise<void> {
  for (const name of await readdir(runtimes)) {
    const path = join(runtimes, name)
    if (path === keep || !(await unused(path))) continue
    const moved = join(runtimes, `.gone-${randomUUID()}`)
    if (
      !(await rename(path, moved).then(
        () => true,
        () => false,
      ))
    )
      continue
    if (await unused(moved))
      await rm(moved, { force: true, recursive: true }).catch(() => undefined)
    else await rename(moved, path).catch(() => undefined)
  }
}
