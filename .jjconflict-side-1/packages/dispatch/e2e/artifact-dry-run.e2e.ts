/** @stack real runs the real `dispatch artifact` with `--dry-run` and without against the server
 *  over every text an upload refuses for the text alone, and compares the two answers with what the
 *  server stored */
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import {
  createIssue,
  createIssueArtifact,
  createProject,
  documentBase,
  getArtifactText,
  listIssueArtifacts,
  markdownRoundTrip,
} from "./api";
import { type CliRun, runDispatch } from "./dispatch-cli";
import { expect, test } from "./test";

type TextPart =
  | { readonly text: string }
  | { readonly base64: string }
  | { readonly repeat: string; readonly times: number }
  | { readonly repeat: string; readonly bytes: number };

interface TextRefusalRow {
  readonly name: string;
  readonly text: readonly TextPart[];
  readonly sent: readonly ("inline" | "file")[];
  readonly command?: readonly "inline"[];
  readonly status: number;
  readonly code: string;
  readonly words: string;
  readonly scope: "upload" | "new-document";
  readonly replaced?: {
    readonly status?: number;
    readonly code?: string;
    readonly words?: string;
    readonly rendering?: string;
  };
}

const textRefusalsFile = new URL(
  "../../envoy/internal/dispatch/api/testdata/text-refusals.json",
  import.meta.url
);
const rows = JSON.parse(readFileSync(textRefusalsFile, "utf8")) as readonly TextRefusalRow[];

const utf8 = new TextEncoder();

function textOf(row: TextRefusalRow): Uint8Array {
  const parts = row.text.map((part, index): Uint8Array => {
    const members = Object.keys(part).sort().join(",");
    if (members === "text" && "text" in part) return utf8.encode(part.text);
    if (members === "base64" && "base64" in part) return Buffer.from(part.base64, "base64");
    if (members === "repeat,times" && "times" in part && part.repeat !== "" && part.times > 0) {
      const unit = utf8.encode(part.repeat);
      return Buffer.alloc(unit.length * part.times, unit);
    }
    if (members === "bytes,repeat" && "bytes" in part && part.repeat !== "" && part.bytes > 0) {
      return Buffer.alloc(part.bytes, utf8.encode(part.repeat));
    }
    throw new Error(
      `${textRefusalsFile.pathname}: part ${index} of ${JSON.stringify(row.name)} is none of ` +
        '{"text": s}, {"base64": s}, {"repeat": s, "times": n} and {"repeat": s, "bytes": n}'
    );
  });
  return Buffer.concat(parts);
}

const ways = [
  { key: "content-file", sent: "inline", label: "--content-file <file>" },
  { key: "stdin", sent: "inline", label: "--content-file - (stdin)" },
  { key: "path", sent: "file", label: "--path <file>.md" },
] as const;

const heldText = "Held.\n";

async function storedOf(
  issue: string,
  held: string | undefined
): Promise<{ names: string[]; held?: { markdown: string; token: string | undefined } }> {
  const names = (await listIssueArtifacts(issue)).map((artifact) => artifact.name).sort();
  if (held === undefined) return { names };
  const { markdown, token } = await getArtifactText(held);
  return { names, held: { markdown, token } };
}

function digested(text: string): string {
  return `${Buffer.byteLength(text, "utf8")} bytes, sha256 ${createHash("sha256").update(text).digest("hex")}`;
}

function printedArguments(stdout: string): Record<string, unknown> {
  const printed = JSON.parse(stdout) as Record<string, unknown>;
  const content = printed.content;
  return typeof content === "string" ? { ...printed, content: digested(content) } : printed;
}

function shown(label: string, run: CliRun): string {
  const cut = (text: string) => (text.length > 2_000 ? `${text.slice(0, 2_000)}…` : text);
  return `${label} exited ${run.code}\nstdout: ${cut(run.stdout)}\nstderr: ${cut(run.stderr)}`;
}

async function replacementRendering(markdown: string): Promise<string> {
  return (await markdownRoundTrip({ markdown })).markdown;
}

const mintedID = /[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/g;

type Expected =
  | { readonly kind: "refused alike"; readonly exit: number; readonly names: readonly string[] }
  | { readonly kind: "gap" };

async function expectedOf(
  row: TextRefusalRow,
  sent: "inline" | "file",
  byCommand: boolean,
  force: boolean,
  text: Uint8Array,
  rendering: () => Promise<string>
): Promise<Expected> {
  if (byCommand) {
    const field = row.words.startsWith("holds ") ? "content " : "";
    return { kind: "refused alike", exit: 1, names: [`${row.code}: ${field}${row.words}`] };
  }
  if (row.scope === "upload" || !force) {
    return { kind: "refused alike", exit: 1, names: [`${row.code}: `, row.words] };
  }
  const replaced = row.replaced;
  if (replaced?.status !== undefined) {
    return { kind: "refused alike", exit: 1, names: [`${replaced.code}: `, replaced.words ?? ""] };
  }
  if (sent === "inline") {
    const given = new TextDecoder().decode(text);
    const stored = await rendering();
    if (stored.replace(/\n$/, "") !== given.replace(/\n$/, "")) {
      const rendering =
        replaced?.rendering === undefined
          ? []
          : [
              `--- the text Dispatch stores ---\n${replaced.rendering}--- end of the text Dispatch stores ---`,
            ];
      return {
        kind: "refused alike",
        exit: 2,
        names: ["Dispatch stores this text under another spelling: ", ...rendering],
      };
    }
  }
  return { kind: "gap" };
}

test.afterEach(() => {
  rmSync(join(test.info().outputPath(), "home"), { force: true, recursive: true });
});

for (const [index, row] of rows.entries()) {
  let built: Uint8Array | undefined;
  const textOfRow = (): Uint8Array => {
    built ??= textOf(row);
    return built;
  };
  let rendered: Promise<string> | undefined;
  const renderingOfRow = (): Promise<string> => {
    rendered ??= replacementRendering(new TextDecoder().decode(textOfRow()));
    return rendered;
  };
  for (const way of ways) {
    const byCommand = way.sent === "inline" && row.command?.includes(way.sent) === true;
    if (!row.sent.includes(way.sent) && !byCommand) continue;
    for (const force of [false, true]) {
      for (const target of ["a new name", "a held name"] as const) {
        const combination = `${row.name}: ${way.label}, ${force ? "--force" : "no --force"}, over ${target}`;
        // SLOW(>=2s): two `bun` starts of the real `dispatch` command for the row, each a fresh
        test(combination, async () => {
          const output = test.info().outputPath();
          const home = join(output, "home");
          mkdirSync(home, { recursive: true });
          await createProject({ key: "DRY", name: "Dry runs" });
          const issue = await createIssue({ project: "DRY", title: "The dry run and the call" });
          const name = `row-${index}-${way.key}-${force ? "force" : "plain"}-${target === "a held name" ? "held" : "new"}.md`;
          const text = textOfRow();

          let held: string | undefined;
          let base: { readonly document: string } | undefined;
          if (target === "a held name") {
            const created = await createIssueArtifact(issue.key, { content: heldText, name });
            held = created.artifact.id;
            if (force) base = await documentBase(held);
          }
          const before = await storedOf(issue.key, held);

          let source: { args: string[]; given: Record<string, string>; stdin?: Uint8Array };
          if (way.key === "path") {
            const file = join(output, name);
            writeFileSync(file, text);
            source = { args: ["--path", file], given: { path: file } };
          } else {
            const content = { content: digested(new TextDecoder().decode(text)) };
            if (way.key === "stdin") {
              source = { args: ["--content-file", "-"], given: content, stdin: text };
            } else {
              const file = join(output, "content");
              writeFileSync(file, text);
              source = { args: ["--content-file", file], given: content };
            }
          }
          const args = [
            "artifact",
            "--issue",
            issue.key,
            "--name",
            name,
            ...source.args,
            ...(force ? ["--force"] : []),
            ...(base === undefined ? [] : ["--precondition-json", JSON.stringify(base)]),
          ];
          const dry = await runDispatch([...args, "--dry-run"], home, { stdin: source.stdin });
          const call = await runDispatch(args, home, { stdin: source.stdin });
          const both = `${shown("the dry run", dry)}\n${shown("the call", call)}`;
          const expected = await expectedOf(row, way.sent, byCommand, force, text, renderingOfRow);

          if (expected.kind === "gap") {
            expect(dry.code, both).toBe(0);
            expect(printedArguments(dry.stdout), both).toEqual({
              issue: issue.key,
              name,
              ...source.given,
              force: true,
              ...(base === undefined ? {} : { precondition: base }),
            });
            expect(call.code, both).toBe(1);
            expect(call.stdout, both).toContain(`${row.code}: `);
            expect(call.stdout, both).toContain(row.words);
          } else {
            expect(dry.code, both).toBe(expected.exit);
            expect(call.code, both).toBe(expected.exit);
            const printed = call.stdout.replaceAll(mintedID, "minted");
            expect(printed, both).toBe(dry.stdout.replaceAll(mintedID, "minted"));
            for (const named of expected.names) expect(printed, both).toContain(named);
          }
          expect(await storedOf(issue.key, held), both).toEqual(before);
        });
      }
    }
  }
}
