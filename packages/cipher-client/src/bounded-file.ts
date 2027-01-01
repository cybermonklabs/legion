import { closeSync, constants, fstatSync, openSync, readSync, type Stats } from "node:fs";
import { type FileHandle, open, stat } from "node:fs/promises";
import { readErrorCode } from "./error-text";

export const FILE_MOST_BYTES = 64 * 1024;

const SYSTEM_FILE_MOST_BYTES = 1024 * 1024;

export const BOUNDED_READ = constants.O_RDONLY | constants.O_NONBLOCK | constants.O_NOCTTY;

export type FileReadKind = "not-a-regular-file" | "too-large";

export class NotARegularFileError extends Error {
  readonly kind: FileReadKind = "not-a-regular-file";

  constructor() {
    super("not a regular file");
    this.name = "NotARegularFileError";
  }
}

export class FileTooLargeError extends Error {
  readonly kind: FileReadKind = "too-large";

  constructor(readonly most: number) {
    super(`over ${most} bytes`);
    this.name = "FileTooLargeError";
  }
}

export function fileReadReason(error: unknown): string {
  return error instanceof NotARegularFileError || error instanceof FileTooLargeError
    ? error.message
    : readErrorCode(error);
}

/**
 * The options that keep a bounded read's refusal as the cause of the error a caller throws, so
 * its kind stays known. Other read errors are not kept: their messages can hold the file's path.
 */
export function fileReadCause(error: unknown): ErrorOptions | undefined {
  return error instanceof NotARegularFileError || error instanceof FileTooLargeError
    ? { cause: error }
    : undefined;
}

function checkRegular(info: Stats): void {
  if (info.isDirectory()) {
    throw Object.assign(new Error("EISDIR: illegal operation on a directory"), { code: "EISDIR" });
  }
  if (!info.isFile()) throw new NotARegularFileError();
}

function kept(data: Buffer, length: number, most: number): Buffer {
  if (length > most) throw new FileTooLargeError(most);
  return data.subarray(0, length);
}

export async function readOpenedFile(handle: FileHandle, most: number): Promise<Buffer> {
  checkRegular(await handle.stat());
  const data = Buffer.alloc(most + 1);
  let length = 0;
  while (length < data.length) {
    const { bytesRead } = await handle.read(data, length, data.length - length, null);
    if (bytesRead === 0) break;
    length += bytesRead;
  }
  return kept(data, length, most);
}

export async function readBoundedFile(path: string, most = FILE_MOST_BYTES): Promise<Buffer> {
  const handle = await open(path, BOUNDED_READ);
  try {
    return await readOpenedFile(handle, most);
  } finally {
    await handle.close().catch(() => {});
  }
}

export function readBoundedFileSync(path: string, most = FILE_MOST_BYTES): Buffer {
  const fd = openSync(path, BOUNDED_READ);
  try {
    checkRegular(fstatSync(fd));
    const data = Buffer.alloc(most + 1);
    let length = 0;
    while (length < data.length) {
      const bytesRead = readSync(fd, data, length, data.length - length, null);
      if (bytesRead === 0) break;
      length += bytesRead;
    }
    return kept(data, length, most);
  } finally {
    closeSync(fd);
  }
}

const systemFiles = new Map<string, { readonly status: string; readonly text: string }>();

export async function readSystemFile(file: string): Promise<string | null> {
  let info: Stats;
  try {
    info = await stat(file);
  } catch {
    return null;
  }
  const status = [info.dev, info.ino, info.size, info.mtimeMs, info.ctimeMs].join(":");
  const cached = systemFiles.get(file);
  if (cached?.status === status) return cached.text;
  const text = await readBoundedFile(file, SYSTEM_FILE_MOST_BYTES).then(
    (data) => data.toString("utf8"),
    () => null
  );
  if (text === null) systemFiles.delete(file);
  else systemFiles.set(file, { status, text });
  return text;
}
