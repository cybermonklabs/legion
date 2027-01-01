import { basename, isAbsolute } from "node:path";

export function pathWord(word: string): string {
  const eq = word.indexOf("=");
  if (eq >= 0 && isAbsolute(word.slice(eq + 1)))
    return word.slice(0, eq + 1) + basename(word.slice(eq + 1));
  return isAbsolute(word) ? basename(word) : word;
}

export function commandWords(prefix: string[], args: string[]): string[] {
  return [...prefix, ...args.map(pathWord)];
}
