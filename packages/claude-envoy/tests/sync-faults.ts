import { existsSync, readFileSync, renameSync, rmSync, statSync, writeFileSync } from "node:fs"
import { open } from "node:fs/promises"
import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"

export const SYNC_FAULTS = ["fails", "does not return"] as const
export type SyncFault = (typeof SYNC_FAULTS)[number]

interface BrokenFile {
  readonly path: string
  readonly fault: SyncFault
}

interface Handle {
  readonly stat: () => Promise<{ readonly dev: number; readonly ino: number }>
  sync: () => Promise<void>
}

/** Replaces the sync of this process's file handles by one that obeys the file `control`. Gives the call that undoes it. */
export async function obeySyncFaults(control: string): Promise<() => void> {
  const probe = await open(import.meta.path)
  const handles: Handle = Object.getPrototypeOf(probe)
  await probe.close()
  const { sync } = handles
  const faultOf = async (file: Handle): Promise<SyncFault | undefined> => {
    if (!existsSync(control)) return undefined
    const { path, fault }: BrokenFile = JSON.parse(readFileSync(control, "utf8"))
    const own = await file.stat()
    const named = statSync(path)
    return own.dev === named.dev && own.ino === named.ino ? fault : undefined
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

/** A disk on which the sync of one file fails, or does not return, until it is mended. */
export function faultyDisk(directory: string) {
  const control = join(directory, "sync-fault.json")
  return {
    obeyHere: () => obeySyncFaults(control),
    preload(): string {
      const file = join(directory, "sync-faults-preload.ts")
      const source = `import { obeySyncFaults } from ${JSON.stringify(import.meta.path)}\nawait obeySyncFaults(${JSON.stringify(control)})\n`
      writeFileSync(file, source)
      return file
    },
    breaks(path: string, fault: SyncFault): void {
      writeFileSync(`${control}.part`, JSON.stringify({ path, fault } satisfies BrokenFile))
      renameSync(`${control}.part`, control)
    },
    reached: () => existsSync(`${control}.reached`),
    mends: () => rmSync(control),
  }
}
