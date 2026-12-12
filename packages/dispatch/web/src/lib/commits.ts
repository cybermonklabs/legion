/** How many characters of a commit the app draws, which is the short form the approved
 *  prototype draws ("a2ea3fd269"): the Verification body's commit and each run's commits in the
 *  Steps tab. */
export const COMMIT_CHARACTERS = 10;

/** A commit as the app draws it: its first ten characters, and the whole of a shorter one. */
export function shortCommit(sha: string): string {
  return sha.slice(0, COMMIT_CHARACTERS);
}
