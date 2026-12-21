/** The repository-relative recordings directory of an entry, or of its current pin.
 * The command and the TypeScript harness use this same rule. */
export function replayDirectory(id: string, pin?: string): string {
  return `contracts/replay/${id}${pin === undefined ? "" : `/${pin.replaceAll(/[/:@]/g, "_")}`}`;
}
