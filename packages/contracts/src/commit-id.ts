/**
 * The object formats Legion works, and the form of a commit id derived from them: the one
 * definition of a commit id. `scripts/gen-go.ts` writes the same values into the Go package
 * `packages/envoy/commitid`, which every Go module of Legion reads them from.
 *
 * `name` is the word Git's `--object-format` and jj's `--object-hash` take; `emptyTree` is the id
 * of the tree that holds nothing in that format (`git hash-object -t tree /dev/null`). The rows
 * run longest first, since an unanchored alternation takes the first alternative that fits, and a
 * shorter one first would take the first digits of a longer id.
 */
export const COMMIT_ID_FORMATS = [
  {
    name: "sha256",
    hexLength: 64,
    emptyTree: "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321",
  },
  { name: "sha1", hexLength: 40, emptyTree: "4b825dc642cb6eb9a060e54bf8d69288fbee4904" },
] as const;

/** A commit id of any format inside a longer text, in lower-case hex. */
export const COMMIT_ID_HEX = `(?:${COMMIT_ID_FORMATS.map(({ hexLength }) => `[0-9a-f]{${hexLength}}`).join("|")})`;

/** A whole commit id of any format, in lower-case hex. */
export const COMMIT_ID = new RegExp(`^${COMMIT_ID_HEX}$`);

/** A commit id or a prefix of one: 7 digits, Git's shortest abbreviation, up to the longest id. */
export const COMMIT_ID_PREFIX_HEX = `[0-9a-f]{7,${Math.max(...COMMIT_ID_FORMATS.map(({ hexLength }) => hexLength))}}`;

/**
 * The commit-id form in words, which a refusal and a route description give: the shortest
 * format's length first, then each longer one with the format that names its objects so.
 */
export const COMMIT_ID_RULE_WORDS = [...COMMIT_ID_FORMATS]
  .sort((a, b) => a.hexLength - b.hexLength)
  .map(({ name, hexLength }, i) =>
    i === 0
      ? `${hexLength} lowercase hex characters`
      : `or ${hexLength} for a ${name.replace(/^sha/, "SHA-")} repository`
  )
  .join(", ");
