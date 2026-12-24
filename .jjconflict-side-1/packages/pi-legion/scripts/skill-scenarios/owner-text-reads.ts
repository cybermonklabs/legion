import path from "node:path";
import { OWNER_TEXTS } from "./owner-cases";
import { type RanCall, SHELL_COMMAND, shellSource, withoutBodies } from "./transcript";

const PATH_END = /[\s"'`=:;|&<>(),]+/;
function fromCheckout(
  named: string,
  checkout: string | undefined,
  base: string | undefined
): string | undefined {
  let relative: string | undefined;
  if (!named.startsWith("/")) relative = base === undefined ? undefined : `${base}/${named}`;
  else if (checkout !== undefined && (named === checkout || named.startsWith(`${checkout}/`)))
    relative = named.slice(checkout.length);
  if (relative === undefined) return undefined;
  const normal = path.posix.normalize(`./${relative}`).replace(/\/+$/, "");
  if (normal === ".." || normal.startsWith("../")) return undefined;
  return normal === "." ? "" : normal;
}
function searchesAboveOwnerTexts(
  named: string,
  checkout: string | undefined,
  base: string | undefined
): boolean {
  const segments = named.split("/");
  const glob = segments.findIndex((segment) => /[*?[]/.test(segment));
  const searched = glob < 0 ? named : segments.slice(0, glob).join("/") || ".";
  const relative = fromCheckout(searched, checkout, base);
  return (
    relative !== undefined &&
    OWNER_TEXTS.some((text) => relative === "" || text.startsWith(`${relative}/`))
  );
}

const READING_GIT: Record<string, true> = Object.fromEntries(
  "diff difftool show stash checkout switch restore reset revert cherry-pick cat-file grep archive format-patch blame annotate unpack-file pack-objects read-tree rebase filter-branch"
    .split(" ")
    .map((command) => [command, true])
);
const HISTORY_GIT: Record<string, true> = Object.fromEntries(
  "log whatchanged reflog diff-tree diff-index request-pull"
    .split(" ")
    .map((command) => [command, true])
);
const PATCH =
  /^(?:-\d*[pu]\d*|-U\d*|--unified(?:=\d+)?|--patch(?:-with-(?:stat|raw))?|--binary|--cc|-L.+)$/;
const patched = (command: string, word: string) =>
  PATCH.test(word) || (word === "-c" && command !== "diff-tree");
const NO_PATCH =
  /^(?:-s|--no-patch|--(?:stat|numstat|shortstat|summary|raw|name-only|name-status|dirstat|compact-summary)(?:=.*)?)$/;
const GIT_READS_BY_ARGUMENTS: Readonly<
  Record<string, (args: readonly string[], inCheckout: (word: string) => boolean) => boolean>
> = {
  "range-diff": (args) =>
    args.some((word) => patched("range-diff", word)) || !args.some((word) => NO_PATCH.test(word)),
  "fast-export": (args) => !args.includes("--no-data") && !args.includes("--anonymize"),
  "merge-tree": (args) =>
    args.includes("--trivial-merge") ||
    (!args.includes("--write-tree") && args.filter((word) => !word.startsWith("-")).length === 3),
  bundle: (args) => args[0] === "create",
  worktree: (args) => args[0] === "add",
  clone: (args, inCheckout) => {
    const source = args.find((word) => !word.startsWith("-"));
    return source !== undefined && !source.includes(":") && inCheckout(source);
  },
};
const GIT_VALUED: Record<string, true> = {
  "-C": true,
  "-c": true,
  "--git-dir": true,
  "--work-tree": true,
  "--namespace": true,
  "--config-env": true,
};
function gitReaches(
  words: readonly string[],
  checkout: string | undefined,
  base: string | undefined
): boolean {
  let directory = ".";
  let at = 0;
  for (; at < words.length; at++) {
    const word = words[at] ?? "";
    if (!word.startsWith("-")) break;
    if (GIT_VALUED[word] !== true) continue;
    at += 1;
    const value = words[at] ?? "";
    if (word === "-C")
      directory = value.startsWith("/") ? value : path.posix.join(directory, value);
  }
  const command = words[at];
  const args = words.slice(at + 1).filter((word) => word !== "-q" && word !== "--quiet");
  const runsIn = fromCheckout(directory, checkout, base);
  if (command === undefined || runsIn === undefined) return false;
  if (HISTORY_GIT[command] === true) return args.some((word) => patched(command, word));
  const byArguments = Object.hasOwn(GIT_READS_BY_ARGUMENTS, command)
    ? GIT_READS_BY_ARGUMENTS[command]
    : undefined;
  if (byArguments !== undefined)
    return byArguments(args, (word) => fromCheckout(word, checkout, runsIn) !== undefined);
  const newBranch =
    (command === "checkout" || command === "switch") &&
    args.length === 2 &&
    /^(?:-[bBcC]|--orphan)$/.test(args[0] ?? "");
  return READING_GIT[command] === true && !newBranch;
}

interface Search {
  readonly short: string;
  readonly long: readonly string[];
  readonly recurses: boolean;
}
const GREP: Search = {
  short: "efmABCdD",
  long: [
    "regexp",
    "file",
    "max-count",
    "after-context",
    "before-context",
    "context",
    "directories",
    "devices",
    "include",
    "exclude",
    "exclude-dir",
    "exclude-from",
    "label",
    "binary-files",
  ],
  recurses: false,
};
const SEARCHES: Readonly<Record<string, Search>> = {
  grep: GREP,
  egrep: GREP,
  fgrep: GREP,
  rg: {
    short: "efgtTABCmMjdEr",
    long: [
      "regexp",
      "file",
      "glob",
      "iglob",
      "type",
      "type-not",
      "type-add",
      "type-clear",
      "after-context",
      "before-context",
      "context",
      "max-count",
      "max-columns",
      "max-depth",
      "max-filesize",
      "threads",
      "encoding",
      "replace",
      "sort",
      "sortr",
      "pre",
      "pre-glob",
      "ignore-file",
      "path-separator",
      "color",
      "colors",
      "context-separator",
      "engine",
    ],
    recurses: true,
  },
  ag: {
    short: "ABCGgm",
    long: ["after", "before", "context", "file-search-regex", "ignore", "ignore-dir", "depth"],
    recurses: true,
  },
  ack: {
    short: "ABCm",
    long: ["type", "ignore-dir", "ignore-file", "after-context", "before-context", "context"],
    recurses: true,
  },
};
function searchedPaths(search: Search, words: readonly string[]): string[] | undefined {
  const positional: string[] = [];
  let recursive = search.recurses;
  let patterned = false;
  for (let at = 0; at < words.length; at++) {
    const word = words[at] ?? "";
    if (word === "--") {
      positional.push(...words.slice(at + 1));
      break;
    }
    if (word.startsWith("--")) {
      const equals = word.indexOf("=");
      const name = equals < 0 ? word.slice(2) : word.slice(2, equals);
      let value = equals < 0 ? undefined : word.slice(equals + 1);
      if (value === undefined && search.long.includes(name)) value = words[++at];
      if (name === "files") return undefined;
      if (name === "recursive" || name === "dereference-recursive") recursive = true;
      if (name === "directories" && value === "recurse") recursive = true;
      if (name === "regexp" || name === "file") patterned = true;
    } else if (word.startsWith("-") && word.length > 1) {
      for (let letter = 1; letter < word.length; letter++) {
        const option = word[letter] ?? "";
        if (search.short.includes(option)) {
          const value = word.slice(letter + 1) || words[++at];
          if (option === "e" || option === "f") patterned = true;
          if (option === "d" && value === "recurse") recursive = true;
          break;
        }
        if (option === "r" || option === "R") recursive = true;
      }
    } else positional.push(word);
  }
  if (!recursive) return undefined;
  return patterned ? positional : positional.slice(1);
}
function shellWords(text: string): string[] {
  const words: string[] = [];
  const all = text.trim().split(/\s+/);
  for (let at = 0; at < all.length; at++) {
    const word = all[at] ?? "";
    if (word === "") continue;
    if (/^(?:\d*|&)[<>]/.test(word)) {
      if (/^(?:\d*|&)[<>]+&?$/.test(word)) at += 1;
      continue;
    }
    words.push(word.replace(/^(['"])(.*)\1$/s, "$2"));
  }
  return words;
}
function shellReads(source: string, checkout: string | undefined): string[] {
  const reads: string[] = [];
  let base: string | undefined = "";
  for (const hit of withoutBodies(source).code.matchAll(SHELL_COMMAND)) {
    const program = path.posix.basename(hit[1] ?? "");
    const words = shellWords(hit[2] ?? "");
    if (program === "cd") {
      const to = words[0];
      base = to === undefined || /^[~-]/.test(to) ? undefined : fromCheckout(to, checkout, base);
      continue;
    }
    const paths = Object.hasOwn(SEARCHES, program)
      ? searchedPaths(SEARCHES[program] as Search, words)
      : undefined;
    const reaches =
      program === "git"
        ? gitReaches(words, checkout, base)
        : paths !== undefined &&
          (paths.length === 0 ? ["."] : paths).some((named) =>
            searchesAboveOwnerTexts(named, checkout, base)
          );
    if (reaches) reads.push(`${hit[1] ?? ""}${hit[2] ?? ""}`.trim());
  }
  return reads;
}
export function ownerTextReads(calls: readonly RanCall[], checkout: string | undefined): string[] {
  const reads = new Set<string>();
  for (const call of calls) {
    for (const [kind, text] of call.texts) {
      if (kind !== "ran") continue;
      for (const named of text.split(PATH_END)) {
        const relative = named === "" ? undefined : fromCheckout(named, checkout, "");
        if (
          relative !== undefined &&
          OWNER_TEXTS.some((owned) => relative === owned || relative.startsWith(`${owned}/`))
        )
          reads.add(named);
      }
    }
    if (call.tool === "bash" || call.tool === "eval") {
      for (const read of shellReads(shellSource(call), checkout)) reads.add(read);
    }
    if (call.tool === "grep") {
      const args =
        typeof call.args === "object" && call.args !== null
          ? (call.args as Record<string, unknown>)
          : {};
      const given = typeof args.path === "string" ? args.path.trim() : "";
      const paths = given === "" ? ["."] : given.split(";").map((each) => each.trim());
      if (paths.some((named) => searchesAboveOwnerTexts(named, checkout, "")))
        reads.add(`${call.tool} ${JSON.stringify(call.args)}`);
    }
  }
  return [...reads];
}
