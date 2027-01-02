import { createHash } from "node:crypto";
import {
  closeSync,
  constants,
  fsyncSync,
  mkdirSync,
  openSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { hasErrnoCode } from "./errors";

const TEXT_FILE = /^(\d{12})-[0-9a-f]{32}\.txt$/;

function syncedWrite(path: string, flags: number, write: (file: number) => void): void {
  const file = openSync(path, flags, 0o600);
  try {
    write(file);
    fsyncSync(file);
  } finally {
    closeSync(file);
  }
}

/** The texts that `dispatch listen` has taken and `dispatch listen --next` has not given out yet. Each is a
 *  file of its own, which its user alone can read. Its name has its place in the order and its key. */
export class ListenInbox {
  readonly #directory: string;

  constructor(sessionDirectory: string) {
    this.#directory = join(sessionDirectory, "unread");
  }

  /** The names of the unread texts, oldest first. */
  unread(): readonly string[] {
    try {
      return readdirSync(this.#directory)
        .filter((name) => TEXT_FILE.test(name))
        .sort();
    } catch (error) {
      if (hasErrnoCode(error, "ENOENT")) return [];
      throw error;
    }
  }

  /** Keeps `text` until it is read. A second text with the key of an unread one changes nothing. It is on
   *  the disk when this returns, since Envoy and Dispatch then count it as received. */
  put(key: string, text: string): void {
    const unread = this.unread();
    const id = createHash("sha256").update(key).digest("hex").slice(0, 32);
    const end = `-${id}.txt`;
    if (unread.some((name) => name.endsWith(end))) return;
    const number = Number(TEXT_FILE.exec(unread.at(-1) ?? "")?.[1] ?? 0) + 1;
    mkdirSync(this.#directory, { recursive: true, mode: 0o700 });
    const unfinished = join(this.#directory, `${id}.tmp`);
    syncedWrite(unfinished, constants.O_WRONLY | constants.O_CREAT | constants.O_TRUNC, (file) =>
      writeFileSync(file, text)
    );
    renameSync(unfinished, join(this.#directory, `${String(number).padStart(12, "0")}${end}`));
    syncedWrite(this.#directory, constants.O_RDONLY, () => {});
  }

  read(name: string): string {
    return readFileSync(join(this.#directory, name), "utf8");
  }

  remove(name: string): void {
    rmSync(join(this.#directory, name));
  }
}
