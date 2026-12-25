/**
 * The command that runs this service's entry again with `args`, for the writer, the read workers
 * and the surface children. A compiled executable (`bun build --compile`) is its own entry: its
 * entry path is inside Bun's embedded file system (`/$bunfs/...`), and Bun puts that path in the
 * child's `argv[1]` itself, so passing it again would shift `args` by one and the child would run
 * the service instead of its own mode.
 */
export function selfCommand(entryPath: string, ...args: string[]): string[] {
  return entryPath.startsWith("/$bunfs/")
    ? [process.execPath, ...args]
    : [process.execPath, entryPath, ...args];
}
