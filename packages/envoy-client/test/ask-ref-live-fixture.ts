import { afterAll, beforeAll, expect } from "bun:test";
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import type { ArtifactUploadResponse, AskRead } from "@legion/contracts";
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
    stack = await startDispatchStack({ work: directories.stack });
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

  async function bearingUpload(title: string) {
    if (stack === undefined) throw new Error("the Dispatch stack did not start");
    const { url, token } = stack;
    const { key } = await createIssue(PROJECT, title);
    const name = "bearing.png";
    const file = Bun.file(await picture(key, name), { type: "image/png" });
    const ref = `dispatch://${key}/artifact/bearing-png`;
    const post = (expectedRef?: string) => {
      const body = new FormData();
      body.set("name", name);
      body.set("actor", JSON.stringify({ kind: "session", id: SESSION }));
      if (expectedRef !== undefined) body.set("expected_picture_ref", expectedRef);
      body.set("file", file, name);
      return fetch(`${url}/api/v1/issues/${key}/artifacts`, {
        method: "POST",
        headers: { Authorization: `Bearer ${token}` },
        body,
      });
    };

    const seed = await post();
    const seedBody = await seed.text();
    expect(seed.status, seedBody).toBe(201);
    const before = await readArtifacts(key);
    expect(before.filter((row) => row.name === name)).toEqual([
      {
        id: expect.any(String),
        name,
        deleted_at: null,
        versions: [{ number: 1, mime: "image/png" }],
      },
    ]);
    const expectNextPin = async () => {
      const accepted = await post(`${ref}@v2`);
      const text = await accepted.text();
      expect(accepted.status, text).toBe(201);
      const { artifact, version } = JSON.parse(text) as ArtifactUploadResponse;
      expect(`dispatch://${artifact.issue_key}/artifact/${artifact.slug}@v${version.number}`).toBe(
        `${ref}@v2`
      );
      expect(await readArtifacts(key)).toEqual(
        before.map((row) =>
          row.name === name
            ? { ...row, versions: [...row.versions, { number: 2, mime: "image/png" }] }
            : row
        )
      );
    };
    return { key, ref, post, before, expectNextPin };
  }

  return {
    addRef,
    asMachine,
    asPerson,
    ask,
    askV1,
    bearingUpload,
    cli,
    createIssue,
    editQuestionFile,
    expectAsk,
    picture,
    readArtifacts,
    runAs,
  };
}
