/** The project an issue key belongs to. A project key holds no hyphen (`^[A-Z][A-Z0-9]{1,9}$`,
 *  the server's `projectkeys.Pattern`), so the part of an issue key before the first one is its
 *  project: `CORE-12` belongs to `CORE`. It is the one rule the web application reads a key's
 *  project by. */
export function issueProject(key: string): string {
  return key.split("-")[0] ?? key;
}

/** The number an issue key ends in, as its text: `12` of `CORE-12`, by the rule `issueProject`
 *  reads the project by, and the empty text for a key that holds no hyphen. */
export function issueNumber(key: string): string {
  const hyphen = key.indexOf("-");
  return hyphen === -1 ? "" : key.slice(hyphen + 1);
}
