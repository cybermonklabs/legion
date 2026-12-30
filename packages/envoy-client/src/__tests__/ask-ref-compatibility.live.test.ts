import { describe, expect, test } from "bun:test";
import type { AskRead } from "@legion/contracts";
import { until } from "@legion/test-fixtures/wait";
import {
  FIRST_NAME,
  PROJECT,
  QUESTION,
  REWORDED,
  SESSION,
  useAskRefStack,
} from "../../test/ask-ref-live-fixture";
import { useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import { dispatchStackEnabled } from "../../test/dispatch-stack";

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)("ask attachment compatibility through Dispatch", () => {
  const {
    addRef,
    asPerson,
    ask,
    askV1,
    cli,
    createIssue,
    editQuestionFile,
    expectAsk,
    picture,
    readArtifacts,
    runAs,
  } = useAskRefStack(directories);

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

  test("edit-ask points reference and picture edits at the document for a block-backed ask", async () => {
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
      const rows = await asPerson<AskRead["ask"][]>("GET", `/api/v1/issues/${key}/asks?state=all`);
      return rows.find((candidate) => candidate.block_id === "route-choice");
    });
    const ref = await addRef(key, FIRST_NAME);
    const image = await picture(key, "ridge.png");
    const artifactsBefore = await readArtifacts(key);

    // Each refused edit writes nothing, so they run together: each CLI run takes 0.2-0.5 s.
    const attempts = await Promise.all(
      [
        ["--ref", ref],
        ["--clear-ref"],
        ["--question", REWORDED, "--ref", ref, "--delete-count", "0"],
        ["--image", image],
        ["--clear-images"],
      ].map((flags) => runAs(SESSION, "edit-ask", ["--ask", row.id, ...flags]))
    );
    for (const attempt of attempts) {
      const output = attempt.stdout + attempt.stderr;
      expect(attempt.code, output).not.toBe(0);
      expect(output).toContain("ASK_BLOCK_TEXT");
    }
    await expectAsk(key, row.id, QUESTION, []);
    expect(await readArtifacts(key)).toEqual(artifactsBefore);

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

    // The author's own picture line stays as written. The footer follows the wording, and only the
    // picture the wording does not show is added after it.
    const withCitation = `${REWORDED} See ${southRef}@v1.`;
    const authored = `${withCitation}\n\n![north.png](${northRef}@v1)`;
    await editQuestionFile(key, id, authored);
    await expectAsk(key, id, `${authored}\n\nRef: ${ref}\n\n![south.png](${southRef}@v1)`, refs);
  }, 5_000);
});
