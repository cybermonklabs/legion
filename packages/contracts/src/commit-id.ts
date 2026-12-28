export const COMMIT_ID_FORMATS = [
  {
    name: "sha256",
    hexLength: 64,
    emptyTree: "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321",
  },
  { name: "sha1", hexLength: 40, emptyTree: "4b825dc642cb6eb9a060e54bf8d69288fbee4904" },
] as const;

export const COMMIT_ID_HEX = `(?:${COMMIT_ID_FORMATS.map(({ hexLength }) => `[0-9a-f]{${hexLength}}`).join("|")})`;

export const COMMIT_ID = new RegExp(`^${COMMIT_ID_HEX}$`);

export const COMMIT_ID_PREFIX_HEX = `[0-9a-f]{7,${Math.max(...COMMIT_ID_FORMATS.map(({ hexLength }) => hexLength))}}`;

export const COMMIT_ID_RULE_WORDS = [...COMMIT_ID_FORMATS]
  .sort((a, b) => a.hexLength - b.hexLength)
  .map(({ name, hexLength }, i) =>
    i === 0
      ? `${hexLength} lowercase hex characters`
      : `or ${hexLength} for a ${name.replace(/^sha/, "SHA-")} repository`
  )
  .join(", ");
