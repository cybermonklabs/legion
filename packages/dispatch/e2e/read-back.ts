import { type ChildProcessWithoutNullStreams, spawn } from "node:child_process";
import { createInterface } from "node:readline";
import { fileURLToPath } from "node:url";

import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type { DocumentReading } from "@legion/proof-editor/reading";

import { createIssue, getArtifactText } from "./api";
import type { DocumentShape, EngineRequest } from "./engine-reading";

export type { DocumentShape };

export async function uploadedDocument(
  markdown: string,
  options?: Parameters<typeof getArtifactText>[1]
) {
  const issue = await createIssue({ project: "CORE", spec: markdown, title: "Read back" });
  return getArtifactText(issue.primary_artifact_id, options);
}

export async function goReadBack(markdown: string): Promise<string> {
  return (await uploadedDocument(markdown)).markdown;
}

const ENGINE_SCRIPT = fileURLToPath(new URL("./engine-reading.ts", import.meta.url));

interface Engine {
  readonly child: ChildProcessWithoutNullStreams;
  readonly owed: Map<number, { resolve(answer: unknown): void; reject(error: Error): void }>;
  next: number;
}

let running: Engine | undefined;
process.once("exit", () => running?.child.kill("SIGKILL"));

function stop(engine: Engine, error: Error): void {
  if (running === engine) running = undefined;
  for (const owed of engine.owed.values()) owed.reject(error);
  engine.owed.clear();
  engine.child.kill("SIGKILL");
}

function startedEngine(): Engine {
  if (running !== undefined) return running;
  const child = spawn("bun", [ENGINE_SCRIPT]);
  const started: Engine = { child, next: 0, owed: new Map() };
  createInterface({ input: child.stdout }).on("line", (line) => {
    let reply: { id: number; answer?: unknown; error?: string };
    try {
      reply = JSON.parse(line);
    } catch {
      stop(started, new Error(`the headless engine wrote a line that is no answer: ${line}`));
      return;
    }
    const owed = started.owed.get(reply.id);
    started.owed.delete(reply.id);
    if (started.owed.size === 0) child.unref();
    if (reply.error !== undefined)
      owed?.reject(new Error(`the headless engine threw: ${reply.error}`));
    else owed?.resolve(reply.answer);
  });
  child.on("error", (error) => stop(started, error));
  child.on("close", (code, signal) =>
    stop(started, new Error(`the headless engine exited (code ${code}, signal ${signal})`))
  );
  child.stderr.on("data", (chunk: Buffer) => process.stderr.write(chunk));
  child.stdin.on("error", (error) => stop(started, error));
  child.unref();
  for (const pipe of [child.stdin, child.stdout, child.stderr]) {
    if ("unref" in pipe && typeof pipe.unref === "function") pipe.unref();
  }
  running = started;
  return started;
}

function ask<Answer>(request: EngineRequest, timeout?: number): Promise<Answer> {
  const engine = startedEngine();
  const id = engine.next++;
  const line = `${JSON.stringify({ id, request })}\n`;
  if (engine.owed.size === 0) engine.child.ref();
  const { promise, reject, resolve } = Promise.withResolvers<Answer>();
  const timer =
    timeout === undefined
      ? undefined
      : setTimeout(() => {
          engine.owed.delete(id);
          const late = `the headless engine's ${request.mode} gave no answer within ${timeout} ms`;
          reject(Object.assign(new Error(late), { code: "ETIMEDOUT" }));
          stop(engine, new Error(`the headless engine was stopped: ${late}`));
        }, timeout);
  engine.owed.set(id, {
    reject: (error) => {
      clearTimeout(timer);
      reject(error);
    },
    resolve: (answer) => {
      clearTimeout(timer);
      resolve(answer as Answer);
    },
  });
  engine.child.stdin.write(line);
  return promise;
}

export function engineDocument(markdown: string, timeout?: number): Promise<DocumentJSON> {
  return ask({ input: markdown, mode: "document" }, timeout);
}

export function engineShapes(
  trees: readonly DocumentJSON[],
  timeout?: number
): Promise<DocumentShape[]> {
  return ask({ input: trees, mode: "shapes" }, timeout);
}

export function engineReadBack(
  tree: DocumentJSON,
  markdown: string,
  timeout?: number
): Promise<[DocumentShape, DocumentShape]> {
  return ask({ input: [tree, markdown], mode: "read-back" }, timeout);
}

export async function engineTables(markdown: string): Promise<string[][][]> {
  return (await ask<DocumentReading>({ input: markdown, mode: "reading" })).tables;
}

export async function engineParagraphs(markdown: string): Promise<string[]> {
  const reading = await ask<DocumentReading>({ input: markdown, mode: "reading" });
  return reading.paragraphs.map(({ text }) => text);
}
