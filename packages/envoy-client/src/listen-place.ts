import {
  closeSync,
  constants,
  ftruncateSync,
  mkdirSync,
  openSync,
  readFileSync,
  writeSync,
} from "node:fs";
import { join } from "node:path";
import { hasErrnoCode } from "./errors";
import { tryFileLock } from "./file-lock";

/** A look at whether a place is taken holds its lock for a moment, so a start tries for longer than that. */
const TAKE_MS = 250;
const PAUSE_MS = 10;

const OPEN = constants.O_RDWR | constants.O_NOFOLLOW;

/** The two programs of a session of which one may run at a time. */
type PlaceName = "listen" | "listen-next";

const placeFile = (directory: string, name: PlaceName): string => join(directory, `${name}.pid`);

/** Takes the session's one place of this name, or answers the number of the process that has it. */
export async function takePlace(
  directory: string,
  name: PlaceName
): Promise<{ readonly leave: () => void } | { readonly pid: string }> {
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  const file = openSync(placeFile(directory, name), OPEN | constants.O_CREAT, 0o600);
  let isOurs = false;
  try {
    const deadline = performance.now() + TAKE_MS;
    for (isOurs = tryFileLock(file); !isOurs; isOurs = tryFileLock(file)) {
      if (performance.now() >= deadline) return { pid: readFileSync(file, "utf8") };
      await Bun.sleep(PAUSE_MS);
    }
    ftruncateSync(file);
    writeSync(file, String(process.pid), 0);
    return { leave: () => closeSync(file) };
  } finally {
    if (!isOurs) closeSync(file);
  }
}

export function isPlaceTaken(directory: string, name: PlaceName): boolean {
  let file: number;
  try {
    file = openSync(placeFile(directory, name), OPEN);
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return false;
    throw error;
  }
  try {
    return !tryFileLock(file);
  } finally {
    closeSync(file);
  }
}
