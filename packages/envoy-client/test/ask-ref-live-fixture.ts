import { afterAll, beforeAll, expect } from "bun:test";
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import type { AskRead } from "@legion/contracts";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { dispatchCliLive, type useDispatchCliDirectories } from "./dispatch-cli-live";
import { type DispatchStack, startDispatchStack } from "./dispatch-stack";

export const PROJECT = "ASKREF";
export const SESSION = "session-ask-ref-live";
export const QUESTION = "Which route should the crew take?";
export const REWORDED = "Which route should the crew take before dusk?";
export const FIRST_NAME = "route-notes-for-the-crew-crossing-the-northern-ridge.md";
const PNG =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";

export function useAskRefStack(directories: ReturnType<typeof useDispatchCliDirectories>) {
  let stack: DispatchStack | undefined;
  const { asMachine, asPerson, createIssue, runAs } = dispatchCliLive({
    stack: () => stack,
    session: SESSION,
    person: "ada@example.com",
    spec: "# Routes\n\nThere are two routes from camp.\n",
    directories,
  });

  beforeAll(async () => {
    useRowGuard(600_000);
    // A document's ask block opens once the document settles. The server's 2 s default took 2 s of
    // each block-backed case's 5 s; the Dispatch e2e harness settles in 250 ms.
    stack = await startDispatchStack({
      work: directories.stack,
      env: { DISPATCH_TEST_SETTLE_DELAY: "250ms" },
    });
    await asPerson("POST", "/api/v1/projects", { key: PROJECT, name: "Route questions" });
  });

  afterAll(async () => {
    await stack?.stop();
  });

  async function cli(command: string, ...args: string[]): Promise<string> {
    const run = await runAs(SESSION, command, args);
    expect(run.code, `${command}: ${run.stdout}${run.stderr}`).toBe(0);
    return run.stdout;
  }

  async function ask(issue: string, question: string, ...args: string[]): Promise<string> {
    const questionFile = join(directories.state, `${issue}-question.md`);
    await Bun.write(questionFile, question);
    const output = await cli("ask", "--issue", issue, "--question-file", questionFile, ...args);
    const id = /^Asked ([0-9a-f-]{36}) on /.exec(output)?.[1];
    if (id === undefined) throw new Error(`dispatch ask did not print an ask ID: ${output}`);
    return id;
  }

  async function askV1(issue: string, question: string): Promise<string> {
    const { id } = await asMachine<{ id: string }>("POST", `/api/v1/issues/${issue}/asks`, {
      question,
      actor: { kind: "session", id: SESSION },
    });
    return id;
  }

  async function editQuestionFile(issue: string, id: string, question: string) {
    const file = join(directories.state, `${issue}-edit.md`);
    await Bun.write(file, question);
    await cli("edit-ask", "--ask", id, "--question-file", file);
  }

  async function addRef(issue: string, name: string): Promise<string> {
    const { artifact } = await asPerson<{ artifact: { slug: string } }>(
      "POST",
      `/api/v1/issues/${issue}/artifacts`,
      { name, content: "# Route\n\nTake water.\n" }
    );
    return `dispatch://${issue}/artifact/${artifact.slug}`;
  }

  async function expectAsk(issue: string, id: string, question: string, refs: string[]) {
    const path = `/api/v1/asks/${id}`;
    const read = await cli("read", "--ref", `dispatch://${issue}/ask/${id}`);
    expect(read).toContain(`Question: ${question}\n`);
    expect(read).toContain("\nLinks:\n");
    expect(read).not.toContain("\nLinks:\n- unavailable");
    const mentions = Array.from(read.matchAll(/^- mentions artifact (\S+) \(.*$/gm));
    expect(mentions.map((match) => match[1]).sort(), read).toEqual([...refs].sort());
    const { ask } = await asPerson<AskRead>("GET", path);
    expect(ask.question).toBe(question);
    return { ask, mentions: mentions.map((match) => match[0]).sort() };
  }

  async function readArtifacts(issue: string) {
    const rows = await asPerson<
      {
        id: string;
        name: string;
        deleted_at?: string;
        versions: { number: number; mime?: string }[];
      }[]
    >("GET", `/api/v1/issues/${issue}/artifacts?include_deleted=true`);
    return rows
      .map(({ id, name, deleted_at, versions }) => ({
        id,
        name,
        deleted_at: deleted_at ?? null,
        versions: versions.map(({ number, mime }) => ({ number, mime })),
      }))
      .sort((a, b) => a.name.localeCompare(b.name));
  }

  async function picture(issue: string, name: string): Promise<string> {
    const directory = join(directories.state, issue);
    const path = join(directory, name);
    await mkdir(directory, { recursive: true });
    await Bun.write(path, Buffer.from(PNG, "base64"));
    return path;
  }

  // Adds a document named "Ridge PNG" to the issue and retires it. A retired document leaves the
  // issue's document lists and keeps its slug, ridge-png, so the next upload of ridge.png gets
  // ridge-png-2. The API has no route that retires a document, so this writes the row that marks
  // it retired.
  async function retireDocument(issue: string): Promise<void> {
    if (stack === undefined) throw new Error("the Dispatch stack did not start");
    const { artifact } = await asPerson<{ artifact: { id: string; slug: string } }>(
      "POST",
      `/api/v1/issues/${issue}/artifacts`,
      { name: "Ridge PNG", content: "# Ridge\n\nThe old ridge notes.\n" }
    );
    expect(artifact.slug).toBe("ridge-png");
    await stack.readDatabase(async (sql) => {
      await sql`insert into artifact_retirements (artifact_id) values (${artifact.id}::uuid)`;
    });
  }

  return {
    addRef,
    asMachine,
    asPerson,
    ask,
    askV1,
    cli,
    createIssue,
    editQuestionFile,
    expectAsk,
    picture,
    readArtifacts,
    retireDocument,
    runAs,
  };
}
