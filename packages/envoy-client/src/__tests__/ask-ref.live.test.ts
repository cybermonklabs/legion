import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import type { ArtifactUploadResponse, AskRead } from "@legion/contracts";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { until } from "@legion/test-fixtures/wait";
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

describe.skipIf(!dispatchStackEnabled)(
  "ask references and question length through Dispatch",
  () => {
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
        expect(
          `dispatch://${artifact.issue_key}/artifact/${artifact.slug}@v${version.number}`
        ).toBe(`${ref}@v2`);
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

    test("question-file alone keeps the stored Ref line and its artifact edge", async () => {
      const { key } = await createIssue(PROJECT, "Keep a route reference");
      const ref = await addRef(key, FIRST_NAME);
      const id = await ask(key, QUESTION, "--ref", ref);
      await expectAsk(key, id, `${QUESTION}\n\nRef: ${ref}`, [ref]);

      await editQuestionFile(key, id, REWORDED);

      await expectAsk(key, id, `${REWORDED}\n\nRef: ${ref}`, [ref]);
    }, 5_000);

    test("--ref replaces the stored Ref line and its artifact edge", async () => {
      const { key } = await createIssue(PROJECT, "Change a route reference");
      const first = await addRef(key, FIRST_NAME);
      const other = await createIssue(PROJECT, "Notes for the southern route");
      const second = await addRef(other.key, "southern-route.md");
      const id = await ask(key, QUESTION, "--ref", first);
      await expectAsk(key, id, `${QUESTION}\n\nRef: ${first}`, [first]);

      await cli("edit-ask", "--ask", id, "--ref", second);

      await expectAsk(key, id, `${QUESTION}\n\nRef: ${second}`, [second]);
    }, 5_000);

    test("an explicit reword and replacement still leave the Ref line removable", async () => {
      const { key } = await createIssue(PROJECT, "Reword and change a route reference");
      const first = await addRef(key, FIRST_NAME);
      const second = await addRef(key, "southern-route.md");
      const id = await ask(key, QUESTION, "--ref", first);

      await cli("edit-ask", "--ask", id, "--question", REWORDED, "--ref", second);
      await expectAsk(key, id, `${REWORDED}\n\nRef: ${second}`, [second]);

      await cli("edit-ask", "--ask", id, "--clear-ref");
      await expectAsk(key, id, REWORDED, []);
    }, 5_000);

    test("changing choices and a reference together updates both", async () => {
      const { key } = await createIssue(PROJECT, "Update choices and a reference in one edit");
      const first = await addRef(key, FIRST_NAME);
      const second = await addRef(key, "southern-route.md");
      const id = await ask(key, QUESTION, "--ref", first, "--option", "Ridge");

      await cli("edit-ask", "--ask", id, "--ref", second, "--option", "River");
      await expectAsk(key, id, `${QUESTION}\n\nRef: ${second}`, [second]);
      expect((await asPerson<AskRead>("GET", `/api/v1/asks/${id}`)).ask.options).toMatchObject([
        { label: "River" },
      ]);

      await cli("edit-ask", "--ask", id, "--clear-ref", "--option", "Trail");
      await expectAsk(key, id, QUESTION, []);
      expect((await asPerson<AskRead>("GET", `/api/v1/asks/${id}`)).ask.options).toMatchObject([
        { label: "Trail" },
      ]);
    }, 5_000);

    test("--clear-ref removes the attached reference and keeps an authored Ref line", async () => {
      const { key } = await createIssue(PROJECT, "Clear a route reference");
      const attached = await addRef(key, FIRST_NAME);
      const manual = await addRef(key, "southern-route.md");
      const authored = `${QUESTION}\n\nRef: ${manual}`;
      const id = await ask(key, authored, "--ref", attached);
      await expectAsk(key, id, `${authored}\n\nRef: ${attached}`, [manual, attached]);

      await cli("edit-ask", "--ask", id, "--clear-ref");

      await expectAsk(key, id, authored, [manual]);
    }, 5_000);

    test("clearing an attached reference preserves the same Ref line written by the author", async () => {
      const { key } = await createIssue(PROJECT, "Clear a reference already present in the text");
      const ref = await addRef(key, FIRST_NAME);
      const authored = `${QUESTION}\n\nRef: ${ref}`;
      const id = await ask(key, authored, "--ref", ref);
      await expectAsk(key, id, authored, [ref]);

      await cli("edit-ask", "--ask", id, "--question", REWORDED);
      await expectAsk(key, id, `${REWORDED}\n\nRef: ${ref}`, [ref]);
      await cli("edit-ask", "--ask", id, "--question", authored);
      await expectAsk(key, id, authored, [ref]);

      await cli("edit-ask", "--ask", id, "--clear-ref");

      await expectAsk(key, id, authored, [ref]);

      await editQuestionFile(key, id, REWORDED);
      await expectAsk(key, id, REWORDED, []);
    }, 5_000);

    test("edit-ask refuses --ref together with --clear-ref", async () => {
      const { key } = await createIssue(PROJECT, "Reject two ways to edit the reference");
      const ref = await addRef(key, FIRST_NAME);
      const other = await addRef(key, "southern-route.md");
      const id = await ask(key, QUESTION, "--ref", ref);
      await expectAsk(key, id, `${QUESTION}\n\nRef: ${ref}`, [ref]);

      const run = await runAs(SESSION, "edit-ask", ["--ask", id, "--ref", other, "--clear-ref"]);
      const output = run.stdout + run.stderr;
      expect(run.code, output).not.toBe(0);
      await expectAsk(key, id, `${QUESTION}\n\nRef: ${ref}`, [ref]);
    }, 5_000);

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
        expect(run.code, run.stdout + run.stderr).not.toBe(0);
      }
      const rows = await asPerson<AskRead["ask"][]>("GET", `/api/v1/issues/${key}/asks`);
      expect(rows.map((row) => row.id)).toEqual([id]);
      await expectAsk(key, id, `${QUESTION}\n\nRef: ${ref}`, [ref]);
    }, 5_000);

    test("Dispatch refuses an attached block reference that cannot be indexed", async () => {
      const { key } = await createIssue(PROJECT, "Refuse an unindexable attachment");
      const ref = `dispatch://${key}/spec#b-${"b".repeat(257)}`;
      await expect(
        asPerson("POST", `/api/v1/issues/${key}/asks`, { question: QUESTION, ref })
      ).rejects.toThrow("400");
      expect(await asPerson<AskRead["ask"][]>("GET", `/api/v1/issues/${key}/asks`)).toEqual([]);
    }, 5_000);

    test("edit-ask points reference edits at the document for a block-backed ask", async () => {
      const { key } = await createIssue(PROJECT, "Keep the block as the source of its question");
      const markdown = `:::ask{#route-choice urgency="med" multiple="false"}\n${QUESTION}\n\n- Ridge\n:::`;
      await cli(
        "doc-edit",
        "--issue",
        key,
        "--artifact",
        "spec",
        "--ops-json",
        JSON.stringify([{ op: "insert", after: "end", markdown }])
      );
      const row = await until("the specification opens its route-choice ask", async () => {
        const rows = await asPerson<AskRead["ask"][]>(
          "GET",
          `/api/v1/issues/${key}/asks?state=all`
        );
        return rows.find((candidate) => candidate.block_id === "route-choice");
      });
      const ref = await addRef(key, FIRST_NAME);

      for (const flags of [
        ["--ref", ref],
        ["--clear-ref"],
        ["--question", REWORDED, "--ref", ref, "--delete-count", "0"],
      ]) {
        const attempt = await runAs(SESSION, "edit-ask", ["--ask", row.id, ...flags]);
        const output = attempt.stdout + attempt.stderr;
        expect(attempt.code, output).not.toBe(0);
        expect(output).toContain("ASK_BLOCK_TEXT");
        expect(output).toContain(":::ask");
      }
      await expectAsk(key, row.id, QUESTION, []);

      await cli("edit-ask", "--ask", row.id, "--question", REWORDED);
      await expectAsk(key, row.id, REWORDED, []);
    }, 5_000);

    test("question-file reword preserves a document-anchored ask and its reference edge", async () => {
      const { key, primary_artifact_id } = await createIssue(PROJECT, "Ask about a route passage");
      const ref = await addRef(key, FIRST_NAME);
      const quote = "There are two routes from camp.";
      const id = await ask(
        key,
        QUESTION,
        "--anchor-json",
        JSON.stringify({ artifact: "spec", quote }),
        "--ref",
        ref
      );
      const before = await expectAsk(key, id, `${QUESTION}\n\nRef: ${ref}`, [ref]);
      expect(before.ask.anchor).toMatchObject({ artifact_id: primary_artifact_id, quote });
      expect(before.ask.block_id ?? null).toBeNull();

      await editQuestionFile(key, id, REWORDED);

      const after = await expectAsk(key, id, `${REWORDED}\n\nRef: ${ref}`, [ref]);
      expect(after.ask.anchor).toEqual(before.ask.anchor);
      expect(after.ask.block_id ?? null).toBeNull();
      expect(after.mentions).toEqual(before.mentions);
    }, 5_000);

    test("an older HTTP editor can reword an ask and keep its attached reference", async () => {
      const { key } = await createIssue(PROJECT, "Keep a reference through an older editor");
      const ref = await addRef(key, FIRST_NAME);
      const id = await ask(key, QUESTION, "--ref", ref);
      await expectAsk(key, id, `${QUESTION}\n\nRef: ${ref}`, [ref]);

      await asPerson("PATCH", `/api/v1/asks/${id}`, { question: REWORDED });

      await expectAsk(key, id, `${REWORDED}\n\nRef: ${ref}`, [ref]);
    }, 5_000);

    test("question-file reword preserves a legacy Ref footer and its exact artifact edge", async () => {
      const { key } = await createIssue(PROJECT, "Keep an older ask's route reference");
      const ref = await addRef(key, FIRST_NAME);
      const original = `${QUESTION}\n\nRef: ${ref}`;
      const id = await askV1(key, original);
      const before = await expectAsk(key, id, original, [ref]);

      await editQuestionFile(key, id, REWORDED);

      const after = await expectAsk(key, id, `${REWORDED}\n\nRef: ${ref}`, [ref]);
      expect(after.mentions).toEqual(before.mentions);
    }, 5_000);

    test("question-file reword replaces a nonterminal authored Ref line", async () => {
      const { key } = await createIssue(PROJECT, "Edit a reference written into an older ask");
      const ref = await addRef(key, FIRST_NAME);
      const authored = `${QUESTION}\n\nRef: ${ref}\n\nCheck the elevation before leaving.`;
      const id = await askV1(key, authored);
      await expectAsk(key, id, authored, [ref]);

      await editQuestionFile(key, id, REWORDED);

      await expectAsk(key, id, REWORDED, []);
    }, 5_000);

    test("941 authored UTF-16 units fit with a reference that takes the stored question past 1000", async () => {
      const { key } = await createIssue(PROJECT, "Fit a question with a long route reference");
      const ref = await addRef(key, FIRST_NAME);
      const question = `${"x".repeat(938)}😀?`;
      const stored = `${question}\n\nRef: ${ref}`;
      expect(question).toHaveLength(941);
      expect(stored.length).toBeGreaterThan(1000);

      const id = await ask(key, question, "--ref", ref);

      await expectAsk(key, id, stored, [ref]);
    }, 5_000);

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
    }, 5_000);

    test("question-file reword preserves a structured Ref and two pinned pictures", async () => {
      const { key } = await createIssue(PROJECT, "Keep a route reference and its two photos");
      const ref = await addRef(key, FIRST_NAME);
      const north = await picture(key, "north.png");
      const south = await picture(key, "south.png");
      const northRef = `dispatch://${key}/artifact/north-png`;
      const southRef = `dispatch://${key}/artifact/south-png`;
      const attachments = `\n\nRef: ${ref}\n\n![north.png](${northRef}@v1)\n![south.png](${southRef}@v1)`;
      const refs = [ref, northRef, southRef];
      const id = await ask(key, QUESTION, "--ref", ref, "--image", north, "--image", south);
      const before = await expectAsk(key, id, `${QUESTION}${attachments}`, refs);

      await editQuestionFile(key, id, REWORDED);

      const after = await expectAsk(key, id, `${REWORDED}${attachments}`, refs);
      expect(after.mentions).toEqual(before.mentions);

      const withCitation = `${REWORDED} See ${southRef}@v1.`;
      await editQuestionFile(key, id, `${withCitation}\n\n![north.png](${northRef}@v1)`);
      await expectAsk(key, id, `${withCitation}${attachments}`, refs);
    }, 5_000);

    test("the API accepts a 1000-unit raw question with a ref and refuses 1001 units", async () => {
      const { key } = await createIssue(PROJECT, "Measure a raw API question with a ref");
      const ref = await addRef(key, FIRST_NAME);
      const question = `${"x".repeat(998)}😀`;
      const { id } = await asPerson<{ id: string }>("POST", `/api/v1/issues/${key}/asks`, {
        question,
        ref,
      });
      await expectAsk(key, id, `${question}\n\nRef: ${ref}`, [ref]);

      await expect(
        asPerson("POST", `/api/v1/issues/${key}/asks`, {
          question: `${question}?`,
          ref,
        })
      ).rejects.toThrow("CAP_EXCEEDED");
    }, 5_000);

    test("the API applies the UTF-16 cap to authored_question when question is shorter", async () => {
      const { key } = await createIssue(
        PROJECT,
        "Refuse overlong authored text in a compatible request"
      );
      const ref = await addRef(key, FIRST_NAME);

      await expect(
        asPerson("POST", `/api/v1/issues/${key}/asks`, {
          question: `${QUESTION}\n\nRef: ${ref}`,
          authored_question: `${"x".repeat(999)}😀`,
          ref,
        })
      ).rejects.toThrow("CAP_EXCEEDED");
    }, 5_000);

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
    }, 5_000);

    test.each([
      ["live", []],
      ["dry-run", ["--dry-run"]],
    ] as const)(
      "%s ask refuses the combined 32000-unit overflow before storing pictures or an ask",
      async (mode, flags) => {
        const { key } = await createIssue(
          PROJECT,
          `Refuse combined wording with pictures in ${mode}`
        );
        const existing = await picture(key, "existing.png");
        const fresh = await picture(key, "fresh.png");
        const question = `${"x".repeat(964)}😀?`;
        const label = "Yes";
        const paddedLabel = `${"\u00a0".repeat(64)}${label}\t`;
        const description = "x".repeat(31_030);
        expect(question).toHaveLength(967);
        expect(question.length + label.length + description.length).toBe(32_000);

        const existingMarkdown = `\n\n![existing.png](dispatch://${key}/artifact/existing-png@v1)`;
        const fittingDescription = description.slice(0, -existingMarkdown.length);
        const seed = await ask(
          key,
          question,
          "--options-json",
          JSON.stringify([{ label: paddedLabel, description: fittingDescription }]),
          "--image",
          existing
        );
        const listAsks = () =>
          asPerson<AskRead["ask"][]>("GET", `/api/v1/issues/${key}/asks?state=all`);
        const asksBefore = await listAsks();
        expect(asksBefore).toHaveLength(1);
        expect(asksBefore[0]).toMatchObject({
          id: seed,
          question: `${question}${existingMarkdown}`,
          options: [{ label, description: fittingDescription }],
        });
        const artifactsBefore = await readArtifacts(key);
        expect(artifactsBefore.filter((row) => row.name.endsWith(".png"))).toEqual([
          {
            id: expect.any(String),
            name: "existing.png",
            deleted_at: null,
            versions: [{ number: 1, mime: "image/png" }],
          },
        ]);

        const run = await runAs(SESSION, "ask", [
          "--issue",
          key,
          "--question",
          question,
          "--options-json",
          JSON.stringify([{ label, description }]),
          "--image",
          existing,
          "--image",
          fresh,
          ...flags,
        ]);
        const artifactsAfter = await readArtifacts(key);
        const asksAfter = await listAsks();
        const output = run.stdout + run.stderr;
        expect(run.code, output).not.toBe(0);
        expect(output).toContain("CAP_EXCEEDED");
        expect(output).toMatch(/\b32,?000\b/);
        expect(artifactsAfter).toEqual(artifactsBefore);
        expect(asksAfter).toEqual(asksBefore);

        const near = await runAs(SESSION, "ask", [
          "--issue",
          key,
          "--question",
          question,
          "--options-json",
          JSON.stringify([{ label, description: `${fittingDescription}x` }]),
          "--image",
          existing,
          ...flags,
        ]);
        const nearOutput = near.stdout + near.stderr;
        expect(await readArtifacts(key), nearOutput).toEqual(artifactsBefore);
        expect(await listAsks(), nearOutput).toEqual(asksBefore);
        expect(near.code, nearOutput).not.toBe(0);
        expect(nearOutput).toMatch(/CAP_EXCEEDED.*32001/s);
      },
      5_000
    );

    test("multipart upload with a stale picture pin leaves the artifact inventory unchanged", async () => {
      const { key, ref, post, before, expectNextPin } = await bearingUpload(
        "Refuse a stale bearing picture pin"
      );
      const stale = await post(`${ref}@v1`);
      const body = await stale.text();

      expect(await readArtifacts(key), `${stale.status}: ${body}`).toEqual(before);
      expect(stale.status, body).toBeGreaterThanOrEqual(400);
      expect(stale.status, body).toBeLessThan(500);

      await expectNextPin();
    }, 5_000);

    test("multipart upload with the next picture pin stores version 2", async () => {
      const { expectNextPin } = await bearingUpload("Keep the next bearing picture pin");
      await expectNextPin();
    }, 5_000);
  }
);
