import { readFileSync } from "node:fs";
import { selfCommand } from "./self-command";
import type { SurfaceChild } from "./surface-modules";

/** The resident memory of a process, from Linux's /proc; undefined once the process is gone. */
export function residentBytes(pid: number): number | undefined {
  try {
    const kilobytes = /^VmRSS:\s+(\d+) kB$/m.exec(readFileSync(`/proc/${pid}/status`, "utf8"))?.[1];
    return kilobytes === undefined ? undefined : Number(kilobytes) * 1024;
  } catch {
    return undefined;
  }
}

/** Starts the named surface process from the service entry file. */
export function spawnSurfaceChild(
  entry: string,
  env: NodeJS.ProcessEnv,
  name: string,
  receive: (message: unknown) => void
): SurfaceChild {
  const child = Bun.spawn({
    cmd: selfCommand(entry, "--surface", name),
    env,
    serialization: "advanced",
    stdio: ["ignore", "inherit", "inherit"],
    ipc: (message) => receive(message),
  });
  return {
    pid: child.pid,
    exited: child.exited,
    send: (message) => child.send(message),
    kill: (signal) => child.kill(signal),
    residentBytes: () => residentBytes(child.pid),
  };
}
