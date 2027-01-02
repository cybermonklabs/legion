import { constants, openSync, readSync, writeSync } from "node:fs";
import { join } from "node:path";

const DEADLINE_MS = 30_000;
const CHUNK = Buffer.alloc(1 << 16, 0x61);

export const PARSES = `
import { openSync, readFileSync, readSync, writeSync } from "node:fs";
import { parseCommand } from ${JSON.stringify(join(import.meta.dir, "..", "dispatch-command.ts"))};
import { readFileText } from ${JSON.stringify(join(import.meta.dir, "..", "dispatch-file-text.ts"))};
const outcome = (argv) => {
  const parsed = parseCommand(argv, { readText: readFileText });
  if (parsed.kind === "refused") return { problems: parsed.problems };
  if (parsed.kind !== "call") return { kind: parsed.kind };
  const body = String(parsed.args.body);
  return { length: body.length, end: body.slice(-5) };
};
const cases = JSON.parse(readFileSync(process.argv[1], "utf8"));
`;

export function namedFlagAndBound(
  flag: string,
  text: string,
  counted: { readonly problems?: readonly string[] }
): boolean {
  const named = (counted.problems ?? []).filter(
    (problem) => problem.includes(flag) && problem.includes(text)
  );
  return named.length === 1;
}

function errorCode(error: unknown): unknown {
  return error instanceof Error && "code" in error ? error.code : undefined;
}

export function heldFifo(directory: string): { readonly path: string; readonly held: number } {
  const path = join(directory, "input");
  const made = Bun.spawnSync(["mkfifo", path]);
  if (made.exitCode !== 0) throw new Error(`mkfifo exited ${made.exitCode}`);
  return { path, held: openSync(path, constants.O_RDWR | constants.O_NONBLOCK) };
}

export function written(fd: number, bytes: Uint8Array): number {
  let count = 0;
  while (count < bytes.length) {
    try {
      count += writeSync(fd, bytes, count);
    } catch (error) {
      if (errorCode(error) === "EAGAIN") return count;
      throw error;
    }
  }
  return count;
}

function pumped(fd: number): number {
  let count = 0;
  for (;;) {
    try {
      count += writeSync(fd, CHUNK);
    } catch (error) {
      if (errorCode(error) === "EAGAIN") return count;
      throw error;
    }
  }
}

export function drained(fd: number): number {
  const sink = Buffer.alloc(1 << 16);
  let count = 0;
  for (;;) {
    try {
      const read = readSync(fd, sink);
      if (read === 0) return count;
      count += read;
    } catch (error) {
      if (errorCode(error) === "EAGAIN") return count;
      throw error;
    }
  }
}

export function turn(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setImmediate(resolve);
  return promise;
}

export async function pumpedUntil<T>(fd: number, settled: Promise<T>): Promise<[T, number]> {
  const state: { done: boolean; value?: T; error?: unknown } = { done: false };
  settled.then(
    (value) => Object.assign(state, { done: true, value }),
    (error: unknown) => Object.assign(state, { done: true, error })
  );
  const deadline = Date.now() + DEADLINE_MS;
  let count = 0;
  while (!state.done) {
    if (Date.now() > deadline) throw new Error("the reader read on past the deadline");
    count += pumped(fd);
    await turn();
  }
  if (state.error !== undefined) throw state.error;
  return [state.value as T, count];
}

export function lines(stream: ReadableStream<Uint8Array>): () => Promise<string> {
  const reader = stream.getReader();
  const decoder = new TextDecoder();
  let held = "";
  return async () => {
    for (;;) {
      const end = held.indexOf("\n");
      if (end !== -1) {
        const line = held.slice(0, end);
        held = held.slice(end + 1);
        return line;
      }
      const { done, value } = await reader.read();
      if (done) throw new Error(`the child ended without a line after ${JSON.stringify(held)}`);
      held += decoder.decode(value, { stream: true });
    }
  };
}
