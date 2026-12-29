export async function exitProcess(code: number, flushMs?: number): Promise<never> {
  const flushed = Promise.all([ended(process.stdout), ended(process.stderr)]);
  if (flushMs === undefined) await flushed;
  else await Promise.race([flushed, Bun.sleep(flushMs)]);
  process.exit(code);
}

function ended(stream: NodeJS.WriteStream): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  if (stream.destroyed || stream.writableFinished) {
    resolve();
  } else {
    stream.once("error", () => resolve());
    stream.end(() => resolve());
  }
  return promise;
}
