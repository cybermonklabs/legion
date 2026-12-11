/** Above Biome's 2 MiB limit; the clone gate refuses larger files by name. */
export const MAX_FILE_BYTES = 4 * 1024 * 1024;

/**
 * Shared scan settings. Only the clone gate adds its baseline and ratchet.
 * `--min-lines` is jscpd's default, written out so it cannot drift. Its default `--max-size`
 * of 1 MiB skips files of 1 to 2 MiB that Biome's 2 MiB limit admits, so MAX_FILE_BYTES is above
 * that limit and the clone gate refuses larger files by name. `--absolute` gives full paths,
 * which the clone gate's `repoPath` makes repository-relative.
 */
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
