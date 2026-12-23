import { readFileSync } from "node:fs";
import { constants } from "node:os";

function ignoreMask(status: string | undefined): bigint | undefined {
  const mask = status === undefined ? undefined : /^SigIgn:\s*([0-9a-f]+)\s*$/m.exec(status)?.[1];
  return mask === undefined ? undefined : BigInt(`0x${mask}`);
}

function ownStatus(): string | undefined {
  try {
    return readFileSync("/proc/self/status", "utf8");
  } catch {
    return undefined;
  }
}

const ignored = ignoreMask(ownStatus());

export function ignoredAtStart(signal: NodeJS.Signals): boolean | undefined {
  if (ignored === undefined) return undefined;
  const number = constants.signals[signal];
  return number !== undefined && ((ignored >> BigInt(number - 1)) & 1n) === 1n;
}

export function armsStopListener(signal: NodeJS.Signals): boolean {
  const ignoredThen = ignoredAtStart(signal);
  if (ignoredThen === undefined) return signal === "SIGINT" || signal === "SIGTERM";
  return !ignoredThen;
}
