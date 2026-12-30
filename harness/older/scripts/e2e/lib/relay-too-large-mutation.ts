import { MANIFEST } from "./relay-too-large-files";
import {
  type FixtureManifest,
  judgeFixtures,
  readFixtureManifest,
} from "./relay-too-large-fixtures";
import { asObject, at, endedLines, type Path, reasonOf } from "./relay-too-large-formats";

export interface Mutation {
  name: string;
  expect: string | ((manifest: FixtureManifest) => string);
  apply: (files: Map<string, string>) => void;
}

export function mutationExpect(files: ReadonlyMap<string, string>, mutation: Mutation): string {
  return typeof mutation.expect === "string" ? mutation.expect : mutation.expect(manifestOf(files));
}

export type Change = (text: string) => string;

export function fixtureText(files: ReadonlyMap<string, string>, name: string): string {
  const text = files.get(name);
  if (text === undefined) throw new Error(`the fixtures hold no ${name}`);
  return text;
}

export function rewrite(files: Map<string, string>, name: string, change: Change): void {
  const before = fixtureText(files, name);
  const after = change(before);
  if (after === before) throw new Error(`the change left ${name} as it was`);
  files.set(name, after);
}

export function edit(
  name: string,
  expect: Mutation["expect"],
  file: string,
  change: Change
): Mutation {
  return { name, expect, apply: (copy) => rewrite(copy, file, change) };
}

export function swap(from: string, to: string): Change {
  return (text) => {
    if (!text.includes(from)) throw new Error(`no '${from}' to change`);
    return text.replace(from, () => to);
  };
}

export function swapAll(from: string, to: string): Change {
  return (text) => {
    if (!text.includes(from)) throw new Error(`no '${from}' to change`);
    return text.split(from).join(to);
  };
}

export function relines(change: (lines: string[]) => string[]): Change {
  return (text) => `${change(endedLines(text)).join("\n")}\n`;
}

export function drop(line: number): Change {
  return relines((lines) => lines.filter((_, index) => index !== line - 1));
}

export function twice(line: number): Change {
  return relines((lines) => [...lines.slice(0, line), lines[line - 1], ...lines.slice(line)]);
}

export function exchange(a: number, b: number): Change {
  return relines((lines) => {
    const out = [...lines];
    [out[a - 1], out[b - 1]] = [lines[b - 1], lines[a - 1]];
    return out;
  });
}

export function setJson(path: Path, change: (old: unknown) => unknown): Change {
  return (text) => {
    const root: unknown = JSON.parse(text);
    const parent = asObject(at(root, path.slice(0, -1)));
    const key = path[path.length - 1];
    if (parent === null || typeof key !== "string" || !(key in parent)) {
      throw new Error(`no ${path.join(".")} to change`);
    }
    const value = change(parent[key]);
    if (value === undefined) {
      Reflect.deleteProperty(parent, key);
    } else {
      parent[key] = value;
    }
    return `${JSON.stringify(root, null, 2)}\n`;
  };
}

export function manifestOf(files: ReadonlyMap<string, string>): FixtureManifest {
  return readFixtureManifest(JSON.parse(fixtureText(files, MANIFEST)));
}

export function other(id: string): string {
  return `${id.slice(0, -1)}${id.endsWith("0") ? "1" : "0"}`;
}

export const plusOne = (old: unknown) => Number(old) + 1;
export const gone = () => undefined;

export interface MutationOutcome {
  caught: boolean;
  diagnostic: string;
}

export function mutationOutcome(
  files: ReadonlyMap<string, string>,
  mutation: Mutation
): MutationOutcome {
  const copy = new Map(files);
  const name = `mutation "${mutation.name}"`;
  const expect = mutationExpect(files, mutation);
  try {
    mutation.apply(copy);
  } catch (error) {
    return { caught: false, diagnostic: `${name} could not be made: ${reasonOf(error)}` };
  }
  const found = judgeFixtures(copy).failures;
  const match = found.find((failure) => failure.includes(expect));
  if (match !== undefined) return { caught: true, diagnostic: match };
  if (found.length === 0) return { caught: false, diagnostic: `${name} passed the check` };
  return {
    caught: false,
    diagnostic: `${name} failed without "${expect}": ${found.join("; ")}`,
  };
}
