import { accessSync, constants, readFileSync, statfsSync } from "node:fs";
import { tmpdir } from "node:os";

export type MemoryRootOptions = {
  need?: number;
};

export function memoryRoot(options: MemoryRootOptions = {}): string {
  const at = "/dev/shm";
  const need = options.need ?? 0;
  let text: string;
  try {
    text = readFileSync("/proc/self/mountinfo", "utf8");
  } catch {
    return tmpdir();
  }
  const mount = text
    .split("\n")
    .map((line) => line.split(" "))
    .filter((fields) => mountPoint(fields[4] ?? "") === at)
    .at(-1);
  if (mount === undefined) return tmpdir();
  const flags = (mount[5] ?? "").split(",");
  const type = mount[mount.indexOf("-") + 1];
  if (type !== "tmpfs" || !flags.includes("rw") || flags.includes("noexec")) return tmpdir();
  try {
    accessSync(at, constants.W_OK | constants.X_OK);
    const { bavail, bsize } = statfsSync(at);
    return bavail * bsize >= need ? at : tmpdir();
  } catch {
    return tmpdir();
  }
}

function mountPoint(field: string): string {
  return field.replace(/\\([0-7]{3})/g, (_, octal: string) =>
    String.fromCharCode(Number.parseInt(octal, 8))
  );
}
