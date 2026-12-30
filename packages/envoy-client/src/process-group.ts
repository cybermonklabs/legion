import type { Spawn, Subprocess } from "bun";

export function killGroup(pid: number): void {
  try {
    process.kill(-pid, "SIGKILL");
  } catch {}
}

const WATCH =
  'exec 3<&0; (while read -r line <&3; do :; done; kill -s KILL -- -$$) </dev/null >/dev/null 2>&1 & exec "$0" "$@" </dev/null 3<&-';

export function groupWatchedBy(argv: readonly string[]): string[] {
  return ["/bin/sh", "-c", WATCH, ...argv];
}

export type WatchedSpawnOptions<Out extends Spawn.Readable, Err extends Spawn.Readable> = Omit<
  Spawn.SpawnOptions<"pipe", Out, Err>,
  "stdin" | "detached"
>;

export interface WatchedCommand<Out extends Spawn.Readable, Err extends Spawn.Readable> {
  readonly child: Subprocess<"pipe", Out, Err>;
  readonly endGroup: () => void;
}

export function spawnWatched<const Out extends Spawn.Readable, const Err extends Spawn.Readable>(
  argv: readonly string[],
  options: WatchedSpawnOptions<Out, Err>
): WatchedCommand<Out, Err> {
  const child = Bun.spawn<"pipe", Out, Err>(groupWatchedBy(argv), {
    ...options,
    stdin: "pipe",
    detached: true,
  });
  let closed = false;
  return {
    child,
    endGroup: () => {
      killGroup(child.pid);
      if (closed) return;
      closed = true;
      void child.stdin.end();
    },
  };
}
