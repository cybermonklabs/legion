import { existsSync, readFileSync, renameSync, rmSync, statSync, writeFileSync } from "node:fs"
import { open } from "node:fs/promises"
import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"

export const SYNC_FAULTS = ["fails", "does not return"] as const
export type SyncFault = (typeof SYNC_FAULTS)[number]

interface BrokenFile {
  readonly path: string
  readonly fault: SyncFault
  readonly holding: string | undefined
}

interface Handle {
  readonly stat: () => Promise<{ readonly dev: number; readonly ino: number }>
  sync: () => Promise<void>
}

async function obeySyncFaults(control: string): Promise<() => void> {
  const probe = await open(import.meta.path)
  const handles: Handle = Object.getPrototypeOf(probe)
  await probe.close()
  const { sync } = handles
  const faultOf = async (file: Handle): Promise<SyncFault | undefined> => {
    if (!existsSync(control)) return undefined
    const { path, fault, holding }: BrokenFile = JSON.parse(readFileSync(control, "utf8"))
    const own = await file.stat()
    const named = statSync(path)
    if (own.dev !== named.dev || own.ino !== named.ino) return undefined
    return holding === undefined || readFileSync(path, "utf8").includes(holding) ? fault : undefined
  }
  handles.sync = async function (this: Handle) {
    const fault = await faultOf(this)
    if (fault !== undefined) writeFileSync(`${control}.reached`, "")
    if (fault === "fails") throw new Error("EIO: i/o error, fsync")
    while (fault !== undefined && existsSync(control)) await delay(20)
    await sync.call(this)
  }
  return () => {
    handles.sync = sync
  }
}

export function faultyDisk(directory: string) {
  const control = join(directory, "sync-fault.json")
  return {
    obeyHere: () => obeySyncFaults(control),
    preload(): string {
      const file = join(directory, "sync-faults-preload.ts")
      const source = `import { faultyDisk } from ${JSON.stringify(import.meta.path)}\nawait faultyDisk(${JSON.stringify(directory)}).obeyHere()\n`
      writeFileSync(file, source)
      return file
    },
    breaks(path: string, fault: SyncFault, holding?: string): void {
      const broken: BrokenFile = { path, fault, holding }
      writeFileSync(`${control}.part`, JSON.stringify(broken))
      renameSync(`${control}.part`, control)
    },
    reached: () => existsSync(`${control}.reached`),
    mends: () => rmSync(control),
  }
}
