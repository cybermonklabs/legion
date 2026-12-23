export const COMMIT_CHARACTERS = 10;

export function shortCommit(sha: string): string {
  return sha.slice(0, COMMIT_CHARACTERS);
}
