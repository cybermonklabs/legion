import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { DISPATCH_ASK_QUESTION_MAX_UNITS, dispatchToolSpecs } from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";
import { commandFlags, commandName, type ParsedCommand, parseCommand } from "../dispatch-command";
import { NotUtf8Error } from "../dispatch-file-text";
import {
  companionContexts,
  flagOperands,
  forms,
  KEPT_VALUES,
  RETIRED_FLAGS,
  readerOperands,
  registerStdinMatrices,
} from "./dispatch-stdin-path-matrices";
import {
  BAD_BYTES,
  besideValue,
  declaredTextFlags,
  HELD,
  keptDiffers,
  type LivePair,
  label,
  noFiles,
  outcome,
  PAIR_WORD,
  PLAIN_PATH,
  PLAIN_WORD,
  pairKey,
  parseWithFiles,
  population,
  positionalContexts,
  problemsNaming,
  proses,
  READ_FAILURE,
  refusalMismatch,
  STDIN_OPERANDS,
  STDIN_SPELLINGS,
  specPairs,
  TAILED,
  UNKNOWN_FLAG,
} from "./dispatch-stdin-path-sets";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const prose =
  "Agents pass /dev/stdin to --question and the Inbox shows the path. Should dispatch ask refuse it?";

describe("a text flag whose whole value is a stdin path", () => {
  let rule: LivePair[];
  beforeAll(() => {
    ({ rule } = population());
  });

  test("every text pair refuses every spelling, as a separate value and after =, with and without a later --dry-run, with one problem that names the path and its own twin", () => {
    expect(rule.length).toBeGreaterThan(100);
    for (const pair of rule) {
      for (const path of STDIN_SPELLINGS) {
        for (const argv of [[pair.flag, path], [`${pair.flag}=${path}`]].flatMap((given) => [
          [...pair.words, ...given],
          [...pair.words, ...given, "--dry-run"],
        ])) {
          const reads: string[] = [];
          const parsed = parseCommand(argv, {
            readText: (path) => {
              reads.push(path);
              throw new Error("the test gives no file");
            },
          });
          expect(reads, argv.join(" ")).toEqual([]);
          const problems = parsed.kind === "refused" ? parsed.problems : [];
          expect(parsed, argv.join(" ")).toMatchObject({ kind: "refused", aboutAFlag: false });
          expect(problems, argv.join(" ")).toHaveLength(1);
          expect(problemsNaming(parsed, path, `${pair.twin} -`), argv.join(" ")).toEqual(problems);
        }
      }
    }
  });

  test("a stdin path as the only word of search is refused as its --query is", () => {
    for (const path of STDIN_SPELLINGS) {
      const parsed = parseCommand(["search", path], noFiles);
      expect(parsed).toMatchObject({ kind: "refused", aboutAFlag: false });
      expect(problemsNaming(parsed, path, "--query-file -")).toHaveLength(1);
      expect(parsed).toEqual(parseCommand(["search", "--query", path], noFiles));
    }
  });

  test("search's leading words follow the query pair beside flags and stay text when another leading word joins them", () => {
    const pair = rule.find(({ words, flag }) => words[0] === "search" && flag === "--query");
    if (pair === undefined) throw new Error("search --query is missing from the text pairs");
    const boundaries = ["-", "-h", "-x", "-dry-run", "-project", "-limit", "-limit=1"];
    const companions = companionContexts("dispatch_search", true);
    for (const beside of [
      ...companions.filter((args) => !boundaries.includes(args[0] ?? "")),
      ...boundaries.map((token) => [token]),
    ]) {
      if (
        beside.length === 0 ||
        beside[0]?.startsWith("--") ||
        boundaries.includes(beside[0] ?? "")
      ) {
        const word = parseWithFiles([...pair.words, PAIR_WORD, ...beside]);
        const given = besideValue(beside);
        const repeated = given.flag === pair.flag && STDIN_OPERANDS.includes(given.value ?? "");
        for (const path of STDIN_SPELLINGS) {
          const argv = [...pair.words, path, ...beside];
          expect(
            refusalMismatch(parseWithFiles(argv), word, pair, path, repeated),
            argv.join(" ")
          ).toBeUndefined();
        }
        for (const value of KEPT_VALUES) {
          const argv = [...pair.words, value, ...beside];
          expect(keptDiffers(parseWithFiles(argv), word, value), argv.join(" ")).toBe(false);
        }
      } else {
        for (const value of [
          ...STDIN_SPELLINGS,
          ...STDIN_SPELLINGS.map((path) => JSON.stringify(path)),
        ]) {
          for (let index = 0; index <= beside.length; index += 1) {
            const queryWords = [...beside.slice(0, index), value, ...beside.slice(index)];
            const argv = [...pair.words, ...queryWords];
            expect(parseWithFiles(argv), argv.join(" ")).toEqual({
              parsed: {
                kind: "call",
                tool: "dispatch_search",
                args: { query: queryWords.join(" ") },
                dryRun: false,
              },
              reads: [],
            });
          }
        }
      }
    }
  });

  test("read and doc-read take a leading reference as their --ref", () => {
    for (const command of ["read", "doc-read"]) {
      for (const reference of positionalContexts(command)) {
        const explicit = parseWithFiles([command, "--ref", ...reference]);
        expect(explicit).toMatchObject({
          parsed: { kind: "call", args: { ref: reference[0] }, dryRun: false },
          reads: [],
        });
        expect(parseWithFiles([command, ...reference])).toEqual(explicit);
      }
    }
  });

  test("both text pairs of a command are refused, each naming its own twin, when both take a stdin path", () => {
    let checked = 0;
    for (const pair of rule) {
      const other = rule.find(
        (candidate) =>
          candidate.words.join(" ") === pair.words.join(" ") && candidate.flag !== pair.flag
      );
      if (other === undefined) continue;
      for (const path of STDIN_SPELLINGS) {
        const both = [...pair.words, other.flag, path, pair.flag, path];
        const parsed = parseCommand(both, noFiles);
        expect(parsed.kind === "refused" ? parsed.problems : [], both.join(" ")).toHaveLength(2);
        for (const twin of [other.twin, pair.twin]) {
          expect(problemsNaming(parsed, path, `${twin} -`), both.join(" ")).toHaveLength(1);
        }
        checked += 1;
      }
    }
    expect(checked).toBeGreaterThan(100);
  });

  test("every declared text flag whose bare - refusal names a -file twin declares that twin, so its pair is tested", () => {
    let pointed = 0;
    for (const spec of dispatchToolSpecs) {
      const flags = commandFlags(spec.name);
      const words = commandName(spec.name).split(" ");
      for (const flag of declaredTextFlags(spec)) {
        if (!flags.includes(flag)) continue;
        const parsed = parseCommand([...words, flag, "-"], noFiles);
        if (problemsNaming(parsed, `${flag}-file -`).length === 0) continue;
        pointed += 1;
        expect(flags, `${words.join(" ")} ${flag}`).toContain(`${flag}-file`);
      }
    }
    expect(pointed).toBe(rule.length);
  });

  test("every applicable pair of the frozen table and the three named additions is present", async () => {
    expect(specPairs).toHaveLength(284);
    const found = new Set(rule.map(pairKey));
    const live = new Set(dispatchToolSpecs.map(({ name }) => commandName(name)));
    const missing = specPairs.filter((pair) => !found.has(pairKey(pair)));
    expect([
      ...missing.filter((pair) => live.has(pair.words.join(" "))).map(pairKey),
      ...["review --project", "result --request-id", "read --references"].filter(
        (key) => !found.has(key)
      ),
    ]).toEqual([]);
    for (const command of new Set(missing.map(({ words }) => words.join(" ")))) {
      requests.length = 0;
      await assertCliRefusal(command.split(" "), 2, "dispatch api");
    }
  });

  test("a whole dash names the text twin, while uploads keep the dash as a path", () => {
    for (const { words, flag, twin } of rule) {
      for (const form of forms(flag, "-")) {
        const argv = [...words, ...form];
        const { parsed, reads } = parseWithFiles(argv);
        expect(problemsNaming(parsed, flag, `${twin} -`), JSON.stringify(argv)).toHaveLength(1);
        expect(reads, JSON.stringify(argv)).toEqual([]);
      }
    }
    for (const { name } of dispatchToolSpecs) {
      const command = commandName(name);
      for (const { flag } of flagOperands(name)) {
        if (flag !== "--image" && !(command === "artifact" && flag === "--path")) continue;
        for (const form of forms(flag, "-")) {
          const { parsed, reads } = parseWithFiles([...command.split(" "), ...form]);
          expect(parsed.kind === "call" ? Object.values(parsed.args) : parsed).toEqual([
            flag === "--image" ? ["-"] : "-",
          ]);
          expect(reads).toEqual([]);
        }
      }
    }
    for (const form of forms("--project", "-")) {
      const { parsed, reads } = parseWithFiles(["config", "list", ...form]);
      expect(problemsNaming(parsed, "--project", "-")).toHaveLength(1);
      expect(problemsNaming(parsed, "--project-file")).toEqual([]);
      expect(reads).toEqual([]);
    }
  });

  test("retired flags differ from unknown flags, while undeclared foreign flags behave as unknown flags", () => {
    const detached = "retired-flag-operand";
    expect(
      problemsNaming(parseCommand(["issue-update", "--blocked-by", detached], noFiles), detached)
    ).toEqual([]);
    for (const flag of ["--clear-blocked-by", "--include-parent", "--no-include-parent"]) {
      expect(
        problemsNaming(parseCommand(["issue-update", flag, detached], noFiles), detached)
      ).toHaveLength(1);
    }
    const inventories = dispatchToolSpecs.map(({ name }) => ({
      command: commandName(name),
      flags: new Set(commandFlags(name)),
    }));
    const candidates = new Set(inventories.flatMap(({ flags }) => [...flags]));
    for (const { command, flags } of inventories) {
      const words = command.split(" ");
      const retired = command === "issue-update" ? RETIRED_FLAGS : [];
      const control = parseWithFiles([...words, UNKNOWN_FLAG, PLAIN_WORD]);
      for (const flag of retired) {
        expect(flags.has(flag), `${command} ${flag}`).toBe(false);
        const parsed = parseWithFiles([...words, flag, PLAIN_WORD]);
        expect(
          JSON.stringify(parsed).replaceAll(flag, UNKNOWN_FLAG),
          `${command} ${flag}`
        ).not.toBe(JSON.stringify(control));
      }
      for (const flag of candidates) {
        if (flags.has(flag) || retired.includes(flag)) continue;
        const parsed = parseWithFiles([...words, flag, PLAIN_WORD]);
        expect(JSON.stringify(parsed).replaceAll(flag, UNKNOWN_FLAG), `${command} ${flag}`).toBe(
          JSON.stringify(control)
        );
      }
    }
  });

  test("any two arguments of a command that would each read stdin, the same flag twice among them, are refused, with one problem that names both where they set different fields, and stdin is read at most once, in either order, as a separate value or after =", () => {
    let checked = 0;
    for (const spec of dispatchToolSpecs) {
      const words = commandName(spec.name).split(" ");
      const readers = readerOperands(spec.name).map(([flag, value]) => {
        const argv = [...words, flag, value];
        const { parsed, reads } = parseWithFiles(argv);
        if (parsed.kind !== "call" || Object.keys(parsed.args).length !== 1) {
          throw new Error(
            `${JSON.stringify(argv)} did not set one field: ${JSON.stringify(parsed)}`
          );
        }
        return { flag, value, field: Object.keys(parsed.args)[0], reads };
      });
      for (const { flag: first, value: one, field: firstField, reads: firstReads } of readers) {
        for (const {
          flag: second,
          value: other,
          field: secondField,
          reads: secondReads,
        } of readers) {
          for (const firstForm of forms(first, one)) {
            for (const secondForm of forms(second, other)) {
              const argv = [...words, ...firstForm, ...secondForm];
              const { parsed, reads } = parseWithFiles(argv);
              const names = [`${first} ${one}`, `${second} ${other}`];
              const both =
                parsed.kind === "refused"
                  ? parsed.problems.filter((problem) =>
                      names.every((name) => problem.includes(name))
                    )
                  : [];
              const expectedReads = [
                ...firstReads,
                ...secondReads.filter((path) => !STDIN_OPERANDS.includes(path)),
              ];
              const duplicateUpload =
                firstField === secondField &&
                (second === "--path" ||
                  (second === "--path-file" && !STDIN_OPERANDS.includes(other)));
              const problems = duplicateUpload ? problemsNaming(parsed, first, second) : both;
              if (
                JSON.stringify(reads) !== JSON.stringify(expectedReads) ||
                problems.length !== 1
              ) {
                throw new Error(
                  `${JSON.stringify(argv)}: ${JSON.stringify({ parsed, reads, expectedReads })}`
                );
              }
              checked += 1;
            }
          }
        }
      }
    }
    expect(checked).toBeGreaterThan(120_000);
  });
});

describe("outside the text pairs, a stdin path parses like any other path", () => {
  const { rule, others } = population();
  const asking = ["ask", "--issue", "INFRA-6037", "--question", "What next?", "--dry-run"];

  test("every other flag and every positional slot treats each stdin spelling as it treats /dev/zero", () => {
    expect(others.length).toBeGreaterThan(100);
    for (const argv of others) {
      const plain = outcome(argv, PLAIN_PATH);
      for (const path of STDIN_SPELLINGS) {
        expect(outcome(argv, path), `${argv.join(" ")} ${path}`).toBe(plain);
      }
    }
  });

  test("a plain path parses like a plain word, and inline JSON flags require paths to be quoted strings", () => {
    const jsonFlags = new Set(
      dispatchToolSpecs.flatMap((spec) =>
        flagOperands(spec.name)
          .filter(({ operand }) => operand === "<json>")
          .map(({ flag }) => `${commandName(spec.name)} ${flag}`)
      )
    );
    expect(jsonFlags.has("ask --anchor-json")).toBe(true);
    for (const argv of others) {
      const flag = argv.at(-1) ?? "";
      const json = jsonFlags.has(argv.join(" "));
      const path = json ? JSON.stringify(PLAIN_PATH) : PLAIN_PATH;
      const word = json ? JSON.stringify(PLAIN_WORD) : PLAIN_WORD;
      expect(outcome(argv, path, PLAIN_PATH), argv.join(" ")).toBe(outcome(argv, word, PLAIN_WORD));
      if (!json) continue;

      const prefix = argv.slice(0, -1);
      for (const spelling of [PLAIN_PATH, ...STDIN_SPELLINGS]) {
        for (const form of [
          (value: string) => [...argv, value],
          (value: string) => [...prefix, `${flag}=${value}`],
        ]) {
          const bare = form(spelling);
          const refused = parseWithFiles(bare);
          const controlPath = "/fixture/ordinary";
          const control = parseWithFiles(form(controlPath));
          expect(refused.parsed.kind, JSON.stringify(bare)).toBe("refused");
          expect(
            refused.parsed.kind === "refused" ? refused.parsed.problems : [],
            JSON.stringify(bare)
          ).toHaveLength(1);
          expect(problemsNaming(refused.parsed, flag), JSON.stringify(bare)).toHaveLength(1);
          expect(refused.parsed, JSON.stringify(bare)).toEqual(
            JSON.parse(JSON.stringify(control.parsed).replaceAll(controlPath, spelling))
          );
          expect(refused.reads, JSON.stringify(bare)).toEqual([]);

          const quoted = form(JSON.stringify(spelling));
          const kept = parseWithFiles(quoted);
          const values =
            kept.parsed.kind === "call" ? Object.values(kept.parsed.args) : kept.parsed;
          expect(values, JSON.stringify(quoted)).toEqual([spelling]);
          expect(kept.reads, JSON.stringify(quoted)).toEqual([]);
        }
      }
    }
  });

  test("ask --option given a stdin path, before or after --question-file -, is a call that reads stdin once", () => {
    for (const path of STDIN_SPELLINGS) {
      for (const argv of [
        ["ask", "--issue", "DSP-1", "--option", path, "--question-file", "-"],
        ["ask", "--issue", "DSP-1", "--question-file", "-", "--option", path],
      ]) {
        const reads: string[] = [];
        const parsed = parseCommand(argv, {
          readText: (file) => {
            reads.push(file);
            return "Which option?";
          },
        });
        expect(reads, argv.join(" ")).toEqual(["-"]);
        expect(parsed, argv.join(" ")).toEqual({
          kind: "call",
          tool: "dispatch_ask",
          args: { issue: "DSP-1", options: [{ label: path }], question: "Which option?" },
          dryRun: false,
        });
      }
    }
  });

  test("control: the same comparison tells every text pair apart", () => {
    for (const pair of rule) {
      const argv = [...pair.words, pair.flag];
      expect(outcome(argv, "/dev/stdin"), label(pair, "")).not.toBe(outcome(argv, PLAIN_PATH));
    }
  });

  test("artifact --path /dev/stdin is a call that uploads stdin", () => {
    expect(
      parseCommand(
        ["artifact", "--issue", "DSP-1", "--name", "notes", "--path", "/dev/stdin"],
        noFiles
      )
    ).toEqual({
      kind: "call",
      tool: "dispatch_artifact",
      args: { issue: "DSP-1", name: "notes", path: "/dev/stdin" },
      dryRun: false,
    });
  });

  test("ask --option keeps a word, a plain path and each stdin spelling as its last label, as a separate value and after =", () => {
    for (const last of ["C", PLAIN_PATH, ...STDIN_SPELLINGS]) {
      for (const given of [["--option", last], [`--option=${last}`]]) {
        const argv = [...asking, "--option", "A", "--option", "B", ...given];
        expect(parseCommand(argv, noFiles), argv.join(" ")).toEqual({
          kind: "call",
          tool: "dispatch_ask",
          args: {
            issue: "INFRA-6037",
            question: "What next?",
            options: [{ label: "A" }, { label: "B" }, { label: last }],
          },
          dryRun: true,
        });
      }
    }
  });

  test("ask --anchor-json-file decodes what it reads through - and each stdin spelling, as a separate value and after =", () => {
    for (const path of STDIN_OPERANDS) {
      for (const given of [["--anchor-json-file", path], [`--anchor-json-file=${path}`]]) {
        const argv = [...asking, ...given];
        const reads: string[] = [];
        const parsed = parseCommand(argv, {
          readText: (file) => {
            reads.push(file);
            return '{"artifact":"design","quote":"keep"}\n';
          },
        });
        expect(reads, argv.join(" ")).toEqual([path]);
        expect(parsed, argv.join(" ")).toEqual({
          kind: "call",
          tool: "dispatch_ask",
          args: {
            issue: "INFRA-6037",
            question: "What next?",
            anchor: { artifact: "design", quote: "keep" },
          },
          dryRun: true,
        });
      }
    }
  });
});

describe("a planted spec built from fresh schemas, parsed by the real parser in a fresh process", () => {
  test("its text pair gets the rule, its other flags take a valid value and treat a stdin path as a path, and both file twins read stdin", () => {
    const values = [...STDIN_SPELLINGS, PLAIN_PATH];
    const others = ["--shape-json", "--shape-json-file", "--tag", "--count"];
    const beside = ["--shape-json", "--tag", "--count"];
    const script = `
      import { dispatchToolSpecs } from ${JSON.stringify(Bun.resolveSync("@legion/contracts", import.meta.dir))};
      import { parseCommand } from ${JSON.stringify(join(import.meta.dir, "..", "dispatch-command.ts"))};
      dispatchToolSpecs.push({
        name: "dispatch_planted",
        order: 1e9,
        description: "A planted command.",
        example: {},
        arguments: (z) => ({
          note: z.string().describe("A planted note."),
          note_json: z.string().describe("A planted text whose name ends in json."),
          shape: z.object({ quote: z.string() }).describe("A planted shape."),
          tags: z.array(z.string()).describe("Planted tags."),
          count: z.number().describe("A planted count."),
        }),
      });
      const run = (argv, held) => {
        const reads = [];
        const parsed = parseCommand(argv, {
          readText: (path) => {
            reads.push(path);
            if (path === "-" && held !== undefined) return held;
            throw new Error("the test gives no file");
          },
        });
        return { parsed, reads };
      };
      const cases = {};
      for (const value of ${JSON.stringify(values)}) {
        for (const flag of ["--note", "--note-json", ...${JSON.stringify(others)}]) cases[flag + " " + value] = run(["planted", flag, value]);
      }
      for (const value of ${JSON.stringify(values)}) {
        for (const flag of ${JSON.stringify(beside)}) {
          cases["before " + flag + " " + value] = run(["planted", flag, value, "--note-file", "-"], "held");
          cases["after " + flag + " " + value] = run(["planted", "--note-file", "-", flag, value], "held");
        }
      }
      cases.valid = run(["planted", "--shape-json", '{"quote":"x"}', "--tag", "x", "--count", "1"]);
      cases["--note-file -"] = run(["planted", "--note-file", "-"], "/dev/stdin");
      cases["--note-json-file -"] = run(["planted", "--note-json-file", "-"], "/dev/stdin");
      cases["--shape-json-file -"] = run(["planted", "--shape-json-file", "-"], '{"quote":"/dev/stdin"}');
      process.stdout.write(JSON.stringify(cases));
    `;
    const child = Bun.spawnSync([process.execPath, "-e", script], {
      env: { PATH: process.env.PATH ?? "", ...bunCacheOff },
      timeout: 30_000,
    });
    expect(child.stderr.toString()).toBe("");
    expect(child.exitCode).toBe(0);
    const cases = JSON.parse(child.stdout.toString()) as Record<
      string,
      { parsed: ParsedCommand; reads: string[] }
    >;
    expect(cases.valid?.parsed).toEqual({
      kind: "call",
      tool: "dispatch_planted",
      args: { shape: { quote: "x" }, tags: ["x"], count: 1 },
      dryRun: false,
    });
    const masked = (flag: string, value: string) =>
      JSON.stringify(cases[`${flag} ${value}`]).split(value).join("<value>");
    for (const path of STDIN_SPELLINGS) {
      for (const flag of ["--note", "--note-json"]) {
        const refused = cases[`${flag} ${path}`]?.parsed;
        expect(refused?.kind, `${flag} ${path}`).toBe("refused");
        expect(problemsNaming(refused, path, `${flag}-file -`), `${flag} ${path}`).toHaveLength(1);
      }
      for (const flag of others) {
        expect(masked(flag, path), `${flag} ${path}`).toBe(masked(flag, PLAIN_PATH));
      }
      for (const flag of beside) {
        for (const order of ["before", "after"]) {
          expect(masked(`${order} ${flag}`, path), `${flag} ${path} ${order} --note-file -`).toBe(
            masked(`${order} ${flag}`, PLAIN_PATH)
          );
        }
      }
      for (const order of ["before", "after"]) {
        expect(cases[`${order} --tag ${path}`], `--tag ${path} ${order} --note-file -`).toEqual({
          parsed: {
            kind: "call",
            tool: "dispatch_planted",
            args: { tags: [path], note: "held" },
            dryRun: false,
          },
          reads: ["-"],
        });
      }
    }
    expect(cases["--note-file -"]?.parsed).toEqual({
      kind: "call",
      tool: "dispatch_planted",
      args: { note: "/dev/stdin" },
      dryRun: false,
    });
    expect(cases["--note-json-file -"]?.parsed).toEqual({
      kind: "call",
      tool: "dispatch_planted",
      args: { note_json: "/dev/stdin" },
      dryRun: false,
    });
    expect(cases["--shape-json-file -"]?.parsed).toEqual({
      kind: "call",
      tool: "dispatch_planted",
      args: { shape: { quote: "/dev/stdin" } },
      dryRun: false,
    });
  });
});

describe("values that still pass", () => {
  const { rule } = population();

  test("every text pair keeps prose that starts, holds or ends with a stdin path, as a separate value and after =", () => {
    for (const pair of rule) {
      for (const text of proses) {
        for (const argv of [
          [...pair.words, pair.flag, text],
          [...pair.words, `${pair.flag}=${text}`],
        ]) {
          const parsed = parseCommand(argv, noFiles);
          expect(
            parsed.kind === "call" ? Object.values(parsed.args) : parsed,
            argv.join(" ")
          ).toEqual([text]);
        }
      }
    }
  });

  test("every text pair keeps a whole value that is another path, a stdin spelling with space around it, a near spelling, or lines of prose with a stdin path on one of them, as a separate value and after =", () => {
    const values = [PLAIN_PATH, "/dev/fd/3", "/proc/self/fd/1", "/dev/stdout", "/dev/stderr"];
    values.push(" /dev/stdin", "/dev/fd/0 ", "/proc/self/fd/0\n");
    values.push("/DEV/STDIN", "/dev//stdin", "/dev/stdin/", "dev/stdin", "internal/stdin");
    values.push("/dev/fd/00", "/proc/thread-self/fd/0", "Run this:\n/dev/stdin\nthen stop.");
    for (const pair of rule) {
      for (const text of values) {
        for (const argv of [
          [...pair.words, pair.flag, text],
          [...pair.words, `${pair.flag}=${text}`],
        ]) {
          const parsed = parseCommand(argv, noFiles);
          expect(
            parsed.kind === "call" ? Object.values(parsed.args) : parsed,
            JSON.stringify(argv)
          ).toEqual([text]);
        }
      }
    }
  });

  test("every text pair's file twin reads stdin once through - and through each stdin spelling, and sends what it holds, even a stdin path", () => {
    for (const pair of rule) {
      for (const operand of STDIN_OPERANDS) {
        for (const form of forms(pair.twin, operand)) {
          const argv = [...pair.words, ...form];
          for (const bytes of STDIN_SPELLINGS) {
            const { parsed, reads } = parseWithFiles(argv, () => bytes);
            expect(reads, JSON.stringify(argv)).toEqual([operand]);
            expect(
              parsed.kind === "call" ? Object.values(parsed.args) : parsed,
              JSON.stringify(argv)
            ).toEqual([bytes]);
          }
        }
      }
    }
  });

  test("every -file flag reads each stdin spelling as it reads -, and keeps what it read", () => {
    let flags = 0;
    for (const spec of dispatchToolSpecs) {
      const words = commandName(spec.name).split(" ");
      for (const flag of commandFlags(spec.name).filter((name) => name.endsWith("-file"))) {
        flags += 1;
        const given = (value: string) => {
          const reads: string[] = [];
          const parsed = parseCommand([...words, flag, value], {
            readText: (path) => {
              reads.push(path);
              return HELD;
            },
          });
          return { parsed, reads };
        };
        const dash = given("-");
        expect(dash.reads, `${words.join(" ")} ${flag} -`).toEqual(["-"]);
        for (const path of STDIN_SPELLINGS) {
          const named = given(path);
          expect(named.reads, `${words.join(" ")} ${flag} ${path}`).toEqual([path]);
          expect(named.parsed, `${words.join(" ")} ${flag} ${path}`).toEqual(dash.parsed);
        }
      }
    }
    expect(flags).toBeGreaterThan(100);
  });

  test("every file reader preserves leading bytes, reports read errors and preserves invalid UTF-8", () => {
    const ordinary = join(makeDirectory(), "present");
    writeFileSync(ordinary, TAILED);
    const finite = () => readFileSync(ordinary, "utf8");
    const cannotDecode = () => {
      throw new NotUtf8Error(BAD_BYTES);
    };
    const fail = () => {
      throw new Error(READ_FAILURE);
    };
    for (const spec of dispatchToolSpecs) {
      const words = commandName(spec.name).split(" ");
      for (const { flag, operand } of flagOperands(spec.name)) {
        if (operand !== "<path>") continue;
        const control = parseWithFiles([...words, flag, ordinary], finite);
        const invalidControl = parseWithFiles([...words, flag, ordinary], cannotDecode);
        expect(control.reads).toEqual([ordinary]);
        const isJson = flag.endsWith("-json-file");
        expect(
          control.parsed.kind === "call" ? Object.values(control.parsed.args) : control.parsed
        ).toEqual(isJson ? [{ quote: " Élan " }] : [TAILED]);
        for (const path of STDIN_OPERANDS) {
          for (const form of forms(flag, path)) {
            const argv = [...words, ...form];
            const given = JSON.stringify(argv);
            expect(
              parseWithFiles(argv, () => TAILED),
              given
            ).toEqual({ parsed: control.parsed, reads: [path] });
            const failed = parseWithFiles(argv, fail);
            expect(failed.reads, given).toEqual([path]);
            expect(
              failed.parsed.kind === "refused" ? failed.parsed.problems : [],
              given
            ).toHaveLength(1);
            expect(problemsNaming(failed.parsed, flag, READ_FAILURE), given).toHaveLength(1);
            const invalid = parseWithFiles(argv, cannotDecode);
            expect(invalid.parsed, given).toMatchObject({ kind: "unstorable", bytes: BAD_BYTES });
            expect(invalid, given).toEqual({ parsed: invalidControl.parsed, reads: [path] });
            expect(parseWithFiles([...argv, UNKNOWN_FLAG], cannotDecode).parsed.kind, given).toBe(
              "refused"
            );
            for (const reader of [fail, cannotDecode]) {
              expect(parseWithFiles([...argv, "--help"], reader).parsed.kind, given).toBe("help");
            }
            if (isJson) {
              const broken = parseWithFiles(argv, () => "{");
              expect(broken.reads, given).toEqual([path]);
              expect(problemsNaming(broken.parsed, flag), given).toHaveLength(1);
            }
          }
        }
      }
    }
  });

  test("every -file flag keeps a payload that ends in two spaces and a newline, read through - and each stdin spelling, as a separate value and after =", () => {
    const sendable: unknown[][] = [[TAILED], [{ quote: " Élan " }]];
    const kept = { text: 0, json: 0 };
    for (const spec of dispatchToolSpecs) {
      const words = commandName(spec.name).split(" ");
      for (const flag of commandFlags(spec.name).filter((name) => name.endsWith("-file"))) {
        for (const path of STDIN_OPERANDS) {
          for (const argv of [
            [...words, flag, path],
            [...words, `${flag}=${path}`],
          ]) {
            const reads: string[] = [];
            const parsed = parseCommand(argv, {
              readText: (file) => {
                reads.push(file);
                return TAILED;
              },
            });
            expect(reads, argv.join(" ")).toEqual([path]);
            const values = parsed.kind === "call" ? Object.values(parsed.args) : [parsed];
            expect(sendable, JSON.stringify(argv)).toContainEqual(values);
            if (values[0] === TAILED) kept.text += 1;
            else kept.json += 1;
          }
        }
      }
    }
    expect(kept.text).toBeGreaterThan(800);
    expect(kept.json).toBeGreaterThan(0);
  });
});

const makeDirectory = temporaryDirectories("dispatch-stdin-path-text");
const TOKEN = fixtureSecret("dsp");
const ASK_ID = "11111111-1111-4111-8111-111111111111";
const ARTIFACT_ID = "22222222-2222-4222-8222-222222222222";
const lookups: Record<string, unknown> = {
  [`/api/v1/asks/${ASK_ID}`]: {
    ask: { id: ASK_ID, issue_key: "INFRA-6037", kind: "question" },
    replies: [],
    edits: [],
    answers: [],
    followers: [],
  },
  "/api/v1/issues/INFRA-6037": {
    key: "INFRA-6037",
    primary_artifact_id: ARTIFACT_ID,
    artifacts: [{ id: ARTIFACT_ID, name: "spec.md", slug: "spec", kind: "doc", primary: true }],
  },
};
interface Recorded {
  readonly line: string;
  readonly fields: Readonly<Record<string, unknown>>;
}
function bodyFields(text: string): Record<string, unknown> {
  if (text === "") return {};
  try {
    const value: unknown = JSON.parse(text);
    return typeof value === "object" && value !== null
      ? (value as Record<string, unknown>)
      : { "<raw body>": text };
  } catch {
    return { "<raw body>": text };
  }
}
const requests: Recorded[] = [];
let serverPort = 0;
let stopServer = (): void => {};
beforeAll(() => {
  const server = Bun.serve({
    port: 0,
    fetch: async (request: Request) => {
      const url = new URL(request.url);
      requests.push({
        line: `${request.method} ${url.pathname}`,
        fields: { ...Object.fromEntries(url.searchParams), ...bodyFields(await request.text()) },
      });
      if (asksWhoami(url.pathname)) return Response.json(WHOAMI_NO_CUT);
      const answer = request.method === "GET" ? lookups[url.pathname] : undefined;
      if (answer !== undefined) return Response.json(answer);
      return Response.json(
        { code: "TEST_REFUSED", error: "the test server takes no write" },
        { status: 400 }
      );
    },
  });
  serverPort = server.port ?? 0;
  stopServer = () => server.stop(true);
});
afterAll(() => stopServer());

let stateDir = "";
beforeEach(() => {
  requests.length = 0;
  stateDir = makeDirectory();
});

async function run(argv: readonly string[], stdin?: string | ((path: string) => string)) {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_URL: `http://127.0.0.1:${serverPort}`,
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "ses-1",
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: (path) => {
        if (typeof stdin === "function") return stdin(path);
        if (stdin !== undefined && STDIN_OPERANDS.includes(path)) return stdin;
        throw new Error(`unexpected read ${path}`);
      },
      cwd: stateDir,
    }
  );
  return { code, stdout, stderr };
}

async function assertCliRefusal(
  argv: readonly string[],
  code: 1 | 2,
  required: string | readonly string[],
  reader?: (path: string) => string
) {
  const given = JSON.stringify(argv);
  const result = await run(argv, reader);
  expect(result.code, given).toBe(code);
  expect(result.stderr, given).toBe("");
  expect(requests, given).toEqual([]);
  for (const token of typeof required === "string" ? [required] : required) {
    expect(result.stdout, given).toContain(token);
  }
  return result.stdout;
}

test("usage refusals and stdin input errors use stdout alone and send no requests", async () => {
  const ask = ["ask", "--issue", "INFRA-6037"];
  const comment = ["comment", "--issue", "INFRA-6037"];
  const artifact = ["artifact", "--issue", "INFRA-6037", "--name", "notes.md"];
  const fail = () => {
    throw new Error(READ_FAILURE);
  };
  const oversized = "a".repeat(1_048_577);
  const long = "x".repeat(DISPATCH_ASK_QUESTION_MAX_UNITS + 1);
  for (const path of STDIN_SPELLINGS) {
    for (const form of forms("--anchor-json", path)) {
      await assertCliRefusal([...ask, "--question", "q", ...form], 2, "--anchor-json");
    }
    for (const form of forms("--observed", path)) {
      await assertCliRefusal(["result", "--project", "INFRA", ...form], 2, "--observed-file -");
    }
    const prefix = [...ask, "--question", "q", "--dry-run"];
    for (const inline of [false, true]) {
      const input = (value: string) => [
        ...prefix,
        ...(inline ? [`--anchor-json=${value}`] : ["--anchor-json", value]),
      ];
      const control = await assertCliRefusal(input('"x"'), 2, "--anchor-json");
      const actual = await assertCliRefusal(input(JSON.stringify(path)), 2, "--anchor-json");
      expect(actual.replaceAll(path, "x"), path).toBe(control);
    }
  }
  for (const path of STDIN_OPERANDS) {
    for (const form of forms("--question-file", path)) {
      await assertCliRefusal([...ask, ...form], 2, ["--question-file", READ_FAILURE], fail);
      await assertCliRefusal(
        [...ask, ...form, "--option", "A", "--option", "B"],
        2,
        "question",
        () => long
      );
    }
    for (const form of forms("--anchor-json-file", path)) {
      await assertCliRefusal(
        [...ask, "--question", "q", ...form],
        2,
        ["--anchor-json-file", READ_FAILURE],
        fail
      );
    }
    for (const form of forms("--body-file", path)) {
      for (const [bytes, code] of [
        [BAD_BYTES, "INVALID_UTF8"],
        [new Uint8Array([0x61, 0]), "NUL_CHARACTER"],
      ] as const) {
        await assertCliRefusal([...comment, ...form], 1, code, () => {
          throw new NotUtf8Error(bytes);
        });
      }
    }
    for (const form of forms("--content-file", path)) {
      await assertCliRefusal([...artifact, ...form], 1, "NUL_CHARACTER", () => "a\u0000b");
      await assertCliRefusal([...artifact, ...form], 1, "CAP_EXCEEDED", () => oversized);
    }
  }
});

describe("the command against a server that records every request", () => {
  test("every text pair given each stdin path, as a separate value and after =, exits 2 before any request and names its file twin", async () => {
    const { rule } = population();
    let checked = 0;
    for (const pair of rule) {
      for (const path of STDIN_SPELLINGS) {
        for (const argv of [
          [...pair.words, pair.flag, path],
          [...pair.words, `${pair.flag}=${path}`],
        ]) {
          requests.length = 0;
          await assertCliRefusal(argv, 2, [`${pair.twin} -`, path]);
          checked += 1;
        }
      }
    }
    expect(checked).toBeGreaterThanOrEqual(specPairs.length * STDIN_SPELLINGS.length * 2);
  });

  test("a refusal that holds another problem beside a stdin path lists the command's flags, every file twin of the spec's table for it among them, and a refusal that holds only the stdin path lists no other twin", async () => {
    const { rule } = population();
    for (const pair of rule) {
      const twins = rule
        .filter((other) => other.words.join(" ") === pair.words.join(" "))
        .map((other) => other.twin);
      const argv = [...pair.words, pair.flag, "/dev/stdin"];
      await assertCliRefusal([...argv, UNKNOWN_FLAG], 2, twins);
      const only = await assertCliRefusal(argv, 2, `${pair.twin} -`);
      expect(
        twins.filter((twin) => twin !== pair.twin && only.includes(twin)),
        pairKey(pair)
      ).toEqual([]);
    }
  });

  test("prose that mentions a stdin path reaches the server once, in the field of the request that carries it, and the same command with only a stdin path sends nothing, as a separate value and after =", async () => {
    for (const [target, field, argv] of [
      [
        "POST /api/v2/issues/INFRA-6037/asks",
        "question",
        ["ask", "--issue", "INFRA-6037", "--question", prose, "--option", "A", "--option", "B"],
      ],
      [
        `PATCH /api/v2/asks/${ASK_ID}`,
        "question",
        ["edit-ask", "--ask", ASK_ID, "--question", prose],
      ],
      [
        "POST /api/v1/issues/INFRA-6037/comments",
        "body",
        ["comment", "--issue", "INFRA-6037", "--body", prose],
      ],
      [
        "POST /api/v2/issues/INFRA-6037/messages",
        "body",
        ["message", "--issue", "INFRA-6037", "--body", prose],
      ],
      ["GET /api/v1/search", "q", ["search", "--query", prose]],
      [
        `POST /api/v1/artifacts/${ARTIFACT_ID}/approval-requests`,
        "summary",
        ["request-approval", "--issue", "INFRA-6037", "--summary", prose],
      ],
    ] as const) {
      const at = argv.indexOf(prose);
      const flag = argv[at - 1] as string;
      const forms = [
        (value: string) => argv.map((word) => (word === prose ? value : word)),
        (value: string) => [...argv.slice(0, at - 1), `${flag}=${value}`, ...argv.slice(at + 1)],
      ];
      for (const form of forms) {
        requests.length = 0;
        await run(form(prose));
        const given = form(prose).join(" ");
        const carriers = requests.filter((request) => JSON.stringify(request).includes(prose));
        expect(
          carriers.map(
            ({ line, fields }) =>
              `${line} ${
                Object.keys(fields)
                  .filter((key) => fields[key] === prose)
                  .join(",") || "?"
              }`
          ),
          given
        ).toEqual([`${target} ${field}`]);
        for (const path of STDIN_SPELLINGS) {
          requests.length = 0;
          await assertCliRefusal(form(path), 2, `${flag}-file -`);
        }
      }
    }
  });

  test("a later --dry-run still refuses a comment body or a question that is only /dev/stdin, before any request", async () => {
    for (const [argv, twin] of [
      [["comment", "--issue", "INFRA-3469", "--body", "/dev/stdin", "--dry-run"], "--body-file -"],
      [
        ["ask", "--issue", "INFRA-3469", "--question", "/dev/stdin", "--dry-run"],
        "--question-file -",
      ],
    ] as const) {
      requests.length = 0;
      await assertCliRefusal(argv, 2, twin);
    }
  });

  test("--dry-run before or after a comment body or a question that is only a stdin path, as a separate value or after =, still exits 2 before any request, while prose in its place exits 0", async () => {
    for (const [words, flag, field, rest] of [
      [["comment", "--issue", "INFRA-6037"], "--body", "body", []],
      [
        ["ask", "--issue", "INFRA-6037"],
        "--question",
        "question",
        ["--option", "A", "--option", "B"],
      ],
    ] as const) {
      for (const value of [prose, ...STDIN_SPELLINGS]) {
        for (const given of [[flag, value], [`${flag}=${value}`]]) {
          for (const argv of [
            [words[0], "--dry-run", ...words.slice(1), ...given, ...rest],
            [...words, ...given, ...rest, "--dry-run"],
          ]) {
            requests.length = 0;
            if (value === prose) {
              const result = await run(argv);
              expect(requests, argv.join(" ")).toEqual([]);
              expect(result.code, argv.join(" ")).toBe(0);
              expect(JSON.parse(result.stdout), argv.join(" ")).toMatchObject({ [field]: prose });
            } else {
              await assertCliRefusal(argv, 2, `${flag}-file -`);
            }
          }
        }
      }
    }
  });

  test("comment --body given a stdin path before or after --issue-file has read the issue through - or a stdin spelling exits 2 before any request, while prose in its place sends one comment", async () => {
    for (const reader of STDIN_OPERANDS) {
      requests.length = 0;
      await run(["comment", "--issue-file", reader, "--body", prose], "INFRA-6037");
      expect(
        requests.filter(({ fields: { body } }) => body === prose).map(({ line }) => line),
        `--issue-file ${reader}`
      ).toEqual(["POST /api/v1/issues/INFRA-6037/comments"]);
      for (const path of STDIN_SPELLINGS) {
        for (const argv of [
          ["comment", "--issue-file", reader, "--body", path],
          ["comment", `--issue-file=${reader}`, `--body=${path}`],
          ["comment", "--body", path, "--issue-file", reader],
          ["comment", `--body=${path}`, `--issue-file=${reader}`],
        ]) {
          requests.length = 0;
          await assertCliRefusal(argv, 2, "--body-file -", () => "INFRA-6037");
        }
      }
    }
  });
});

describe("dispatch ask, the control of dispatch://INFRA-6971", () => {
  const ask = ["ask", "--dry-run", "--issue", "INFRA-6037"];
  const options = ["--option", "A", "--option", "B"];
  const sent = (question: string) => ({
    issue: "INFRA-6037",
    question,
    options: [{ label: "A" }, { label: "B" }],
  });

  test("the dry run of a question that is only /dev/stdin exits 2 before any request and names --question-file -", async () => {
    await assertCliRefusal(
      [...ask, "--question", "/dev/stdin", ...options],
      2,
      "--question-file -"
    );
  });

  test("prose that mentions /dev/stdin passes", async () => {
    const passed = await run([...ask, "--question", prose, ...options]);
    expect(passed.code, passed.stdout).toBe(0);
    expect(JSON.parse(passed.stdout)).toEqual(sent(prose));
  });

  test("--question-file - keeps the question on stdin", async () => {
    const held = `${prose}\n`;
    const passed = await run([...ask, "--question-file", "-", ...options], held);
    expect(passed.code, passed.stdout).toBe(0);
    expect(JSON.parse(passed.stdout)).toEqual(sent(held));
  });

  test("--question-file keeps a question that ends in two spaces and a newline byte for byte, read through - and each stdin spelling, as a separate value and after =", async () => {
    const held = "  Élan from stdin\r\n\nTail spaces.  \n";
    for (const path of STDIN_OPERANDS) {
      for (const given of [["--question-file", path], [`--question-file=${path}`]]) {
        const passed = await run([...ask, ...given, ...options], held);
        expect(passed.code, `${given.join(" ")} ${passed.stdout}`).toBe(0);
        expect(JSON.parse(passed.stdout), given.join(" ")).toEqual(
          sent("  Élan from stdin\r\n\nTail spaces.  \n")
        );
      }
    }
  });
});

test("leading issue keys and references bind once, and config gives its positional slots to the action", () => {
  expect(parseCommand([], noFiles)).toEqual({ kind: "help" });
  expect(parseCommand(["--help"], noFiles)).toEqual({ kind: "help" });
  for (const command of ["not-a-dispatch-command", "issue blocker add"]) {
    expect(problemsNaming(parseCommand([command], noFiles), command)).toHaveLength(1);
  }
  expect(parseCommand(["comment", "DSP-1"], noFiles)).toMatchObject({ args: { issue: "DSP-1" } });
  for (const prefix of [["--dry-run"], ["--issue", "DSP-1"], ["--issue-file", "-"]]) {
    const { parsed } = parseWithFiles(["comment", ...prefix, "DSP-2"], () => "DSP-1");
    expect(problemsNaming(parsed, "DSP-2", "--issue"), JSON.stringify(prefix)).toHaveLength(1);
  }
  for (const command of ["read", "doc-read"]) {
    for (const reference of positionalContexts(command)) {
      for (const prefix of [["--dry-run"], ["--ref=dispatch://OTHER-2"], ["--ref-file=-"]]) {
        const { parsed } = parseWithFiles(
          [command, ...prefix, ...reference],
          () => "dispatch://OTHER-2"
        );
        expect(
          problemsNaming(parsed, reference[0] ?? "", "--ref"),
          JSON.stringify(prefix)
        ).toHaveLength(1);
      }
    }
  }
  for (const value of STDIN_SPELLINGS) {
    for (const action of ["get", "set", "unset"]) {
      expect(parseCommand(["config", action, value], noFiles)).toMatchObject({
        args: { action, setting: value },
      });
    }
    expect(parseCommand(["config", value], noFiles)).toMatchObject({ args: { action: value } });
    expect(parseCommand(["config", "set", "key", value], noFiles)).toMatchObject({
      args: { value },
    });
  }
  for (const prefix of [[], ["get"], ["unset"], ["set"], ["set", "key"]]) {
    expect(problemsNaming(parseCommand(["config", ...prefix, "-"], noFiles), "-")).toHaveLength(1);
  }
  for (const tail of [
    ["--dry-run", "get"],
    ["set", "--dry-run", "key"],
    ["set", "key", "value", "extra", "second"],
  ]) {
    const parsed = parseCommand(["config", ...tail], noFiles);
    expect(parsed.kind === "refused" ? parsed.problems : [], JSON.stringify(tail)).toHaveLength(1);
  }
});

test("operand conversion, repeated settings, and flags without operands keep their distinct results", () => {
  expect(parseCommand(["ask", "--multiple"], noFiles)).toMatchObject({ args: { multiple: true } });
  expect(parseCommand(["ask", "--no-multiple"], noFiles)).toMatchObject({
    args: { multiple: false },
  });
  expect(parseCommand(["ask", "--question", "/dev/stdin", "--help"], noFiles)).toMatchObject({
    kind: "help",
  });
  expect(problemsNaming(parseCommand(["ask", "--help=x"], noFiles), "--help")).toHaveLength(1);
  for (const [command, flag] of [
    ["comment", "--issue"],
    ["comment", "--artifact"],
    ["issue", "--project"],
    ["issue", "--parent"],
    ["issues", "--parent"],
    ["result", "--check"],
    ["result", "--commit"],
    ["results", "--at"],
    ["result", "--retract"],
    ["read", "--comment"],
    ["send-to-agent", "--session"],
  ] as const) {
    for (const bytes of ["", " ", "\u2003"]) {
      for (const form of forms(flag, bytes)) {
        expect(problemsNaming(parseCommand([command, ...form], noFiles), flag)).toHaveLength(1);
      }
      for (const form of forms(`${flag}-file`, "-")) {
        const { parsed, reads } = parseWithFiles([command, ...form], () => bytes);
        expect(problemsNaming(parsed, `${flag}-file`)).toHaveLength(1);
        expect(reads).toEqual(["-"]);
      }
    }
  }
  for (const [command, flag] of [
    ["comment", "--issue"],
    ["comment", "--artifact"],
    ["issue", "--project"],
    ["result", "--retract"],
    ["read", "--comment"],
    ["send-to-agent", "--session"],
  ] as const) {
    for (const form of forms(flag, "./")) {
      expect(problemsNaming(parseCommand([command, ...form], noFiles), flag)).toHaveLength(1);
    }
    expect(
      problemsNaming(parseWithFiles([command, `${flag}-file=-`], () => "./").parsed, `${flag}-file`)
    ).toHaveLength(1);
  }
  expect(parseCommand(["result", "--commit", "./"], noFiles)).toMatchObject({
    args: { commit: "./" },
  });
  expect(parseCommand(["issue-update", "--parent", ""], noFiles)).toMatchObject({
    args: { parent: "" },
  });
  for (const inline of [false, true]) {
    const form = (flag: string, value: string) => (inline ? [`${flag}=${value}`] : [flag, value]);
    for (const command of ["ask", "edit-ask"]) {
      expect(
        parseCommand([command, ...form("--option", "A"), ...form("--option", "A: B")], noFiles)
      ).toMatchObject({ args: { options: [{ label: "A" }, { label: "A", description: "B" }] } });
    }
    expect(
      parseCommand(
        [
          "issues",
          ...form("--priority", "none"),
          ...form("--priority", "null"),
          ...form("--priority", "1"),
        ],
        noFiles
      )
    ).toMatchObject({ args: { priority: [null, null, 1] } });
    expect(parseCommand(["issue", ...form("--priority", "0")], noFiles)).toMatchObject({
      args: { priority: 0 },
    });
    for (const value of ["", " ", "Infinity", "plainword"]) {
      for (const command of ["issue", "issues"]) {
        expect(
          problemsNaming(
            parseCommand([command, ...form("--priority", value)], noFiles),
            "--priority"
          )
        ).toHaveLength(1);
      }
    }
    for (const [flag, prefix] of [
      ["--mention-role", "role:"],
      ["--mention-person", "person:"],
    ] as const) {
      expect(parseCommand(["comment", ...form(flag, "x")], noFiles)).toMatchObject({
        args: { mentions: [`${prefix}x`] },
      });
      for (const value of ["", " ", `${prefix}x`]) {
        expect(
          problemsNaming(parseCommand(["comment", ...form(flag, value)], noFiles), flag)
        ).toHaveLength(1);
      }
    }
  }
  expect(
    parseCommand(
      ["comment", "--mention", "x", "--mention-role", "y", "--mention-person", "z"],
      noFiles
    )
  ).toMatchObject({ args: { mentions: ["x", "role:y", "person:z"] } });
  expect(parseCommand(["issue-update", "--clear-parent", "--clear-labels"], noFiles)).toMatchObject(
    { args: { parent: null, labels: [] } }
  );
  for (const tail of [
    ["--clear-mentions", "--mention", "x"],
    ["--mention", "x", "--clear-mentions"],
  ]) {
    expect(
      problemsNaming(parseCommand(["comment", ...tail], noFiles), "--mention", "--clear-mentions")
    ).toHaveLength(1);
  }
  for (const value of ["--dry-run", "x=y"]) {
    expect(parseCommand(["comment", `--body=${value}`], noFiles)).toMatchObject({
      args: { body: value },
      dryRun: false,
    });
  }
  for (const tail of [["--body"], ["--body", "--dry-run"]]) {
    expect(problemsNaming(parseCommand(["comment", ...tail], noFiles), "--body")).toHaveLength(1);
  }
  const besideStrayWord = parseCommand(
    ["comment", "--issue", "DSP-1", "--dry-run", PLAIN_WORD, "--body", "/dev/stdin"],
    noFiles
  );
  expect(problemsNaming(besideStrayWord, PLAIN_WORD)).toHaveLength(1);
  expect(problemsNaming(besideStrayWord, "--body-file -")).toHaveLength(1);
});

test("a file reader that reserves stdin before learning an upload path can reject a second reservation", () => {
  for (const named of STDIN_SPELLINGS) {
    for (const operand of STDIN_OPERANDS) {
      for (const form of forms("--path-file", operand)) {
        const { parsed, reads } = parseWithFiles(["artifact", ...form], () => named);
        expect(problemsNaming(parsed, `--path-file ${operand}`, named)).toHaveLength(1);
        expect(reads).toEqual([operand]);
      }
    }
    const held = parseWithFiles(["artifact", "--path-file", `/holds${named}`]);
    expect(held).toMatchObject({ parsed: { args: { path: named } }, reads: [`/holds${named}`] });
  }
});

test("stdin refusal survives independently parsed companion values", () => {
  const path = "/dev/stdin";
  for (const [argv, twin] of [
    [["comment", "--body", path, `--mention=Agents pass ${path} to --question.`], "--body-file -"],
    [["comment", "--issue", "", "--body", path], "--body-file -"],
    [["comment", "--issue=", "--body", "/dev/fd/0"], "--body-file -"],
    [["comment", "--mention-role", "role:x", "--body", path], "--body-file -"],
    [["ask", "--issue", "DSP-1", "--option", "A: B", "--question", path], "--question-file -"],
    [["ask", "--anchor-json", '{"quote":"x"}', "--question", path], "--question-file -"],
    [["issue", "--priority", "3", "--project", path], "--project-file -"],
    [["issues", "--priority", "none", "--project", path], "--project-file -"],
    [["issue-update", "--blocked-by", "DSP-2", "--reason", "/dev/fd/0"], "--reason-file -"],
    [["issue-update", "--issue", "DSP-1", "--include-parent", "--title", path], "--title-file -"],
  ] as const) {
    expect(problemsNaming(parseWithFiles(argv).parsed, twin), JSON.stringify(argv)).toHaveLength(1);
  }
  const quoted = JSON.stringify(path);
  expect(parseWithFiles(["comment", "--dry-run", "--body", quoted]).parsed).toMatchObject({
    args: { body: quoted },
    dryRun: true,
  });
  const middle = "Agents pass /dev/stdin to --question.";
  const argv = ["comment", "--issue", "DSP-1", "--nosuch"];
  expect(parseWithFiles([...argv, "--body", middle])).toEqual(
    parseWithFiles([...argv, "--body", PAIR_WORD])
  );
  expect(
    parseWithFiles(["ask", "--option", JSON.stringify("/dev/fd/0"), "--dry-run"]).parsed
  ).toMatchObject({ args: { options: [{ label: '"/dev/fd/0"' }] }, dryRun: true });
  expect(parseWithFiles(["ask", "--image", path, "--image", "-"]).parsed).toMatchObject({
    args: { images: [path, "-"] },
  });
});

test("outside operands beside valid converted values and search word boundaries keep their ordinary behavior", () => {
  const control = "/fixture/ordinary";
  for (const prefix of [
    ["search", PLAIN_WORD, "--dry-run=x", "--kind"],
    ["search", PLAIN_WORD, "-x", "--kind"],
    ["search", PLAIN_WORD, "-project", "--kind"],
    ["search", PLAIN_WORD, "-dry-run", "--kind"],
    ["comment", "--body", "plainword", "--body", "ordinary", "--mention"],
    ["issue", "--priority", "1", "--dry-run"],
    ["ask", "--anchor-json", "{}", "--option"],
    ["comment", "--mention-role", "", "--mention"],
    ["comment", "--mention-role", "role:x", "--mention"],
    ["ask", "--option", "A: B", "--image"],
    ["issues", "--priority", "none", "--dry-run"],
    ["issues", "--priority", "1", "--dry-run"],
    ["comment", "--issue", "", "--mention"],
    ["comment", "--issue", " ", "--mention"],
    ["comment", "--issue", "./", "--mention"],
  ]) {
    const flag = prefix.at(-1) ?? "";
    const words = prefix.slice(0, -1);
    for (const form of [false, true]) {
      for (const quoted of [false, true]) {
        const argv = (value: string) => {
          const operand = quoted ? JSON.stringify(value) : value;
          return [...words, ...(form ? [`${flag}=${operand}`] : [flag, operand])];
        };
        const expected = JSON.stringify(parseWithFiles(argv(control)));
        for (const path of STDIN_SPELLINGS) {
          const actual = JSON.stringify(parseWithFiles(argv(path)));
          expect(actual, JSON.stringify(argv(path))).toBe(expected.replaceAll(control, path));
        }
      }
    }
  }
});

registerStdinMatrices();
