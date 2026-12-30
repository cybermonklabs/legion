import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import type { AskRead } from "@legion/contracts";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { dispatchCliLive, useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

const PROJECT = "ASKREF";
const SESSION = "session-ask-ref-live";
const QUESTION = "Which route should the crew take?";
const REWORDED = "Which route should the crew take before dusk?";
const FIRST_NAME = "route-notes-for-the-crew-crossing-the-northern-ridge.md";
const PNG =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)("ask references and question length through Dispatch", () => {
  let stack: DispatchStack | undefined;
  const { asPerson, createIssue, runAs } = dispatchCliLive({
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
  }, 600_000);

  afterAll(async () => {
    await stack?.stop();
  }, 60_000);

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
    const targets = Array.from(read.matchAll(/^- mentions artifact (\S+) \(/gm), (match) => match[1]);
    expect(targets.sort(), read).toEqual([...refs].sort());
    expect((await asPerson<AskRead>("GET", path)).ask.question).toBe(question);
  }

  async function readArtifacts(issue: string) {
    const rows = await asPerson<{
      id: string;
      name: string;
      versions: { number: number; mime?: string }[];
    }[]>("GET", `/api/v1/issues/${issue}/artifacts?include_deleted=true`);
    return rows
      .map(({ id, name, versions }) => ({
        id,
        name,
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

  test("question-file alone keeps the stored Ref line and its artifact edge", async () => {
    const { key } = await createIssue(PROJECT, "Keep a route reference");
    const ref = await addRef(key, FIRST_NAME);
    const id = await ask(key, QUESTION, "--ref", ref);
    await expectAsk(key, id, `${QUESTION}\n\nRef: ${ref}`, [ref]);

    const file = join(directories.state, `${key}-edit.md`);
    await Bun.write(file, REWORDED);
    await cli("edit-ask", "--ask", id, "--question-file", file);

    await expectAsk(key, id, `${REWORDED}\n\nRef: ${ref}`, [ref]);
  });

  test("--ref replaces the stored Ref line and its artifact edge", async () => {
    const { key } = await createIssue(PROJECT, "Change a route reference");
    const first = await addRef(key, FIRST_NAME);
    const other = await createIssue(PROJECT, "Notes for the southern route");
    const second = await addRef(other.key, "southern-route.md");
    const id = await ask(key, QUESTION, "--ref", first);
    await expectAsk(key, id, `${QUESTION}\n\nRef: ${first}`, [first]);

    await cli("edit-ask", "--ask", id, "--ref", second);

    await expectAsk(key, id, `${QUESTION}\n\nRef: ${second}`, [second]);
  });

  test("--clear-ref removes the attached reference and keeps an authored Ref line", async () => {
    const { key } = await createIssue(PROJECT, "Clear a route reference");
    const attached = await addRef(key, FIRST_NAME);
    const manual = await addRef(key, "southern-route.md");
    const authored = `${QUESTION}\n\nRef: ${manual}`;
    const id = await ask(key, authored, "--ref", attached);
    await expectAsk(key, id, `${authored}\n\nRef: ${attached}`, [manual, attached]);

    await cli("edit-ask", "--ask", id, "--clear-ref");

    await expectAsk(key, id, authored, [manual]);
  });

  test("clearing an attached reference preserves the same Ref line written by the author", async () => {
    const { key } = await createIssue(PROJECT, "Clear a reference already present in the text");
    const ref = await addRef(key, FIRST_NAME);
    const authored = `${QUESTION}\n\nRef: ${ref}`;
    const id = await ask(key, authored, "--ref", ref);
    await expectAsk(key, id, authored, [ref]);

    await cli("edit-ask", "--ask", id, "--clear-ref");

    await expectAsk(key, id, authored, [ref]);
  });

  test("edit-ask refuses --ref together with --clear-ref", async () => {
    const { key } = await createIssue(PROJECT, "Reject two ways to edit the reference");
    const ref = await addRef(key, FIRST_NAME);
    const id = await ask(key, QUESTION, "--ref", ref);
    await expectAsk(key, id, `${QUESTION}\n\nRef: ${ref}`, [ref]);

    const run = await runAs(SESSION, "edit-ask", ["--ask", id, "--ref", ref, "--clear-ref"]);
    const output = run.stdout + run.stderr;
    expect(run.code, output).not.toBe(0);
    expect(output).toMatch(/--ref and --clear-ref cannot be used together/);
    await expectAsk(key, id, `${QUESTION}\n\nRef: ${ref}`, [ref]);
  });

  test("ask and edit-ask both refuse a ref whose document segment is missing", async () => {
    const { key } = await createIssue(PROJECT, "Reject a malformed route reference");
    const ref = await addRef(key, FIRST_NAME);
    const id = await ask(key, QUESTION, "--ref", ref);
    const malformed = `dispatch://${key}/artifact/`;

    const create = await runAs(SESSION, "ask", [
      "--issue",
      key,
      "--question",
      QUESTION,
      "--ref",
      malformed,
    ]);
    const edit = await runAs(SESSION, "edit-ask", ["--ask", id, "--ref", malformed]);
    for (const run of [create, edit]) {
      const output = run.stdout + run.stderr;
      expect(run.code, output).not.toBe(0);
      expect(output).toContain("ref must be");
    }
    await expectAsk(key, id, `${QUESTION}\n\nRef: ${ref}`, [ref]);
  });

  test("an older HTTP editor can reword an ask and keep its attached reference", async () => {
    const { key } = await createIssue(PROJECT, "Keep a reference through an older editor");
    const ref = await addRef(key, FIRST_NAME);
    const id = await ask(key, QUESTION, "--ref", ref);
    await expectAsk(key, id, `${QUESTION}\n\nRef: ${ref}`, [ref]);

    await asPerson("PATCH", `/api/v1/asks/${id}`, { question: REWORDED });

    await expectAsk(key, id, `${REWORDED}\n\nRef: ${ref}`, [ref]);
  });

  test("an older HTTP ask's literal trailing Ref line can be replaced as question text", async () => {
    const { key } = await createIssue(PROJECT, "Edit a reference written into an older ask");
    const ref = await addRef(key, FIRST_NAME);
    const authored = `${QUESTION}\n\nRef: ${ref}`;
    const { id } = await asPerson<{ id: string }>("POST", `/api/v1/issues/${key}/asks`, {
      question: authored,
    });
    await expectAsk(key, id, authored, [ref]);

    await asPerson("PATCH", `/api/v1/asks/${id}`, { question: REWORDED });

    await expectAsk(key, id, REWORDED, []);
  });

  test("941 authored UTF-16 units fit with a reference that takes the stored question past 1000", async () => {
    const { key } = await createIssue(PROJECT, "Fit a question with a long route reference");
    const ref = await addRef(key, FIRST_NAME);
    const question = `${"x".repeat(938)}😀?`;
    const stored = `${question}\n\nRef: ${ref}`;
    expect(question).toHaveLength(941);
    expect(stored.length).toBeGreaterThan(1000);

    const id = await ask(key, question, "--ref", ref);

    await expectAsk(key, id, stored, [ref]);
  });

  test("967 authored UTF-16 units fit with two uploaded pictures", async () => {
    const { key } = await createIssue(PROJECT, "Fit a question with two route pictures");
    const north = await picture(key, "northern-ridge-at-sunset.png");
    const south = await picture(key, "southern-ridge-at-sunrise.png");
    const question = `${"x".repeat(964)}😀?`;
    const pictures = [
      `![northern-ridge-at-sunset.png](dispatch://${key}/artifact/northern-ridge-at-sunset-png@v1)`,
      `![southern-ridge-at-sunrise.png](dispatch://${key}/artifact/southern-ridge-at-sunrise-png@v1)`,
    ];
    const stored = `${question}\n\n${pictures.join("\n")}`;
    expect(question).toHaveLength(967);
    expect(stored.length).toBeGreaterThan(1000);

    const id = await ask(key, question, "--image", north, "--image", south);

    expect((await asPerson<AskRead>("GET", `/api/v1/asks/${id}`)).ask.question).toBe(stored);
    expect((await readArtifacts(key)).filter((row) => row.name.endsWith(".png"))).toMatchObject([
      { name: "northern-ridge-at-sunset.png", versions: [{ number: 1, mime: "image/png" }] },
      { name: "southern-ridge-at-sunrise.png", versions: [{ number: 1, mime: "image/png" }] },
    ]);
  });

  test("1000 authored UTF-16 units fit and a refused 1001-unit ask stores no picture or version", async () => {
    const { key } = await createIssue(PROJECT, "Refuse a question before uploading pictures");
    const existing = await picture(key, "existing.png");
    const fresh = await picture(key, "fresh.png");
    const atLimit = `${"x".repeat(998)}😀`;
    expect(atLimit).toHaveLength(1000);
    const id = await ask(key, atLimit);
    await expectAsk(key, id, atLimit, []);
    await ask(key, QUESTION, "--image", existing);
    const before = await readArtifacts(key);
    expect(before.filter((row) => row.name.endsWith(".png"))).toMatchObject([
      { name: "existing.png", versions: [{ number: 1, mime: "image/png" }] },
    ]);
    const overLimit = `${atLimit}?`;
    expect(overLimit).toHaveLength(1001);

    for (const flags of [[], ["--dry-run"]]) {
      const run = await runAs(SESSION, "ask", [
        "--issue",
        key,
        "--question",
        overLimit,
        "--image",
        existing,
        "--image",
        fresh,
        ...flags,
      ]);
      const output = run.stdout + run.stderr;
      expect(run.code, output).not.toBe(0);
      expect(output).toMatch(/1,?001/);
      expect(output).toContain("UTF-16");
      expect(await readArtifacts(key)).toEqual(before);
    }
  });
});
