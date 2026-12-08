/** Above Biome's 2 MiB limit; the clone gate refuses larger files by name. */
export const MAX_FILE_BYTES = 4 * 1024 * 1024;

/** Shared scan settings. Only the clone gate adds its baseline and ratchet. */
export const JSCPD_OPTIONS: readonly string[] = [
  "--min-tokens",
  "50",
  "--min-lines",
  "5",
  "--format",
  "typescript,tsx",
  "--cross-formats",
  "typescript,tsx",
  "--no-colors",
  "--max-size",
  String(MAX_FILE_BYTES),
  "--absolute",
  "--fail-on-empty",
];
