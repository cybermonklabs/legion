import { expect, test } from "bun:test";
import { dispatchToolSpecs } from "@legion/contracts";
import { commandFlagTable, commandName } from "../dispatch-command";
import {
  besideValue,
  HELD_PATHS,
  keptDiffers,
  LOCAL_FILE,
  PAIR_WORD,
  PLACINGS,
  PLAIN_WORD,
  pairKey,
  parseWithFiles,
  placed,
  population,
  positionalContexts,
  proses,
  refusalMismatch,
  STDIN_OPERANDS,
  STDIN_SPELLINGS,
  UNKNOWN_FLAG,
} from "./dispatch-stdin-path-sets";

const QUOTED = STDIN_SPELLINGS.map((path) => JSON.stringify(path));
export const KEPT_VALUES = [...proses, ...QUOTED];
const KEPT_WITH_COMPANION = [
  "/dev/stdin held the question.",
  "Agents pass /dev/fd/0 to --question.",
  "The question was in /proc/self/fd/0",
  ...QUOTED,
];
export const RETIRED_FLAGS = [
  "--blocked-by",
  "--clear-blocked-by",
  "--include-parent",
  "--no-include-parent",
];

export const forms = (flag: string, value: string): string[][] => [
  [flag, value],
  [`${flag}=${value}`],
];

export function flagOperands(tool: string) {
  return commandFlagTable(tool).flatMap(({ flag: row }) => {
    if (!row.startsWith("--")) return [];
    const space = row.indexOf(" ");
    return space === -1
      ? [{ flag: row, operand: "" }]
      : [{ flag: row.slice(0, space), operand: row.slice(space + 1) }];
  });
}

export function companionContexts(tool: string, full: boolean): string[][] {
  const command = commandName(tool);
  const held = [...HELD_PATHS.keys(), "/fails", "/not-utf8"];
  const base = [PLAIN_WORD, ...STDIN_OPERANDS];
  return [
    [],
    ...["DSP-1", PLAIN_WORD, ...STDIN_OPERANDS, "-h", "-x", "-dry-run", "-nosuch", "--"].map(
      (token) => [token]
    ),
    [UNKNOWN_FLAG],
    ...forms(UNKNOWN_FLAG, "x"),
    ...positionalContexts(command),
    ...flagOperands(tool).flatMap(({ flag, operand }) => {
      if (operand === "") return [[flag], [`${flag}=x`]];
      const extra =
        operand === "<path>"
          ? held
          : !full
            ? []
            : operand === "<n>"
              ? ["1", "none", "null"]
              : operand === "<json>"
                ? ["{}", "[]"]
                : [...proses, "./", "A: B", "role:x", "person:x"];
      const values = full ? [...base, "", " ", ...extra] : [...base, ...extra];
      return [[flag], ...values.flatMap((value) => forms(flag, value))];
    }),
    ...(command === "issue-update"
      ? RETIRED_FLAGS.flatMap((flag) => [
          [flag],
          ...forms(flag, PLAIN_WORD),
          ...forms(flag, "DSP-2"),
        ])
      : []),
  ];
}

export function readsStdin(command: string, flag: string, value: string): boolean {
  if (flag === "--image" || (command === LOCAL_FILE.command && flag === LOCAL_FILE.flag)) {
    return STDIN_SPELLINGS.some((path) => path === value);
  }
  return (
    flag.endsWith("-file") &&
    (STDIN_OPERANDS.includes(value) ||
      (command === LOCAL_FILE.command && flag === "--path-file" && HELD_PATHS.has(value)))
  );
}

export function readerOperands(tool: string): [string, string][] {
  const command = commandName(tool);
  return flagOperands(tool).flatMap(({ flag }) =>
    [...STDIN_OPERANDS, ...HELD_PATHS.keys()]
      .filter((value) => readsStdin(command, flag, value))
      .map((value): [string, string] => [flag, value])
  );
}

function assertOutside(quoted: boolean, before: boolean) {
  const { rule } = population();
  const pairs = new Map(rule.map((pair) => [pairKey(pair), pair]));
  const shape = (path: string) => (quoted ? JSON.stringify(path) : path);
  const ordinary = "/fixture/ordinary";
  let compared = 0;
  for (const { name } of dispatchToolSpecs) {
    const command = commandName(name);
    const words = command.split(" ");
    const flags = flagOperands(name);
    const operands = new Set(flags.filter(({ operand }) => operand !== "").map(({ flag }) => flag));
    const readers = new Set(readerOperands(name).map((operand) => JSON.stringify(operand)));
    const targets = flags
      .filter(({ flag, operand }) => operand !== "<path>" && !pairs.has(`${command} ${flag}`))
      .map(({ flag }) => ({ prefix: words, flag: flag as string | undefined }));
    const prefixes =
      command === "search"
        ? [[PLAIN_WORD], ["plain", "words"]]
        : command === "read" || command === "doc-read"
          ? [[]]
          : commandFlagTable(name).some(({ flag }) => flag.startsWith("<action> "))
            ? [[], ["get"], ["set"], ["unset"], ["set", "key"]]
            : [];
    targets.push(...prefixes.map((prefix) => ({ prefix: [...words, ...prefix], flag: undefined })));
    for (const { prefix, flag } of targets) {
      for (const beside of companionContexts(name, false)) {
        const other = besideValue(beside);
        for (const placing of PLACINGS) {
          if (placing.before !== before || (flag === undefined && placing.inline)) continue;
          const controlArgv = placed(prefix, beside, flag, shape(ordinary), placing);
          const control = parseWithFiles(controlArgv);
          const expected = JSON.stringify(control);
          for (const path of STDIN_SPELLINGS) {
            const argv = placed(prefix, beside, flag, shape(path), placing);
            if (
              !quoted &&
              flag !== undefined &&
              other.flag !== undefined &&
              other.value !== undefined &&
              readsStdin(command, flag, path) &&
              readsStdin(command, other.flag, other.value)
            ) {
              const subject = forms(flag, path)[Number(placing.inline)];
              const companion = forms(other.flag, other.value);
              const ordered = placing.before ? [beside, subject] : [subject, beside];
              if (
                !readers.has(JSON.stringify([flag, path])) ||
                !readers.has(JSON.stringify([other.flag, other.value])) ||
                !companion.some((form) => JSON.stringify(form) === JSON.stringify(beside)) ||
                JSON.stringify([...prefix, ...ordered.flat()]) !== JSON.stringify(argv)
              ) {
                throw new Error(`Missing two-reader vector ${JSON.stringify(argv)}`);
              }
              continue;
            }
            const actual = parseWithFiles(argv);
            const consumedPair =
              !quoted &&
              flag === undefined &&
              before &&
              other.flag !== undefined &&
              other.value === undefined &&
              operands.has(other.flag)
                ? pairs.get(`${command} ${other.flag}`)
                : undefined;
            const mismatch =
              consumedPair === undefined
                ? JSON.stringify(actual) !== expected.replaceAll(ordinary, path)
                : refusalMismatch(actual, control, consumedPair, path, false) !== undefined;
            if (mismatch) {
              throw new Error(
                `${JSON.stringify(argv)}: ${JSON.stringify(actual)}, control ${expected}`
              );
            }
            compared += 1;
          }
        }
      }
    }
  }
  expect(compared).toBeGreaterThan(100_000);
}

export function registerStdinMatrices() {
  for (const before of [true, false]) {
    const order = before ? "after" : "before";
    for (const placing of PLACINGS.filter((placing) => placing.before === before)) {
      const form = placing.inline ? "inline" : "separate";
      // SLOW(>=2s): Every live pair, stdin spelling and companion from the command's flag table.
      test(`stdin refusal matrix ${order} its companion (${form})`, () => {
        const { rule } = population();
        for (const pair of rule) {
          for (const beside of companionContexts(pair.tool, true)) {
            const other = besideValue(beside);
            const repeated =
              (other.flag === pair.flag && STDIN_OPERANDS.includes(other.value ?? "")) ||
              (before &&
                pair.tool === "dispatch_search" &&
                pair.flag === "--query" &&
                beside.length === 1 &&
                STDIN_SPELLINGS.some((path) => beside[0] === path));
            const control = parseWithFiles(
              placed(pair.words, beside, pair.flag, PAIR_WORD, placing)
            );
            for (const path of STDIN_SPELLINGS) {
              const argv = placed(pair.words, beside, pair.flag, path, placing);
              const mismatch = refusalMismatch(parseWithFiles(argv), control, pair, path, repeated);
              if (mismatch !== undefined) throw new Error(`${JSON.stringify(argv)}: ${mismatch}`);
            }
          }
        }
      });
      for (const part of [0, 1]) {
        // SLOW(>=2s): Each live pair in this range runs with the full kept companion set.
        test(`stdin kept matrix ${order} its companion (${form}) part ${part + 1}`, () => {
          const { rule } = population();
          const start = Math.floor((part * rule.length) / 2);
          const end = Math.floor(((part + 1) * rule.length) / 2);
          for (const pair of rule.slice(start, end)) {
            for (const beside of companionContexts(pair.tool, true)) {
              const control = parseWithFiles(
                placed(pair.words, beside, pair.flag, PAIR_WORD, placing)
              );
              for (const value of beside.length === 0 ? KEPT_VALUES : KEPT_WITH_COMPANION) {
                const argv = placed(pair.words, beside, pair.flag, value, placing);
                const actual = parseWithFiles(argv);
                if (keptDiffers(actual, control, value)) {
                  throw new Error(`${JSON.stringify(argv)}: ${JSON.stringify(actual)}`);
                }
              }
            }
          }
        });
      }
    }
    for (const quoted of [false, true]) {
      // SLOW(>=2s): Every outside flag and positional slot, with a fixed operand shape and order.
      test(`stdin outside matrix ${order} its companion (${quoted ? "quoted" : "literal"})`, () => {
        assertOutside(quoted, before);
      });
    }
  }
}
